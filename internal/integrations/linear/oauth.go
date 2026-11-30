package linear

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"anvil/internal/integrations"
)

const (
	authInstall = "install"
	authLink    = "link"

	// installScopes lets people delegate issues to Anvil and mention it.
	installScopes = "read,write,app:assignable,app:mentionable"
	// linkScopes only reads who the person is.
	linkScopes = "read"

	pendingAuthTTL = 10 * time.Minute
	// stateCookie ties a sign-in to the browser that started it, so nobody
	// can get their sign-in link finished by someone else's Linear account.
	stateCookie = "anvil_linear_state"
	cookiePath  = "/integrations/linear/"
)

// pendingAuth is a sign-in in progress. The callback is a cross-site
// redirect, so it carries no Anvil sign-in; the state token ties it to the
// person who started it.
type pendingAuth struct {
	kind        string
	userID      string
	redirectURL string
	created     time.Time
}

func (l *Linear) oauthConfig(ctx context.Context, redirectURL, scopes string) (*oauth2.Config, error) {
	config, err := l.loadConfig(ctx)
	if errors.Is(err, integrations.ErrNotFound) || (err == nil && (config.ClientID == "" || config.ClientSecretSealed == "")) {
		return nil, errors.New("an administrator has to set up the Linear app in Settings first")
	}
	if err != nil {
		return nil, err
	}
	secret, err := l.openSecret(config.ClientSecretSealed, "linear:client-secret")
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{
		ClientID:     config.ClientID,
		ClientSecret: secret,
		Endpoint:     oauth2.Endpoint{AuthURL: l.authURL, TokenURL: l.tokenURL, AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL:  redirectURL,
		// Linear separates scopes with commas.
		Scopes: []string{scopes},
	}, nil
}

func settingsRedirect(w http.ResponseWriter, r *http.Request, key, value string) {
	http.Redirect(w, r, "/ui/?view=settings&"+key+"="+url.QueryEscape(value), http.StatusFound)
}

func (l *Linear) startInstall(w http.ResponseWriter, r *http.Request) {
	user := l.signedIn(w, r, true)
	if user == nil {
		return
	}
	l.startAuth(w, r, pendingAuth{kind: authInstall, userID: user.ID}, installScopes, oauth2.SetAuthURLParam("actor", "app"))
}

func (l *Linear) startLink(w http.ResponseWriter, r *http.Request) {
	user := l.signedIn(w, r, false)
	if user == nil {
		return
	}
	l.startAuth(w, r, pendingAuth{kind: authLink, userID: user.ID}, linkScopes)
}

func (l *Linear) startAuth(w http.ResponseWriter, r *http.Request, pending pendingAuth, scopes string, options ...oauth2.AuthCodeOption) {
	pending.redirectURL = trimURL(l.host.PublicURL(r)) + "/integrations/linear/callback"
	pending.created = l.now()
	config, err := l.oauthConfig(r.Context(), pending.redirectURL, scopes)
	if err != nil {
		settingsRedirect(w, r, "linearError", err.Error())
		return
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		writeError(w, http.StatusInternalServerError, "start Linear sign-in")
		return
	}
	state := base64.RawURLEncoding.EncodeToString(buf)
	l.mu.Lock()
	for key, value := range l.pending {
		if l.now().Sub(value.created) > pendingAuthTTL {
			delete(l.pending, key)
		}
	}
	l.pending[state] = pending
	l.mu.Unlock()
	// Lax: sent on the top-level redirect back from Linear.
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: cookiePath, MaxAge: int(pendingAuthTTL.Seconds()), HttpOnly: true, Secure: strings.HasPrefix(pending.redirectURL, "https://"), SameSite: http.SameSiteLaxMode})
	options = append(options, oauth2.SetAuthURLParam("prompt", "consent"))
	http.Redirect(w, r, config.AuthCodeURL(state, options...), http.StatusFound)
}

func (l *Linear) callback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: cookiePath, MaxAge: -1})
	if cookie, err := r.Cookie(stateCookie); err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		settingsRedirect(w, r, "linearError", "That Linear sign-in was started in another browser. Please try again.")
		return
	}
	l.mu.Lock()
	pending, ok := l.pending[state]
	delete(l.pending, state)
	l.mu.Unlock()
	if !ok || l.now().Sub(pending.created) > pendingAuthTTL {
		settingsRedirect(w, r, "linearError", "That Linear sign-in expired. Please try again.")
		return
	}
	if r.URL.Query().Get("error") != "" {
		settingsRedirect(w, r, "linearError", "Linear cancelled the sign-in. "+r.URL.Query().Get("error_description"))
		return
	}
	scopes := linkScopes
	if pending.kind == authInstall {
		scopes = installScopes
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, l.http)
	config, err := l.oauthConfig(ctx, pending.redirectURL, scopes)
	if err != nil {
		settingsRedirect(w, r, "linearError", err.Error())
		return
	}
	token, err := config.Exchange(ctx, r.URL.Query().Get("code"))
	if err != nil {
		settingsRedirect(w, r, "linearError", "Linear did not accept the sign-in. Check the client ID, secret and callback URL.")
		return
	}
	c := &client{http: l.http, endpoint: l.apiURL, token: token.AccessToken}
	viewer, err := c.viewer(ctx)
	if err != nil {
		settingsRedirect(w, r, "linearError", "Could not read the Linear account: "+err.Error())
		return
	}
	if pending.kind == authInstall {
		if err := l.saveInstall(ctx, r, pending.userID, viewer, token); err != nil {
			settingsRedirect(w, r, "linearError", err.Error())
			return
		}
		l.host.Audit(ctx, integrations.AuditEvent{Integration: name, UserID: pending.userID, Action: "linear.install", Detail: viewer.Organization.Name})
		settingsRedirect(w, r, "linear", "installed")
		return
	}
	if err := l.saveLink(ctx, r, pending.userID, viewer); err != nil {
		settingsRedirect(w, r, "linearError", err.Error())
		return
	}
	l.host.Audit(ctx, integrations.AuditEvent{Integration: name, UserID: pending.userID, Action: "linear.link", Detail: viewer.Viewer.Name})
	l.resumeWaiting(viewer.Viewer.ID)
	settingsRedirect(w, r, "linear", "linked")
}

func (l *Linear) saveInstall(ctx context.Context, r *http.Request, userID string, viewer viewerInfo, token *oauth2.Token) error {
	org := viewer.Organization.ID
	if org == "" {
		return errors.New("Linear did not say which workspace Anvil was installed in")
	}
	inst := install{OrganizationID: org, Name: viewer.Organization.Name, URLKey: viewer.Organization.URLKey, AppUserID: viewer.Viewer.ID, InstalledBy: userID, InstalledAt: l.now().UTC()}
	if err := l.sealToken(&inst, token); err != nil {
		return err
	}
	record, err := integrations.NewRecord(kindInstall, org, "", inst)
	if err == nil {
		err = l.records.Put(ctx, record)
	}
	if err != nil {
		return fmt.Errorf("save the Linear install: %w", err)
	}
	// Webhook work links back to Anvil at the address the admin installed from.
	if config, err := l.loadConfig(ctx); err == nil {
		config.PublicURL = trimURL(l.host.PublicURL(r))
		if record, err := integrations.NewRecord(kindConfig, configKey, "", config); err == nil {
			_ = l.records.Put(ctx, record)
		}
	}
	return nil
}

func (l *Linear) sealToken(inst *install, token *oauth2.Token) error {
	additional := "linear:install:" + inst.OrganizationID
	sealed, err := l.sealSecret(token.AccessToken, additional)
	if err != nil {
		return err
	}
	inst.TokenSealed = sealed
	inst.ExpiresAt = token.Expiry
	if token.RefreshToken != "" {
		if inst.RefreshSealed, err = l.sealSecret(token.RefreshToken, additional+":refresh"); err != nil {
			return err
		}
	}
	return nil
}

func (l *Linear) saveLink(ctx context.Context, r *http.Request, userID string, viewer viewerInfo) error {
	linearUserID := viewer.Viewer.ID
	if existing, err := l.ownerFor(ctx, linearUserID); err != nil {
		return err
	} else if existing != "" && existing != userID {
		return errors.New("that Linear account is already linked to another Anvil account")
	}
	if err := l.deleteLinks(r, userID); err != nil {
		return err
	}
	record, err := integrations.NewRecord(kindLink, linearUserID, userID, link{LinearUserID: linearUserID, Name: viewer.Viewer.Name, Email: viewer.Viewer.Email, OrganizationID: viewer.Organization.ID, LinkedAt: l.now().UTC()})
	if err == nil {
		err = l.records.Put(ctx, record)
	}
	if err != nil {
		return fmt.Errorf("save the link: %w", err)
	}
	return nil
}

// clientFor returns an API client for Anvil's install in a Linear workspace,
// refreshing its token when it is about to expire.
func (l *Linear) clientFor(ctx context.Context, organizationID string) (*client, *install, error) {
	l.refreshMu.Lock()
	defer l.refreshMu.Unlock()
	record, err := l.records.Get(ctx, kindInstall, organizationID)
	if errors.Is(err, integrations.ErrNotFound) {
		return nil, nil, errors.New("Anvil is not installed in this Linear workspace")
	}
	if err != nil {
		return nil, nil, err
	}
	var inst install
	if err := integrations.Load(record, &inst); err != nil {
		return nil, nil, err
	}
	if inst.Revoked {
		return nil, nil, errors.New("Anvil's access to this Linear workspace was revoked")
	}
	additional := "linear:install:" + organizationID
	token, err := l.openSecret(inst.TokenSealed, additional)
	if err != nil {
		return nil, nil, err
	}
	if !inst.ExpiresAt.IsZero() && l.now().Add(2*time.Minute).After(inst.ExpiresAt) && inst.RefreshSealed != "" {
		refresh, err := l.openSecret(inst.RefreshSealed, additional+":refresh")
		if err != nil {
			return nil, nil, err
		}
		config, err := l.oauthConfig(ctx, "", installScopes)
		if err != nil {
			return nil, nil, err
		}
		refreshed, err := config.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, l.http), &oauth2.Token{RefreshToken: refresh, Expiry: time.Unix(1, 0)}).Token()
		if err != nil {
			return nil, nil, fmt.Errorf("refresh the Linear token: %w", err)
		}
		if err := l.sealToken(&inst, refreshed); err != nil {
			return nil, nil, err
		}
		updated, err := integrations.NewRecord(kindInstall, organizationID, "", inst)
		if err == nil {
			err = l.records.Put(ctx, updated)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("save the refreshed Linear token: %w", err)
		}
		token = refreshed.AccessToken
	}
	return &client{http: l.http, endpoint: l.apiURL, token: token}, &inst, nil
}

// revokeInstall marks an install revoked after Linear says so.
func (l *Linear) revokeInstall(ctx context.Context, organizationID string) {
	l.refreshMu.Lock()
	defer l.refreshMu.Unlock()
	record, err := l.records.Get(ctx, kindInstall, organizationID)
	if err != nil {
		return
	}
	var inst install
	if integrations.Load(record, &inst) != nil {
		return
	}
	inst.Revoked = true
	if updated, err := integrations.NewRecord(kindInstall, organizationID, "", inst); err == nil {
		_ = l.records.Put(ctx, updated)
	}
	l.logger.Warn("Linear revoked Anvil's access", "organization", inst.Name)
}
