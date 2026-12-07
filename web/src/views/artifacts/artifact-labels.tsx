import type { MouseEvent } from "react";
import { t } from "../../i18n";
import type { ArtifactExpiryDays, ArtifactNetworkLevel, ArtifactSourceKind, ArtifactWarning } from "../../lib/artifacts";
import { href, navigate, type Route } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function networkLabel(level: ArtifactNetworkLevel): string {
  switch (level) {
    case "offline":
      return t("artifacts.net_offline");
    case "open":
      return t("artifacts.net_open");
    default:
      return t("artifacts.net_standard");
  }
}

export function networkHint(level: ArtifactNetworkLevel): string {
  switch (level) {
    case "offline":
      return t("artifacts.net_offline_hint");
    case "open":
      return t("artifacts.net_open_hint");
    default:
      return t("artifacts.net_standard_hint");
  }
}

export function expiryChoiceLabel(days: ArtifactExpiryDays): string {
  switch (days) {
    case 1:
      return t("artifacts.expiry_1d");
    case 30:
      return t("artifacts.expiry_30d");
    case 0:
      return t("artifacts.expiry_long_term");
    default:
      return t("artifacts.expiry_7d");
  }
}

export function fallbackReasonLabel(reason: string): string {
  switch (reason) {
    case "conversation_changed":
      return t("artifacts.fallback_conversation_changed");
    case "network_widened":
    case "network_escalated":
      return t("artifacts.fallback_network_widened");
    case "downloads_enabled":
    case "downloads_escalated":
      return t("artifacts.fallback_downloads_enabled");
    case "secret_suspected":
    case "secret_warning":
      return t("artifacts.fallback_secret_suspected");
    case "auto_update_off":
      return t("artifacts.fallback_auto_update_off");
    default:
      return t("artifacts.fallback_generic");
  }
}

export function versionKindLabel(kind: string): string {
  switch (kind) {
    case "auto_update":
    case "assistant_auto":
      return t("artifacts.version_by_auto_update");
    case "agent_auto":
      return t("artifacts.version_by_agent_auto");
    case "agent_confirmed":
      return t("artifacts.version_by_agent");
    case "assistant_confirmed":
      return t("artifacts.version_by_assistant");
    case "rollback":
    case "restore":
      return t("artifacts.version_by_rollback");
    default:
      return t("artifacts.version_by_owner");
  }
}

export interface ArtifactOriginInfo {
  source_kind?: ArtifactSourceKind | string;
  source_machine_id?: string;
  source_machine_name?: string;
  source_session_id?: string;
  source_session_title?: string;
  source_todo_id?: string;
  source_todo_title?: string;
}

function handleSpaClick(route: Route) {
  return (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    navigate(route);
  };
}

export function ArtifactOriginLine({
  origin,
  variant,
  className,
}: {
  origin: ArtifactOriginInfo;
  variant: "draft" | "published";
  className?: string;
}) {
  if (origin.source_kind !== "agent_session") return null;

  const sessionLabel = origin.source_session_title?.trim() || t("artifacts.origin_agent_session_fallback");
  const machineName = origin.source_machine_name?.trim() || "";
  const sessionRoute: Route | null = origin.source_machine_id && origin.source_session_id
    ? { name: "session", mid: origin.source_machine_id, sid: origin.source_session_id }
    : null;
  const todoTitle = origin.source_todo_title?.trim() || "";
  const todoRoute: Route | null = origin.source_todo_id && todoTitle
    ? { name: "todos", id: origin.source_todo_id }
    : null;

  const SENTINEL = "\u0000";
  const key = variant === "draft"
    ? (machineName ? "artifacts.origin_drafted_agent_on" : "artifacts.origin_drafted_agent")
    : (machineName ? "artifacts.origin_published_agent_on" : "artifacts.origin_published_agent");
  const rendered = machineName
    ? t(key, { session: SENTINEL, machine: machineName })
    : t(key, { session: SENTINEL });
  const [before, after = ""] = rendered.split(SENTINEL);

  const sessionNode = sessionRoute ? (
    <a
      href={href(sessionRoute)}
      data-artifact-origin-session=""
      onClick={handleSpaClick(sessionRoute)}
      className="font-medium text-accent-ink hover:underline"
    >
      {sessionLabel}
    </a>
  ) : (
    <span className="font-medium text-ink" data-artifact-origin-session="">
      {sessionLabel}
    </span>
  );

  return (
    <p
      data-artifact-origin="agent_session"
      className={cx("flex flex-wrap items-center gap-1.5 text-xs text-ink-2", className)}
    >
      <Icon name="agent" size={13} className="shrink-0 text-ink-3" />
      <span className="min-w-0 break-words">
        {before}
        {sessionNode}
        {after}
        {todoTitle && (
          <>
            {" · "}
            {todoRoute ? (
              <a
                href={href(todoRoute)}
                data-artifact-origin-todo=""
                onClick={handleSpaClick(todoRoute)}
                className="text-ink-2 hover:text-ink hover:underline"
              >
                {t("artifacts.origin_task", { task: todoTitle })}
              </a>
            ) : (
              <span data-artifact-origin-todo="">{t("artifacts.origin_task", { task: todoTitle })}</span>
            )}
          </>
        )}
      </span>
    </p>
  );
}

export function NetworkBadge({ level }: { level: ArtifactNetworkLevel }) {
  const tone = level === "open"
    ? "bg-orange-tint text-orange"
    : level === "offline"
      ? "bg-field text-ink-2"
      : "bg-green-tint text-green";
  return (
    <span className={cx("inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-submeta font-medium", tone)}>
      {level === "open" && <Icon name="shieldAlert" size={11} />}
      {networkLabel(level)}
    </span>
  );
}

export function DraftWarningsBox({ warnings }: { warnings: readonly ArtifactWarning[] }) {
  if (!warnings.length) return null;
  return (
    <div role="alert" className="rounded-control border border-orange/40 bg-orange-tint/40 px-3 py-2 text-xs text-ink">
      <div className="mb-1 flex items-center gap-1.5 font-semibold text-orange">
        <Icon name="shieldAlert" size={14} className="shrink-0" />
        <span>{t("artifacts.warnings_heading")}</span>
      </div>
      <ul className="flex flex-col gap-1 text-ink-2">
        {warnings.slice(0, 8).map((w, i) => (
          <li key={`${w.kind}:${w.file ?? ""}:${w.line ?? i}`} className="break-words">
            {w.kind === "secret_suspected" ? (
              <>
                <span>{t("artifacts.warning_secret_line", { file: w.file ?? "index.html", line: w.line ?? 0 })}</span>
                {w.snippet && <code className="ml-1.5 rounded bg-surface px-1 py-0.5 font-mono text-submeta text-ink">{w.snippet}</code>}
              </>
            ) : (
              <span>{w.file ? `${w.file}: ` : ""}{w.message ?? w.kind}</span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
