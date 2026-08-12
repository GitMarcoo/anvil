package server

import (
	"net/http"
	"os"
	"sort"

	"anvil/internal/forge"
)

func (s *Server) listRepositories(w http.ResponseWriter, r *http.Request) {
	forgejoURL := os.Getenv("ANVIL_FORGEJO_URL")
	forgejoToken := os.Getenv("ANVIL_FORGEJO_TOKEN")
	if forgejoURL == "" || forgejoToken == "" {
		writeJSON(w, http.StatusOK, map[string]any{"repositories": []PublicRepository{}})
		return
	}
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
	publicRepos := make([]PublicRepository, 0, len(repos))
	for _, repo := range repos {
		publicRepos = append(publicRepos, PublicRepository{FullName: repo.FullName, CloneURL: repo.CloneURL, HTMLURL: repo.HTMLURL})
	}
	sort.Slice(publicRepos, func(i, j int) bool { return publicRepos[i].FullName < publicRepos[j].FullName })
	writeJSON(w, http.StatusOK, map[string]any{"repositories": publicRepos})
}
