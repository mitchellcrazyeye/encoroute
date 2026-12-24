import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { resolve } from "node:path";

// The dashboard is served by the Go binary (web/dist is embedded). During development,
// `npm run dev` proxies the API and media endpoints to ENCOROUTE_URL.
const target = process.env.ENCOROUTE_URL ?? "http://localhost:8080";

export default defineConfig({
  plugins: [react(), tailwind()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
    chunkSizeWarningLimit: 900,
    rollupOptions: {
      input: { main: resolve(import.meta.dirname, "index.html"), embed: resolve(import.meta.dirname, "embed.html") },
    },
  },
  server: {
    proxy: Object.fromEntries(
      ["/api", "/whep", "/whip", "/hls", "/embed/"].map((p) => [p, { target, changeOrigin: true, ws: p === "/api" }]),
    ),
  },
});
