import { useEffect, useRef, useState, type ReactNode } from "react";
import { defineMessage, defineMessages, useIntl } from "react-intl";
// oxlint-disable-next-line import/default -- Vite answers ?url with the emitted file's address.
import pdfWorker from "pdfjs-dist/build/pdf.worker.min.mjs?url";
import { Meta } from "@/components/app";

const m = defineMessages({
  pagesHere: { defaultMessage: "The pages appear here.", id: "1gF6jj", description: "Where an agreement's pages are drawn, while they load" },
  notFetched: {
    defaultMessage: "The document couldn't be fetched.",
    id: "OM6iz1",
    description: "When an agreement's PDF couldn't be loaded to show its pages",
  },
});

const pageOf = defineMessage<{ n: number; total: number }>({
  defaultMessage: "Page {n} of {total}",
  id: "ka0pPD",
  description: "What a screen reader calls one of an agreement's pages. {n} is the page's number, {total} how many pages there are",
});

export type Sheet = { page: import("pdfjs-dist").PDFPageProxy; w: number; h: number };

// sheetsOf draws a PDF's pages to fit width, with pdf.js, loaded on the page that needs it alone.
export async function sheetsOf(data: ArrayBuffer, width: number): Promise<Sheet[]> {
  const pdfjs = await import("pdfjs-dist");
  pdfjs.GlobalWorkerOptions.workerSrc = pdfWorker;
  const pdf = await pdfjs.getDocument({ data: new Uint8Array(data) }).promise;
  const out: Sheet[] = [];
  for (let n = 1; n <= pdf.numPages; n++) {
    const page = await pdf.getPage(n);
    const view = page.getViewport({ scale: 1 });
    out.push({ page, w: width, h: (width * view.height) / view.width });
  }
  return out;
}

// Canvas draws one page, at the width it is shown and the screen's pixel density.
export function Canvas({ sheet }: { sheet: Sheet }) {
  const ref = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;
    const viewport = sheet.page.getViewport({ scale: (sheet.w / sheet.page.getViewport({ scale: 1 }).width) * devicePixelRatio });
    canvas.width = viewport.width;
    canvas.height = viewport.height;
    const task = sheet.page.render({ canvas, viewport });
    return () => task.cancel();
  }, [sheet]);
  return <canvas ref={ref} className="block w-full" />;
}

// Document draws a PDF's pages, whatever load fetches, with what goes over each page.
// load is fetched again only when it changes.
export function Document({ load, over }: { load: () => Promise<ArrayBuffer | undefined>; over?: (page: number) => ReactNode }) {
  const say = useIntl().formatMessage;
  const here = useRef<HTMLDivElement>(null);
  const [sheets, setSheets] = useState<Sheet[]>([]);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let gone = false;
    (async () => {
      const data = await load();
      if (!data) throw new Error("no document");
      const out = await sheetsOf(data, Math.min(here.current?.clientWidth || 640, 760));
      if (!gone) setSheets(out);
    })().catch(() => {
      if (!gone) setFailed(true);
    });
    return () => {
      gone = true;
    };
  }, [load]);
  if (failed)
    return (
      <p className="text-sm text-[var(--stop)]" role="alert">
        {say(m.notFetched)}
      </p>
    );
  return (
    <div ref={here} className="flex flex-col items-center gap-6">
      {sheets.length === 0 && <Meta>{say(m.pagesHere)}</Meta>}
      {sheets.map((s, i) => (
        <div
          key={i}
          data-page={i + 1}
          role="img"
          aria-label={say(pageOf, { n: i + 1, total: sheets.length })}
          className="relative w-full overflow-hidden rounded-sm border border-border bg-card"
          style={{ maxWidth: s.w, aspectRatio: `${s.w} / ${s.h}`, boxShadow: "6px 6px 0 var(--ink)" }}
        >
          <Canvas sheet={s} />
          {over?.(i + 1)}
        </div>
      ))}
    </div>
  );
}
