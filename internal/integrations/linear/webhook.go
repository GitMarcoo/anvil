package linear

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// Linear sends webhookTimestamp; older deliveries are refused as replays.
	maxWebhookAge = time.Minute
	// Deliveries are remembered a little longer than they are accepted.
	deliveryMemory = 5 * time.Minute
	// maxWebhookBody matches what Linear's SDK accepts.
	maxWebhookBody = 5 << 20
)

type webhookPayload struct {
	Type             string  `json:"type"`
	Action           string  `json:"action"`
	OrganizationID   string  `json:"organizationId"`
	WebhookTimestamp float64 `json:"webhookTimestamp"`
	PromptContext    string  `json:"promptContext"`
	AgentSession     struct {
		ID        string `json:"id"`
		CreatorID string `json:"creatorId"`
		Creator   *struct {
			ID string `json:"id"`
		} `json:"creator"`
		IssueID string `json:"issueId"`
		Issue   *struct {
			ID         string `json:"id"`
			Identifier string `json:"identifier"`
		} `json:"issue"`
	} `json:"agentSession"`
	AgentActivity *struct {
		Body    string `json:"body"`
		Signal  string `json:"signal"`
		UserID  string `json:"userId"`
		Content struct {
			Type string `json:"type"`
			Body string `json:"body"`
		} `json:"content"`
	} `json:"agentActivity"`
}

func (p webhookPayload) creatorID() string {
	if p.AgentSession.CreatorID != "" {
		return p.AgentSession.CreatorID
	}
	if p.AgentSession.Creator != nil {
		return p.AgentSession.Creator.ID
	}
	return ""
}

func (p webhookPayload) issueID() string {
	if p.AgentSession.IssueID != "" {
		return p.AgentSession.IssueID
	}
	if p.AgentSession.Issue != nil {
		return p.AgentSession.Issue.ID
	}
	return ""
}

func (p webhookPayload) identifier() string {
	if p.AgentSession.Issue != nil {
		return p.AgentSession.Issue.Identifier
	}
	return ""
}

// prompt is a follow-up's text and signal (for example stop).
func (p webhookPayload) prompt() (string, string) {
	if p.AgentActivity == nil {
		return "", ""
	}
	body := p.AgentActivity.Body
	if body == "" {
		body = p.AgentActivity.Content.Body
	}
	return strings.TrimSpace(body), p.AgentActivity.Signal
}

func validSignature(body []byte, header, secret string) bool {
	got, err := hex.DecodeString(strings.TrimSpace(header))
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// webhook receives Linear's events. Linear waits at most five seconds, so it
// answers at once and works in the background.
func (l *Linear) webhook(w http.ResponseWriter, r *http.Request) {
	// Every refusal is logged with its reason: Linear only shows that a
	// delivery failed, so the log is where an administrator finds out why.
	refuse := func(status int, message, reason string, args ...any) {
		l.logger.Warn("refused Linear webhook: "+reason, append([]any{"status", status, "from", webhookSender(r)}, args...)...)
		writeError(w, status, message)
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody))
	if err != nil {
		refuse(http.StatusBadRequest, "read body", "could not read the body", "error", err)
		return
	}
	config, err := l.loadConfig(r.Context())
	if err != nil || config.WebhookSecretSealed == "" {
		refuse(http.StatusNotFound, "Linear is not set up in Anvil", "the Linear app is not set up in Settings → Linear")
		return
	}
	secret, err := l.openSecret(config.WebhookSecretSealed, "linear:webhook-secret")
	if err != nil {
		refuse(http.StatusServiceUnavailable, "webhook secret unavailable", "the stored webhook signing secret can't be opened", "error", err)
		return
	}
	if !validSignature(body, r.Header.Get("Linear-Signature"), secret) {
		refuse(http.StatusUnauthorized, "invalid signature", "invalid signature; the webhook signing secret in Settings → Linear must match the Linear app's", "signed", r.Header.Get("Linear-Signature") != "")
		return
	}
	var payload webhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		refuse(http.StatusBadRequest, "invalid json", "invalid JSON", "error", err)
		return
	}
	sent := time.UnixMilli(int64(payload.WebhookTimestamp))
	if age := l.now().Sub(sent); payload.WebhookTimestamp == 0 || age > maxWebhookAge || age < -maxWebhookAge {
		refuse(http.StatusUnauthorized, "stale webhook", "sent too long ago; check the clock on this machine", "age", age.Round(time.Second).String())
		return
	}
	// A resent copy carries the same signature; Linear's SDK skips those too.
	// The signature is remembered as validSignature reads it, so a copy whose
	// signature differs only in case or spacing is a repeat too.
	if l.seenDelivery(strings.ToLower(strings.TrimSpace(r.Header.Get("Linear-Signature")))) {
		l.logger.Info("ignored a repeated Linear webhook", "type", payload.Type, "action", payload.Action)
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}
	l.logger.Info("Linear webhook", "type", payload.Type, "action", payload.Action, "agent_session", payload.AgentSession.ID, "issue", payload.identifier())
	writeJSON(w, http.StatusOK, map[string]string{"status": "accepted"})
	l.background(func() { l.dispatch(payload) })
}

// webhookSender is who sent a webhook, as Cloudflare or a proxy reports it.
func webhookSender(r *http.Request) string {
	for _, header := range []string{"CF-Connecting-IP", "X-Forwarded-For"} {
		if value := strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0]); value != "" {
			return value
		}
	}
	return r.RemoteAddr
}

// seenDelivery remembers deliveries by signature, reporting ones it has seen.
func (l *Linear) seenDelivery(id string) bool {
	if id == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for key, at := range l.deliveries {
		if now.Sub(at) > deliveryMemory {
			delete(l.deliveries, key)
		}
	}
	if _, seen := l.deliveries[id]; seen {
		return true
	}
	l.deliveries[id] = now
	return false
}

func (l *Linear) dispatch(payload webhookPayload) {
	switch payload.Type {
	case "AgentSessionEvent":
		switch payload.Action {
		case "created":
			l.created(payload)
		case "prompted":
			l.prompted(payload)
		}
	case "OAuthApp":
		if payload.Action == "revoked" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			l.revokeInstall(ctx, payload.OrganizationID)
		}
	}
}
