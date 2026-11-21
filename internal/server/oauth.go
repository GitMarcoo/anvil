package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// Sign in with Forgejo/Gitea, GitHub, GitLab or any OpenID Connect provider.
// Administrators register providers; people link them to their account, or
// join through an invite. Signing in with a git host can also connect it for
// agents, using short-lived OAuth tokens that Anvil refreshes.

var signInProviderTypes = []string{"forgejo", "gitea", "github", "gitlab", "oidc"}

type SignInProvider struct {
	ID                 string    `json:"id"`
	Type               string    `json:"type"`
	Name               string    `json:"name"`
	BaseURL            string    `json:"baseUrl"`
	ClientID           string    `json:"clientId"`
	ClientSecretSealed string    `json:"-"`
	Scopes             string    `json:"scopes"`
	ConnectGit         bool      `json:"connectGit"`
	Enabled            bool      `json:"enabled"`
	CreatedAt          time.Time `json:"createdAt"`
}

type Identity struct {
	ProviderID string    `json:"providerId"`
	Subject    string    `json:"-"`
	UserID     string    `json:"-"`
	Email      string    `json:"email,omitempty"`
	Username   string    `json:"username,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

type OAuthStore interface {
	ListSignInProviders(ctx context.Context) ([]*SignInProvider, error)
	SaveSignInProvider(ctx context.Context, provider *SignInProvider) error
	DeleteSignInProvider(ctx context.Context, id string) error
	IdentityUser(ctx context.Context, providerID string, subject string) (string, error)
	SaveIdentity(ctx context.Context, identity Identity) error
	ListIdentities(ctx context.Context, userID string) ([]Identity, error)
	DeleteIdentity(ctx context.Context, userID string, providerID string) error
}

type pendingSignIn struct {
	providerID string
	verifier   string
	invite     string
	linkUserID string
	created    time.Time
}

type oauthState struct {
	store   OAuthStore
	mu      sync.Mutex
	pending map[string]pendingSignIn
}

func (s *Server) SetOAuthStore(store OAuthStore) {
	s.oauth = &oauthState{store: store, pending: map[string]pendingSignIn{}}
}

func (s *Server) oauthReady() bool { return s.oauth != nil && s.authEnabled() }

// publicBaseURL is where browsers reach Anvil; OAuth callbacks go there.
func publicBaseURL(r *http.Request) string {
	if configured := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")), "/"); configured != "" {
		return configured
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	host := r.Host
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
		host = strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	return scheme + "://" + host
}

func callbackURL(r *http.Request, providerID string) string {
	return publicBaseURL(r) + "/auth/oauth/" + providerID + "/callback"
}

func defaultScopes(providerType string, connectGit bool) string {
	switch providerType {
	case "github":
		if connectGit {
			return "read:user user:email repo"
		}
		return "read:user user:email"
	case "gitlab":
		if connectGit {
			return "openid profile email api write_repository"
		}
		return "openid profile email"
	}
	return "openid profile email"
}

type providerEndpoints struct {
	auth, token, userinfo string
}

func (s *Server) endpointsFor(ctx context.Context, provider *SignInProvider) (providerEndpoints, error) {
	if provider.Type == "github" {
		base := strings.TrimRight(provider.BaseURL, "/")
		if base == "" || strings.Contains(base, "://github.com") {
			return providerEndpoints{auth: "https://github.com/login/oauth/authorize", token: "https://github.com/login/oauth/access_token", userinfo: "https://api.github.com/user"}, nil
		}
		return providerEndpoints{auth: base + "/login/oauth/authorize", token: base + "/login/oauth/access_token", userinfo: base + "/api/v3/user"}, nil
	}
	var discovery struct {
		Auth     string `json:"authorization_endpoint"`
		Token    string `json:"token_endpoint"`
		UserInfo string `json:"userinfo_endpoint"`
	}
	status, err := s.oauthGetJSON(ctx, strings.TrimRight(provider.BaseURL, "/")+"/.well-known/openid-configuration", "", &discovery)
	if err != nil {
		return providerEndpoints{}, fmt.Errorf("read the provider's OpenID configuration: %w", err)
	}
	if status != http.StatusOK || discovery.Auth == "" || discovery.Token == "" || discovery.UserInfo == "" {
		return providerEndpoints{}, fmt.Errorf("the provider's OpenID configuration is incomplete (HTTP %d)", status)
	}
	return providerEndpoints{auth: discovery.Auth, token: discovery.Token, userinfo: discovery.UserInfo}, nil
}

func (s *Server) oauthGetJSON(ctx context.Context, endpoint, bearer string, out any) (int, error) {
	client := http.DefaultClient
	if s.connections != nil {
		client = s.connections.httpClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 || out == nil {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
}

func (s *Server) oauthConfig(ctx context.Context, r *http.Request, provider *SignInProvider) (*oauth2.Config, providerEndpoints, error) {
	endpoints, err := s.endpointsFor(ctx, provider)
	if err != nil {
		return nil, endpoints, err
	}
	if !s.connectionsReady() {
		return nil, endpoints, errors.New("stored keys are unavailable: " + s.connections.boxError)
	}
	secret, err := s.connections.box.Open(provider.ClientSecretSealed, provider.ID)
	if err != nil {
		return nil, endpoints, err
	}
	config := &oauth2.Config{
		ClientID:     provider.ClientID,
		ClientSecret: secret,
		Endpoint:     oauth2.Endpoint{AuthURL: endpoints.auth, TokenURL: endpoints.token},
		Scopes:       strings.Fields(provider.Scopes),
	}
	if r != nil {
		config.RedirectURL = callbackURL(r, provider.ID)
	}
	return config, endpoints, nil
}

type providerUser struct {
	Subject, Email, Name, Username string
	EmailVerified                  bool
}

func (s *Server) fetchProviderUser(ctx context.Context, provider *SignInProvider, endpoints providerEndpoints, token string) (providerUser, error) {
	if provider.Type == "github" {
		var user struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Name  string `json:"name"`
			Email string `json:"email"`
		}
		if status, err := s.oauthGetJSON(ctx, endpoints.userinfo, token, &user); err != nil || status != http.StatusOK {
			return providerUser{}, fmt.Errorf("read GitHub account (HTTP %d): %v", status, err)
		}
		result := providerUser{Subject: strconv.FormatInt(user.ID, 10), Username: user.Login, Name: user.Name}
		var emails []struct {
			Email    string `json:"email"`
			Primary  bool   `json:"primary"`
			Verified bool   `json:"verified"`
		}
		if status, err := s.oauthGetJSON(ctx, strings.TrimSuffix(endpoints.userinfo, "/user")+"/user/emails", token, &emails); err == nil && status == http.StatusOK {
			for _, email := range emails {
				if email.Primary && email.Verified {
					result.Email, result.EmailVerified = email.Email, true
				}
			}
		}
		if result.Subject == "0" {
			return providerUser{}, errors.New("GitHub did not return an account id")
		}
		return result, nil
	}
	var info struct {
		Subject       string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
		Name          string `json:"name"`
		Preferred     string `json:"preferred_username"`
		Nickname      string `json:"nickname"`
	}
	if status, err := s.oauthGetJSON(ctx, endpoints.userinfo, token, &info); err != nil || status != http.StatusOK {
		return providerUser{}, fmt.Errorf("read account from the provider (HTTP %d): %v", status, err)
	}
	if info.Subject == "" {
		return providerUser{}, errors.New("the provider did not return an account id")
	}
	verified := info.EmailVerified == true || info.EmailVerified == "true"
	username := info.Preferred
	if username == "" {
		username = info.Nickname
	}
	return providerUser{Subject: info.Subject, Email: info.Email, EmailVerified: verified, Name: info.Name, Username: username}, nil
}

func (s *Server) findSignInProvider(ctx context.Context, id string) (*SignInProvider, error) {
	providers, err := s.oauth.store.ListSignInProviders(ctx)
	if err != nil {
		return nil, err
	}
	for _, provider := range providers {
		if provider.ID == id {
			return provider, nil
		}
	}
	return nil, ErrNotFound
}

func (s *Server) enabledProviders(ctx context.Context) []map[string]string {
	if !s.oauthReady() {
		return nil
	}
	providers, err := s.oauth.store.ListSignInProviders(ctx)
	if err != nil {
		return nil
	}
	var out []map[string]string
	for _, provider := range providers {
		if provider.Enabled {
			out = append(out, map[string]string{"id": provider.ID, "name": provider.Name, "type": provider.Type})
		}
	}
	return out
}

func authErrorRedirect(w http.ResponseWriter, r *http.Request, message string) {
	http.Redirect(w, r, "/ui/?authError="+url.QueryEscape(message), http.StatusFound)
}

// startOAuth sends the browser to the provider. ?invite= carries an invite
// through sign-up; ?link=1 links the provider to the signed-in account.
func (s *Server) startOAuth(w http.ResponseWriter, r *http.Request) {
	if !s.oauthReady() {
		writeError(w, http.StatusNotFound, "sign-in providers are not enabled")
		return
	}
	provider, err := s.findSignInProvider(r.Context(), r.PathValue("id"))
	if err != nil || !provider.Enabled {
		authErrorRedirect(w, r, "That sign-in option is not available.")
		return
	}
	config, _, err := s.oauthConfig(r.Context(), r, provider)
	if err != nil {
		authErrorRedirect(w, r, "Sign-in with "+provider.Name+" is not working: "+err.Error())
		return
	}
	pending := pendingSignIn{providerID: provider.ID, verifier: oauth2.GenerateVerifier(), invite: r.URL.Query().Get("invite"), created: time.Now()}
	if r.URL.Query().Get("link") == "1" {
		user := UserFrom(r.Context())
		if user == nil {
			authErrorRedirect(w, r, "Sign in first, then link your account.")
			return
		}
		pending.linkUserID = user.ID
	}
	state, err := randomToken(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "start sign-in")
		return
	}
	s.oauth.mu.Lock()
	for key, value := range s.oauth.pending {
		if time.Since(value.created) > 10*time.Minute {
			delete(s.oauth.pending, key)
		}
	}
	s.oauth.pending[state] = pending
	s.oauth.mu.Unlock()
	http.Redirect(w, r, config.AuthCodeURL(state, oauth2.S256ChallengeOption(pending.verifier)), http.StatusFound)
}

func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	if !s.oauthReady() {
		writeError(w, http.StatusNotFound, "sign-in providers are not enabled")
		return
	}
	state := r.URL.Query().Get("state")
	s.oauth.mu.Lock()
	pending, ok := s.oauth.pending[state]
	delete(s.oauth.pending, state)
	s.oauth.mu.Unlock()
	if !ok || pending.providerID != r.PathValue("id") || time.Since(pending.created) > 10*time.Minute {
		authErrorRedirect(w, r, "That sign-in attempt expired. Please try again.")
		return
	}
	if message := r.URL.Query().Get("error_description"); message != "" || r.URL.Query().Get("error") != "" {
		authErrorRedirect(w, r, "The provider cancelled the sign-in. "+message)
		return
	}
	provider, err := s.findSignInProvider(r.Context(), pending.providerID)
	if err != nil {
		authErrorRedirect(w, r, "That sign-in option is not available.")
		return
	}
	config, endpoints, err := s.oauthConfig(r.Context(), r, provider)
	if err != nil {
		authErrorRedirect(w, r, err.Error())
		return
	}
	token, err := config.Exchange(r.Context(), r.URL.Query().Get("code"), oauth2.VerifierOption(pending.verifier))
	if err != nil {
		authErrorRedirect(w, r, provider.Name+" did not accept the sign-in. Check the client ID, secret and callback URL.")
		return
	}
	account, err := s.fetchProviderUser(r.Context(), provider, endpoints, token.AccessToken)
	if err != nil {
		authErrorRedirect(w, r, err.Error())
		return
	}
	ctx := r.Context()
	linkedUserID, err := s.oauth.store.IdentityUser(ctx, provider.ID, account.Subject)
	if err != nil && !errors.Is(err, ErrNotFound) {
		authErrorRedirect(w, r, "Could not check linked accounts.")
		return
	}
	identity := Identity{ProviderID: provider.ID, Subject: account.Subject, Email: account.Email, Username: account.Username, CreatedAt: time.Now().UTC()}

	var user *User
	switch {
	case pending.linkUserID != "":
		if linkedUserID != "" && linkedUserID != pending.linkUserID {
			authErrorRedirect(w, r, "That "+provider.Name+" account is already linked to another Anvil account.")
			return
		}
		identity.UserID = pending.linkUserID
		if err := s.oauth.store.SaveIdentity(ctx, identity); err != nil {
			authErrorRedirect(w, r, "Could not link the account.")
			return
		}
		s.connectOAuthGit(ctx, provider, pending.linkUserID, account, token)
		http.Redirect(w, r, "/ui/?view=settings&linked="+url.QueryEscape(provider.Name), http.StatusFound)
		return
	case linkedUserID != "":
		user, err = s.auth.store.UserByID(ctx, linkedUserID)
		if err != nil || user.Disabled {
			authErrorRedirect(w, r, "This account can't sign in. Ask an administrator.")
			return
		}
	case pending.invite != "":
		user, err = s.signUpWithProvider(r, provider, account, pending.invite)
		if err != nil {
			authErrorRedirect(w, r, err.Error())
			return
		}
		identity.UserID = user.ID
		if err := s.oauth.store.SaveIdentity(ctx, identity); err != nil {
			authErrorRedirect(w, r, "Could not link the account.")
			return
		}
	default:
		authErrorRedirect(w, r, "No Anvil account is linked to this "+provider.Name+" account. Sign in with your password and link it under Settings, or ask an administrator for an invite.")
		return
	}
	s.connectOAuthGit(ctx, provider, user.ID, account, token)
	if err := s.startAuthSession(w, r, user); err != nil {
		authErrorRedirect(w, r, "Could not sign in.")
		return
	}
	http.Redirect(w, r, "/ui/", http.StatusFound)
}

// passwordlessHash marks accounts created through a provider; no password
// matches it until the person sets one.
const passwordlessHash = "!"

func (s *Server) signUpWithProvider(r *http.Request, provider *SignInProvider, account providerUser, inviteToken string) (*User, error) {
	invite, err := s.validInvite(r, inviteToken)
	if err != nil {
		return nil, errors.New("this invite link is not valid or has expired")
	}
	email, err := NormalizeEmail(account.Email)
	if err != nil {
		return nil, errors.New(provider.Name + " did not share an email address; join with email and password instead")
	}
	if invite.Email != "" && invite.Email != email {
		return nil, errors.New("this invite is for " + invite.Email)
	}
	if _, _, err := s.auth.store.UserByEmail(r.Context(), email); err == nil {
		return nil, errors.New("an Anvil account with " + email + " already exists; sign in with it and link " + provider.Name + " under Settings")
	}
	if err := s.auth.store.MarkInviteUsed(r.Context(), invite.ID, time.Now().UTC()); err != nil {
		return nil, errors.New("this invite link has already been used")
	}
	id, err := NewUserID()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(account.Name)
	if name == "" {
		name = account.Username
	}
	if name == "" {
		name = strings.Split(email, "@")[0]
	}
	user := &User{ID: id, Email: email, Name: name, Role: invite.Role, CreatedAt: time.Now().UTC()}
	if err := s.auth.store.CreateUser(r.Context(), user, passwordlessHash); err != nil {
		return nil, errors.New("could not create the account")
	}
	return user, nil
}

// connectOAuthGit stores the provider's token as the user's git connection
// when the provider is a git host and the admin enabled it.
func (s *Server) connectOAuthGit(ctx context.Context, provider *SignInProvider, userID string, account providerUser, token *oauth2.Token) {
	if !provider.ConnectGit || provider.Type == "oidc" || !s.connectionsReady() || token.AccessToken == "" {
		return
	}
	connections, err := s.connections.store.ListConnections(ctx, userID)
	if err != nil {
		return
	}
	var connection *Connection
	for _, existing := range connections {
		if existing.SignInProvider == provider.ID {
			connection = existing
		}
	}
	now := time.Now().UTC()
	if connection == nil {
		id, err := newID("con_")
		if err != nil {
			return
		}
		base := strings.TrimRight(provider.BaseURL, "/")
		if provider.Type == "github" && base == "" {
			base = "https://github.com"
		}
		parsed, _ := url.Parse(base)
		name := provider.Name
		if parsed != nil {
			name = parsed.Host
		}
		connection = &Connection{ID: id, OwnerID: userID, Kind: ConnectionGit, Provider: provider.Type, Name: name, BaseURL: base, Permissions: defaultGitPermissions(), SignInProvider: provider.ID, CreatedAt: now}
	}
	sealed, err := s.connections.box.Seal(token.AccessToken, connection.ID)
	if err != nil {
		return
	}
	refresh := ""
	if token.RefreshToken != "" {
		if refresh, err = s.connections.box.Seal(token.RefreshToken, connection.ID); err != nil {
			return
		}
	}
	connection.AuthType, connection.SecretSealed, connection.RefreshSealed = "oauth", sealed, refresh
	connection.Last4, connection.TokenExpiresAt, connection.UpdatedAt = lastFour(token.AccessToken), token.Expiry.UTC(), now
	connection.Username = account.Username
	connection.Detail = "Signed in with " + provider.Name
	if err := s.connections.store.SaveConnection(ctx, connection); err != nil {
		s.logger.Warn("save sign-in git connection", "error", err)
		return
	}
	s.audit(ctx, AuditEvent{UserID: userID, ConnectionID: connection.ID, Action: "connection.oauth", Detail: provider.Name})
}

func (s *Server) refreshOAuthConnection(ctx context.Context, connection *Connection) error {
	if s.oauth == nil {
		return errors.New("sign-in providers are not enabled")
	}
	provider, err := s.findSignInProvider(ctx, connection.SignInProvider)
	if err != nil {
		return errors.New("the sign-in provider for this connection was removed; sign in again")
	}
	config, _, err := s.oauthConfig(ctx, nil, provider)
	if err != nil {
		return err
	}
	refresh, err := s.connections.box.Open(connection.RefreshSealed, connection.ID)
	if err != nil {
		return err
	}
	token, err := config.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh, Expiry: time.Now().Add(-time.Hour)}).Token()
	if err != nil {
		return fmt.Errorf("sign in with %s again: %w", provider.Name, err)
	}
	if connection.SecretSealed, err = s.connections.box.Seal(token.AccessToken, connection.ID); err != nil {
		return err
	}
	if token.RefreshToken != "" {
		if connection.RefreshSealed, err = s.connections.box.Seal(token.RefreshToken, connection.ID); err != nil {
			return err
		}
	}
	connection.Last4, connection.TokenExpiresAt, connection.UpdatedAt = lastFour(token.AccessToken), token.Expiry.UTC(), time.Now().UTC()
	return s.connections.store.SaveConnection(ctx, connection)
}

// --- linked sign-ins -------------------------------------------------------------

func (s *Server) listIdentities(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return
	}
	if !s.oauthReady() {
		writeJSON(w, http.StatusOK, map[string]any{"identities": []Identity{}})
		return
	}
	identities, err := s.oauth.store.ListIdentities(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list linked accounts")
		return
	}
	if identities == nil {
		identities = []Identity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"identities": identities})
}

func (s *Server) deleteIdentity(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(w, r)
	if !ok || !s.oauthReady() {
		return
	}
	// Keep a way to sign in: passwordless accounts need another linked provider.
	_, hash, err := s.auth.store.UserByEmail(r.Context(), user.Email)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check account")
		return
	}
	identities, err := s.oauth.store.ListIdentities(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list linked accounts")
		return
	}
	if hash == passwordlessHash && len(identities) <= 1 {
		writeError(w, http.StatusBadRequest, "set a password first, so you can still sign in")
		return
	}
	if err := s.oauth.store.DeleteIdentity(r.Context(), user.ID, r.PathValue("provider")); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "not linked")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "unlink account")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- admin: sign-in providers --------------------------------------------------

type providerRequest struct {
	Type         string `json:"type"`
	Name         string `json:"name"`
	BaseURL      string `json:"baseUrl"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	Scopes       string `json:"scopes"`
	ConnectGit   *bool  `json:"connectGit"`
	Enabled      *bool  `json:"enabled"`
}

func (s *Server) requireProviderAdmin(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.currentUser(w, r); !ok || !s.requireAdmin(w, r) {
		return false
	}
	if !s.oauthReady() {
		writeError(w, http.StatusNotFound, "sign-in providers are not enabled")
		return false
	}
	return true
}

func (s *Server) adminListProviders(w http.ResponseWriter, r *http.Request) {
	if !s.requireProviderAdmin(w, r) {
		return
	}
	providers, err := s.oauth.store.ListSignInProviders(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list providers")
		return
	}
	type view struct {
		*SignInProvider
		CallbackURL string `json:"callbackUrl"`
	}
	out := []view{}
	for _, provider := range providers {
		out = append(out, view{provider, callbackURL(r, provider.ID)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": out, "callbackBase": publicBaseURL(r) + "/auth/oauth/", "storageReady": s.connectionsReady()})
}

func (s *Server) adminSaveProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireProviderAdmin(w, r) {
		return
	}
	if !s.connectionsReady() {
		writeError(w, http.StatusServiceUnavailable, "storing the client secret needs the master key: "+s.connections.boxError)
		return
	}
	var req providerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	id := r.PathValue("id")
	var provider *SignInProvider
	if id != "" {
		found, err := s.findSignInProvider(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, "provider not found")
			return
		}
		provider = found
	} else {
		newProviderID, err := newID("idp_")
		if err != nil {
			writeError(w, http.StatusInternalServerError, "create provider id")
			return
		}
		providerType := strings.ToLower(strings.TrimSpace(req.Type))
		if !slices.Contains(signInProviderTypes, providerType) {
			writeError(w, http.StatusBadRequest, "type must be forgejo, gitea, github, gitlab or oidc")
			return
		}
		provider = &SignInProvider{ID: newProviderID, Type: providerType, Enabled: true, ConnectGit: providerType != "oidc", CreatedAt: time.Now().UTC()}
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		provider.Name = name
	}
	if req.BaseURL != "" || provider.BaseURL == "" {
		if provider.Type == "github" && strings.TrimSpace(req.BaseURL) == "" {
			provider.BaseURL = "https://github.com"
		} else {
			base, err := normalizeBaseURL(req.BaseURL)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			provider.BaseURL = base
		}
	}
	if clientID := strings.TrimSpace(req.ClientID); clientID != "" {
		provider.ClientID = clientID
	}
	if secret := strings.TrimSpace(req.ClientSecret); secret != "" {
		sealed, err := s.connections.box.Seal(secret, provider.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "encrypt client secret")
			return
		}
		provider.ClientSecretSealed = sealed
	}
	if req.ConnectGit != nil {
		provider.ConnectGit = *req.ConnectGit && provider.Type != "oidc"
	}
	if req.Enabled != nil {
		provider.Enabled = *req.Enabled
	}
	if scopes := strings.Join(strings.Fields(req.Scopes), " "); scopes != "" {
		provider.Scopes = scopes
	} else if provider.Scopes == "" || req.ConnectGit != nil {
		provider.Scopes = defaultScopes(provider.Type, provider.ConnectGit)
	}
	if provider.Name == "" {
		provider.Name = map[string]string{"forgejo": "Forgejo", "gitea": "Gitea", "github": "GitHub", "gitlab": "GitLab", "oidc": "Single sign-on"}[provider.Type]
	}
	if provider.ClientID == "" || provider.ClientSecretSealed == "" {
		writeError(w, http.StatusBadRequest, "client ID and client secret are required")
		return
	}
	if err := s.oauth.store.SaveSignInProvider(r.Context(), provider); err != nil {
		writeError(w, http.StatusInternalServerError, "save provider")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"provider": provider, "callbackUrl": callbackURL(r, provider.ID)})
}

func (s *Server) adminDeleteProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireProviderAdmin(w, r) {
		return
	}
	if err := s.oauth.store.DeleteSignInProvider(r.Context(), r.PathValue("id")); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "provider not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete provider")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
