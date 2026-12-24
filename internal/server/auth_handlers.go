package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type authStatusResponse struct {
	AuthEnabled   bool                `json:"authEnabled"`
	SetupRequired bool                `json:"setupRequired"`
	User          *User               `json:"user,omitempty"`
	HasPassword   bool                `json:"hasPassword,omitempty"`
	Providers     []map[string]string `json:"providers,omitempty"`
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authEnabled() {
		writeJSON(w, http.StatusOK, authStatusResponse{})
		return
	}
	count, err := s.auth.store.CountUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check accounts")
		return
	}
	response := authStatusResponse{AuthEnabled: true, SetupRequired: count == 0}
	if count > 0 {
		response.Providers = s.enabledProviders(r.Context())
		user, _, viaCookie, err := s.identify(r)
		if err == nil && user != nil && (!viaCookie || sameOrigin(r)) {
			response.User = user
			if _, hash, err := s.auth.store.UserByEmail(r.Context(), user.Email); err == nil {
				response.HasPassword = hash != passwordlessHash
			}
		}
	}
	writeJSON(w, http.StatusOK, response)
}

type credentialsRequest struct {
	SetupCode string `json:"setupCode,omitempty"`
	Invite    string `json:"invite,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email"`
	Password  string `json:"password"`
}

// setupFirstAdmin creates the first account. It only works while there are no
// accounts, and needs the setup code from the server log.
func (s *Server) setupFirstAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return
	}
	var req credentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	key := "setup:" + clientIP(r)
	if s.auth.limited(key) {
		writeError(w, http.StatusTooManyRequests, "too many attempts; try again in a few minutes")
		return
	}
	// Serialise setup so two requests can't both create a first admin.
	s.auth.setupMu.Lock()
	defer s.auth.setupMu.Unlock()
	count, err := s.auth.store.CountUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check accounts")
		return
	}
	if count > 0 {
		writeError(w, http.StatusConflict, "Anvil is already set up; sign in instead")
		return
	}
	code := strings.ToUpper(strings.TrimSpace(req.SetupCode))
	if s.auth.setupCode == "" || subtle.ConstantTimeCompare([]byte(code), []byte(s.auth.setupCode)) != 1 {
		s.auth.recordFailure(key)
		writeError(w, http.StatusForbidden, "the setup code is not right; find it in the Anvil server log")
		return
	}
	user, status, err := s.createAccount(r, req, RoleAdmin)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	s.auth.clearFailures(key)
	s.claimUnowned(user.ID)
	if err := s.startAuthSession(w, r, user); err != nil {
		writeError(w, http.StatusInternalServerError, "sign in")
		return
	}
	s.logger.Info("first administrator created", "user_id", user.ID)
	writeJSON(w, http.StatusCreated, user)
}

// checkNewAccount validates sign-up details without creating anything.
func (s *Server) checkNewAccount(r *http.Request, req credentialsRequest) (int, error) {
	email, err := NormalizeEmail(req.Email)
	if err != nil {
		return http.StatusBadRequest, err
	}
	if err := ValidatePassword(req.Password); err != nil {
		return http.StatusBadRequest, err
	}
	if len([]rune(strings.Join(strings.Fields(req.Name), " "))) > 80 {
		return http.StatusBadRequest, errors.New("name must be at most 80 characters")
	}
	if _, _, err := s.auth.store.UserByEmail(r.Context(), email); err == nil {
		return http.StatusConflict, errors.New("an account with this email already exists")
	} else if !errors.Is(err, ErrNotFound) {
		return http.StatusInternalServerError, errors.New("check accounts")
	}
	return 0, nil
}

func (s *Server) createAccount(r *http.Request, req credentialsRequest, role string) (*User, int, error) {
	if status, err := s.checkNewAccount(r, req); err != nil {
		return nil, status, err
	}
	email, _ := NormalizeEmail(req.Email)
	name := strings.Join(strings.Fields(req.Name), " ")
	if name == "" {
		name = strings.Split(email, "@")[0]
	}
	hash, err := HashPassword(req.Password)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.New("hash password")
	}
	id, err := NewUserID()
	if err != nil {
		return nil, http.StatusInternalServerError, errors.New("create account id")
	}
	user := &User{ID: id, Email: email, Name: name, Role: role, CreatedAt: time.Now().UTC()}
	if err := s.auth.store.CreateUser(r.Context(), user, hash); err != nil {
		return nil, http.StatusInternalServerError, errors.New("create account")
	}
	return user, http.StatusCreated, nil
}

func (s *Server) startAuthSession(w http.ResponseWriter, r *http.Request, user *User) error {
	token, err := randomToken(32)
	if err != nil {
		return err
	}
	expires := time.Now().Add(authSessionTTL)
	if err := s.auth.store.CreateAuthSession(r.Context(), hashToken(token), user.ID, expires.UTC()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(authSessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return
	}
	var req credentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	ipKey, emailKey := "login-ip:"+clientIP(r), "login-email:"+email
	if s.auth.limited(ipKey) || s.auth.limited(emailKey) {
		writeError(w, http.StatusTooManyRequests, "too many attempts; try again in a few minutes")
		return
	}
	user, hash, err := s.auth.store.UserByEmail(r.Context(), email)
	if err != nil && !errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "check accounts")
		return
	}
	if user == nil {
		hash = dummyHash
	}
	if !verifyPassword(hash, req.Password) || user == nil || user.Disabled {
		s.auth.recordFailure(ipKey)
		s.auth.recordFailure(emailKey)
		writeError(w, http.StatusUnauthorized, "email or password is not right")
		return
	}
	s.auth.clearFailures(emailKey)
	if err := s.startAuthSession(w, r, user); err != nil {
		writeError(w, http.StatusInternalServerError, "sign in")
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.authEnabled() {
		if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
			if err := s.auth.store.DeleteAuthSession(r.Context(), hashToken(cookie.Value)); err != nil {
				s.logger.Warn("delete sign-in session", "error", err)
			}
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) validInvite(r *http.Request, token string) (*Invite, error) {
	invite, err := s.auth.store.InviteByHash(r.Context(), hashToken(strings.TrimSpace(token)))
	if err != nil {
		return nil, err
	}
	if !invite.UsedAt.IsZero() || time.Now().After(invite.ExpiresAt) {
		return nil, ErrNotFound
	}
	return invite, nil
}

func (s *Server) getInvite(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return
	}
	invite, err := s.validInvite(r, r.PathValue("token"))
	if err != nil {
		writeError(w, http.StatusNotFound, "this invite link is not valid or has expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"email": invite.Email, "role": invite.Role, "expiresAt": invite.ExpiresAt})
}

func (s *Server) signup(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return
	}
	var req credentialsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	key := "signup:" + clientIP(r)
	if s.auth.limited(key) {
		writeError(w, http.StatusTooManyRequests, "too many attempts; try again in a few minutes")
		return
	}
	invite, err := s.validInvite(r, req.Invite)
	if err != nil {
		s.auth.recordFailure(key)
		writeError(w, http.StatusForbidden, "this invite link is not valid or has expired")
		return
	}
	if invite.Email != "" {
		if email, _ := NormalizeEmail(req.Email); email != invite.Email {
			writeError(w, http.StatusBadRequest, "this invite is for "+invite.Email)
			return
		}
	}
	// Check the details first, then claim the invite atomically so one link
	// can't create two accounts.
	if status, err := s.checkNewAccount(r, req); err != nil {
		writeError(w, status, err.Error())
		return
	}
	if err := s.auth.store.MarkInviteUsed(r.Context(), invite.ID, time.Now().UTC()); err != nil {
		writeError(w, http.StatusForbidden, "this invite link has already been used")
		return
	}
	user, status, err := s.createAccount(r, req, invite.Role)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	if err := s.startAuthSession(w, r, user); err != nil {
		writeError(w, http.StatusInternalServerError, "sign in")
		return
	}
	writeJSON(w, http.StatusCreated, user)
}

// --- your own account ----------------------------------------------------------

func (s *Server) currentUser(w http.ResponseWriter, r *http.Request) (*User, bool) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return nil, false
	}
	user := UserFrom(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "sign in required")
		return nil, false
	}
	return user, true
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	if user, ok := s.currentUser(w, r); ok {
		writeJSON(w, http.StatusOK, user)
	}
}

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if name == "" || len([]rune(name)) > 80 {
		writeError(w, http.StatusBadRequest, "name must be 1 to 80 characters")
		return
	}
	updated := *user
	updated.Name = name
	if err := s.auth.store.UpdateUser(r.Context(), &updated); err != nil {
		writeError(w, http.StatusInternalServerError, "update account")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// checkCurrentPassword re-confirms the password for sensitive changes, so a
// page running on Anvil's origin (such as an app preview) can't do them with
// the signed-in cookie alone.
func (s *Server) checkCurrentPassword(w http.ResponseWriter, r *http.Request, user *User, password string) bool {
	key := "confirm:" + user.ID
	if s.auth.limited(key) {
		writeError(w, http.StatusTooManyRequests, "too many attempts; try again in a few minutes")
		return false
	}
	_, hash, err := s.auth.store.UserByEmail(r.Context(), user.Email)
	if err == nil && hash == passwordlessHash {
		writeError(w, http.StatusForbidden, "set a password first (Settings → Your account); it confirms changes like this")
		return false
	}
	if err != nil || !verifyPassword(hash, password) {
		s.auth.recordFailure(key)
		writeError(w, http.StatusForbidden, "your current password is not right")
		return false
	}
	s.auth.clearFailures(key)
	return true
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Current string `json:"currentPassword"`
		New     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	// Accounts created by signing in with a provider set their first password
	// without a current one.
	if _, hash, err := s.auth.store.UserByEmail(r.Context(), user.Email); err != nil || hash != passwordlessHash {
		if !s.checkCurrentPassword(w, r, user, req.Current) {
			return
		}
	}
	if err := ValidatePassword(req.New); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	hash, err := HashPassword(req.New)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "hash password")
		return
	}
	if err := s.auth.store.SetPasswordHash(r.Context(), user.ID, hash); err != nil {
		writeError(w, http.StatusInternalServerError, "change password")
		return
	}
	// Sign out everywhere else, then keep this browser signed in.
	if err := s.auth.store.DeleteUserAuthSessions(r.Context(), user.ID); err != nil {
		s.logger.Warn("end other sign-ins", "error", err)
	}
	if err := s.startAuthSession(w, r, user); err != nil {
		writeError(w, http.StatusInternalServerError, "sign in")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAccessTokens(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	tokens, err := s.auth.store.ListAccessTokens(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list tokens")
		return
	}
	if tokens == nil {
		tokens = []*AccessToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) createAccessToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Name          string   `json:"name"`
		ExpiresInDays int      `json:"expiresInDays"`
		Password      string   `json:"password"`
		Scopes        []string `json:"scopes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if name == "" || len([]rune(name)) > 80 {
		writeError(w, http.StatusBadRequest, "name must be 1 to 80 characters")
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		writeError(w, http.StatusBadRequest, "expiry must be between 0 (never) and 3650 days")
		return
	}
	scopes, err := normalizeScopes(req.Scopes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.checkCurrentPassword(w, r, user, req.Password) {
		return
	}
	secret, err := randomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create token")
		return
	}
	value := accessTokenPrefix + secret
	id, err := newID("tok_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create token")
		return
	}
	token := &AccessToken{ID: id, UserID: user.ID, Name: name, Last4: value[len(value)-4:], Scopes: scopes, CreatedAt: time.Now().UTC()}
	if req.ExpiresInDays > 0 {
		token.ExpiresAt = token.CreatedAt.Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
	}
	if err := s.auth.store.CreateAccessToken(r.Context(), token, hashToken(value)); err != nil {
		writeError(w, http.StatusInternalServerError, "create token")
		return
	}
	response := map[string]any{"token": value, "accessToken": token}
	if len(scopes) == 0 {
		// Left out by choice or by mistake, so say what it means.
		response["warning"] = fullAccessWarning
	}
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) deleteAccessToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	if err := s.auth.store.DeleteAccessToken(r.Context(), user.ID, r.PathValue("id")); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "revoke token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- administration ----------------------------------------------------------

func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(w, r); !ok || !s.requireAdmin(w, r) {
		return
	}
	users, err := s.auth.store.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list users")
		return
	}
	// Admins see how much each person uses, never what they work on.
	type userSummary struct {
		*User
		Workspaces int `json:"workspaces"`
		Running    int `json:"running"`
	}
	counts := map[string]*userSummary{}
	summaries := make([]*userSummary, 0, len(users))
	for _, user := range users {
		summary := &userSummary{User: user}
		counts[user.ID] = summary
		summaries = append(summaries, summary)
	}
	s.mu.RLock()
	for _, session := range s.sessions {
		if summary := counts[session.OwnerID]; summary != nil && session.Status != "deleted" {
			summary.Workspaces++
			if session.Status == "running" {
				summary.Running++
			}
		}
	}
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"users": summaries})
}

func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.currentUser(w, r)
	if !ok || !s.requireAdmin(w, r) {
		return
	}
	var req struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	target, err := s.auth.store.UserByID(r.Context(), r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "user not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "find user")
		return
	}
	updated := *target
	if req.Role != nil {
		if *req.Role != RoleAdmin && *req.Role != RoleMember {
			writeError(w, http.StatusBadRequest, "role must be admin or member")
			return
		}
		updated.Role = *req.Role
	}
	if req.Disabled != nil {
		updated.Disabled = *req.Disabled
	}
	if target.ID == admin.ID && (updated.Disabled || updated.Role != RoleAdmin) {
		writeError(w, http.StatusBadRequest, "you can't remove your own admin access")
		return
	}
	if err := s.auth.store.UpdateUser(r.Context(), &updated); err != nil {
		writeError(w, http.StatusInternalServerError, "update user")
		return
	}
	if updated.Disabled && !target.Disabled {
		if err := s.auth.store.DeleteUserAuthSessions(r.Context(), target.ID); err != nil {
			s.logger.Warn("end sign-ins of disabled user", "error", err)
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) adminListInvites(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(w, r); !ok || !s.requireAdmin(w, r) {
		return
	}
	invites, err := s.auth.store.ListInvites(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list invites")
		return
	}
	open := []*Invite{}
	for _, invite := range invites {
		if invite.UsedAt.IsZero() && time.Now().Before(invite.ExpiresAt) {
			open = append(open, invite)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": open})
}

func (s *Server) adminCreateInvite(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.currentUser(w, r)
	if !ok || !s.requireAdmin(w, r) {
		return
	}
	var req struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	role := req.Role
	if role == "" {
		role = RoleMember
	}
	if role != RoleAdmin && role != RoleMember {
		writeError(w, http.StatusBadRequest, "role must be admin or member")
		return
	}
	email := ""
	if strings.TrimSpace(req.Email) != "" {
		normalized, err := NormalizeEmail(req.Email)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		email = normalized
	}
	token, err := randomToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create invite")
		return
	}
	id, err := newID("inv_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create invite")
		return
	}
	now := time.Now().UTC()
	invite := &Invite{ID: id, Email: email, Role: role, CreatedBy: admin.ID, CreatedAt: now, ExpiresAt: now.Add(inviteTTL)}
	if err := s.auth.store.CreateInvite(r.Context(), invite, hashToken(token)); err != nil {
		writeError(w, http.StatusInternalServerError, "create invite")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"invite": invite, "token": token, "path": "/ui/?invite=" + token})
}

func (s *Server) adminDeleteInvite(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(w, r); !ok || !s.requireAdmin(w, r) {
		return
	}
	if err := s.auth.store.DeleteInvite(r.Context(), r.PathValue("id")); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "invite not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete invite")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
