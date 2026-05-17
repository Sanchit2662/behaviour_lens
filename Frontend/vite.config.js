import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  build: {
    // Production build lands in the Go binary via go:embed.
    outDir: "../Backend/cmd/server/ui",
    emptyOutDir: true,
  },
  server: {
    port: 5173,
    proxy: {
      "/api":    "http://localhost:8080",
      "/auth":   "http://localhost:8080",
      "/health": "http://localhost:8080",
      "/events": "http://localhost:8080",
    },
  },
});
