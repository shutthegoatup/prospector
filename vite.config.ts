import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

import { messages } from "./web/vite/messages.ts";
import { prerender } from "./web/vite/prerender.ts";

const web = (path: string) => fileURLToPath(new URL(`./web/${path}`, import.meta.url));

// One `vite build` writes web/dist, which the server embeds and serves under /assets/.
// messages() compiles the catalogues first; then each environment builds in turn:
//
// - client: web/public as it is, index.html (the page the server answers every app
//   address with), the app's script and chunks in app/, named for their content so a
//   browser keeps them for good, and the Tailwind build as css/output.css, which the
//   prerendered pages name too and the server versions.
// - form: the front page's script, built on its own so that it shares no chunk with the
//   app: one file the server versions, and each language's messages a chunk named for
//   its content.
// - ssr: the public site's renderer, which prerender() runs last to write the front page
//   in each language and the /api reference beside the rest. It is never served.
export default defineConfig({
  root: web(""),
  base: "/assets/",
  publicDir: web("public"),
  plugins: [messages(), react(), tailwindcss(), prerender("render.js")],
  resolve: { alias: { "@": web("src") } },
  builder: {
    // In this order: the client empties web/dist, and prerender() follows them all.
    async buildApp(builder) {
      for (const name of ["client", "form", "ssr"]) await builder.build(builder.environments[name]!);
    },
  },
  environments: {
    client: {
      build: {
        outDir: web("dist"),
        emptyOutDir: true,
        target: "es2022",
        cssCodeSplit: false,
        rolldownOptions: {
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
      consumer: "client",
      build: {
        outDir: web("dist"),
        emptyOutDir: false,
        copyPublicDir: false,
        target: "es2022",
        rolldownOptions: {
          input: web("src/site/main.tsx"),
          output: { entryFileNames: "app/site.js", chunkFileNames: "app/site-[name]-[hash].js" },
        },
      },
    },
    ssr: {
      build: {
        outDir: fileURLToPath(new URL("./node_modules/.vite/site", import.meta.url)),
        emptyOutDir: true,
        copyPublicDir: false,
        rolldownOptions: { input: web("src/site/render.tsx"), output: { entryFileNames: "render.js" } },
      },
    },
  },
});
