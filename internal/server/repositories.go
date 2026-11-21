package server

import (
	"net/http"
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
	user := UserFrom(r.Context())
	if user != nil && s.connections != nil {
		repos, err := s.userRepositories(r.Context(), user.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, repo := range repos {
			add(repo)
		}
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
		repos, err := client.ListRepositories(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, repo := range repos {
			add(PublicRepository{FullName: repo.FullName, CloneURL: repo.CloneURL, HTMLURL: repo.HTMLURL})
		}
	}
	sort.Slice(publicRepos, func(i, j int) bool { return publicRepos[i].FullName < publicRepos[j].FullName })
	writeJSON(w, http.StatusOK, map[string]any{"repositories": publicRepos})
}
