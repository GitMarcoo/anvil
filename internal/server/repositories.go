package server

import (
	"net/http"
	"net/url"
	"os"
	"sort"

	"anvil/internal/forge"
)

// listRepositories lists what the caller can start work on: repositories from
// their own git connections, plus the server's Forgejo account for admins.
func (s *Server) listRepositories(w http.ResponseWriter, r *http.Request) {
	publicRepos := []PublicRepository{}
	seen := map[string]bool{}
	add := func(repo PublicRepository) {
		if repo.CloneURL != "" && !seen[repo.CloneURL] {
			seen[repo.CloneURL] = true
			publicRepos = append(publicRepos, repo)
		}
	}
	warnings := []RepositoryWarning{}
	user := UserFrom(r.Context())
	if user != nil && s.connections != nil {
		repos, connectionWarnings, err := s.userRepositories(r.Context(), user.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, repo := range repos {
			add(repo)
		}
		warnings = append(warnings, connectionWarnings...)
	}
	serverAccess := !s.authEnabled() || s.connections == nil || user.IsAdmin()
	forgejoURL := os.Getenv("ANVIL_FORGEJO_URL")
	forgejoToken := os.Getenv("ANVIL_FORGEJO_TOKEN")
	if serverAccess && forgejoURL != "" && forgejoToken != "" {
		client, err := forge.NewForgejo(forgejoURL, forgejoToken, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		serverSource := forgejoURL
		if parsed, err := url.Parse(forgejoURL); err == nil && parsed.Host != "" {
			serverSource = parsed.Host
		}
		repos, err := client.ListRepositories(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, repo := range repos {
			add(PublicRepository{FullName: repo.FullName, CloneURL: repo.CloneURL, HTMLURL: repo.HTMLURL, Source: serverSource, Provider: "forgejo"})
		}
	}
	sort.Slice(publicRepos, func(i, j int) bool { return publicRepos[i].FullName < publicRepos[j].FullName })
	writeJSON(w, http.StatusOK, map[string]any{"repositories": publicRepos, "warnings": warnings})
}
