// Out-of-band declarative UI cards and successful notify_user content: rendered between the collapsed work and the
// final assistant answer through this lazy boundary, so first-screen bundle limits stay intact.
import { memo, useLayoutEffect, useMemo } from "react";
import { t } from "../../i18n";
import { ExtensionOwnerScope } from "../../lib/extension-owner";
import { notifyUserCards, type NotifyUserCard } from "../../lib/notify-user";
import { turnToolViews, type TurnToolView } from "../../lib/turn-tool-views";
import type { Step } from "../../lib/turns";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { INERT, ViewSections } from "../extensions/view-sections-lazy";

export function TurnToolViews({ steps, mid, sid, onContentChange }: { steps: readonly Step[]; mid: string; sid: string; onContentChange?: (present: boolean) => void }) {
  const notifications = useMemo(() => notifyUserCards(steps), [steps]);
  const views = useMemo(() => turnToolViews(steps, mid, sid), [steps, mid, sid]);
  const hasContent = notifications.length > 0 || views.length > 0;
  useLayoutEffect(() => {
    if (!onContentChange || !hasContent) return;
    onContentChange(true);
    return () => onContentChange(false);
  }, [hasContent, onContentChange]);
  return <>
    <NotificationCards notifications={notifications} />
    <ToolViews views={views} />
  </>;
}

/** The notification's own words, not a delivery claim; its tool call stays collapsed and manually inspectable. */
export const NotificationCards = memo(function NotificationCards({ notifications }: { notifications: readonly NotifyUserCard[] }) {
  if (!notifications.length) return null;
  return (
    <section aria-label={t("chat-toolviews.notification_region_label")} data-notify-user-cards={notifications.length} className="flex min-w-0 flex-col gap-2">
      {notifications.map((notification) => (
        <article key={notification.id} aria-label={t("chat-toolviews.notification_label")} data-notify-user={notification.id} className="flex min-w-0 gap-2.5 rounded-card bg-accent-tint px-3 py-2.5 shadow-hairline">
          <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-accent" />
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <div className="flex items-start gap-1.5 text-[length:var(--chat-secondary)] font-semibold text-ink" data-notify-user-title>
              <Icon name="bell" size={13} className="mt-0.5 shrink-0 text-accent" />
              <span className="min-w-0 [overflow-wrap:anywhere]">{notification.title || t("chat-toolviews.notification_label")}</span>
            </div>
            {notification.body && <div data-notify-user-body><Markdown text={notification.body} small compact lineBreaks /></div>}
          </div>
        </article>
      ))}
    </section>
  );
});

export const ToolViews = memo(function ToolViews({ views }: { views: readonly TurnToolView[] }) {
  if (!views.length) return null;
  return (
    <section aria-label={t("chat-toolviews.region_label")} data-tool-views={views.length} className="flex min-w-0 flex-col gap-2">
      {views.map((tv) => (
        <article key={tv.id} data-tool-view={tv.id} className="overflow-clip rounded-card bg-surface shadow-card">
          {/* #25169: overflow-clip keeps the rounded corner clip without becoming a scroll container, so a code
              view's sticky head inside the tool card sticks to the chat scroller instead of this article. */}
          {(tv.tool || tv.view.title) && (
            <header className="flex min-w-0 items-center gap-1.5 border-b border-line px-4 py-2">
              {tv.tool && <span className="shrink-0 truncate text-label font-medium text-ink-3">{tv.tool}</span>}
              {tv.tool && tv.view.title && <span aria-hidden className="shrink-0 text-submeta text-ink-3">·</span>}
              {tv.view.title && <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{tv.view.title}</span>}
            </header>
          )}
          <ExtensionOwnerScope owner={tv.owner}>
            <ViewSections view={tv.view} compact {...INERT} />
          </ExtensionOwnerScope>
        </article>
      ))}
    </section>
  );
});
