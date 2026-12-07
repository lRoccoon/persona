import { rangeInText, textOf } from "../../lib/comment-marks";
import { prefersReducedMotion, scrollBehavior } from "../../ui/stream/motion";

const SCROLLER = "[data-chat-scroll]";
const PARAGRAPH = "p, li, h1, h2, h3, h4, h5, h6, pre, td, th, blockquote";
const FLASH_MS = 1500;
const flashes = new WeakMap<HTMLElement, Animation>();

/** Sent text comments carry only the displayed words. Work backward within the current transcript. */
export function jumpToSentComment(origin: HTMLElement, quote: string): boolean {
  const scroller = origin.closest<HTMLElement>(SCROLLER);
  const excerpt = quote.trim();
  if (!scroller || !excerpt) return false;
  const words = excerpt.split(/\s+/);
  const pattern = new RegExp(words.map((word) => word.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("\\s+"), "g");

  // Prefer replies. A reader can also select words from a previous user message's body.
  for (const selector of ["[data-answer]", "[data-bubble-text]"]) {
    const rows: NodeListOf<HTMLElement> = scroller.querySelectorAll(selector);
    for (let i = rows.length - 1; i >= 0; i--) {
      const row = rows[i];
      if (row.closest(SCROLLER) !== scroller || row.contains(origin) ||
          !(row.compareDocumentPosition(origin) & Node.DOCUMENT_POSITION_FOLLOWING) ||
          row.checkVisibility?.({ visibilityProperty: true }) === false) continue;
      const range = matchingRange(row, excerpt, pattern);
      if (!range) continue;
      reveal(scroller, row, range);
      return true;
    }
  }
  return false;
}

function matchingRange(row: HTMLElement, excerpt: string, pattern: RegExp): Range | null {
  const text = textOf(row);
  const exact = text.lastIndexOf(excerpt);
  if (exact >= 0) return rangeInText(row, exact, exact + excerpt.length);
  let match: RegExpMatchArray | undefined;
  for (const found of text.matchAll(pattern)) match = found;
  return match?.index === undefined ? null : rangeInText(row, match.index, match.index + match[0].length);
}

function reveal(scroller: HTMLElement, row: HTMLElement, range: Range) {
  const paragraph = range.startContainer.parentElement?.closest<HTMLElement>(PARAGRAPH);
  const target = paragraph && row.contains(paragraph) ? paragraph : row;
  const bounds = scroller.getBoundingClientRect();
  const line = range.getClientRects()[0] ?? target.getBoundingClientRect();
  scroller.scrollTo({ top: scroller.scrollTop + (line.top + line.bottom) / 2 - bounds.top - scroller.clientHeight / 2, behavior: scrollBehavior() });
  // under reduced motion the tint holds and is cut, rather than fading
  const fades = !prefersReducedMotion();
  flashes.get(scroller)?.cancel();
  const tint = "var(--accent-tint)";
  const animation = target.animate?.([
    { backgroundColor: tint, offset: 0 },
    { backgroundColor: tint, offset: 0.65 },
    { backgroundColor: fades ? getComputedStyle(target).backgroundColor : tint },
  ], { duration: FLASH_MS, easing: "ease-out" });
  if (animation) {
    flashes.set(scroller, animation);
    animation.addEventListener("finish", () => {
      if (flashes.get(scroller) === animation) flashes.delete(scroller);
    }, { once: true });
  }
}
