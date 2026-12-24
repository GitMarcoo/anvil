import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  base: "/ui/",
  build: {
    rollupOptions: {
      // preview-notes.js is the note button Anvil adds to app previews
      // (internal/server/preview_notes.go). It keeps its name, outside the
      // cached assets folder, so a new version is picked up on the next load.
      input: { main: "index.html", "preview-notes": "src/previewNotes.ts" },
      output: { entryFileNames: (chunk) => chunk.name === "preview-notes" ? "preview-notes.js" : "assets/[name]-[hash].js" }
    }
  },
  server: {
    proxy: {
      "/tasks": "http://localhost:8080",
      "/sessions": "http://localhost:8080",
      "/repositories": "http://localhost:8080",
      "/preview": "http://localhost:8080",
      "/opencode": "http://localhost:8080",
      "/terminal": { target: "http://localhost:8080", ws: true },
      "/config": "http://localhost:8080",
      "/schedules": "http://localhost:8080",
      "/pr-reviews": "http://localhost:8080",
      "/notes": "http://localhost:8080",
      "/brain2": "http://localhost:8080",
      "/environments": "http://localhost:8080",
      "/workspace-templates": "http://localhost:8080",
      "/settings": "http://localhost:8080",
      "/auth": "http://localhost:8080",
      "/me": "http://localhost:8080",
      "/admin": "http://localhost:8080",
      "/integrations": "http://localhost:8080",
      "/system": "http://localhost:8080",
      "/healthz": "http://localhost:8080",
      "/openapi.json": "http://localhost:8080"
    }
  }
});
