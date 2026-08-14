package server

import "net/http"

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(openAPISpec))
}

const openAPISpec = `{
  "openapi": "3.1.0",
  "info": {"title": "Anvil API", "version": "0.1.0"},
  "security": [{"bearerAuth": []}],
  "components": {
    "securitySchemes": {"bearerAuth": {"type": "http", "scheme": "bearer"}},
    "schemas": {
      "Task": {"type": "object"},
      "Session": {"type": "object"},
      "CreateTaskRequest": {"type": "object"},
      "CreateSessionRequest": {"type": "object"},
      "PublishSessionRequest": {"type": "object"},
      "PublishSessionResponse": {"type": "object"}
    }
  },
  "paths": {
    "/healthz": {"get": {"summary": "Health check", "responses": {"200": {"description": "OK"}}}},
      "/config": {"get": {"summary": "Safe public configuration", "responses": {"200": {"description": "Config"}}}},
    "/repositories": {"get": {"summary": "List repositories available for tasks and sessions", "responses": {"200": {"description": "Repositories"}, "500": {"description": "Forgejo repository lookup failed"}}}},
    "/tasks": {
      "get": {"summary": "List tasks", "responses": {"200": {"description": "Tasks"}}},
      "post": {"summary": "Create automated task", "responses": {"202": {"description": "Accepted"}}}
    },
    "/tasks/{id}": {"get": {"summary": "Get task", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Task"}, "404": {"description": "Not found"}}}},
    "/sessions": {
      "get": {"summary": "List sessions", "responses": {"200": {"description": "Sessions"}}},
      "post": {"summary": "Create interactive session", "responses": {"202": {"description": "Accepted"}}}
    },
    "/sessions/{id}": {
      "get": {"summary": "Get session", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Session"}, "404": {"description": "Not found"}}},
      "delete": {"summary": "Delete session", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Deleted"}}}
    },
    "/sessions/{id}/publish": {"post": {"summary": "Publish session changes as PR", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Published"}}}}
  }
}`
