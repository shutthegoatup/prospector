import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type UserConfig } from "vite";

const web = (path: string) => fileURLToPath(new URL(`./web/${path}`, import.meta.url));

// Three builds, by --mode:
//
// - the app (the default) writes web/dist, which the server embeds and serves under
//   /assets/: web/public as it is, index.html (the page the server answers every app
//   address with), the app's script and chunks in app/, named for their content so a
//   browser keeps them for good, and the Tailwind build as css/output.css, which the
//   prerendered pages name too and the server versions.
// - form is the front page's script, built after the app so that neither shares a
//   chunk: one file the server versions, and each language's messages a chunk named for
//   its content.
// - site renders the public site's pages for web/prerender.mjs: run while building,
//   never served.
const modes: Record<string, UserConfig> = {
  production: {
    base: "/assets/",
    publicDir: web("public"),
    plugins: [react(), tailwindcss()],
    build: {
      outDir: web("dist"),
      emptyOutDir: true,
      target: "es2022",
      cssCodeSplit: false,
      rollupOptions: {
        input: web("index.html"),
        output: {
          entryFileNames: "app/main-[hash].js",
          chunkFileNames: "app/chunks/[name]-[hash].js",
          assetFileNames: (asset) => (asset.names.some((n) => n.endsWith(".css")) ? "css/output.css" : "app/[name]-[hash][extname]"),
        },
      },
    },
  },
  form: {
    build: {
      outDir: web("dist"),
      emptyOutDir: false,
      target: "es2022",
      rollupOptions: {
        input: web("src/site/main.tsx"),
        output: { entryFileNames: "app/site.js", chunkFileNames: "app/site-[name]-[hash].js" },
      },
    },
  },
  site: {
    build: {
      ssr: web("src/site/render.tsx"),
      outDir: web("site-build"),
      emptyOutDir: true,
      rollupOptions: { output: { entryFileNames: "render.js" } },
    },
  },
};

export default defineConfig(({ mode }) => ({
  root: web(""),
  publicDir: false,
  plugins: [react()],
  resolve: { alias: { "@": web("src") } },
  ...modes[mode],
}));
