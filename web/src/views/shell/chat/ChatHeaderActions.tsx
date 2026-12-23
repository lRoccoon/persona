import { cx, IconButton } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { isHeaderPlacementID, type ChatHeaderAction } from "../../chat/conversation-header-placements";

/** The page supplies its own controls inside a named slot. The header admits only these suppliers. */
export function ChatHeaderContribution({ children }: {
  source: "space-actions" | "module-actions";
  children: React.ReactNode;
}) {
  return children;
}

export type HeaderContribution = React.ReactElement<React.ComponentProps<typeof ChatHeaderContribution>, typeof ChatHeaderContribution>;

function ChatHeaderActionItem({ action }: { action: ChatHeaderAction }) {
  if (!isHeaderPlacementID(action.key)) return null;
  const labeled = action.variant === "icon-label";
  const overview = action.overviewTrigger && !labeled;
  const tip = action.tooltip?.text ?? action.attentionDot?.title ?? action.title ?? action.label;

  // Right alignment can push a long hint past the left edge on compact headers.
  function onIntent(event: React.SyntheticEvent<HTMLSpanElement>) {
    const item = event.currentTarget;
    item.style.setProperty("--header-right", item.getBoundingClientRect().right + "px");
    action.onIntent?.();
  }

  const wrapped = Boolean(action.tooltip || action.attentionDot);
  function withTooltip(button: React.ReactElement) {
    return (
      <span
        className="relative flex shrink-0"
        data-ui-placement={wrapped && !overview ? action.key : undefined}
        data-ui-variant={wrapped && labeled ? "icon-label" : undefined}
        onPointerEnter={onIntent}
        onFocus={onIntent}
      >
        {button}
        {!overview && action.attentionDot && (
          <span
            aria-hidden
            data-terminal-waits={action.attentionDot.terminalWaits || undefined}
            className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-status-needs"
          />
        )}
        <span
          aria-hidden
          data-testid={action.tooltip?.testId}
          className={cx(
            "pointer-events-none invisible absolute top-full right-0 z-30 mt-1 w-max max-w-60 wrap-anywhere rounded-control border border-tooltip-border bg-tooltip-bg px-2.5 py-1.5 text-xs leading-snug whitespace-normal text-tooltip-fg shadow-overlay",
            "translate-x-[max(0%,100%_-_var(--header-right,100%))]",
            "transition-[visibility] duration-0 peer-hover/header:visible peer-hover/header:delay-300 peer-focus-visible/header:visible peer-focus-visible/header:transition-none",
            labeled && "@min-[680px]:hidden",
          )}
        >
          {tip}
        </span>
      </span>
    );
  }

  if (action.overviewTrigger && !labeled) {
    return withTooltip(
      /* renders projected core/conversation.header actions */
      <button
        type="button"
        data-session-overview-trigger
        data-ui-placement={action.key}
        aria-label={action.label}
        aria-pressed={action.pressed}
        aria-description={action.ariaDescription}
        aria-controls={action.ariaControls}
        disabled={action.disabled}
        onClick={action.onSelect}
        className={cx(
          "peer/header touch-hit relative flex size-7 shrink-0 items-center justify-center rounded-control transition-colors hover:bg-hover hover:text-ink disabled:opacity-40",
          action.pressed || action.active ? "bg-hover text-ink" : "text-ink-3",
          action.className,
        )}
      >
        <Icon name={action.icon} size={15} />
        {/* the right-hand workspace's button in its place (#30419): the terminal's dot, more pressing than the count */}
        {action.attentionDot ? (
          <span aria-hidden data-terminal-waits={action.attentionDot.terminalWaits || undefined} className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-status-needs" />
        ) : action.badgeCount !== undefined && action.badgeCount > 0 && !action.pressed && (
          <span
            aria-hidden
            data-background-count
            className="pointer-events-none absolute -top-1 -right-1 flex h-4 min-w-4 items-center justify-center rounded-full bg-field px-1 text-submeta leading-none font-semibold text-ink-2 tabular-nums ring-2 ring-page"
          >
            {action.badgeCount}
          </span>
        )}
      </button>
    );
  }

  const button = labeled ? (
    /* renders projected core/conversation.header actions */
    <button
      type="button"
      data-session-overview-trigger={action.overviewTrigger || undefined}
      data-ui-placement={wrapped ? undefined : action.key}
      data-ui-variant={wrapped ? undefined : "icon-label"}
      data-testid={action.testId}
      aria-label={action.label}
      aria-pressed={action.pressed}
      aria-description={action.ariaDescription}
      aria-controls={action.ariaControls}
      disabled={action.disabled}
      onClick={action.onSelect}
      className={cx(
        "peer/header touch-hit relative inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control px-2 text-label font-medium whitespace-nowrap transition-[background-color,color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96] disabled:opacity-40",
        action.overviewTrigger && action.badgeCount && !action.pressed
          ? "@max-[680px]:px-1.5"
          : "@max-[680px]:size-7 @max-[680px]:justify-center @max-[680px]:px-0",
        action.pressed || action.active ? "bg-hover text-ink" : "text-ink-3",
        action.danger && "hover:text-red",
        action.className,
      )}
    >
      <Icon name={action.icon} size={14} className="shrink-0" />
      <span data-header-action-label className="max-w-36 truncate @max-[680px]:hidden">{action.label}</span>
      {action.overviewTrigger && action.badgeCount !== undefined && action.badgeCount > 0 && !action.pressed && (
        <span
          aria-hidden
          data-background-count
          className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-field px-1 text-submeta leading-none font-semibold text-ink-2 tabular-nums"
        >
          {action.badgeCount}
        </span>
      )}
    </button>
  ) : (
    /* renders projected core/conversation.header actions */
    <IconButton
      buttonRef={action.buttonRef}
      aria-haspopup={action.children ? "menu" : undefined}
      icon={action.icon}
      label={action.label}
      title={null}
      pressed={action.pressed}
      active={action.active}
      disabled={action.disabled}
      testId={action.testId}
      className={cx("peer/header", action.className, action.danger && "hover:text-red")}
      onClick={action.onSelect}
    />
  );

  return withTooltip(button);
}

/** The managed toolbar slot for core/conversation.header. Its host supplies resolved actions and handles selection. */
export function ChatHeaderActions({
  action,
  actions,
}: {
  action?: ChatHeaderAction;
  actions?: readonly ChatHeaderAction[];
}) {
  const list = actions ?? (action ? [action] : []);
  if (list.length === 0) return null;
  return (
    <>
      {list.map((item) => (
        <ChatHeaderActionItem key={item.key} action={item} />
      ))}
    </>
  );
}
