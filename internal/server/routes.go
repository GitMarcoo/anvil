package server

import (
	"net/http"

	"golang.org/x/net/websocket"
)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", s.createTask)
	mux.HandleFunc("GET /tasks", s.listTasks)
	mux.HandleFunc("GET /tasks/{id}", s.getTask)
	mux.HandleFunc("GET /tasks/{id}/events", s.taskEventsHandler)
	mux.HandleFunc("POST /tasks/{id}/cancel", s.cancelTask)
	mux.HandleFunc("GET /schedules", s.listSchedules)
	mux.HandleFunc("POST /schedules", s.createSchedule)
	mux.HandleFunc("GET /schedules/{id}", s.getSchedule)
	mux.HandleFunc("PUT /schedules/{id}", s.updateScheduleHandler)
	mux.HandleFunc("DELETE /schedules/{id}", s.deleteSchedule)
	mux.HandleFunc("POST /schedules/{id}/run", s.runScheduleNow)
	mux.HandleFunc("GET /workspace-templates", s.listWorkspaceTemplates)
	mux.HandleFunc("POST /workspace-templates", s.createWorkspaceTemplate)
	mux.HandleFunc("PUT /workspace-templates/{id}", s.updateWorkspaceTemplate)
	mux.HandleFunc("DELETE /workspace-templates/{id}", s.deleteWorkspaceTemplate)
	mux.HandleFunc("GET /settings", s.getSettings)
	mux.HandleFunc("PUT /settings/secrets/{service}", s.setSecret)
	mux.HandleFunc("DELETE /settings/secrets/{service}", s.removeSecret)
	mux.HandleFunc("PUT /settings/sandbox", s.updateSandboxSettings)
	mux.HandleFunc("POST /sessions", s.createSession)
	mux.HandleFunc("GET /sessions", s.listSessions)
	mux.HandleFunc("GET /sessions/{id}", s.getSession)
	mux.HandleFunc("PATCH /sessions/{id}", s.renameSession)
	mux.HandleFunc("PUT /sessions/{id}/main", s.setMainSessionHandler)
	mux.HandleFunc("PUT /sessions/{id}/auto-start", s.setAutoStartHandler)
	mux.HandleFunc("GET /sessions/{id}/branches", s.getSessionBranches)
	mux.HandleFunc("GET /sessions/{id}/diff", s.getSessionDiff)
	mux.HandleFunc("POST /sessions/{id}/branches", s.createSessionBranch)
	mux.HandleFunc("PUT /sessions/{id}/branches", s.switchSessionBranch)
	mux.HandleFunc("POST /sessions/{id}/pull-main", s.pullSessionDefaultBranch)
	mux.HandleFunc("POST /sessions/{id}/commit-push", s.commitAndPushSessionBranch)
	mux.HandleFunc("GET /sessions/{id}/api-requests", s.getSessionAPIRequests)
	mux.HandleFunc("GET /sessions/{id}/preview", s.listPreviewPorts)
	mux.HandleFunc("GET /sessions/{id}/usage", s.getSessionUsage)
	mux.HandleFunc("GET /sessions/{id}/editor", s.sessionEditor)
	mux.HandleFunc("GET /sessions/{id}/editor/open", s.openSessionEditor)
	mux.HandleFunc("POST /sessions/{id}/publish", s.publishSession)
	mux.HandleFunc("POST /sessions/{id}/stop", s.stopSession)
	mux.HandleFunc("POST /sessions/{id}/restart", s.restartSession)
	mux.HandleFunc("POST /sessions/{id}/ide-access", s.grantSessionIDEAccess)
	mux.HandleFunc("DELETE /sessions/{id}/ide-access", s.revokeSessionIDEAccess)
	mux.HandleFunc("GET /sessions/{id}/opencode/debug", s.debugOpenCodeSession)
	mux.HandleFunc("DELETE /sessions/{id}", s.deleteSession)
	mux.Handle("GET /terminal/{id}", websocket.Handler(s.terminal))
	mux.HandleFunc("/preview/{id}/{port}", s.proxyPreview)
	mux.HandleFunc("/preview/{id}/{port}/{path...}", s.proxyPreview)
	mux.HandleFunc("/opencode/{id}", s.proxyOpenCode)
	mux.HandleFunc("/opencode/{id}/{path...}", s.proxyOpenCode)
	for _, path := range openCodeRootProxyPaths() {
		mux.HandleFunc(path, s.proxyOpenCodeFromReferer)
	}
	mux.HandleFunc(mcpPath, s.mcpEndpoint)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /system", s.getSystem)
	mux.HandleFunc("POST /system/diagnose", s.diagnoseSystem)
	mux.HandleFunc("GET /config", s.getConfig)
	mux.HandleFunc("GET /repositories", s.listRepositories)
	mux.HandleFunc("GET /openapi.json", s.openapi)
	if s.uiDir != "" {
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/ui/", http.StatusFound)
		})
		mux.Handle("GET /ui/", http.StripPrefix("/ui/", spaFileServer(s.uiDir)))
		mux.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusFound))
	}
	handler := s.routeProxyRequests(mux)
	s.mcpHandler = s.newMCPHandler(mux)
	return handler
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
