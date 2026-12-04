import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig, type UserConfig } from "vite";

const web = (path: string) => fileURLToPath(new URL(`./web/${path}`, import.meta.url));

// Three builds, by --mode:
//
// - the app (the default) builds into web/dist/app, which the server embeds and serves
//   under /assets/app/: index.html is the page it answers every app address with. Its
//   script and each page's chunk are named for their content, so a browser keeps them
//   for good and the server adds no version to them. Styles come from the shared
//   Tailwind build (web/public/css/output.css), so nothing here processes CSS.
// - form is the front page's script, built after the app so that neither shares a
//   chunk: one file the server versions, and each language's messages a chunk named for
//   its content.
// - site renders the public site's pages for web/prerender.mjs: run while building,
//   never served.
const modes: Record<string, UserConfig["build"]> = {
  production: {
    outDir: web("dist/app"),
    emptyOutDir: true,
    target: "es2022",
    cssCodeSplit: false,
    rollupOptions: {
      input: web("index.html"),
      output: {
        entryFileNames: "main-[hash].js",
        chunkFileNames: "chunks/[name]-[hash].js",
        assetFileNames: "[name][extname]",
      },
    },
  },
  form: {
    outDir: web("dist/app"),
    emptyOutDir: false,
    target: "es2022",
    rollupOptions: {
      input: web("src/site/main.tsx"),
      output: { entryFileNames: "site.js", chunkFileNames: "site-[name]-[hash].js" },
    },
  },
  site: {
    ssr: web("src/site/render.tsx"),
    outDir: web("site-build"),
    emptyOutDir: true,
    rollupOptions: { output: { entryFileNames: "render.js" } },
  },
};

export default defineConfig(({ mode }) => ({
  root: web(""),
  publicDir: false,
  plugins: [react()],
  resolve: { alias: { "@": web("src") } },
  base: mode === "production" ? "/assets/app/" : "/",
  build: modes[mode],
}));
