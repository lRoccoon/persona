import { useLayoutEffect, useRef, type ReactNode } from "react";
import { t } from "../../../i18n";
import { openFromPage } from "../../../lib/handoff";
import { resolveWorkGoalActions } from "../../../lib/todo-detail-template";
import { Button, IconButton, Menu, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { MenuItem } from "../../../ui/menu-model";

/** The bar's height as one row: its `py-2.5`, the `h-7.5` controls and its 1 px border. The detail sets it as
 *  `--sticky-top`, so a long code block's head in the detail sticks under the bar instead of behind it (#25133); a bar
 *  that wraps to a second row in a narrow column still covers the head's top. */
export const TODO_DETAIL_BAR_ROW = "calc(3.125rem + 1px)";

export function TodoDetailActions({
  overviewItems,
  instead,
  canRetry,
  retrying,
  retry,
  isWorkGoalV2,
  workGoalActions,
  open,
  onOpenHandover,
  onToggleDone,
  completeLabel,
  menu,
  v2MenuItems,
  agentsInDetail,
}: {
  overviewItems: ReactNode[];
  instead?: string;
  canRetry: boolean;
  retrying: boolean;
  retry: (launcher?: string) => void;
  isWorkGoalV2: boolean;
  workGoalActions?: ReturnType<typeof resolveWorkGoalActions>;
  open: boolean;
  onOpenHandover: () => void;
  onToggleDone: (open: boolean) => void;
  completeLabel: string;
  menu: ReturnType<typeof useMenu>;
  v2MenuItems: MenuItem[];
  agentsInDetail?: boolean;
}) {
  const barRef = useRef<HTMLElement | null>(null);

  // #25169: the detail's sticky code heads read --sticky-top to stop under this bar. TODO_DETAIL_BAR_ROW is the
  // one-row value the root paints with first; in a narrow column the bar wraps to two rows and its real height is
  // larger, so measure the header and publish that height on the detail root (the common ancestor owning the
  // variable, which the sibling body's code blocks inherit). ResizeObserver follows wraps and font/width changes.
  useLayoutEffect(() => {
    const bar = barRef.current;
    const root = bar?.parentElement;
    if (!bar || !root) return;
    const sync = () => root.style.setProperty("--sticky-top", `${bar.offsetHeight}px`);
    sync();
    if (typeof ResizeObserver === "undefined") {
      window.addEventListener("resize", sync);
      return () => window.removeEventListener("resize", sync);
    }
    const observer = new ResizeObserver(sync);
    observer.observe(bar);
    return () => observer.disconnect();
  }, []);

  return (
    <header
      ref={barRef}
      data-testid="todo-detail-sticky-bar"
      className="sticky top-0 z-10 flex flex-wrap items-center justify-between gap-2 border-b border-line bg-surface/95 px-5 py-2.5 backdrop-blur-xs @min-[36rem]:px-7"
    >
      {overviewItems.length > 0 && (
        <section
          data-testid="todo-detail-ownership"
          aria-label={t("todos.detail_ownership_region")}
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2"
        >
          {overviewItems.flatMap((node, index) =>
            index === 0 ? [node] : [<span key={`sep-${index}`} className="text-ink-3" aria-hidden>·</span>, node],
          )}
        </section>
      )}
      <div data-testid="todo-detail-sticky-actions" className="ml-auto flex shrink-0 flex-wrap items-center gap-1.5">
        {instead && (
          <Button
            tone="accent"
            size="sm"
            icon="retry"
            busy={retrying}
            disabled={retrying}
            onClick={() => void retry(instead)}
            testId="todo-retry-launcher"
            className="h-7.5 px-3 text-label whitespace-nowrap"
          >
            {t("assistant-task-actions.use_launcher_instead", { launcher: instead })}
          </Button>
        )}
        {canRetry && (
          <Button
            tone={instead ? "secondary" : "accent"}
            size="sm"
            icon="retry"
            busy={retrying}
            disabled={retrying}
            onClick={() => void retry()}
            className="h-7.5 px-3 text-label whitespace-nowrap"
          >
            {t("todos.retry")}
          </Button>
        )}
        {isWorkGoalV2 ? (
          <>
            {open && workGoalActions?.primaryAction === "open_agent" && workGoalActions.activeAgent ? (
              agentsInDetail ? null : <Button
                tone={instead || canRetry ? "secondary" : "accent"}
                size="sm"
                icon="terminal"
                testId="todo-open-active-agent"
                onClick={() => openFromPage({ name: "session", mid: workGoalActions.activeAgent!.machineId, sid: workGoalActions.activeAgent!.sessionId })}
                className="h-7.5 px-3 text-label whitespace-nowrap"
              >
                {t("todos.detail_open_active_agent")}
              </Button>
            ) : open ? (
              <Button
                tone={instead || canRetry || workGoalActions?.handOverTone === "secondary" ? "secondary" : "accent"}
                size="sm"
                icon={workGoalActions?.handOverMode === "add_agent" ? "plus" : "hand"}
                testId="todo-hand-over"
                onClick={onOpenHandover}
                className="h-7.5 px-3 text-label whitespace-nowrap"
              >
                {workGoalActions?.handOverMode === "add_agent" ? t("todos.detail_add_agent") : t("todos.hand_over")}
              </Button>
            ) : (
              <Button
                tone="accent"
                size="sm"
                icon="undo"
                testId="todo-toggle-done"
                onClick={() => onToggleDone(false)}
                className="h-7.5 px-3 text-label whitespace-nowrap"
              >
                {t("todos.reopen")}
              </Button>
            )}
            {workGoalActions?.prUrl && (
              <a
                href={workGoalActions.prUrl}
                target="_blank"
                rel="noopener noreferrer"
                data-testid="todo-open-pr"
                className="inline-flex h-7.5 items-center gap-1.5 rounded-control border border-line bg-surface px-2.5 text-label font-medium whitespace-nowrap text-ink transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
              >
                <Icon name="external" size={12} stroke={2} />
                <span>{t("todos.detail_open_pr")}</span>
              </a>
            )}
            {open && (
              <Button
                tone="secondary"
                size="sm"
                icon="check"
                testId="todo-toggle-done"
                onClick={() => onToggleDone(true)}
                className="h-7.5 px-2.5 text-label whitespace-nowrap"
              >
                {completeLabel}
              </Button>
            )}
          </>
        ) : (
          <>
            <Button
              tone={instead || canRetry ? "secondary" : "accent"}
              size="sm"
              icon={open ? "check" : "undo"}
              testId="todo-toggle-done"
              onClick={() => onToggleDone(open)}
              className="h-7.5 px-3 text-label whitespace-nowrap"
            >
              {open ? completeLabel : t("todos.reopen")}
            </Button>
            {open && (
              <Button
                tone="secondary"
                size="sm"
                icon="hand"
                testId="todo-hand-over"
                onClick={onOpenHandover}
                className="h-7.5 px-2.5 text-label whitespace-nowrap"
              >
                {t("todos.hand_over")}
              </Button>
            )}
          </>
        )}
        <span data-testid="todo-detail-more-menu" className="inline-flex">
          <IconButton
            icon="more"
            label={t("todos.more_options")}
            onClick={menu.open}
            active={Boolean(menu.anchor)}
          />
        </span>
        {menu.anchor && (
          <Menu
            anchor={menu.anchor}
            onClose={menu.close}
            align="right"
            items={v2MenuItems}
          />
        )}
      </div>
    </header>
  );
}
