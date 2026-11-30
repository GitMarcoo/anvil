package linear

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"anvil/internal/integrations"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// signedIn answers 401 when nobody is signed in, and 403 when admin is
// required and the person isn't one.
func (l *Linear) signedIn(w http.ResponseWriter, r *http.Request, admin bool) *integrations.User {
	user := l.host.CurrentUser(r)
	if user == nil {
		writeError(w, http.StatusUnauthorized, "sign in required")
		return nil
	}
	if admin && !user.Admin {
		writeError(w, http.StatusForbidden, "only administrators can do this")
		return nil
	}
	return user
}

type statusResponse struct {
	StorageReady     bool            `json:"storageReady"`
	Admin            bool            `json:"admin"`
	Configured       bool            `json:"configured"`
	ClientID         string          `json:"clientId,omitempty"`
	HasWebhookSecret bool            `json:"hasWebhookSecret"`
	CallbackURL      string          `json:"callbackUrl"`
	WebhookURL       string          `json:"webhookUrl"`
	Warning          string          `json:"warning,omitempty"`
	Installs         []installStatus `json:"installs"`
	Link             *link           `json:"link,omitempty"`
	Teams            []teamDefaults  `json:"teams"`
	TeamsError       string          `json:"teamsError,omitempty"`
}

type installStatus struct {
	OrganizationID string    `json:"organizationId"`
	Name           string    `json:"name"`
	URLKey         string    `json:"urlKey"`
	InstalledAt    time.Time `json:"installedAt"`
	Revoked        bool      `json:"revoked,omitempty"`
}

func (l *Linear) status(w http.ResponseWriter, r *http.Request) {
	user := l.signedIn(w, r, false)
	if user == nil {
		return
	}
	ctx := r.Context()
	base := trimURL(l.host.PublicURL(r))
	resp := statusResponse{
		StorageReady: l.host.Secrets() != nil,
		Admin:        user.Admin,
		CallbackURL:  base + "/integrations/linear/callback",
		WebhookURL:   base + "/integrations/linear/webhook",
		Installs:     []installStatus{},
		Teams:        []teamDefaults{},
	}
	if !strings.HasPrefix(base, "https://") {
		resp.Warning = "Linear only sends webhooks to a public HTTPS address. Set ANVIL_PUBLIC_URL to Anvil's public https:// address."
	}
	config, err := l.loadConfig(ctx)
	if err != nil && !errors.Is(err, integrations.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "read Linear settings: "+err.Error())
		return
	}
	if config != nil {
		resp.Configured = config.ClientID != "" && config.ClientSecretSealed != "" && config.WebhookSecretSealed != ""
		resp.ClientID = config.ClientID
		resp.HasWebhookSecret = config.WebhookSecretSealed != ""
	}
	installs, err := l.records.List(ctx, kindInstall)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read Linear installs: "+err.Error())
		return
	}
	defaults := map[string]teamDefaults{}
	teamRecords, _ := l.records.List(ctx, kindTeam)
	for i := range teamRecords {
		var team teamDefaults
		if integrations.Load(&teamRecords[i], &team) == nil {
			defaults[team.TeamID] = team
		}
	}
	for i := range installs {
		var inst install
		if integrations.Load(&installs[i], &inst) != nil {
			continue
		}
		resp.Installs = append(resp.Installs, installStatus{OrganizationID: inst.OrganizationID, Name: inst.Name, URLKey: inst.URLKey, InstalledAt: inst.InstalledAt, Revoked: inst.Revoked})
		if inst.Revoked || !user.Admin {
			continue
		}
		c, _, err := l.clientFor(ctx, inst.OrganizationID)
		var teams []teamInfo
		if err == nil {
			teams, err = c.teams(ctx)
		}
		if err != nil {
			resp.TeamsError = "Could not read teams from " + inst.Name + ": " + err.Error()
			continue
		}
		for _, team := range teams {
			entry := defaults[team.ID]
			entry.TeamID, entry.Key, entry.Name, entry.OrganizationID = team.ID, team.Key, team.Name, inst.OrganizationID
			resp.Teams = append(resp.Teams, entry)
		}
	}
	links, _ := l.records.List(ctx, kindLink)
	for i := range links {
		if links[i].OwnerID != user.ID {
			continue
		}
		var linked link
		if integrations.Load(&links[i], &linked) == nil {
			resp.Link = &linked
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type configRequest struct {
	ClientID      string `json:"clientId"`
	ClientSecret  string `json:"clientSecret"`
	WebhookSecret string `json:"webhookSecret"`
}

// saveConfig stores the OAuth application. Empty secrets keep the stored ones.
func (l *Linear) saveConfig(w http.ResponseWriter, r *http.Request) {
	if l.signedIn(w, r, true) == nil {
		return
	}
	var req configRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	ctx := r.Context()
	config, err := l.loadConfig(ctx)
	if errors.Is(err, integrations.ErrNotFound) {
		config, err = &appConfig{}, nil
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read Linear settings: "+err.Error())
		return
	}
	config.ClientID = strings.TrimSpace(req.ClientID)
	if config.ClientID == "" {
		writeError(w, http.StatusBadRequest, "client ID is required")
		return
	}
	for _, secret := range []struct {
		value, additional string
		sealed            *string
	}{
		{strings.TrimSpace(req.ClientSecret), "linear:client-secret", &config.ClientSecretSealed},
		{strings.TrimSpace(req.WebhookSecret), "linear:webhook-secret", &config.WebhookSecretSealed},
	} {
		if secret.value == "" {
			continue
		}
		sealed, err := l.sealSecret(secret.value, secret.additional)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		*secret.sealed = sealed
	}
	if config.ClientSecretSealed == "" || config.WebhookSecretSealed == "" {
		writeError(w, http.StatusBadRequest, "client secret and webhook signing secret are required")
		return
	}
	config.PublicURL = trimURL(l.host.PublicURL(r))
	config.UpdatedAt = l.now().UTC()
	record, err := integrations.NewRecord(kindConfig, configKey, "", config)
	if err == nil {
		err = l.records.Put(ctx, record)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "save Linear settings: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func (l *Linear) removeInstall(w http.ResponseWriter, r *http.Request) {
	if l.signedIn(w, r, true) == nil {
		return
	}
	if err := l.records.Delete(r.Context(), kindInstall, r.PathValue("org")); err != nil {
		writeError(w, http.StatusInternalServerError, "remove install: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (l *Linear) unlink(w http.ResponseWriter, r *http.Request) {
	user := l.signedIn(w, r, false)
	if user == nil {
		return
	}
	if err := l.deleteLinks(r, user.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "unlink: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (l *Linear) deleteLinks(r *http.Request, ownerID string) error {
	links, err := l.records.List(r.Context(), kindLink)
	if err != nil {
		return err
	}
	for _, record := range links {
		if record.OwnerID == ownerID {
			if err := l.records.Delete(r.Context(), kindLink, record.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

type teamRequest struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	OrganizationID string `json:"organizationId"`
	Repository     string `json:"repository"`
	BaseBranch     string `json:"baseBranch"`
}

// saveTeam sets a Linear team's default repository; an empty one removes it.
func (l *Linear) saveTeam(w http.ResponseWriter, r *http.Request) {
	if l.signedIn(w, r, true) == nil {
		return
	}
	var req teamRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	teamID := r.PathValue("team")
	repository := strings.TrimSpace(req.Repository)
	if repository == "" {
		if err := l.records.Delete(r.Context(), kindTeam, teamID); err != nil {
			writeError(w, http.StatusInternalServerError, "save team: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
		return
	}
	if !looksLikeRepository(repository) {
		writeError(w, http.StatusBadRequest, "use the repository's clone URL, such as https://git.example.com/owner/app.git")
		return
	}
	team := teamDefaults{TeamID: teamID, Key: req.Key, Name: req.Name, OrganizationID: req.OrganizationID, Repository: repository, BaseBranch: strings.TrimSpace(req.BaseBranch)}
	record, err := integrations.NewRecord(kindTeam, teamID, "", team)
	if err == nil {
		err = l.records.Put(r.Context(), record)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "save team: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, team)
}

func looksLikeRepository(value string) bool {
	if strings.HasPrefix(value, "git@") && strings.Contains(value, ":") {
		return true
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "https" || parsed.Scheme == "http" || parsed.Scheme == "ssh"
}
