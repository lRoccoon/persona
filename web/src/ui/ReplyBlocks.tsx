import { createContext, useContext, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../i18n";
import { copyText, cx } from "./atoms";
import { Icon } from "./icons";

/** The reply around these blocks is still being written: its quotes do not fold yet (they would fold and open as the
 *  words came). Markdown provides it. */
export const ReplyStreaming = createContext(false);

/** A code block's title bar, as Telegram draws it (#2984): the fence's language on the left (none when it names
 *  none), Copy on the right, which takes the whole block. Copy is 24 px drawn, 44 px to the finger (`touch-hit`). */
export function CodeBar({ lang, onCopy }: { lang: string; onCopy: () => void }) {
  return (
    <div className="flex h-8 items-center gap-2 bg-ink/[0.05] pr-1.5 pl-3 text-[12px] text-ink-3" data-code-bar>
      {lang && <span className="min-w-0 truncate font-medium">{lang}</span>}
      <button
        type="button"
        aria-label={t("ui-markdown.copy_code")}
        onClick={onCopy}
        className="ml-auto flex h-6 touch-hit items-center gap-1 rounded-[6px] px-1.5 whitespace-nowrap transition-colors hover:bg-hover-2 hover:text-ink focus-visible:text-ink"
      >
        <Icon name="copy" size={13} />
        {t("ui-markdown.copy")}
      </button>
    </div>
  );
}

/** Inline code: a click copies it (#2984), as Telegram does. Not inside a link (a path that opens is a link, and the
 *  link goes first), and not at the end of a drag that selected words; Enter or Space with it focused copies too. */
export function copyInlineCode(e: React.MouseEvent<HTMLElement> | React.KeyboardEvent<HTMLElement>) {
  const el = e.currentTarget;
  if (el.closest("a")) return;
  if ("key" in e && e.key !== "Enter" && e.key !== " ") return;
  if (!("key" in e) && window.getSelection()?.toString()) return;
  e.preventDefault();
  void copyText(el.textContent ?? "");
}

/** About four lines of a quote show while it is folded. */
const FOLD_PX = 104;

/** Read the mounted body even when CSS clips it. Markdown's DOM marks hard breaks and block boundaries explicitly,
 *  so the same text is available with or without a layout engine. */
function quoteText(root: Element): string {
  const parts: string[] = [];
  let inline = "";
  const block = (text: string, gap = "\n\n") => {
    if (!text) return;
    if (parts.length) parts.push(gap);
    parts.push(text);
  };
  const flush = () => {
    block(inline.replace(/ +/g, " ").replace(/ *\n */g, "\n").trim());
    inline = "";
  };
  const walk = (node: Node) => {
    if (node.nodeType === Node.TEXT_NODE) {
      inline += (node.nodeValue ?? "").replace(/[\t\n\f\r ]+/g, " ");
      return;
    }
    if (!(node instanceof Element) || node.matches("button, [data-code-bar], [data-code-notice], [aria-hidden='true']")) return;
    if (node.localName === "br") {
      inline += "\n";
    } else if (node.localName === "pre") {
      flush();
      block((node.textContent ?? "").replace(/\n$/, ""));
    } else if (node.matches("p, blockquote, h1, h2, h3, h4, h5, h6")) {
      flush();
      block(quoteText(node));
    } else if (node.matches("ol, ul")) {
      flush();
      const items = Array.from(node.children, quoteText).filter(Boolean);
      block(items.join("\n"), root.localName === "li" ? "\n" : "\n\n");
    } else if (node instanceof HTMLTableElement) {
      flush();
      block(Array.from(node.rows, (row) => Array.from(row.cells, quoteText).join("\t")).join("\n"));
    } else {
      node.childNodes.forEach(walk);
    }
  };
  root.childNodes.forEach(walk);
  flush();
  return parts.join("");
}

/** A reply's quote, as Telegram draws it (#2984): a bar in the accent on the left of a faint accent card, a quote mark
 *  at its top right that gives way to Copy. A long reply quote folds to about four lines and opens on a click. */
export function ReplyQuote({ children, foldable = true }: { children?: ReactNode; foldable?: boolean }) {
  const streaming = useContext(ReplyStreaming);
  const body = useRef<HTMLDivElement>(null);
  const copyTimer = useRef<number | undefined>(undefined);
  const [copied, setCopied] = useState(false);
  const [long, setLong] = useState(false);
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    const el = body.current;
    if (el && foldable) setLong(el.scrollHeight > FOLD_PX + 24);
  }, [children, foldable]);
  useEffect(() => () => window.clearTimeout(copyTimer.current), []);
  const folds = foldable && long && !streaming;
  const folded = folds && !open;
  const copyLabel = t("ui-markdown.copy_quote");
  const handleCopy = async (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    const el = body.current;
    if (!el) return;
    const text = quoteText(el).replace(/^\n+|\n+$/g, "");
    if (!text.trim()) return;
    const ok = await copyText(text);
    if (!ok || body.current !== el) return;
    window.clearTimeout(copyTimer.current);
    setCopied(true);
    copyTimer.current = window.setTimeout(() => setCopied(false), 1500);
  };
  return (
    <blockquote className="relative" data-reply-quote>
      <div
        ref={body}
        onClick={folded ? () => setOpen(true) : undefined}
        className={cx(folded && "cursor-pointer overflow-hidden [mask-image:linear-gradient(to_bottom,black_65%,transparent)]")}
        style={folded ? { maxHeight: FOLD_PX } : undefined}
      >
        {children}
      </div>
      <button
        type="button"
        aria-label={copyLabel}
        title={copyLabel}
        onClick={handleCopy}
        className={cx("top-1 right-1 flex size-6 touch-hit items-center justify-center rounded-chip bg-surface shadow-btn hover:bg-hover-2",
          copied ? "text-green" : "text-ink-3 hover:text-ink focus-visible:text-ink")}
        data-quote-copy
        data-copied={copied ? "" : undefined}
      >
        <Icon name={copied ? "check" : "copy"} size={14} />
      </button>
      <Icon name="quote" size={14} className="quote-mark pointer-events-none absolute top-2 right-2 text-accent-ink" />
      {folds && (
        <button
          type="button"
          aria-expanded={open}
          aria-label={open ? t("ui-markdown.quote_less") : t("ui-markdown.quote_more")}
          onClick={() => setOpen((o) => !o)}
          className="absolute right-1 bottom-1 flex size-6 touch-hit items-center justify-center rounded-[6px] text-accent-ink transition-colors hover:bg-hover-2"
          data-quote-fold
        >
          <Icon name="chevron" size={14} className={cx(open && "rotate-180")} />
        </button>
      )}
    </blockquote>
  );
}

type HNode = { type: string; tagName?: string; value?: string; properties?: Record<string, unknown>; children?: HNode[] };

/** A rehype plugin, last: inline code inside a link (a path that opens, a written link) is marked `data-linked`, so
 *  it stays the link's and is not a copy button of its own inside it (Markdown's `code`). Inline code in a table cell
 *  of at most 24 characters is marked `data-chip`: styles.css keeps it whole on one line (#9146). A side of inline code
 *  whose words beside it end or start with a CJK letter is marked in `data-gap` (`s` before it, `e` after it), and
 *  styles.css leaves a little room there (#9477): with no background, code written straight against Chinese words ran into them. Not beside
 *  a space or CJK punctuation, which have room of their own. Only plain words count (the first screen's bytes): code
 *  after bold words or alone in a link gets none. */
export function rehypeLinkedCode() {
  return (tree: HNode) => mark(tree, false, false);
}

/** Words that end, or start, with a kana or Han letter, about (iOS reads Hangul and bopomofo too, PersonaKit
 *  `CJKEmphasis.isCJKLetter`; one range here for the first screen's bytes). CJK punctuation (U+3000–303F, the
 *  full-width forms) is outside it. Read from an element or nothing, `undefined` is no letter. */
const CJK_END = /[\u3041-\u9fff]$/, CJK_START = /^[\u3041-\u9fff]/;

function mark(node: HNode, inLink: boolean, inCell: boolean) {
  const kids = node.children ?? [];
  kids.forEach((c, i) => {
    if (c.type !== "element") return;
    if (c.tagName === "code") {
      const gap = (CJK_END.test(kids[i - 1]?.value!) ? "s" : "") + (CJK_START.test(kids[i + 1]?.value!) ? "e" : "");
      c.properties = { ...c.properties, ...(inLink && { dataLinked: true }), ...(inCell && !node.properties?.dataPathLink && c.children?.length === 1 && c.children[0].value!.length <= 24 && { dataChip: true }), ...(gap && { dataGap: gap }) };
    }
    mark(c, inLink || c.tagName === "a", inCell || c.tagName === "td");
  });
}
