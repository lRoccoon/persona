// Meetings recorded on another device (docs/web/web.md "Meetings", Recorded elsewhere): while the Meetings page is open
// and shown, it asks the hub every 30 seconds which meetings some device records now (`GET /api/v1/recordings?now=1`;
// the hub decides, recordings_now.go) and shows each, its device and name, with Open; Start Meeting asks first while
// one records, so a meeting is not recorded twice by mistake. An older hub answers without `now`: nothing shows.
//
// Each can be ended from here (#22594): End asks as the page's own End does, then `POST /api/v1/recordings/{id}/stop`
// (#22551) tells its recorder, or ends it on the hub when the recorder is away. The row says Ending at once and goes
// once the hub no longer lists it. A meeting another tab of this browser records (it holds the meeting's lock,
// recorder.ts) says This computer is recording: the tab that showed it may have lost it (the recording module turned off
// under it) or be out of sight. That tab is also asked directly (askTabToEnd), so it ends at once and even with a hub
// too old to end it; a meeting on another device with such a hub says so: end it on the device that records it.
import { useEffect, useState } from "react";
import { t } from "../../../i18n";
import { api, ApiError } from "../../../lib/api";
import { navigate } from "../../../lib/router";
import { Button, Dialog, Spinner, toast, useNow } from "../../../ui/atoms";
import { recordingDeviceLabel } from "../recording-view";
import { askTabToEnd, liveClock, meetingLockName } from "./meeting-parts";

/** One meeting some device records now, as the hub lists it. */
export interface RecordingNow {
  id: string;
  name: string;
  device: string;
  started_at: string;
  /** Another tab of this browser records it (it holds the meeting's lock): this computer. */
  here?: boolean;
}

const EVERY_MS = 30_000;
/** After an End the hub answered "stopping" (the recorder was told), the list is read again this soon. */
const AGAIN_MS = 3_000;

const rereads = new Set<() => void>();

/** The locks this browser's tabs hold now (none where the browser has no lock manager). */
async function heldLocks(): Promise<Set<string>> {
  try {
    const s = await navigator.locks?.query();
    return new Set((s?.held ?? []).map((l) => l.name ?? ""));
  } catch {
    return new Set();
  }
}

/** The meetings recorded now on other devices than this page's own recording (`own`), read while the page shows. */
export function useRecordingsElsewhere(own: string | undefined): RecordingNow[] {
  const [list, setList] = useState<RecordingNow[]>([]);
  useEffect(() => {
    let alive = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = () => {
      clearTimeout(timer);
      if (document.visibilityState === "visible") {
        api<{ now?: unknown }>("/recordings", { query: { now: "1" } }).then(
          async (r) => {
            const rows = Array.isArray(r.now) ? (r.now as RecordingNow[]).filter((x) => x && typeof x.id === "string") : [];
            const held = rows.some((x) => x.device === "computer") ? await heldLocks() : new Set<string>();
            if (alive) setList(rows.map((x) => ({ ...x, here: held.has(meetingLockName(x.id)) })));
          },
          () => {},
        );
      }
      timer = setTimeout(read, EVERY_MS);
    };
    read();
    rereads.add(read);
    const shown = () => document.visibilityState === "visible" && read();
    document.addEventListener("visibilitychange", shown);
    return () => {
      alive = false;
      clearTimeout(timer);
      rereads.delete(read);
      document.removeEventListener("visibilitychange", shown);
    };
  }, []);
  return own ? list.filter((x) => x.id !== own) : list;
}

/** A hub (or assistant) from before #22551 has no stop: its own 404 or 405, not the recording's `recording_not_found`. */
function stopUnknown(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 405 || e.status === 501 || (e.status === 404 && e.code !== "recording_not_found"));
}

/** Ends meeting `id` through the hub: "ended", "stopping" (its recorder was told), or null when the hub refused or could
 *  not be reached (said in a toast). One this browser records in another tab (`here`) is asked there too, at once. The
 *  list is read again either way. */
export async function endElsewhere(id: string, here = false): Promise<"ended" | "stopping" | null> {
  if (here) askTabToEnd(id);
  try {
    const r = await api<{ state?: string }>(`/recordings/${id}/stop`, { method: "POST" });
    const state = r.state === "stopping" ? "stopping" : "ended";
    setTimeout(() => rereads.forEach((f) => f()), state === "stopping" ? AGAIN_MS : 0);
    return state;
  } catch (e) {
    if (here && stopUnknown(e)) {
      // the tab was asked: it ends and lets go of the meeting, and the hub stops listing it
      setTimeout(() => rereads.forEach((f) => f()), AGAIN_MS);
      return "stopping";
    }
    toast(t(stopUnknown(e) ? "recording.meet_end_old_hub" : "recording.meet_end_failed"), "error");
    rereads.forEach((f) => f());
    return null;
  }
}

/** A device's name as a recording's detail says it. */
export function deviceName(device: string): string {
  return recordingDeviceLabel(device);
}

export function ElsewhereRows({ list }: { list: RecordingNow[] }) {
  const now = useNow(1000);
  const [asking, setAsking] = useState<RecordingNow | null>(null);
  // ended here: gone from the list at once (the hub answered ended), or Ending until the hub no longer lists it
  const [ending, setEnding] = useState<Record<string, "stopping" | "ended">>({});
  const shown = list.filter((r) => ending[r.id] !== "ended");
  if (!shown.length) return null;
  const end = (r: RecordingNow) => {
    setAsking(null);
    setEnding((e) => ({ ...e, [r.id]: "stopping" }));
    void endElsewhere(r.id, r.here).then((state) =>
      setEnding((e) => {
        const next = { ...e };
        if (state) next[r.id] = state;
        else delete next[r.id];
        return next;
      }),
    );
  };
  return (
    <section data-testid="meeting-elsewhere" className="flex flex-col gap-2">
      {shown.map((r) => {
        const since = Date.parse(r.started_at);
        const stopping = ending[r.id] === "stopping";
        return (
          <div key={r.id} data-here={r.here || undefined} className="flex items-center gap-2.5 rounded-card bg-surface px-3 py-2.5 text-meta shadow-card">
            <span className="size-2 shrink-0 rounded-full bg-red" />
            <span className="min-w-0 flex-1 truncate">
              <span className="font-semibold text-ink">{r.here ? t("recording.meet_now_here") : t("recording.meet_now_on", { device: deviceName(r.device) })}</span>
              <span className="text-ink-2"> · {r.name}</span>
              {Number.isFinite(since) && <span className="tabular-nums text-ink-3"> · {liveClock(now - since)}</span>}
            </span>
            {stopping ? (
              <span role="status" className="flex shrink-0 items-center gap-1.5 text-ink-2">
                <Spinner size={12} />
                {t("recording.meet_ending")}
              </span>
            ) : (
              <>
                <Button tone="secondary" testId="meeting-elsewhere-open" onClick={() => navigate(`/kb/recordings/${r.id}`)}>
                  {t("recording.meet_now_open")}
                </Button>
                <Button tone="secondary" icon="stop" testId="meeting-elsewhere-end" onClick={() => setAsking(r)} className="text-red">
                  {t("recording.meet_stop")}
                </Button>
              </>
            )}
          </div>
        );
      })}
      <Dialog
        open={Boolean(asking)}
        onClose={() => setAsking(null)}
        title={t("recording.meet_stop_title")}
        width={380}
        footer={
          <>
            <Button tone="quiet" onClick={() => setAsking(null)}>{t("recording.meet_keep_recording")}</Button>
            <Button tone="danger" testId="meeting-elsewhere-end-confirm" onClick={() => asking && end(asking)}>
              {t("recording.meet_stop")}
            </Button>
          </>
        }
      >
        <p className="text-meta text-ink-2">{t("recording.meet_stop_body")}</p>
      </Dialog>
    </section>
  );
}

/** Asks before recording here while `other` records on another device. */
export function ElsewhereConfirm({ other, onClose, onStart }: { other: RecordingNow | null; onClose: () => void; onStart: () => void }) {
  const device = other ? deviceName(other.device) : "";
  return (
    <Dialog
      open={Boolean(other)}
      onClose={onClose}
      title={t("recording.meet_now_confirm_title", { device })}
      width={420}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>{t("recording.meet_cancel")}</Button>
          <Button tone="primary" testId="meeting-elsewhere-start" onClick={onStart}>{t("recording.meet_now_start_anyway")}</Button>
        </>
      }
    >
      <p className="text-meta leading-relaxed text-ink">{t("recording.meet_now_confirm_body", { device, name: other?.name ?? "" })}</p>
    </Dialog>
  );
}
