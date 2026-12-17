package server

import (
	"net/http"
	"strings"
)

// appSession is POST /auth/app-session. The native Anvil app signs in with a
// personal access token; its Dashboard tab is the web dashboard, which signs
// in with a cookie. This turns the token into an ordinary dashboard sign-in
// for the app's web view, so the user signs in once. Only an access token in
// the Authorization header is accepted, never a cookie: a page on another
// site cannot use it to start a session.
func (s *Server) appSession(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		writeError(w, http.StatusNotFound, "accounts are not enabled")
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeError(w, http.StatusUnauthorized, "an access token is required")
		return
	}
	user, viaCookie, err := s.identify(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check sign-in")
		return
	}
	if user == nil || viaCookie {
		writeError(w, http.StatusUnauthorized, "the access token was not accepted")
		return
	}
	if err := s.startAuthSession(w, r, user); err != nil {
		writeError(w, http.StatusInternalServerError, "start session")
		return
	}
	writeJSON(w, http.StatusOK, user)
}
