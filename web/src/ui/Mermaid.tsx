// A ```mermaid block drawn as its diagram (lib/mermaid.ts), with the source a click away. While a reply is still
// streaming the code changes: it is drawn once it has been still for a moment, keeping the last drawing until then.
import { useEffect, useState } from "react";
import { cachedMermaid, mermaidProblem, renderMermaid } from "../lib/mermaid";
import { isNoHover } from "./media-query";
import { copyText, cx } from "./atoms";
import { Disclosure } from "./Disclosure";
import { t } from "../i18n";
import { Icon } from "./icons";
import { useDark } from "./use-dark";
import { lazyOverlay } from "../views/LazyOverlay";

const SETTLE_MS = 350;

// The zoomed view only opens on a click: its pan and pinch code loads then, from a chunk of its own, not with every
// first screen that can draw a reply (LazyOverlay.tsx).
export const MermaidViewer = lazyOverlay(() => import("./MermaidViewer").then((m) => m.MermaidViewer));
// Reaching "Enlarge" (the pointer, the focus) starts the chunk, so the click opens it at once.
const preloadViewer = () => void MermaidViewer.preload().catch(() => {});

export function MermaidBlock({ code }: { code: string }) {
  const dark = useDark();
  const [svg, setSvg] = useState(() => (typeof document === "undefined" ? undefined : cachedMermaid(code, dark)));
  const [error, setError] = useState<{ summary: string; detail: string } | null>(null);
  const [source, setSource] = useState(false);
  const [big, setBig] = useState(false);

  useEffect(() => {
    const hit = cachedMermaid(code, dark);
    if (hit) {
      setSvg(hit);
      setError(null);
      return;
    }
    const controller = new AbortController();
    const timer = setTimeout(() => {
      renderMermaid(code, dark, controller.signal).then(
        (s) => {
          if (controller.signal.aborted) return;
          setSvg(s);
          setError(null);
        },
        (error) => { if (!controller.signal.aborted) setError(mermaidProblem(error)); },
      );
    }, SETTLE_MS);
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [code, dark]);

  const showSource = source || (!svg && !!error);
  // The source <pre> is the body whenever the diagram is not drawn (the user opened Source, or it is still pending /
  // failed); otherwise the SVG diagram is.
  const sourceView = showSource || !svg;
  const tool = "flex size-6 touch-hit items-center justify-center rounded-[6px] bg-surface text-ink-3 shadow-btn hover:text-ink";
  const stripClass =
    "absolute top-1.5 right-1.5 flex gap-1 opacity-0 transition-opacity duration-150 group-hover/code:opacity-100 focus-within:opacity-100 [@media(hover:none)]:opacity-100";
  const stripButtons = (
    <>
      {svg && (
        <button type="button" aria-label={showSource ? t("ui-mermaid.show_diagram") : t("ui-mermaid.show_source")} title={showSource ? t("ui-mermaid.show_diagram") : t("ui-mermaid.show_source")} onClick={() => setSource(!source)} className={tool}>
          <Icon name={showSource ? "image" : "terminal"} size={13} />
        </button>
      )}
      {svg && !showSource && (
        <button type="button" aria-label={t("ui-mermaid.zoom")} title={t("ui-mermaid.zoom")} onClick={() => setBig(true)} onPointerEnter={preloadViewer} onFocus={preloadViewer} className={tool}>
          <Icon name="external" size={13} />
        </button>
      )}
      <button type="button" aria-label={t("ui-mermaid.copy_code")} title={t("ui-mermaid.copy")} onClick={() => copyText(code)} className={tool}>
        <Icon name="copy" size={13} />
      </button>
    </>
  );
  return (
    <div className="group/code relative my-3" data-mermaid="">
      {/* #25169: on the long source view the same chip strip rides a zero-height sticky anchor: the chips stay
          absolutely placed over the pre's top-right at rest, and the anchor pins them to the outer scroller while
          this block is in view. The drawn diagram keeps the plain absolute hover overlay. */}
      {sourceView ? (
        <div className="code-sticky-head h-0" data-mermaid-source-head="">
          <div className={stripClass}>{stripButtons}</div>
        </div>
      ) : (
        <div className={stripClass}>{stripButtons}</div>
      )}
      {sourceView ? (
        <pre className={cx(!svg && !error && "opacity-60")}>
          <code>{code}</code>
        </pre>
      ) : (
        <div
          // on a touch screen (no hover to find "Enlarge" by) a tap on the diagram opens it big
          onClick={() => isNoHover() && setBig(true)}
          data-mermaid-diagram=""
          className="overflow-x-auto rounded-[10px] border border-line bg-surface p-3 [@media(hover:none)]:cursor-zoom-in [&_svg]:mx-auto [&_svg]:h-auto [&_svg]:max-h-[460px] [&_svg]:max-w-full"
          // Mermaid's strict mode has already sanitized this markup (DOMPurify)
          dangerouslySetInnerHTML={{ __html: svg }}
        />
      )}
      {/* what went wrong in plain words, the parser's own under Original (3.10.1) */}
      {error && (
        <div className="mt-1 text-label">
          <p className="text-red">{error.summary}</p>
          <Disclosure kind="raw">
            <pre className="overflow-x-auto rounded-[6px] bg-inset px-2 py-1.5 font-mono text-submeta whitespace-pre text-ink-2">{error.detail}</pre>
          </Disclosure>
        </div>
      )}
      {big && svg && <MermaidViewer svg={svg} onClose={() => setBig(false)} />}
    </div>
  );
}
