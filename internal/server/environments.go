package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Environments are workspace templates Anvil builds itself: an agent's
// Docker Sandboxes template plus tools picked from a catalog, extra packages
// and a setup script. Anvil turns the recipe into a Dockerfile, builds it on
// the host, tags it anvil-env/<name>:v<N> and starts workspaces from it. Each
// environment has an agent guide, added to the agent's instructions.

type EnvRecipe struct {
	Base       string   `json:"base"`
	Tools      []string `json:"tools,omitempty"`
	Apt        []string `json:"apt,omitempty"`
	Npm        []string `json:"npm,omitempty"`
	Pip        []string `json:"pip,omitempty"`
	Setup      string   `json:"setup,omitempty"`
	Dockerfile string   `json:"dockerfile,omitempty"`
}

type envTool struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Note    string   `json:"note"`
	Apt     []string `json:"-"`
	Npm     []string `json:"-"`
	Run     string   `json:"-"`
	Guide   string   `json:"-"`
	Version string   `json:"-"`
}

// envCatalog lists the tools the builder offers. Version probes run after a
// build to show what is really installed.
var envCatalog = []envTool{
	{ID: "python", Name: "Python 3", Note: "with pip and venv", Apt: []string{"python3", "python3-pip", "python3-venv"}, Guide: "Python 3 is installed (`python3`, `pip install --break-system-packages`, or a venv).", Version: "python3 --version"},
	{ID: "go", Name: "Go 1.25", Note: "toolchain in /usr/local/go", Run: `ARCH="$(dpkg --print-architecture)" && curl -fsSL "https://go.dev/dl/go1.25.4.linux-${ARCH}.tar.gz" | tar -C /usr/local -xz && ln -sf /usr/local/go/bin/go /usr/local/bin/go && ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt`, Guide: "Go is installed (`go build ./...`, `go test ./...`).", Version: "go version"},
	{ID: "pnpm", Name: "pnpm", Note: "Node package manager", Npm: []string{"pnpm"}, Guide: "pnpm is installed; prefer it when the repository has a pnpm-lock.yaml.", Version: "pnpm --version"},
	{ID: "playwright", Name: "Playwright + Chromium", Note: "browser tests and screenshots", Run: "npx -y playwright@1.49.1 install --with-deps chromium", Guide: "Playwright's Chromium is installed for browser tests and screenshots (`npx playwright test`).", Version: "npx -y playwright@1.49.1 --version"},
	{ID: "libreoffice", Name: "LibreOffice", Note: "convert to PDF and PowerPoint", Apt: []string{"libreoffice-core", "libreoffice-writer", "libreoffice-impress", "fonts-noto"}, Guide: "LibreOffice is installed: convert documents with `soffice --headless --convert-to pdf <file>`.", Version: "soffice --version"},
	{ID: "marp", Name: "Marp CLI", Note: "slides from Markdown", Npm: []string{"@marp-team/marp-cli"}, Guide: "Marp is installed: build slides with `marp slides.md --pdf` or `--pptx`.", Version: "marp --version"},
	{ID: "postgres", Name: "PostgreSQL client", Note: "psql, pg_dump", Apt: []string{"postgresql-client"}, Guide: "The PostgreSQL client is installed (`psql`, `pg_dump`).", Version: "psql --version"},
	{ID: "java", Name: "Java 21", Note: "OpenJDK, headless", Apt: []string{"openjdk-21-jdk-headless"}, Guide: "Java 21 (OpenJDK) is installed.", Version: "java -version 2>&1 | head -1"},
}

var envBases = map[string]string{
	"claude":   "docker/sandbox-templates:claude-code",
	"opencode": "docker/sandbox-templates:opencode",
	"gemini":   "docker/sandbox-templates:gemini",
	"codex":    "docker/sandbox-templates:codex",
}

var packageName = regexp.MustCompile(`^[A-Za-z0-9@][A-Za-z0-9@._+/:=<>~-]{0,127}$`)

func normalizeRecipe(recipe *EnvRecipe, agent string) (*EnvRecipe, error) {
	if recipe == nil {
		return nil, nil
	}
	out := *recipe
	if strings.TrimSpace(out.Base) == "" {
		out.Base = envBases[agent]
	}
	out.Base = strings.TrimSpace(out.Base)
	if out.Base == "" || strings.ContainsAny(out.Base, " \t\n") {
		return nil, fmt.Errorf("base must be a Docker image")
	}
	out.Tools = nil
	for _, tool := range recipe.Tools {
		if !slices.ContainsFunc(envCatalog, func(item envTool) bool { return item.ID == tool }) {
			return nil, fmt.Errorf("unknown tool %q", tool)
		}
		if !slices.Contains(out.Tools, tool) {
			out.Tools = append(out.Tools, tool)
		}
	}
	for _, list := range []*[]string{&out.Apt, &out.Npm, &out.Pip} {
		var clean []string
		for _, item := range *list {
			for _, name := range strings.Fields(item) {
				if !packageName.MatchString(name) {
					return nil, fmt.Errorf("%q is not a package name", name)
				}
				if !slices.Contains(clean, name) {
					clean = append(clean, name)
				}
			}
		}
		*list = clean
	}
	if len(out.Setup) > 20000 || len(out.Dockerfile) > 50000 {
		return nil, fmt.Errorf("the setup script or Dockerfile is too long")
	}
	return &out, nil
}

// GenerateDockerfile turns a recipe into a Dockerfile. A hand-written
// Dockerfile in the recipe replaces the generated one.
func GenerateDockerfile(recipe *EnvRecipe) string {
	if strings.TrimSpace(recipe.Dockerfile) != "" {
		return recipe.Dockerfile
	}
	apt, npm := append([]string(nil), recipe.Apt...), append([]string(nil), recipe.Npm...)
	var runs []string
	for _, id := range recipe.Tools {
		for _, tool := range envCatalog {
			if tool.ID == id {
				apt, npm = append(apt, tool.Apt...), append(npm, tool.Npm...)
				if tool.Run != "" {
					runs = append(runs, tool.Run)
				}
			}
		}
	}
	if len(recipe.Pip) > 0 && !slices.Contains(apt, "python3-pip") {
		apt = append(apt, "python3-pip")
	}
	sort.Strings(apt)
	apt = slices.Compact(apt)
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by Anvil from an environment recipe.\nFROM %s\nUSER root\n", recipe.Base)
	if len(apt) > 0 {
		fmt.Fprintf(&b, "RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends %s && rm -rf /var/lib/apt/lists/*\n", strings.Join(apt, " "))
	}
	if len(npm) > 0 {
		fmt.Fprintf(&b, "RUN npm install -g %s\n", strings.Join(npm, " "))
	}
	if len(recipe.Pip) > 0 {
		fmt.Fprintf(&b, "RUN pip install --no-cache-dir --break-system-packages %s\n", strings.Join(recipe.Pip, " "))
	}
	for _, run := range runs {
		fmt.Fprintf(&b, "RUN %s\n", run)
	}
	if setup := strings.TrimSpace(recipe.Setup); setup != "" {
		// Base64 keeps any quoting in the script intact without BuildKit heredocs.
		script := base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\nset -e\n" + setup + "\n"))
		fmt.Fprintf(&b, "RUN echo %s | base64 -d > /usr/local/bin/anvil-env-setup && chmod 0755 /usr/local/bin/anvil-env-setup && /usr/local/bin/anvil-env-setup\n", script)
	}
	b.WriteString("USER agent\n")
	return b.String()
}

// DraftGuide writes a first agent guide from the recipe. Lines between the
// generated markers are rewritten on regenerate; the rest is kept.
func DraftGuide(name string, recipe *EnvRecipe, installed map[string]string, existing string) string {
	var lines []string
	for _, id := range recipe.Tools {
		for _, tool := range envCatalog {
			if tool.ID == id {
				line := "- " + tool.Guide
				if version := installed[tool.ID]; version != "" {
					line += " Installed: " + version + "."
				}
				lines = append(lines, line)
			}
		}
	}
	for _, list := range []struct {
		label string
		items []string
	}{{"System packages", recipe.Apt}, {"Global npm packages", recipe.Npm}, {"Python packages", recipe.Pip}} {
		if len(list.items) > 0 {
			lines = append(lines, fmt.Sprintf("- %s: %s.", list.label, strings.Join(list.items, ", ")))
		}
	}
	generated := "<!-- generated -->\n" + strings.Join(lines, "\n") + "\n<!-- /generated -->"
	block := regexp.MustCompile(`(?s)<!-- generated -->.*<!-- /generated -->`)
	if block.MatchString(existing) {
		return block.ReplaceAllString(existing, generated)
	}
	if strings.TrimSpace(existing) != "" {
		return strings.TrimRight(existing, "\n") + "\n\n" + generated + "\n"
	}
	return "# " + name + " environment\n\n" + generated + "\n\n- Add your own notes for the agent here.\n"
}

// EnvironmentBuilder builds an image from a Dockerfile, writing progress to
// log, and returns the image reference to start sandboxes from.
type EnvironmentBuilder func(ctx context.Context, tag string, dockerfile string, log io.Writer) (string, error)

// EnvironmentProber runs commands in a built image and returns their output.
type EnvironmentProber func(ctx context.Context, image string, script string) (string, error)

func (s *Server) SetEnvironmentBuilder(builder EnvironmentBuilder, prober EnvironmentProber) {
	s.envBuilder, s.envProber = builder, prober
}

func (s *Server) environmentCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tools": envCatalog, "bases": envBases, "buildsEnabled": s.envBuilder != nil})
}

func (s *Server) previewDockerfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent  string     `json:"agent"`
		Recipe *EnvRecipe `json:"recipe"`
		Name   string     `json:"name"`
		Guide  string     `json:"guide"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Recipe == nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	recipe, err := normalizeRecipe(req.Recipe, req.Agent)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"dockerfile": GenerateDockerfile(recipe), "guide": DraftGuide(firstNonEmptyString(req.Name, "This"), recipe, nil, req.Guide)})
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

type buildLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *buildLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	if l.buf.Len() > 256*1024 {
		trimmed := l.buf.Bytes()[l.buf.Len()-192*1024:]
		l.buf.Reset()
		l.buf.WriteString("[…earlier output trimmed]\n")
		l.buf.Write(trimmed)
	}
	return len(p), nil
}

func (l *buildLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// buildEnvironment starts building an environment's next version.
func (s *Server) buildEnvironment(w http.ResponseWriter, r *http.Request) {
	if s.envBuilder == nil {
		writeError(w, http.StatusNotImplemented, "building environments is not available on this server")
		return
	}
	id := r.PathValue("id")
	s.mu.Lock()
	template := s.workspaceTemplates[id]
	if template == nil || template.Recipe == nil {
		s.mu.Unlock()
		writeError(w, http.StatusNotFound, "environment not found")
		return
	}
	if template.BuildStatus == "building" {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "a build is already running")
		return
	}
	version := template.Version + 1
	template.BuildStatus, template.BuildLog, template.BuildError = "building", "", ""
	recipe := *template.Recipe
	slug := slugify(template.Name)
	if slug == "" {
		slug = strings.TrimPrefix(template.ID, "tmpl-")
	}
	_ = s.saveWorkspaceTemplateLocked(template)
	s.mu.Unlock()

	log := &buildLog{}
	s.envBuilds.Store(id, log)
	tag := fmt.Sprintf("anvil-env/%s:v%d", slug, version)
	dockerfile := GenerateDockerfile(&recipe)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		fmt.Fprintf(log, "Building %s\n\n", tag)
		image, err := s.envBuilder(ctx, tag, dockerfile, log)
		installed := map[string]string{}
		if err == nil && s.envProber != nil {
			installed = s.probeInstalled(ctx, image, recipe.Tools)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		current := s.workspaceTemplates[id]
		if current == nil {
			return
		}
		current.BuildLog = log.String()
		current.UpdatedAt = time.Now().UTC()
		if err != nil {
			current.BuildStatus, current.BuildError = "failed", err.Error()
		} else {
			current.BuildStatus, current.Image, current.Version, current.BuiltAt = "ready", image, version, time.Now().UTC()
			current.Installed = installed
			current.Guide = DraftGuide(current.Name, current.Recipe, installed, current.Guide)
		}
		_ = s.saveWorkspaceTemplateLocked(current)
		s.envBuilds.Delete(id)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"tag": tag, "version": version})
}

func (s *Server) probeInstalled(ctx context.Context, image string, tools []string) map[string]string {
	var script strings.Builder
	for _, tool := range envCatalog {
		if slices.Contains(tools, tool.ID) || tool.ID == "python" {
			fmt.Fprintf(&script, "printf '%%s=' %s; (%s) 2>/dev/null | head -1 || echo; ", tool.ID, tool.Version)
		}
	}
	script.WriteString("printf 'node='; node --version 2>/dev/null || echo; printf 'claude='; claude --version 2>/dev/null | head -1 || echo; printf 'opencode='; opencode --version 2>/dev/null | head -1 || echo")
	output, err := s.envProber(ctx, image, script.String())
	installed := map[string]string{}
	if err != nil {
		return installed
	}
	for _, line := range strings.Split(output, "\n") {
		if name, version, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(version) != "" {
			installed[name] = strings.TrimSpace(version)
		}
	}
	return installed
}

// environmentBuildLog returns the live log of a running build.
func (s *Server) environmentBuildLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	template := s.workspaceTemplates[id]
	var status, stored, buildErr string
	if template != nil {
		status, stored, buildErr = template.BuildStatus, template.BuildLog, template.BuildError
	}
	s.mu.RUnlock()
	if template == nil {
		writeError(w, http.StatusNotFound, "environment not found")
		return
	}
	if live, ok := s.envBuilds.Load(id); ok {
		stored = live.(*buildLog).String()
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status, "log": stored, "error": buildErr})
}

// Captured is what a sandbox has installed beyond its environment.
type Captured struct {
	Apt []string `json:"apt"`
	Npm []string `json:"npm"`
	Pip []string `json:"pip"`
}

// SandboxInspector lists packages installed in a running sandbox.
type SandboxInspector func(ctx context.Context, sandboxName string) (Captured, error)

func (s *Server) SetSandboxInspector(inspector SandboxInspector) { s.sandboxInspector = inspector }

// captureEnvironment lists what was installed in a workspace's sandbox, so it
// can be saved as an environment ("Save as environment").
func (s *Server) captureEnvironment(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if session.Status != "running" || s.sandboxInspector == nil {
		writeError(w, http.StatusConflict, "start the workspace first; Anvil reads what is installed from its running sandbox")
		return
	}
	captured, err := s.sandboxInspector(r.Context(), sandboxNameFor(session))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	// Leave out what the environment already provides.
	s.mu.RLock()
	for _, template := range s.workspaceTemplates {
		if template.Image != "" && template.Image == session.Template && template.Recipe != nil {
			captured.Apt = without(captured.Apt, template.Recipe.Apt)
			captured.Npm = without(captured.Npm, template.Recipe.Npm)
			captured.Pip = without(captured.Pip, template.Recipe.Pip)
		}
	}
	s.mu.RUnlock()
	base := session.Template
	if base == "" {
		base = envBases[session.Agent]
	}
	writeJSON(w, http.StatusOK, map[string]any{"captured": captured, "base": base, "agent": session.Agent, "mode": session.Mode})
}

func without(items, remove []string) []string {
	var out []string
	for _, item := range items {
		if !slices.Contains(remove, item) {
			out = append(out, item)
		}
	}
	return out
}

// environmentGuideFor returns the agent guide of the environment a session
// was started from.
func (s *Server) environmentGuideFor(session *Session) (string, string) {
	if session.Template == "" {
		return "", ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, template := range s.workspaceTemplates {
		if template.Image == session.Template && strings.TrimSpace(template.Guide) != "" && s.ownerMatches(template.OwnerID, session.OwnerID) {
			return template.Name, template.Guide
		}
	}
	return "", ""
}

func (s *Server) ownerMatches(templateOwner, sessionOwner string) bool {
	return templateOwner == "" || sessionOwner == "" || templateOwner == sessionOwner
}
