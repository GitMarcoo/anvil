package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	taskpkg "anvil/internal/task"
)

// WorkspaceTemplate is a saved starting point for new sessions: a prepared
// Docker Sandboxes image plus the agent it runs, for example a presentation
// workspace with slide tooling preinstalled.
type WorkspaceTemplate struct {
	ID          string    `json:"id"`
	OwnerID     string    `json:"ownerId,omitempty"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Image       string    `json:"image"`
	Mode        string    `json:"mode"`
	Agent       string    `json:"agent"`
	Repo        string    `json:"repo,omitempty"`
	BaseBranch  string    `json:"baseBranch,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// Environments: "image" uses Image as given; "recipe" is built by Anvil.
	Kind        string            `json:"kind,omitempty"`
	Recipe      *EnvRecipe        `json:"recipe,omitempty"`
	Guide       string            `json:"guide,omitempty"`
	Version     int               `json:"version,omitempty"`
	BuildStatus string            `json:"buildStatus,omitempty"`
	BuildError  string            `json:"buildError,omitempty"`
	BuildLog    string            `json:"buildLog,omitempty"`
	BuiltAt     time.Time         `json:"builtAt,omitempty"`
	Installed   map[string]string `json:"installed,omitempty"`
}

type WorkspaceTemplateStore interface {
	LoadWorkspaceTemplates(ctx context.Context) ([]*WorkspaceTemplate, error)
	SaveWorkspaceTemplate(ctx context.Context, template *WorkspaceTemplate) error
	DeleteWorkspaceTemplate(ctx context.Context, id string) error
}

type workspaceTemplateRequest struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Image       string     `json:"image"`
	Mode        string     `json:"mode"`
	Agent       string     `json:"agent"`
	Repo        string     `json:"repo"`
	BaseBranch  string     `json:"baseBranch"`
	Kind        string     `json:"kind"`
	Recipe      *EnvRecipe `json:"recipe"`
	Guide       string     `json:"guide"`
}

var workspaceTemplateAgents = []string{"opencode", "claude", "gemini", "codex"}

// normalize trims the request and checks that it describes a session Anvil
// can start. Agent chat always runs OpenCode.
func (req workspaceTemplateRequest) normalize() (workspaceTemplateRequest, error) {
	req.Name = strings.Join(strings.Fields(req.Name), " ")
	req.Description = strings.TrimSpace(req.Description)
	req.Image = strings.TrimSpace(req.Image)
	req.Repo = strings.TrimSpace(req.Repo)
	req.BaseBranch = strings.TrimSpace(req.BaseBranch)
	req.Mode = strings.TrimSpace(req.Mode)
	if req.Mode == "" {
		req.Mode = "opencode-web"
	}
	req.Agent = strings.TrimSpace(req.Agent)
	if req.Mode == "opencode-web" || req.Agent == "" {
		req.Agent = "opencode"
	}
	if req.Name == "" {
		return req, fmt.Errorf("name is required")
	}
	if len([]rune(req.Name)) > 80 {
		return req, fmt.Errorf("name must be at most 80 characters")
	}
	req.Kind = strings.TrimSpace(req.Kind)
	if req.Recipe != nil {
		req.Kind = "recipe"
	}
	if req.Kind == "" {
		req.Kind = "image"
	}
	if req.Kind != "image" && req.Kind != "recipe" {
		return req, fmt.Errorf("kind must be image or recipe")
	}
	if len(req.Guide) > 20000 {
		return req, fmt.Errorf("the agent guide is too long")
	}
	if req.Kind == "recipe" {
		recipe, err := normalizeRecipe(req.Recipe, req.Agent)
		if err != nil {
			return req, err
		}
		if recipe == nil {
			return req, fmt.Errorf("a recipe is required")
		}
		req.Recipe = recipe
	} else if req.Image == "" || strings.ContainsAny(req.Image, " \t\n") {
		return req, fmt.Errorf("image must be a Docker image reference")
	}
	if req.Mode != "opencode-web" && req.Mode != "terminal" {
		return req, fmt.Errorf("mode must be opencode-web or terminal")
	}
	if !slices.Contains(workspaceTemplateAgents, req.Agent) {
		return req, fmt.Errorf("agent must be one of %s", strings.Join(workspaceTemplateAgents, ", "))
	}
	return req, nil
}

func (s *Server) SetWorkspaceTemplateStore(store WorkspaceTemplateStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaceTemplateStore = store
}

func (s *Server) LoadWorkspaceTemplates(ctx context.Context, store WorkspaceTemplateStore) error {
	templates, err := store.LoadWorkspaceTemplates(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, template := range templates {
		s.workspaceTemplates[template.ID] = template
	}
	return nil
}

func (s *Server) listWorkspaceTemplates(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	templates := make([]WorkspaceTemplate, 0, len(s.workspaceTemplates))
	for _, template := range s.workspaceTemplates {
		if s.canSee(r, template.OwnerID) {
			copy := *template
			copy.BuildLog = "" // served by GET /workspace-templates/{id}/build
			templates = append(templates, copy)
		}
	}
	s.mu.RUnlock()
	slices.SortFunc(templates, func(a, b WorkspaceTemplate) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	writeJSON(w, http.StatusOK, map[string]any{"templates": templates})
}

func (s *Server) createWorkspaceTemplate(w http.ResponseWriter, r *http.Request) {
	var req workspaceTemplateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req, err := req.normalize()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create template id")
		return
	}
	now := time.Now().UTC()
	template := &WorkspaceTemplate{ID: "tmpl-" + id, OwnerID: ownerOf(r), CreatedAt: now}
	template.apply(req, now)
	s.mu.Lock()
	s.workspaceTemplates[template.ID] = template
	err = s.saveWorkspaceTemplateLocked(template)
	copy := *template
	s.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, copy)
}

func (s *Server) updateWorkspaceTemplate(w http.ResponseWriter, r *http.Request) {
	var req workspaceTemplateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	req, err := req.normalize()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	template := s.workspaceTemplates[r.PathValue("id")]
	var copy WorkspaceTemplate
	if template != nil {
		template.apply(req, time.Now().UTC())
		err = s.saveWorkspaceTemplateLocked(template)
		copy = *template
	}
	s.mu.Unlock()
	if template == nil {
		writeError(w, http.StatusNotFound, "template not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, copy)
}

func (s *Server) deleteWorkspaceTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	_, found := s.workspaceTemplates[id]
	delete(s.workspaceTemplates, id)
	store := s.workspaceTemplateStore
	s.mu.Unlock()
	if !found {
		writeError(w, http.StatusNotFound, "template not found")
		return
	}
	if store != nil {
		if err := store.DeleteWorkspaceTemplate(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (template *WorkspaceTemplate) apply(req workspaceTemplateRequest, now time.Time) {
	template.Name, template.Description = req.Name, req.Description
	template.Mode, template.Agent = req.Mode, req.Agent
	template.Repo, template.BaseBranch = req.Repo, req.BaseBranch
	template.Kind, template.Guide = req.Kind, req.Guide
	if req.Kind == "recipe" {
		// The image comes from the last successful build.
		template.Recipe = req.Recipe
	} else {
		template.Recipe, template.Image = nil, req.Image
	}
	template.UpdatedAt = now
}

func (s *Server) saveWorkspaceTemplateLocked(template *WorkspaceTemplate) error {
	if s.workspaceTemplateStore == nil {
		return nil
	}
	return s.workspaceTemplateStore.SaveWorkspaceTemplate(context.Background(), template)
}
