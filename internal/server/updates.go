package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Anvil runs as an unprivileged account, so it can't replace itself. It checks
// for releases and, when an administrator asks, writes a request file; the
// root-owned anvil-update helper (started by anvil-update.path) downloads,
// verifies and installs the release, and reports back in its status file.
const (
	defaultUpdateConf       = "/etc/anvil/update.conf"
	defaultUpdateRequestDir = "/var/lib/anvil/update"
	defaultUpdateStatusDir  = "/var/lib/anvil-update"
	updateCheckInterval     = 6 * time.Hour
)

var releaseTagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([.+-][0-9A-Za-z.-]+)?$`)

type updateState struct {
	mu        sync.Mutex
	latest    *releaseInfo
	checkedAt time.Time
	checkErr  string
	client    *http.Client
}

type releaseInfo struct {
	Tag         string    `json:"tag"`
	URL         string    `json:"url,omitempty"`
	Notes       string    `json:"notes,omitempty"`
	PublishedAt time.Time `json:"publishedAt,omitzero"`
}

// updaterStatus is written by the anvil-update helper.
type updaterStatus struct {
	State   string    `json:"state"`
	Version string    `json:"version,omitempty"`
	Message string    `json:"message,omitempty"`
	At      time.Time `json:"at"`
}

type updateInfo struct {
	Current    string         `json:"current"`
	Latest     *releaseInfo   `json:"latest,omitempty"`
	Available  bool           `json:"available"`
	CheckedAt  *time.Time     `json:"checkedAt,omitempty"`
	CheckError string         `json:"checkError,omitempty"`
	Configured bool           `json:"configured"`
	AutoUpdate bool           `json:"autoUpdate"`
	Pending    string         `json:"pending,omitempty"`
	Status     *updaterStatus `json:"status,omitempty"`
}

// SetVersion records the running release, for example "v1.2.3" ("dev" for local builds).
func (s *Server) SetVersion(version string) { s.version = version }

func updatePath(env, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(env)); value != "" {
		return value
	}
	return fallback
}

// readUpdateConf reads the KEY=value lines of the updater's configuration.
func readUpdateConf() map[string]string {
	values := map[string]string{}
	file, err := os.Open(updatePath("ANVIL_UPDATE_CONF", defaultUpdateConf))
	if err != nil {
		return values
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return values
}

// releasesAPI turns https://host/owner/repo into its releases API: GitHub's
// for github.com, Forgejo/Gitea's for any other host.
func releasesAPI(repo string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(repo), "/"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", errors.New("ANVIL_UPDATE_REPO must be a repository URL such as https://git.example.com/owner/anvil")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 {
		return "", errors.New("ANVIL_UPDATE_REPO must name an owner and a repository")
	}
	if strings.EqualFold(parsed.Host, "github.com") {
		if len(parts) != 2 {
			return "", errors.New("ANVIL_UPDATE_REPO must be https://github.com/owner/repository")
		}
		return fmt.Sprintf("https://api.github.com/repos/%s/%s/releases", parts[0], parts[1]), nil
	}
	prefix := strings.Join(parts[:len(parts)-2], "/")
	if prefix != "" {
		prefix = "/" + prefix
	}
	return fmt.Sprintf("%s://%s%s/api/v1/repos/%s/%s/releases", parsed.Scheme, parsed.Host, prefix, parts[len(parts)-2], parts[len(parts)-1]), nil
}

func (s *Server) fetchLatestRelease(ctx context.Context, repo string) (*releaseInfo, error) {
	api, err := releasesAPI(repo)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/latest", nil)
	if err != nil {
		return nil, err
	}
	client := s.updates.client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the release server: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("no releases published yet")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the release server answered %s", resp.Status)
	}
	var body struct {
		TagName     string    `json:"tag_name"`
		HTMLURL     string    `json:"html_url"`
		Body        string    `json:"body"`
		PublishedAt time.Time `json:"published_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("unreadable release information: %w", err)
	}
	if !releaseTagPattern.MatchString(body.TagName) {
		return nil, fmt.Errorf("the latest release has an unexpected tag %q", body.TagName)
	}
	notes := body.Body
	if len(notes) > 4000 {
		notes = notes[:4000] + "…"
	}
	return &releaseInfo{Tag: body.TagName, URL: body.HTMLURL, Notes: notes, PublishedAt: body.PublishedAt}, nil
}

func (s *Server) updateInfo(ctx context.Context, refresh bool) updateInfo {
	conf := readUpdateConf()
	repo := conf["ANVIL_UPDATE_REPO"]
	info := updateInfo{Current: s.version, Configured: repo != "", AutoUpdate: strings.EqualFold(conf["ANVIL_AUTO_UPDATE"], "true")}
	if info.Current == "" {
		info.Current = "dev"
	}
	if data, err := os.ReadFile(filepath.Join(updatePath("ANVIL_UPDATE_STATUS_DIR", defaultUpdateStatusDir), "status.json")); err == nil {
		var status updaterStatus
		if json.Unmarshal(data, &status) == nil && status.State != "" {
			info.Status = &status
		}
	}
	if data, err := os.ReadFile(filepath.Join(updatePath("ANVIL_UPDATE_REQUEST_DIR", defaultUpdateRequestDir), "request")); err == nil {
		info.Pending = strings.TrimSpace(string(data))
	}
	if repo == "" {
		return info
	}

	s.updates.mu.Lock()
	defer s.updates.mu.Unlock()
	if refresh || s.updates.checkedAt.IsZero() || time.Since(s.updates.checkedAt) > updateCheckInterval {
		latest, err := s.fetchLatestRelease(ctx, repo)
		s.updates.checkedAt = time.Now().UTC()
		if err != nil {
			s.updates.checkErr = err.Error()
		} else {
			s.updates.latest, s.updates.checkErr = latest, ""
		}
	}
	checkedAt := s.updates.checkedAt
	info.CheckedAt = &checkedAt
	info.CheckError = s.updates.checkErr
	info.Latest = s.updates.latest
	info.Available = info.Latest != nil && newerVersion(info.Latest.Tag, info.Current)
	return info
}

func (s *Server) getUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, s.updateInfo(r.Context(), r.URL.Query().Get("refresh") == "1"))
}

// requestUpdate asks the anvil-update helper to install a release or to turn
// automatic updates on or off.
func (s *Server) requestUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var req struct {
		Action  string `json:"action"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	var line string
	switch req.Action {
	case "", "update":
		version := strings.TrimSpace(req.Version)
		if version == "" {
			version = "latest"
		}
		if version != "latest" && !releaseTagPattern.MatchString(version) {
			writeError(w, http.StatusBadRequest, "version must be a release tag such as v1.2.3")
			return
		}
		line = "update " + version
	case "auto-on":
		line = "auto on"
	case "auto-off":
		line = "auto off"
	default:
		writeError(w, http.StatusBadRequest, "action must be update, auto-on or auto-off")
		return
	}
	if readUpdateConf()["ANVIL_UPDATE_REPO"] == "" {
		writeError(w, http.StatusConflict, "updates from the dashboard need an install made with install.sh from a release bundle")
		return
	}
	dir := updatePath("ANVIL_UPDATE_REQUEST_DIR", defaultUpdateRequestDir)
	tmp, err := os.CreateTemp(dir, ".request-")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not write the update request; is the updater installed?")
		return
	}
	_, writeErr := tmp.WriteString(line + "\n")
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil || os.Rename(tmp.Name(), filepath.Join(dir, "request")) != nil {
		os.Remove(tmp.Name())
		writeError(w, http.StatusInternalServerError, "could not write the update request")
		return
	}
	s.logger.Info("update requested", "request", line, "user", ownerOf(r))
	writeJSON(w, http.StatusAccepted, s.updateInfo(r.Context(), false))
}

// newerVersion reports whether release tag a is newer than b. Builds that
// aren't releases ("dev", commit hashes) are never offered an update.
func newerVersion(a, b string) bool {
	left, ok := parseVersion(a)
	right, ok2 := parseVersion(b)
	if !ok || !ok2 {
		return false
	}
	for i := range left.numbers {
		if left.numbers[i] != right.numbers[i] {
			return left.numbers[i] > right.numbers[i]
		}
	}
	// A pre-release (v1.2.0-rc.1) comes before its release (v1.2.0).
	return left.pre == "" && right.pre != ""
}

type releaseVersion struct {
	numbers [3]int
	pre     string
}

func parseVersion(tag string) (releaseVersion, bool) {
	var v releaseVersion
	if !releaseTagPattern.MatchString(tag) {
		return v, false
	}
	core := strings.TrimPrefix(tag, "v")
	if index := strings.IndexAny(core, "+-"); index >= 0 {
		if core[index] == '-' {
			v.pre = core[index+1:]
		}
		core = core[:index]
	}
	parts := strings.Split(core, ".")
	if len(parts) < 3 {
		return v, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return v, false
		}
		v.numbers[i] = n
	}
	return v, true
}
