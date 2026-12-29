// The way back to the Inbox item a full-page conversation belongs to. It shares the hand-off strip's appearance.
// Dismissing it hides the strip for that conversation and item in this browser; opening the conversation from the
// item itself offers it again, and a changed item shows it anew.
import { useState } from "react";
import { t } from "../../i18n";
import { itemRoute, sameItem } from "../../lib/inbox";
import { inboxReturnTo } from "../../lib/inbox-nav";
import { useInboxOrigin, type InboxOrigin } from "../../lib/inbox-origin";
import { navigate } from "../../lib/router";
import type { Session } from "../../lib/types";
import { BackStrip } from "./HandoffBack";

const DISMISSED_KEY = "persona.inboxBack.dismissed";

/** The Inbox item whose way back this conversation hid in this browser, if any. */
function dismissedItem(key: string): string | undefined {
  try {
    const all = JSON.parse(localStorage.getItem(DISMISSED_KEY) ?? "{}") as Record<string, unknown>;
    return typeof all[key] === "string" ? all[key] : undefined;
  } catch {
    return undefined;
  }
}

function rememberDismissed(key: string, itemId: string) {
  try {
    let all: Record<string, string> = {};
    try {
      const stored = JSON.parse(localStorage.getItem(DISMISSED_KEY) ?? "{}") as unknown;
      if (stored && typeof stored === "object") all = stored as Record<string, string>;
    } catch {
      /* start over */
    }
    delete all[key];
    all[key] = itemId;
    const keys = Object.keys(all);
    if (keys.length > 300) for (const k of keys.slice(0, keys.length - 200)) delete all[k];
    localStorage.setItem(DISMISSED_KEY, JSON.stringify(all));
  } catch {
    // Blocked or full storage keeps the dismissal for this page only.
  }
}

export function inboxBackLabel(item: Pick<InboxOrigin, "title">): string {
  const title = item.title?.trim();
  return title ? t("chat-backstrip.inbox_back_title", { title }) : t("chat-backstrip.inbox_back_generic");
}

export function InboxBack({ mid, sid, session }: { mid: string; sid: string; session: Session | undefined }) {
  const item = useInboxOrigin(mid, sid, session);
  const key = `${mid}/${sid}`;
  // The item each conversation dismissed during this mounted visit, so switching mid/sid never shares a dismissal.
  const [dismissedHere, setDismissedHere] = useState<Record<string, string>>({});
  const from = inboxReturnTo(history.state);
  const fromItem = Boolean(item && from && sameItem(from, item));
  if (!item) return null;
  // ✕ hides the strip for this visit of this conversation and item, even when the visit started from the item
  // itself. A direct reopen keeps the browser's dismissal; a fresh opening from the item or another item shows it.
  if (dismissedHere[key] === item.id) return null;
  if (!fromItem && dismissedItem(key) === item.id) return null;
  const back = () => {
    const from = inboxReturnTo(history.state);
    if (from && sameItem(from, item)) return history.back();
    navigate(itemRoute(item));
  };
  const dismiss = () => {
    setDismissedHere((all) => ({ ...all, [key]: item.id }));
    rememberDismissed(key, item.id);
  };
  return <BackStrip inbox label={inboxBackLabel(item)} dismissLabel={t("chat-backstrip.handoff_dismiss")} onBack={back} onDismiss={dismiss} />;
}
