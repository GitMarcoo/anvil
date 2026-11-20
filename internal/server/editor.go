package server

import (
	"context"
	"io"
	"net/http"
	"time"

	"anvil/internal/sandbox"
)

func (s *Server) sessionEditor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.serveSessionEditor(w, r)
}

func (s *Server) openSessionEditor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, editorLaunchPage)
}

func (s *Server) serveSessionEditor(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not running")
		return
	}
	if s.editorStarter == nil {
		writeError(w, http.StatusServiceUnavailable, "VS Code web editor is not configured")
		return
	}

	s.editorMu.Lock()
	defer s.editorMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	editorURL := "/preview/" + id + "/" + sandbox.VSCodePort + "/"
	knownHostPort := ""
	if hostPorts, err := s.publishedHostPorts(ctx, session, sandbox.VSCodePort); err == nil {
		knownHostPort = hostPorts[sandbox.VSCodePort]
	}
	// Reopening a running editor needs no sbx calls at all.
	if knownHostPort != "" && sandbox.NewSBX(nil, nil).VSCodeServerAvailable(ctx, "http://127.0.0.1:"+knownHostPort) {
		writeJSON(w, http.StatusOK, map[string]string{"url": editorURL})
		return
	}
	hostPort, err := s.editorStarter(ctx, session, knownHostPort)
	if err != nil {
		writeError(w, http.StatusBadGateway, "start VS Code web editor: "+err.Error())
		return
	}
	stillRunning := false
	s.updateSession(id, func(current *Session) {
		if current.Status != "running" || current.Sandbox == nil {
			return
		}
		stillRunning = true
		for _, port := range current.Sandbox.PublishedPorts {
			if port == sandbox.VSCodePort {
				return
			}
		}
		current.Sandbox.PublishedPorts = append(current.Sandbox.PublishedPorts, sandbox.VSCodePort)
	})
	if !stillRunning {
		writeError(w, http.StatusConflict, "session stopped while starting editor")
		return
	}
	s.rememberHostPort(id, sandbox.VSCodePort, hostPort)
	writeJSON(w, http.StatusOK, map[string]string{"url": editorURL})
}

const editorLaunchPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Starting VS Code · Anvil</title>
  <style>
    :root { color-scheme: dark; font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #101310; color: #e8ece5; }
    body { min-height: 100vh; display: grid; place-items: center; margin: 0; }
    main { width: min(420px, calc(100% - 40px)); padding: 30px; border: 1px solid rgba(224,237,221,.12); border-radius: 14px; background: #171c17; box-shadow: 0 24px 80px #0008; }
    .spinner { width: 24px; height: 24px; margin-bottom: 20px; border: 2px solid #40503a; border-top-color: #b9ed7f; border-radius: 50%; animation: spin .8s linear infinite; }
    @keyframes spin { to { transform: rotate(360deg); } }
    h1 { margin: 0; font-size: 18px; } p { color: #9ba797; font-size: 13px; line-height: 1.55; }
    #error { color: #f0a99c; white-space: pre-wrap; overflow-wrap: anywhere; }
  </style>
</head>
<body><main><div class="spinner" id="spinner"></div><h1 id="title">Starting your VS Code editor</h1><p id="status">Connecting to the sandbox. The first launch in a workspace prepares code-server and takes a little longer.</p><p id="error" hidden></p></main>
<script>
  const endpoint = window.location.pathname.replace(/\/open\/?$/, "");
  fetch(endpoint, { cache: "no-store" })
    .then(async (response) => {
      if (!response.ok) throw new Error(await response.text() || (response.status + " " + response.statusText));
      return response.json();
    })
    .then(({ url }) => window.location.replace(url))
    .catch((error) => {
      document.getElementById("spinner").hidden = true;
      document.getElementById("title").textContent = "The editor could not start";
      document.getElementById("status").textContent = "Check that the session is running and the sandbox can reach GitHub Releases.";
      const details = document.getElementById("error");
      details.textContent = error instanceof Error ? error.message : String(error);
      details.hidden = false;
    });
</script></body>
</html>`
