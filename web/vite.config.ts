import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";

// The Go host embeds dist/ (see web/embed.go). `vite build` empties dist/,
// so the postbuild script recreates dist/.keep, which is the only tracked
// file there and makes the directory visible to go:embed on a fresh clone.
//
// base "/pagent/": on TOS the page is served through the platform portal
// route /pagent/ (iframe mode, guide §8.3.2.2), so asset URLs must be
// root-absolute under that prefix.
export default defineConfig({
  plugins: [vue()],
  base: "/pagent/",
  server: {
    // `npm run dev` talks to a locally running host (go run ./cmd/pagent
    // serve with PAGENT_DEV_USER=dev): the dev proxy mirrors the platform
    // routes so the same API_BASE works in both worlds.
    proxy: {
      // /pagent/api is the production API base (the app serves everything
      // under its portal path); dev mirrors it to the local host.
      "/pagent/api": {
        target: "http://127.0.0.1:18260",
        rewrite: (p) => p.replace(/^\/pagent/, ""),
      },
      "/v2/proxy/pagent/api": {
        target: "http://127.0.0.1:18260",
        rewrite: (p) => p.replace(/^\/v2\/proxy\/pagent/, ""),
      },
      "/api": "http://127.0.0.1:18260",
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
});
