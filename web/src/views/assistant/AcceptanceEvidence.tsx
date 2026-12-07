import { useState } from "react";
import { formatDate, t } from "../../i18n";
import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { fileName, isWindowsDrivePath } from "../../lib/files";
import { openPanel } from "../../lib/panel";
import type { ChecklistEntry } from "../../lib/supervision";
import { useTodoMinute } from "../../lib/todo-owner-needs";
import { normalizedPR, PR_STATUS_FRESH_MS, type Todo } from "../../lib/todos";
import { Markdown } from "../../ui/Markdown";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ReplyFiles } from "../chat/FileCards";
import type { ViewerImage } from "../chat/ImageViewer";
import { ImageViewer } from "../chat/LazyImageViewer";

export function evidenceURL(value?: string): string | undefined {
  try {
    const url = new URL(value ?? "");
    return ["http:", "https:"].includes(url.protocol) && !url.username && !url.password ? url.href : undefined;
  } catch { return undefined; }
}

function freshObservation(at?: string): boolean {
  const age = Date.now() - Date.parse(at ?? "");
  return age >= 0 && age <= PR_STATUS_FRESH_MS;
}

/** Keep claims and dated external observations side by side; never infer a merge from prose. */
export function AcceptanceEvidence({ todo, entry, preview }: { todo: Todo; entry: ChecklistEntry; preview?: "media" | "links" }) {
  useTodoMinute(); // Age labels expire even when provider reads fail and no task snapshot moves.
  const [image, setImage] = useState<ViewerImage>();
  const shortLinks = preview === "links";
  const linkClass = shortLinks ? "text-accent-ink underline" : "text-accent underline";
  const artifacts = entry.artifacts ?? [];
  const urls = new Set([
    ...(entry.evidence?.match(/https?:\/\/[^\s<>"')]+/g) ?? []),
    ...artifacts.filter((a) => a.kind === "pr").map((a) => a.url ?? ""),
  ].map(normalizedPR));
  const latest = new Map<string, NonNullable<Todo["pr_status"]>>();
  for (const p of [todo.pr_status, ...(todo.other_prs ?? [])]) {
    if (!p || !urls.has(normalizedPR(p.url))) continue;
    const key = normalizedPR(p.url);
    const prior = latest.get(key);
    if (!prior || prior.state !== "merged" && (p.state === "merged" || Date.parse(p.checked_at) > Date.parse(prior.checked_at))) latest.set(key, p);
  }
  const facts = [...latest.values()];
  const agent = todo.agents?.find((a) => !a.dismissed_at && entry.by === `agent:${a.machine_id}/${a.session_id}`);
  return (
    <div className={cx("min-w-0 gap-2 text-meta text-ink-2 select-text [overflow-wrap:anywhere]",
      shortLinks ? "grid grid-cols-2 [&>*]:rounded-control [&>*]:border [&>*]:border-line [&>*]:px-3 [&>*]:py-2"
        : preview === "media" ? "flex flex-wrap" : "flex flex-col")}>
      {entry.evidence && <Markdown text={entry.evidence} small />}
      {agent && entry.evidence && <ReplyFiles text={entry.evidence} mid={agent.machine_id} cwd={agent.cwd} onOpenFile={(file) => openPanel({ kind: "file", mid: agent.machine_id, path: file.path, readOnly: true })} />}
      {facts.map((p) => {
        if (!p) return null;
        const observed = artifacts.filter((a) => a.kind === "pr" && normalizedPR(a.url ?? "") === normalizedPR(p.url) && a.observed_state)
          .sort((a, b) => Number(b.observed_state === "merged") - Number(a.observed_state === "merged") || (Date.parse(b.observed_at ?? "") || 0) - (Date.parse(a.observed_at ?? "") || 0))[0];
        const mergedArtifact = observed?.observed_state === "merged" ? observed : undefined;
        const artifactWins = !!observed && (observed.observed_state === "merged" && p.state !== "merged" || (p.state !== "merged" || observed.observed_state === "merged") && Date.parse(observed.observed_at ?? "") > Date.parse(p.checked_at));
        const known = p.state === "merged" || !!mergedArtifact || freshObservation(artifactWins ? observed?.observed_at : p.checked_at);
        const observedAt = artifactWins ? observed!.observed_at! : p.checked_at;
        const state = !known ? "unknown" : p.state === "merged" || mergedArtifact ? "merged" : artifactWins ? observed!.observed_state! : p.state === "closed" ? "closed" : p.conflicts ? "conflicts" : "review";
        return <div key={p.url} data-testid="acceptance-pr" className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <a href={evidenceURL(p.url)} target="_blank" rel="noopener noreferrer" className={linkClass}>{p.title || p.url}</a>
          <span>{t(`criterion-review.acceptance_${state}`)}</span>
          {!shortLinks && <>
            {!known && <span className="text-submeta text-ink-3">{t("criterion-review.acceptance_observation_old")}</span>}
            <time dateTime={observedAt}>{t("criterion-review.acceptance_observed", { time: formatDate(observedAt, { dateStyle: "short", timeStyle: "short" }) })}</time>
          </>}
        </div>;
      })}
      {artifacts.map((a, i) => {
        const url = evidenceURL(a.url);
        // Files use the normal authenticated viewer and only a computer linked to this task.
        const linked = todo.agents?.find((agent) => agent.machine_id === a.machine_id && !agent.dismissed_at);
        if ((a.kind === "file" || a.kind === "image") && linked && a.path && (a.path.startsWith("/") || isWindowsDrivePath(a.path) || /^\\\\[^\\/]+[\\/][^\\/]+/.test(a.path))) {
          const path = a.path;
          const label = a.label || fileName(path) || "";
          const open = () => {
            if (preview === "media" && a.kind === "image") {
              setImage({ id: path, src: fileDownloadURL(linked.machine_id, path, undefined, { inline: true }), name: fileName(path), label });
            } else openPanel({ kind: "file", mid: linked.machine_id, path, readOnly: true });
          };
          return <button key={i} type="button" className={cx("touch-hit flex min-w-0 flex-col items-start gap-1", preview === "media" ? "max-w-full rounded-control border border-line p-2 text-left text-ink-2 hover:bg-hover" : "text-accent")} onClick={open}>
            {a.kind === "image" && <EvidenceThumbnail key={`${linked.machine_id}/${path}`} mid={linked.machine_id} path={path} label={label} compact={preview === "media"} />}
            <span>{label}</span>
          </button>;
        }
        if (a.kind === "deploy") return <div key={i} className="flex flex-col gap-1">
          {url && <a href={url} target="_blank" rel="noopener noreferrer" className={linkClass}>{a.label || url}</a>}
          {(!shortLinks || !url) && <>
            <span>{t("criterion-review.acceptance_build")}: <code>{freshObservation(a.observed_at) && a.current_build || t("criterion-review.acceptance_unknown")}</code>{a.build && <span> · {t("criterion-review.acceptance_recorded_build")}: <code>{a.build}</code></span>}</span>
            <span className="text-submeta text-ink-3">{t(`criterion-review.acceptance_deploy_${!a.head_oid ? "unpinned" : a.observed_state === "included" ? "included" : a.observed_state === "not_in" ? "removed" : "unverified"}`)}</span>
            {a.observed_at && Number.isFinite(Date.parse(a.observed_at)) && <time dateTime={a.observed_at} className="text-submeta text-ink-3">{t("criterion-review.acceptance_observed", { time: formatDate(a.observed_at, { dateStyle: "short", timeStyle: "short" }) })}</time>}
          </>}
        </div>;
        if (url && a.kind === "pr" && !facts.some((p) => p && normalizedPR(p.url) === normalizedPR(url))) return <div key={i} className="flex flex-wrap items-center gap-x-2 gap-y-1"><a href={url} target="_blank" rel="noopener noreferrer" className={linkClass}>{a.label || url}</a> · {t(`criterion-review.acceptance_${(a.observed_state === "merged" || freshObservation(a.observed_at)) && a.observed_state && ["merged", "closed", "review", "conflicts"].includes(a.observed_state) ? a.observed_state : "unknown"}`)}
          {!shortLinks && <>
            {a.observed_state !== "merged" && !freshObservation(a.observed_at) && <span className="text-submeta text-ink-3">{t("criterion-review.acceptance_observation_old")}</span>}
            {a.observed_at && Number.isFinite(Date.parse(a.observed_at)) && <time dateTime={a.observed_at} className="block text-submeta text-ink-3">{t("criterion-review.acceptance_observed", { time: formatDate(a.observed_at, { dateStyle: "short", timeStyle: "short" }) })}</time>}
          </>}
        </div>;
        if (url && a.kind !== "pr") return <a key={i} href={url} target="_blank" rel="noopener noreferrer" className={linkClass}>{a.label || url}</a>;
        return null;
      })}
      {image && <ImageViewer start={0} images={[image]} onClose={() => setImage(undefined)} />}
    </div>
  );
}

/** Keep the preview action and its single caption when a thumbnail is unavailable. */
function EvidenceThumbnail({ mid, path, label, compact = false }: { mid: string; path: string; label: string; compact?: boolean }) {
  const [failed, setFailed] = useState(false);
  return failed ? <Icon name="image" size={16} className="text-ink-3" /> : <img src={fileThumbURL(mid, path)} alt={compact ? "" : label} loading="lazy" onError={() => setFailed(true)} className={cx("max-w-full rounded-control object-contain", compact ? "h-16 sm:h-20" : "h-24")} />;
}
