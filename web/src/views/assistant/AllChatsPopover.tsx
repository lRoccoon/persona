// Every Persona chat in a panel beside the sidebar (Persona chats › All Persona chats): search them, pick one and go,
// while the chat on the main screen and the sidebar stay as they are. The full page (tags, archiving, many at once) is
// the link at the panel's foot, and a ⌘ / Ctrl click on the sidebar row still opens it. Loaded on the first open.
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { useCloseOnBack } from "../../lib/back-close";
import { autoOrigin } from "../../lib/conversation-origins";
import { conversationTitle, groupByDay } from "../../lib/conversations";
import { activityOf, shortTime } from "../../lib/format";
import { executionMachineId, isSwitchedMachine, machineWithHub } from "../../lib/mesh";
import { href, navigate, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { cx, useExit } from "../../ui/atoms";
import { OriginMark } from "../../ui/ChannelMark";
import { Icon } from "../../ui/icons";
import { useEscapeClose } from "../../ui/overlay";
import { StatusMark } from "../../ui/StatusMark";

const WIDTH = 340;
const GAP = 6;
/** It grows out from beside the row it opens from, as a menu grows from its button (pop-in, styles.css), on a curve
 *  that does not overshoot; it goes back the same way, a little quicker. */
const ENTER = "pop-in 180ms var(--ease-out-strong) both";
const OUT_MS = 140;
const OUT: Keyframe[] = [{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateY(-2px) scale(0.96)" }];

export function AllChatsPopover({ open, onClose, anchor, chats, activeKey, routeOf }: {
  open: boolean;
  onClose: () => void;
  /** The sidebar row it opens from: the panel sits right of the sidebar, level with it. */
  anchor: HTMLElement | null;
  chats: Session[];
  /** The sidebar's open row (`j:<session id>` for a chat), drawn lit. */
  activeKey: string;
  routeOf: (s: Session) => Route;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const machines = useStore((st) => st.machines);
  const assistantMachine = useStore((st) => st.assistant?.machine_id);
  const [query, setQuery] = useState("");
  const [at, setAt] = useState(0);
  const [place, setPlace] = useState<{ left: number; top: number; maxHeight: number; origin: string } | null>(null);
  useCloseOnBack(open, onClose);
  // closed, it stays on screen while it goes back toward its row (useExit), then leaves the page
  const { mounted, leaving } = useExit(open, OUT_MS, () => [panel.current?.animate(OUT, { duration: OUT_MS, easing: "cubic-bezier(0.4, 0, 1, 1)", fill: "forwards" })]);
  // Escape through the shared stack, so the topmost overlay closes first; the row that opened it gets the focus back
  const opener = useRef<HTMLElement | null>(null);
  if (anchor) opener.current = anchor;
  useEscapeClose(open, () => {
    onClose();
    opener.current?.focus({ preventScroll: true });
  });

  // what the words match (the title or the latest message), newest first, by day as All chats lists them
  const groups = useMemo(() => {
    const q = query.trim().toLowerCase();
    const shown = q ? chats.filter((s) => `${conversationTitle(s)}\n${s.last_text ?? ""}`.toLowerCase().includes(q)) : chats;
    return groupByDay(shown, new Date());
  }, [chats, query]);
  const flat = useMemo(() => groups.flatMap((g) => g.items), [groups]);

  useLayoutEffect(() => {
    if (!open || !anchor) return;
    const side = anchor.closest("[data-sidebar-root]")?.getBoundingClientRect() ?? anchor.getBoundingClientRect();
    const row = anchor.getBoundingClientRect();
    const tall = Math.min(560, innerHeight - 16);
    const top = Math.max(8, Math.min(row.top - 48, innerHeight - tall - 8));
    // its left edge, level with the row's middle: where it grows from and goes back to
    const origin = `0 ${Math.round(row.top + row.height / 2 - top)}px`;
    setPlace({ left: Math.min(side.right + GAP, innerWidth - WIDTH - 8), top, maxHeight: innerHeight - top - 8, origin });
    setQuery("");
    setAt(0);
  }, [open, anchor]);
  // the search field takes the keys once the panel is there: on its first open it is drawn only after `place` is set
  useLayoutEffect(() => {
    if (open && place) input.current?.focus({ preventScroll: true });
  }, [open, place]);

  useEffect(() => {
    if (!open) return;
    const away = (e: PointerEvent) => {
      const el = e.target as Node;
      if (!panel.current?.contains(el) && !anchor?.contains(el)) onClose();
    };
    document.addEventListener("pointerdown", away, true);
    return () => document.removeEventListener("pointerdown", away, true);
  }, [open, anchor, onClose]);

  if (!mounted || !place) return null;
  const go = (s: Session) => {
    navigate(routeOf(s));
    onClose();
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setAt((i) => Math.max(0, Math.min(flat.length - 1, i + (e.key === "ArrowDown" ? 1 : -1))));
    } else if (e.key === "Enter" && flat[at] && !e.nativeEvent.isComposing) {
      e.preventDefault();
      go(flat[at]);
    }
  };
  let index = -1;
  return createPortal(
    <div
      ref={panel}
      role="dialog"
      aria-label={t("sidebar.all_chats")}
      onKeyDown={onKey}
      data-all-chats
      className="fixed z-50 flex flex-col rounded-card bg-surface shadow-overlay"
      inert={leaving || undefined}
      style={{
        left: place.left, top: place.top, width: WIDTH, maxHeight: place.maxHeight, transformOrigin: place.origin,
        // the enter plays once per open (reduced motion: the global 1 ms rule); leaving, the exit holds its last frame
        animation: leaving ? undefined : ENTER,
      }}
    >
      {/* the field's 6 px corner: the card's 14 px less the 8 px padding (concentric) */}
      <div className="p-2 pb-1">
        <label className="flex h-8 items-center gap-2 rounded-chip bg-field px-2.5 text-ink-3">
          <Icon name="search" size={13} stroke={2} />
          <input
            ref={input}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setAt(0);
            }}
            aria-label={t("assistant-history.search_label")}
            placeholder={t("assistant-history.search_placeholder")}
            className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
        </label>
      </div>
      <div role="listbox" aria-label={t("sidebar.all_chats")} className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-1.5 pb-1.5">
        {groups.map((g) => (
          <div key={g.title} role="group" aria-label={g.title}>
            <div className="px-2 pt-2 pb-1 text-label font-semibold text-ink-3">{g.title}</div>
            {g.items.map((s) => {
              index++;
              const i = index;
              const current = activeKey === `j:${s.session_id}`;
              // the same marks the sidebar row beside it carries (#25035): its state, and what opened it. The row stays
              // one line, so a scheduled task's clock mark and the time say what the phone's second line says.
              const st = activityOf(s);
              const origin = autoOrigin(s);
              return (
                <a
                  key={s.session_id}
                  role="option"
                  aria-selected={i === at}
                  aria-current={current ? "page" : undefined}
                  href={href(routeOf(s))}
                  onClick={(e) => {
                    if (e.metaKey || e.ctrlKey || e.shiftKey) return;
                    e.preventDefault();
                    go(s);
                  }}
                  onMouseMove={() => setAt(i)}
                  className={cx("flex h-8 items-center gap-2 rounded-[7px] px-2 text-meta", current ? "bg-hover-2 font-medium text-ink" : i === at ? "bg-hover text-ink" : "text-ink")}
                >
                  {/* the state in the sidebar row's place, read down the left edge: working, unread or needing you draws
                      its mark, everything else the grey dot, so every title starts in the same column */}
                  <span className="flex size-3.5 shrink-0 items-center justify-center">
                    <StatusMark state={st === "working" || st === "unread" || st === "needs_you" ? st : "idle"} />
                  </span>
                  <span className={cx("min-w-0 flex-1 truncate", st === "needs_you" || st === "unread" ? "font-medium" : undefined)}>{conversationTitle(s)}</span>
                  {origin && <OriginMark origin={origin} size={16} session={s} />}
                  {isSwitchedMachine(s, assistantMachine) && (
                    <span
                      data-execution-machine={s.execution_machine_id}
                      title={t("chat-chatview.running_on_computer", { computer: machineWithHub(executionMachineId(s), machines) })}
                      className="max-w-24 shrink-0 truncate rounded-full bg-field px-1.5 py-0.5 text-label text-ink-3"
                    >
                      {machineWithHub(executionMachineId(s), machines)}
                    </span>
                  )}
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{shortTime(s.updated_at)}</span>
                </a>
              );
            })}
          </div>
        ))}
        {flat.length === 0 && <p className="px-2 py-6 text-center text-meta text-ink-3">{t("sidebar.no_match")}</p>}
      </div>
      <a
        href={href({ name: "history" })}
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey) return;
          e.preventDefault();
          navigate({ name: "history" });
          onClose();
        }}
        className="flex h-10 shrink-0 items-center gap-2 border-t border-line px-3.5 text-meta text-ink-2 hover:text-ink"
      >
        <Icon name="list" size={13} stroke={2} />
        <span className="min-w-0 flex-1 truncate">{t("sidebar.all_chats")}</span>
        <Icon name="chevronRight" size={12} stroke={2.2} />
      </a>
    </div>,
    document.body,
  );
}
