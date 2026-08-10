import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  base: "/ui/",
  server: {
    proxy: {
      "/tasks": "http://localhost:8080",
      "/sessions": "http://localhost:8080",
      "/config": "http://localhost:8080",
      "/healthz": "http://localhost:8080",
      "/openapi.json": "http://localhost:8080"
    }
  }
});
