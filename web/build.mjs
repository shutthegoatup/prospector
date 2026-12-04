// Fills web/dist, which the binary embeds and serves under /assets/, around the app Vite
// wrote into dist/app: the committed styles, fonts and images from public/, and pdf.js's
// worker, which the agreement field editor loads, so running Prospector needs no Node.
import { copyFile, cp, mkdir, rm } from "node:fs/promises";

for (const dir of ["css", "fonts", "img", "js"]) await rm(`dist/${dir}`, { recursive: true, force: true });
await cp("public", "dist", { recursive: true });
await mkdir("dist/js");
await copyFile("../node_modules/pdfjs-dist/build/pdf.worker.min.mjs", "dist/js/pdf.worker.min.mjs");
await copyFile("../node_modules/pdfjs-dist/LICENSE", "dist/js/pdf.js.LICENSE.txt");
