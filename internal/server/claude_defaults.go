package server

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Each person picks the model and effort their Claude Code agents use, in
// workspaces (at every start, also when continuing) and in tasks. A model set
// on a workspace or task itself goes first.

const (
	defaultClaudeModel  = "claude-opus-5-6"
	defaultClaudeEffort = "medium"
)

// claudeModels are the models offered in Settings; "" is Claude Code's own
// default. Any other name Claude Code takes can be set through the API.
var claudeModels = []claudeModelOption{
	{defaultClaudeModel, "Opus 5.6"}, {"claude-opus-5-5", "Opus 5.5"}, {"claude-sonnet-5-5", "Sonnet 5.5"},
	{"claude-haiku-5-5", "Haiku 5.5"}, {"claude-fable-5-2", "Fable 5.2"}, {"", "Claude Code's default"},
}

type claudeModelOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// claudeEfforts are Claude Code's --effort levels; "" leaves it to the model.
var claudeEfforts = []string{"", "low", "medium", "high", "xhigh", "max"}

// claudeModelPattern is a model alias or name as Claude Code takes them.
var claudeModelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.\[\]-]{0,63}$`)

// UserPreferences are a person's own settings.
type UserPreferences struct {
	OwnerID string `json:"ownerId"`
	// ClaudeModel and ClaudeEffort are nil until the person picks them, so
	// the defaults apply; "" means Claude Code's own default.
	ClaudeModel  *string   `json:"claudeModel,omitempty"`
	ClaudeEffort *string   `json:"claudeEffort,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type PreferenceStore interface {
	LoadUserPreferences(ctx context.Context) ([]*UserPreferences, error)
	SaveUserPreferences(ctx context.Context, preferences *UserPreferences) error
}

type preferenceState struct {
	mu    sync.Mutex
	byID  map[string]*UserPreferences
	store PreferenceStore
}

func (s *Server) preferences() *preferenceState {
	s.preferencesOnce.Do(func() { s.preferenceState = &preferenceState{byID: map[string]*UserPreferences{}} })
	return s.preferenceState
}

// SetPreferenceStore loads everyone's preferences.
func (s *Server) SetPreferenceStore(ctx context.Context, store PreferenceStore) error {
	all, err := store.LoadUserPreferences(ctx)
	if err != nil {
		return err
	}
	state := s.preferences()
	state.mu.Lock()
	defer state.mu.Unlock()
	state.store = store
	for _, item := range all {
		state.byID[item.OwnerID] = item
	}
	return nil
}

// claudeDefaults are the model and effort owner's Claude Code agents use.
func (s *Server) claudeDefaults(owner string) (model, effort string) {
	model, effort = defaultClaudeModel, defaultClaudeEffort
	state := s.preferences()
	state.mu.Lock()
	defer state.mu.Unlock()
	if prefs := state.byID[owner]; prefs != nil {
		if prefs.ClaudeModel != nil {
			model = *prefs.ClaudeModel
		}
		if prefs.ClaudeEffort != nil {
			effort = *prefs.ClaudeEffort
		}
	}
	return model, effort
}

// claudeModelFor is the model a workspace's Claude Code runs: its own, else
// its owner's default. OpenCode's provider/model names don't apply.
func (s *Server) claudeModelFor(session *Session) (model, effort string) {
	model, effort = s.claudeDefaults(session.OwnerID)
	if own := strings.TrimSpace(session.Model); own != "" && !strings.Contains(own, "/") && claudeModelPattern.MatchString(own) {
		model = own
	}
	return model, effort
}

type claudePreferences struct {
	Model   string              `json:"model"`
	Effort  string              `json:"effort"`
	Models  []claudeModelOption `json:"models"`
	Efforts []string            `json:"efforts"`
}

func (s *Server) getClaudePreferences(w http.ResponseWriter, r *http.Request) {
	model, effort := s.claudeDefaults(ownerOf(r))
	writeJSON(w, http.StatusOK, claudePreferences{Model: model, Effort: effort, Models: claudeModels, Efforts: claudeEfforts})
}

func (s *Server) updateClaudePreferences(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model  *string `json:"model"`
		Effort *string `json:"effort"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.Model != nil {
		trimmed := strings.TrimSpace(*req.Model)
		if trimmed != "" && !claudeModelPattern.MatchString(trimmed) {
			writeError(w, http.StatusBadRequest, "that isn't a Claude model name, such as claude-opus-5-6 or opus")
			return
		}
		req.Model = &trimmed
	}
	if req.Effort != nil && !slices.Contains(claudeEfforts, *req.Effort) {
		writeError(w, http.StatusBadRequest, "effort must be low, medium, high, xhigh, max or empty")
		return
	}
	owner := ownerOf(r)
	state := s.preferences()
	state.mu.Lock()
	prefs := state.byID[owner]
	if prefs == nil {
		prefs = &UserPreferences{OwnerID: owner, CreatedAt: time.Now().UTC()}
		state.byID[owner] = prefs
	}
	if req.Model != nil {
		prefs.ClaudeModel = req.Model
	}
	if req.Effort != nil {
		prefs.ClaudeEffort = req.Effort
	}
	prefs.UpdatedAt = time.Now().UTC()
	saved := *prefs
	store := state.store
	state.mu.Unlock()
	if store != nil {
		if err := store.SaveUserPreferences(r.Context(), &saved); err != nil {
			writeError(w, http.StatusInternalServerError, "could not save")
			return
		}
	}
	s.getClaudePreferences(w, r)
}
