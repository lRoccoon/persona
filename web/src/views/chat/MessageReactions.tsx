import { useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { useReactions } from "../../lib/message-reactions";
import type { StarOrigin } from "../../lib/starred-rows";
import { countUse } from "../../lib/ui-placement-activation";
import { cx, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { placeBeside } from "../../ui/place-beside";
import { useHoverPopover } from "../../ui/useHoverPopover";
import type { ResolvedMessageFooterPlacements } from "./message-footer-placements";
import { MESSAGE_REACT, projectMessageReactions } from "./message-reaction-placements";
import { useChatActions } from "./chat-actions";

const root = "../../../../spec/message-reactions/";
const assets = import.meta.glob<string>("../../../../spec/message-reactions/*.svg", { eager: true, query: "?url", import: "default" });
const [catalog] = Object.values(import.meta.glob<{ quick: string[]; more: string[] }>(
  "../../../../spec/message-reactions/catalog.json", { eager: true, import: "default" },
));
const allKeys = [...catalog.quick, ...catalog.more];
const icon = (key: string) => assets[root + key + ".svg"];
const name = (key: string) => t(`chat-messageactions.reaction_${key}`);

export function MessageReactionForm({ source, menuClose, footer, placementId }: {
  placementId: typeof MESSAGE_REACT;
  source: StarOrigin;
  menuClose?: () => void;
  footer: Pick<ResolvedMessageFooterPlacements, "visibility">;
}) {
  const reactions = projectMessageReactions(footer);
  const label = name("react");
  const chat = useChatActions();
  const { view: { canWrite, pending, owner, assistant }, choose } =
    useReactions(source.mid, source.sid, chat?.history, chat?.sourceManager, source.item, source.fingerprint ?? "");
  const writable = canWrite && chat?.canCompose !== false;
  const select = (key: string) => {
    countUse(placementId, !!menuClose);
    void choose(key, () => toast(name("failed"), "error"));
  };
  const pop = useHoverPopover();
  const { anchorRef, popRef, open, byKeyboard, close } = pop;
  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    const panel = popRef.current;
    if (!open || !anchor || !panel) return;
    const position = () => {
      const rect = anchor.getBoundingClientRect();
      const message = anchor.closest("[data-reaction-message]")?.getBoundingClientRect();
      // On short messages near the top, leave the whole bubble readable below the trigger.
      const anchorBox = message && window.innerHeight - message.bottom > panel.scrollHeight
        ? new DOMRect(rect.left, rect.top, rect.width, Math.max(rect.height, message.bottom - rect.top))
        : rect;
      const { left, top, bottom, maxHeight } = placeBeside(anchorBox, panel.offsetWidth, { prefer: "above", minRoom: panel.scrollHeight });
      Object.assign(panel.style, {
        left: left + "px", maxHeight: maxHeight + "px",
        top: top === undefined ? "" : top + "px", bottom: bottom === undefined ? "" : bottom + "px",
      });
    };
    const scroll = (event: Event) => { if (!(event.target instanceof Node && panel.contains(event.target))) close(); };
    position();
    const resize = typeof ResizeObserver === "function" ? new ResizeObserver(position) : undefined;
    if (panel.firstElementChild) resize?.observe(panel.firstElementChild);
    if (byKeyboard) panel.querySelector("button")?.focus({ preventScroll: true });
    window.addEventListener("resize", position);
    window.addEventListener("scroll", scroll, true);
    return () => {
      resize?.disconnect();
      window.removeEventListener("resize", position);
      window.removeEventListener("scroll", scroll, true);
    };
  }, [open, anchorRef, popRef, byKeyboard, close]);

  const formRef = useRef<HTMLFormElement>(null);
  const [expanded, setExpanded] = useState(false);
  const focusAfterExpand = useRef(false);
  if (!menuClose && !open && expanded) setExpanded(false);
  const button = "flex min-w-0 items-center justify-center rounded-full outline-offset-1 hover:bg-hover motion-safe:transition-transform motion-safe:hover:scale-110 motion-safe:active:scale-95";
  function expand() {
    focusAfterExpand.current = true;
    setExpanded(true);
  }
  useLayoutEffect(() => {
    if (!expanded || !focusAfterExpand.current) return;
    focusAfterExpand.current = false;
    const form = formRef.current;
    if (!form) return;
    const firstMore = catalog.more[0];
    const target =
      Array.from(form.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.value === firstMore) ??
      form.querySelector<HTMLButtonElement>("button");
    target?.focus({ preventScroll: true });
  }, [expanded]);
  const picker = (finish: () => void) => (
    <form ref={formRef} aria-label={label} onSubmit={event => {
      event.preventDefault();
      event.stopPropagation();
      const submitter = (event.nativeEvent as SubmitEvent).submitter;
      if (submitter instanceof HTMLButtonElement && submitter.value) {
        select(submitter.value);
        finish();
      }
    }}
      onKeyDown={event => { if (event.key === "Enter" || event.key === " ") event.stopPropagation(); }}
      className={cx("grid gap-0.5", expanded ? "grid-cols-5" : "grid-cols-8")}>
      {(expanded ? allKeys : catalog.quick).map(key => (
        reactions.visible && <button key={key} type="submit" value={key} data-ui-placement={MESSAGE_REACT} title={name(key)} aria-pressed={key === owner}
          className={cx(button, expanded ? "h-11" : "h-9", key === owner && "bg-accent/15 ring-1 ring-inset ring-accent")}>
          <img draggable={false} src={icon(key)} className={expanded ? "size-8" : "size-6"} alt={name(key)} />
        </button>
      ))}
      {!expanded && (
        <button type="button" aria-label={name("expand")} title={name("expand")} className={cx(button, "h-9 bg-inset text-ink-2")}
          onClick={expand}>
          <Icon name="chevron" size={16} />
        </button>
      )}
    </form>
  );
  if (!reactions.visible) return null;
  if (menuClose) return writable ? picker(menuClose) : null;
  const pair = owner && assistant && icon(owner) && icon(assistant);
  const badge = (key: string | undefined, who: "owner" | "assistant") => {
    if (!key || !icon(key)) return null;
    const label = name(who) + " · " + name(key);
    const style = cx("inline-flex items-center justify-center gap-1 text-submeta font-medium",
      pair ? "px-2 py-1" : "size-7 rounded-full border border-line bg-surface shadow-sm",
      pair && (who === "owner" ? "bg-accent/10 text-accent" : "bg-green/10 text-green"));
    const content = <><img src={icon(key)} draggable={false} className="size-5" alt="" />{pair && name(who)}</>;
    return reactions.visible && who === "owner" && writable
      ? <button type="button" aria-label={label} title={label} data-ui-placement={MESSAGE_REACT}
          className={cx(style, "hover:bg-hover motion-safe:active:scale-95")} onClick={() => select(key)}>{content}</button>
      : <span title={label} role="img" aria-label={label} className={style}>{content}</span>;
  };
  return (
    <>
      {(owner || assistant) && <div data-reaction-badge={pair ? "pair" : "single"} aria-busy={pending}
        className={cx(pair ? "mt-1 flex w-fit overflow-hidden rounded-full border border-line bg-surface" : "absolute -top-3 right-0 z-10 flex",
          pending && "opacity-75")}>
        {badge(owner, "owner")}{badge(assistant, "assistant")}
      </div>}
      {reactions.visible && writable && <div className={cx("absolute top-0", !pair && (owner || assistant) ? "right-8" : "right-0")}>
        <button type="button" ref={anchorRef} data-ui-placement={MESSAGE_REACT} aria-label={label}
          aria-haspopup="dialog" aria-expanded={!!open} onClick={pop.toggle} onPointerEnter={pop.enter} onPointerLeave={pop.leave}
          className={cx("absolute -top-3 right-0 z-10 flex size-7 items-center justify-center rounded-full border border-line bg-surface text-ink-2 shadow-sm hover:text-accent motion-safe:transition-opacity",
            !open && "pointer-events-none opacity-0 group-hover/msg:pointer-events-auto group-hover/msg:opacity-100 focus-visible:pointer-events-auto focus-visible:opacity-100")}>
          <Icon name="smile" size={16} />
        </button>
        {open && createPortal(
          <div ref={popRef} role="dialog" aria-label={label} onPointerEnter={pop.enter} onPointerLeave={pop.leave}
            onClickCapture={open === "hover" ? pop.toggle : undefined}
            className="fixed z-50 w-80 max-w-[95vw] overflow-y-auto rounded-card border border-line bg-surface p-1.5 text-ink shadow-overlay">
            {picker(close)}
          </div>, document.body,
        )}
      </div>}
    </>
  );
}
