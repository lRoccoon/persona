// Shared online-meeting artifacts on a recording's Knowledge detail (magic-share documents and in-meeting chat
// images, files, and links), reusing the meeting photos pattern: Core read endpoints
// `GET /api/v1/recordings/{id}/artifacts` and `GET …/artifacts/{n}` (for downloaded chat images), live refresh on
// `meeting_live` `artifacts` revisions, safe external links, collapsible text excerpts, and `ImageViewer` lightbox.
import { useCallback, useEffect, useId, useMemo, useRef, useState, type CSSProperties } from "react";
import { t } from "../../i18n";
import { api, apiBlob, enc } from "../../lib/api";
import { safeWebURL } from "../../lib/format";
import { type KBDetail, type MinutesReference, type RecordingArtifact } from "../../lib/kb";
import { messageManager } from "../../lib/manager-choice";
import { onHubEvent, useStore } from "../../lib/store";
import { Collapse, cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { ImageViewer } from "../../views/chat/ImageViewer";
import { Card, SectionTitle, TonePill } from "../../views/knowledge/KBParts";
import { MEETING_PHOTOS_FEATURE } from "./meeting-thread";
import { countsAsMeeting, recordingArtifacts, recordingClock, type RecordingView } from "./recording-view";

type Auth = { token: string; tokenOwner: string; headers: Record<string, string> };

const PARALLEL = 3;

export interface ArtifactImages {
  url: (n: number) => string | false | undefined;
  want: (n: number) => void;
}

export interface MeetingArtifacts {
  list?: RecordingArtifact[];
  images: ArtifactImages;
}

/** Element anchor that inline artifact citations jump to. */
export function artifactAnchor(n: number): string {
  return `recording-artifact-${n}`;
}

/** Reads images of artifacts that have `has_image: true`, bounded to PARALLEL concurrent downloads. */
export function useArtifactImages(recording: string, list: RecordingArtifact[] | undefined, auth: Auth, current: () => boolean): ArtifactImages {
  const [got, setGot] = useState<{ of: string; urls: Record<number, string | false> }>({ of: recording, urls: {} });
  const book = useRef<{ of: string; urls: Map<number, string>; started: Set<number>; failed: Set<number>; queue: number[]; running: number; ac: AbortController } | null>(null);
  const request = useRef(auth);
  request.current = auth;

  const fresh = useCallback((of: string) => ({ of, urls: new Map<number, string>(), started: new Set<number>(), failed: new Set<number>(), queue: [] as number[], running: 0, ac: new AbortController() }), []);
  const drop = useCallback(() => {
    const b = book.current;
    if (!b) return;
    b.ac.abort();
    b.urls.forEach((url) => URL.revokeObjectURL(url));
    book.current = null;
  }, []);
  useEffect(() => drop, [recording, drop]);

  const pump = useCallback((b: NonNullable<typeof book.current>) => {
    while (b.running < PARALLEL && b.queue.length) {
      const n = b.queue.shift()!;
      b.running++;
      apiBlob(`/recordings/${enc(b.of)}/artifacts/${n}`, { ...request.current, signal: b.ac.signal })
        .then((blob) => {
          if (book.current !== b || !b.started.has(n) || b.urls.has(n) || !current()) return;
          const url = URL.createObjectURL(blob);
          b.urls.set(n, url);
          setGot((prev) => ({ of: b.of, urls: { ...(prev.of === b.of ? prev.urls : {}), [n]: url } }));
        })
        .catch(() => {
          if (book.current !== b || b.ac.signal.aborted || !b.started.has(n) || !current()) return;
          b.failed.add(n);
          setGot((prev) => ({ of: b.of, urls: { ...(prev.of === b.of ? prev.urls : {}), [n]: false } }));
        })
        .finally(() => {
          b.running--;
          if (book.current === b) pump(b);
        });
    }
  }, [current]);

  const want = useCallback((n: number) => {
    if (book.current?.of !== recording) {
      drop();
      book.current = fresh(recording);
    }
    const b = book.current!;
    if (b.started.has(n)) return;
    b.started.add(n);
    b.queue.push(n);
    pump(b);
  }, [recording, fresh, drop, pump]);

  useEffect(() => {
    const b = book.current;
    if (!b || !list) return;
    const withImage = new Set(list.filter((a) => a.has_image).map((a) => a.n));
    const gone: number[] = [];
    b.urls.forEach((url, n) => {
      if (withImage.has(n)) return;
      URL.revokeObjectURL(url);
      b.urls.delete(n);
      gone.push(n);
    });
    const retry = [...b.failed].filter((n) => withImage.has(n));
    b.failed.clear();
    for (const n of b.started) if (!withImage.has(n)) b.started.delete(n);
    b.queue = [...b.queue.filter((n) => withImage.has(n)), ...retry];
    pump(b);
    if (gone.length || retry.length) {
      setGot((prev) => {
        if (prev.of !== b.of) return prev;
        const urls = { ...prev.urls };
        for (const n of [...gone, ...retry]) delete urls[n];
        return { of: b.of, urls };
      });
    }
  }, [list, pump]);

  const urls = got.of === recording ? got.urls : undefined;
  return useMemo(() => ({ url: (n: number) => urls?.[n], want }), [urls, want]);
}

/** Loads a meeting recording's shared artifacts (`GET /api/v1/recordings/{id}/artifacts`) and refreshes when
 *  `meeting_live` announces an `artifacts` update or when the recording's minutes version changes. Older hubs
 *  without the route silently return an empty list. */
export function useRecordingArtifacts(
  detail: KBDetail | null | undefined,
  auth: Auth,
  current: () => boolean,
  manager: string,
): MeetingArtifacts {
  const id = detail?.kind === "recordings" ? detail.id : "";
  const meeting = detail?.kind === "recordings" && countsAsMeeting(detail.meta);
  const hasMediaRoute = useStore((s) => s.features.includes(MEETING_PHOTOS_FEATURE));
  const shouldLoad = !!id && meeting && (
    hasMediaRoute ||
    detail?.meta?.device === "lark" ||
    (Array.isArray(detail?.minutes?.references) && detail.minutes.references.length > 0)
  );
  const minutesVersion = detail?.minutes?.version ?? 0;
  const [state, setState] = useState<{ id: string; list?: RecordingArtifact[] }>({ id });
  const request = useRef(auth);
  request.current = auth;
  const shown = useRef(id);
  shown.current = id;

  const load = useCallback(() => {
    if (!shouldLoad || !current()) return;
    const target = id;
    api<unknown>(`/recordings/${enc(target)}/artifacts`, { ...request.current, dedupe: false })
      .then((r) => {
        if (!current() || shown.current !== target) return;
        setState({ id: target, list: recordingArtifacts(r) });
      })
      .catch(() => {
        if (!current() || shown.current !== target) return;
        setState((prev) => (prev.id === target && prev.list !== undefined ? prev : { id: target, list: [] }));
      });
  }, [id, shouldLoad, current]);

  useEffect(() => {
    if (!shouldLoad) {
      setState({ id });
      return;
    }
    load();
    const offHello = onHubEvent("hello", load);
    const offLive = onHubEvent("meeting_live", (msg) => {
      if (String(msg.recording_id ?? "").toLowerCase() !== id.toLowerCase() || messageManager(msg) !== manager) return;
      const changed = Array.isArray(msg.changed) ? msg.changed : [];
      if (changed.includes("artifacts")) load();
    });
    return () => {
      offHello();
      offLive();
    };
  }, [id, shouldLoad, minutesVersion, manager, load]);

  const list = state.id === id ? state.list : undefined;
  const images = useArtifactImages(id, list, auth, current);
  return useMemo(() => ({ list, images }), [list, images]);
}

function artifactIcon(kind: string): IconName {
  switch (kind) {
    case "image":
      return "image";
    case "file":
      return "file";
    case "link":
      return "web";
    default:
      return "read";
  }
}

function artifactSourceLabel(source: string): string {
  return source === "chat" ? t("recording.artifact_source_chat") : t("recording.artifact_source_magic_share");
}

function artifactDisplayTitle(a: Pick<RecordingArtifact, "n" | "title" | "url">): string {
  return a.title?.trim() || a.url?.trim() || t("recording.artifact_label", { n: a.n });
}

function ArtifactThumb({ artifact, images, className, style }: { artifact: RecordingArtifact; images: ArtifactImages; className?: string; style?: CSSProperties }) {
  const { want } = images;
  useEffect(() => {
    if (artifact.has_image) want(artifact.n);
  }, [want, artifact.n, artifact.has_image]);
  const url = images.url(artifact.n);
  return (
    <span data-artifact-thumb={url ? "ready" : url === false ? "failed" : "loading"} style={style} className={cx("relative block shrink-0 overflow-hidden bg-field shadow-hairline", className)}>
      {url ? (
        <img src={url} alt="" decoding="async" className="size-full object-cover" />
      ) : url === false ? (
        <span className="flex size-full items-center justify-center text-ink-3"><Icon name="image" size={16} /></span>
      ) : null}
    </span>
  );
}

/** **Shared material**: documents, images, files, and links shared during the meeting, oldest first. */
export function RecordingArtifacts({ rec, artifacts, highlighted }: { rec: RecordingView; artifacts: MeetingArtifacts; highlighted: string }) {
  const heading = useId();
  const [open, setOpen] = useState<RecordingArtifact | null>(null);
  const list = artifacts.list ?? [];
  if (!list.length) return null;
  const openUrl = open ? artifacts.images.url(open.n) : undefined;
  return (
    <section aria-labelledby={heading} data-recording-artifacts>
      <SectionTitle title={<span id={heading}>{t("recording.artifacts_title")}</span>} count={list.length} />
      {rec.trimmedAt && <p className="mb-2 px-1 text-label leading-relaxed text-ink-3">{t("recording.artifacts_trimmed")}</p>}
      <Card>
        <ol className="divide-y divide-line">
          {list.map((a) => (
            <ArtifactRow
              key={a.n}
              artifact={a}
              rec={rec}
              images={artifacts.images}
              highlighted={highlighted === artifactAnchor(a.n)}
              onOpenImage={() => setOpen(a)}
            />
          ))}
        </ol>
      </Card>
      {open && openUrl && (
        <ImageViewer
          images={[{
            id: open.id,
            src: openUrl,
            mime: open.mime || "image/png",
            label: artifactDisplayTitle(open),
            name: `artifact-${open.n}.${open.mime === "image/png" ? "png" : "jpg"}`,
          }]}
          start={0}
          onClose={() => setOpen(null)}
        />
      )}
    </section>
  );
}

function ArtifactRow({ artifact: a, rec, images, highlighted, onOpenImage }: {
  artifact: RecordingArtifact;
  rec: RecordingView;
  images: ArtifactImages;
  highlighted: boolean;
  onOpenImage: () => void;
}) {
  const title = artifactDisplayTitle(a);
  const safeUrl = safeWebURL(a.url);
  const clock = recordingClock(rec.startedAt, a.at);
  const loaded = a.has_image && !!images.url(a.n);

  return (
    <li
      id={artifactAnchor(a.n)}
      tabIndex={-1}
      data-artifact={a.n}
      data-artifact-kind={a.kind}
      className={cx("flex items-start gap-3 px-4 py-3 outline-none transition-colors", highlighted && "bg-accent-tint")}
    >
      {a.has_image ? (
        <button
          type="button"
          disabled={!loaded}
          onClick={onOpenImage}
          aria-label={t("recording.artifact_open_image", { n: a.n })}
          className="shrink-0 rounded-control enabled:cursor-zoom-in"
        >
          <ArtifactThumb artifact={a} images={images} className="size-16 rounded-control" />
        </button>
      ) : (
        <span aria-hidden className="flex size-10 shrink-0 items-center justify-center rounded-control bg-field text-ink-2 shadow-hairline">
          <Icon name={artifactIcon(a.kind)} size={16} />
        </span>
      )}
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {safeUrl ? (
            <a
              href={safeUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex min-w-0 items-center gap-1 break-words text-meta font-medium text-accent-ink hover:underline"
            >
              <span className="min-w-0 break-words">{title}</span>
              <Icon name="arrowUpRight" size={12} className="shrink-0" />
            </a>
          ) : (
            <span className="break-words text-meta font-medium text-ink">{title}</span>
          )}
          <span className="text-submeta text-ink-3 tabular-nums">{clock}</span>
          {a.sharer && <span className="text-submeta text-ink-3">{a.sharer}</span>}
          <span className="text-submeta text-ink-3">{artifactSourceLabel(a.source)}</span>
          {a.cited && <TonePill tone="accent">{t("recording.photo_cited")}</TonePill>}
        </div>
        {a.caption && <p className="mt-1 text-meta leading-relaxed break-words text-ink select-text">{a.caption}</p>}
        {a.note && (
          <p className="mt-1 flex gap-1.5 text-label leading-relaxed text-ink-2">
            <Icon name="spark" size={12} className="mt-[3px] shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 break-words select-text">{a.note}</span>
          </p>
        )}
        {!a.content && !a.has_image && a.unreadable_reason && (
          <p data-artifact-unreadable className="mt-1 text-label leading-relaxed break-words text-ink-3">
            {t("recording.artifact_unreadable", { reason: a.unreadable_reason })}
          </p>
        )}
        {a.content && <ArtifactExcerpt text={a.content} />}
      </div>
    </li>
  );
}

function ArtifactExcerpt({ text }: { text: string }) {
  const [open, setOpen] = useState(false);
  const body = useId();
  return (
    <div className="mt-1">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={body}
        onClick={() => setOpen((x) => !x)}
        className="touch-hit flex min-w-0 items-center gap-1.5 rounded-control py-0.5 text-left text-label text-ink-3 hover:text-ink"
      >
        <Icon name="read" size={12} className="shrink-0" />
        <span className="min-w-0 truncate">{t("recording.artifact_content")}</span>
        <Icon name="chevron" size={12} stroke={2.2} className={cx("shrink-0 transition-transform duration-200", open && "rotate-180")} />
      </button>
      <Collapse open={open} lazy>
        <pre id={body} className="mt-1 max-h-60 overflow-auto rounded-control bg-field px-3 py-2 font-sans text-label leading-relaxed break-words whitespace-pre-wrap text-ink-2 select-text">{text}</pre>
      </Collapse>
    </div>
  );
}

/** Inline citation badge placed next to a conclusion, bullet, decision, action, or open item that cites artifact `n`. */
export function ArtifactCite({ n, artifacts, references, onJump }: {
  n: number;
  artifacts?: MeetingArtifacts;
  references?: readonly MinutesReference[];
  onJump: (id: string) => void;
}) {
  const found = artifacts?.list?.find((a) => a.n === n);
  const ref = references?.find((r) => r.n === n);
  const label = found?.title?.trim() || ref?.title?.trim() || t("recording.artifact_label", { n });
  const kind = found?.kind || ref?.kind || "doc";
  const hasAnchor = !!found;
  const safeUrl = !hasAnchor ? safeWebURL(ref?.url) : "";
  if (hasAnchor) {
    return (
      <button
        type="button"
        data-minutes-artifact={n}
        aria-controls={artifactAnchor(n)}
        aria-label={t("recording.minutes_artifact_jump", { title: label })}
        onClick={() => onJump(artifactAnchor(n))}
        className="inline-flex max-w-[14rem] shrink-0 items-center gap-1 truncate rounded-control bg-field px-1.5 py-0.5 text-submeta text-accent-ink hover:bg-hover"
      >
        <Icon name={artifactIcon(kind)} size={11} className="shrink-0" />
        <span className="truncate">{label}</span>
      </button>
    );
  }
  if (safeUrl) {
    return (
      <a
        href={safeUrl}
        target="_blank"
        rel="noopener noreferrer"
        data-minutes-artifact={n}
        className="inline-flex max-w-[14rem] shrink-0 items-center gap-1 truncate rounded-control bg-field px-1.5 py-0.5 text-submeta text-accent-ink hover:underline"
      >
        <Icon name={artifactIcon(kind)} size={11} className="shrink-0" />
        <span className="truncate">{label}</span>
        <Icon name="arrowUpRight" size={10} className="shrink-0" />
      </a>
    );
  }
  return (
    <span data-minutes-artifact={n} className="inline-flex max-w-[14rem] shrink-0 items-center gap-1 truncate rounded-control bg-field px-1.5 py-0.5 text-submeta text-ink-3">
      <Icon name={artifactIcon(kind)} size={11} className="shrink-0" />
      <span className="truncate">{label}</span>
    </span>
  );
}

/** **Referenced material** list shown at the end of meeting minutes (both summary card and legacy layout). */
export function MinutesReferencesSection({ references, artifacts, onJump }: {
  references: readonly MinutesReference[];
  artifacts?: MeetingArtifacts;
  onJump?: (id: string) => void;
}) {
  const headingId = useId();
  if (!references.length) return null;
  const listed = new Set((artifacts?.list ?? []).map((a) => a.n));
  return (
    <div aria-labelledby={headingId} data-minutes-references className="px-4 py-3.5">
      <h4 id={headingId} className="mb-2 text-meta font-semibold text-ink">
        {t("recording.minutes_references")}
      </h4>
      <ul className="space-y-1.5">
        {references.map((ref) => {
          const title = ref.title?.trim() || ref.url?.trim() || t("recording.artifact_label", { n: ref.n });
          const safeUrl = safeWebURL(ref.url);
          const canJump = !!onJump && listed.has(ref.n);
          return (
            <li key={ref.n} data-minutes-reference={ref.n} className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-meta leading-relaxed">
              <span className="shrink-0 font-mono text-submeta text-ink-3">[M{ref.n}]</span>
              {safeUrl ? (
                <a
                  href={safeUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex min-w-0 items-center gap-1 break-words text-accent-ink hover:underline"
                >
                  <span className="min-w-0 break-words">{title}</span>
                  <Icon name="arrowUpRight" size={12} className="shrink-0" />
                </a>
              ) : canJump ? (
                <button
                  type="button"
                  onClick={() => onJump(artifactAnchor(ref.n))}
                  className="min-w-0 break-words text-left text-accent-ink hover:underline"
                >
                  {title}
                </button>
              ) : (
                <span className="min-w-0 break-words text-ink">{title}</span>
              )}
              {ref.sharer && <span className="text-label text-ink-3">{ref.sharer}</span>}
              {ref.unreadable_reason && (
                <span className="text-label text-ink-3">
                  — {t("recording.artifact_unreadable", { reason: ref.unreadable_reason })}
                </span>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
