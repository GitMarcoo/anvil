package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"anvil/internal/sandbox"
)

// SecretManager stores provider credentials and sandbox settings. The default
// implementation uses sbx, whose proxy injects secrets into sandbox requests.
type SecretManager interface {
	ListSecretServices(ctx context.Context) (map[string]bool, error)
	SetSecret(ctx context.Context, service string, value string) error
	RemoveSecret(ctx context.Context, service string) error
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key string, value string) error
}

type sbxSecretManager struct{}

func (sbxSecretManager) ListSecretServices(ctx context.Context) (map[string]bool, error) {
	return sandbox.ListSecretServices(ctx)
}
func (sbxSecretManager) SetSecret(ctx context.Context, service, value string) error {
	return sandbox.SetSecret(ctx, service, value)
}
func (sbxSecretManager) RemoveSecret(ctx context.Context, service string) error {
	return sandbox.RemoveSecret(ctx, service)
}
func (sbxSecretManager) GetSetting(ctx context.Context, key string) (string, error) {
	return sandbox.GetSetting(ctx, key)
}
func (sbxSecretManager) SetSetting(ctx context.Context, key, value string) error {
	return sandbox.SetSetting(ctx, key, value)
}

const claudeRemoteControlSetting = "claude.remoteControl"

var secretServiceLabels = map[string]string{
	"anthropic": "Anthropic (Claude Code)", "openai": "OpenAI", "github": "GitHub", "google": "Google Gemini",
	"openrouter": "OpenRouter", "groq": "Groq", "mistral": "Mistral", "xai": "xAI", "copilot": "GitHub Copilot",
	"cursor": "Cursor", "devin": "Devin", "droid": "Factory Droid", "nebius": "Nebius",
}

// Environment variables that still provide a key without sbx, shown so the
// user knows where a credential comes from before moving it into sbx.
var secretServiceEnv = map[string][]string{
	"openai":    {"ANVIL_OPENAI_API_KEY", "OPENAI_API_KEY"},
	"anthropic": {"ANTHROPIC_API_KEY"},
}

type secretStatus struct {
	Service    string `json:"service"`
	Label      string `json:"label"`
	Configured bool   `json:"configured"`
	Source     string `json:"source,omitempty"`
}

type settingsResponse struct {
	Secrets             []secretStatus `json:"secrets"`
	SecretsError        string         `json:"secretsError,omitempty"`
	ClaudeRemoteControl bool           `json:"claudeRemoteControl"`
	SandboxError        string         `json:"sandboxError,omitempty"`
	ForgejoConfigured   bool           `json:"forgejoConfigured"`
	ForgejoURL          string         `json:"forgejoUrl,omitempty"`
	MCPPath             string         `json:"mcpPath"`
	MCPTokenRequired    bool           `json:"mcpTokenRequired"`
	CollectedAt         time.Time      `json:"collectedAt"`
}

// Every sbx call costs seconds, so settings reads are cached briefly and
// refreshed after each change.
const settingsCacheTTL = time.Minute

type settingsCache struct {
	mu       sync.Mutex
	value    *settingsResponse
	loadedAt time.Time
}

func (s *Server) SetSecretManager(manager SecretManager) {
	s.secrets = manager
}

func (s *Server) secretManager() SecretManager {
	if s.secrets != nil {
		return s.secrets
	}
	return sbxSecretManager{}
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.loadSettings(r.Context(), r.URL.Query().Get("refresh") == "true"))
}

func (s *Server) loadSettings(ctx context.Context, force bool) settingsResponse {
	s.settings.mu.Lock()
	defer s.settings.mu.Unlock()
	if !force && s.settings.value != nil && time.Since(s.settings.loadedAt) < settingsCacheTTL {
		return *s.settings.value
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	manager := s.secretManager()
	var stored map[string]bool
	var secretsErr, settingErr error
	var remoteControl string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); stored, secretsErr = manager.ListSecretServices(ctx) }()
	go func() {
		defer wg.Done()
		remoteControl, settingErr = manager.GetSetting(ctx, claudeRemoteControlSetting)
	}()
	wg.Wait()

	result := settingsResponse{
		ClaudeRemoteControl: strings.EqualFold(remoteControl, "true"),
		ForgejoConfigured:   os.Getenv("ANVIL_FORGEJO_URL") != "" && os.Getenv("ANVIL_FORGEJO_TOKEN") != "",
		ForgejoURL:          safeGrafanaURL(os.Getenv("ANVIL_FORGEJO_URL")),
		MCPPath:             mcpPath,
		MCPTokenRequired:    strings.TrimSpace(os.Getenv("ANVIL_MCP_TOKEN")) != "",
		CollectedAt:         time.Now().UTC(),
	}
	if secretsErr != nil {
		result.SecretsError = secretsErr.Error()
	}
	if settingErr != nil {
		result.SandboxError = settingErr.Error()
	}
	for _, service := range sandbox.SecretServices {
		status := secretStatus{Service: service, Label: secretServiceLabels[service]}
		if stored[service] {
			status.Configured, status.Source = true, "sandbox"
		} else {
			for _, name := range secretServiceEnv[service] {
				if strings.TrimSpace(os.Getenv(name)) != "" {
					status.Configured, status.Source = true, "environment"
					break
				}
			}
		}
		result.Secrets = append(result.Secrets, status)
	}
	if secretsErr == nil && settingErr == nil {
		s.settings.value, s.settings.loadedAt = &result, time.Now()
	}
	return result
}

func (s *Server) invalidateSettings() {
	s.settings.mu.Lock()
	s.settings.value = nil
	s.settings.mu.Unlock()
}

func (s *Server) setSecret(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := s.secretManager().SetSecret(ctx, r.PathValue("service"), req.Value); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidateSettings()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeSecret(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := s.secretManager().RemoveSecret(ctx, r.PathValue("service")); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidateSettings()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateSandboxSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClaudeRemoteControl *bool `json:"claudeRemoteControl"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.ClaudeRemoteControl != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		value := "false"
		if *req.ClaudeRemoteControl {
			value = "true"
		}
		if err := s.secretManager().SetSetting(ctx, claudeRemoteControlSetting, value); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	s.invalidateSettings()
	w.WriteHeader(http.StatusNoContent)
}
