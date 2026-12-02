import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";

// The Go host embeds dist/ (see web/embed.go). `vite build` empties dist/,
// so the postbuild script recreates dist/.keep, which is the only tracked
// file there and makes the directory visible to go:embed on a fresh clone.
export default defineConfig({
  plugins: [vue()],
  server: {
    // `npm run dev` talks to a locally running host (go run ./cmd/pagent serve).
    proxy: { "/api": "http://127.0.0.1:18260" },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
});
