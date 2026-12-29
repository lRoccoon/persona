import { useEffect, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, ApiError, credentialOwner, errorText, fullItem, getToken, subscribeCredentialOwner } from "./api";
import { chosenManager, defaultKnown, onDefaultManager, onManagerChoice, shownManager, stampedHeaders } from "./manager-choice";
import { numericInputID, setStarredRows, starKey, starProof, type Star, type StarInput, type StarSource } from "./starred-rows";
import { starSnapshot } from "./star-snapshot";
import { setStarredSummary } from "./starred-summary";
import { onHubEvent } from "./store";

const PATH = "/assistant/starred";

type Ref = StarSource & { id: string; seq?: number };
type List = { stars: readonly Star[]; status: "loading" | "ready" | "unsupported" | "failed"; error: string; canWrite: boolean };

const blank = (): List => ({ stars: [], status: "loading", error: "", canWrite: false });
let list = blank();
let index = new Map<string, Ref>();
let indexState: "pending" | "ready" | "unavailable" = "pending";
let indexWrite = false;
const pending = new Map<string, "add" | "remove">();
const pendingSeq = new Map<string, number>();
const listeners = new Set<() => void>();
let stop: (() => void)[] | undefined;
let detailUsers = 0;
let generation = 0;
let indexRead = 0;
const legacyReads = new Set<string>();
let detailRead = 0;
let manager = "";

function request() {
  const credential = credentialOwner();
  const at = generation;
  const id = shownManager();
  const current = () => at === generation && credential === credentialOwner() && id === shownManager();
  return {
    current,
    options: { token: getToken(), tokenOwner: credential, headers: stampedHeaders(id), isAuthContextCurrent: current },
  };
}

function publishRows() {
  const rows = new Map<string, { id?: string; pending?: "add" | "remove"; seq?: number }>();
  for (const [key, ref] of index) rows.set(key, { id: ref.id, ...(ref.seq && ref.seq > 0 ? { seq: ref.seq } : {}) });
  for (const [key, operation] of pending) {
    const seq = pendingSeq.get(key) ?? index.get(key)?.seq;
    rows.set(key, { id: index.get(key)?.id, pending: operation, ...(seq && seq > 0 ? { seq } : {}) });
  }
  setStarredRows(rows, indexWrite);
  setStarredSummary(indexState === "ready" ? index.size : indexState === "unavailable" ? null : undefined, indexWrite);
}

function clearIndex(state: "pending" | "unavailable") {
  index = new Map();
  indexState = state;
  indexWrite = false;
  publishRows();
}

function publishList(next: List) {
  list = next;
  listeners.forEach((l) => l());
}

const knowsManager = () => defaultKnown() || chosenManager() !== null;

async function readIndex() {
  if (!knowsManager() || !getToken()) return;
  const owner = request();
  const n = ++indexRead;
  try {
    const result = await api<{ refs: Ref[]; can_write: boolean }>(PATH + "?index=1", owner.options);
    if (n !== indexRead || !owner.current()) return;
    legacyReads.clear();
    index = new Map(result.refs.map((ref) => [starKey(ref), ref]));
    indexState = "ready";
    indexWrite = result.can_write;
    publishRows();
  } catch (error) {
    if (n !== indexRead || !owner.current()) return;
    if (error instanceof ApiError && (error.status === 404 || error.status === 403)) clearIndex("unavailable");
  }
}

/** Only a visible numeric user block can ask for the missing metadata.
 * Discard the text immediately and recheck both the owner and the index. */
export async function loadLegacyStarRefs(mid: string, sid: string) {
  const session = mid + "/" + sid;
  if (legacyReads.has(session) || !knowsManager() || !getToken() || ![...index.values()].some((ref) =>
    ref.machine_id === mid && ref.session_id === sid && !ref.role && !ref.input_generation && numericInputID(ref.item_id))) return;
  legacyReads.add(session);
  const owner = request();
  const n = indexRead;
  try {
    const { stars } = await api<{ stars: Star[] }>(PATH + "?session=" + encodeURIComponent(session), owner.options);
    if (n !== indexRead || !owner.current()) return;
    for (const star of stars) {
      if (star.machine_id !== mid || star.session_id !== sid || star.conversation !== "agent" ||
          star.role !== "user" || !numericInputID(star.item_id)) continue;
      const bare = starKey({ machine_id: mid, session_id: sid, item_id: star.item_id, conversation: "agent" });
      const ref = index.get(bare);
      if (ref?.id !== star.id || ref.role || ref.input_generation) continue;
      const next = { ...ref, role: star.role, written_at: star.written_at, input_generation: star.input_generation };
      index.delete(bare);
      index.set(starKey(next), next);
    }
    publishRows();
  } catch {
    // A missing or retired source does not take down the compact index.
  }
}

export async function reloadStarred() {
  if (!knowsManager() || !getToken()) return;
  const owner = request();
  const n = ++detailRead;
  try {
    const result = await api<{ stars: Star[]; can_write: boolean }>(PATH, owner.options);
    if (n !== detailRead || !owner.current() || !detailUsers) return;
    indexRead++;
    index = new Map(result.stars.map((star) => [starKey(star), star]));
    indexState = "ready";
    indexWrite = result.can_write;
    publishRows();
    publishList({ stars: result.stars, canWrite: result.can_write, status: "ready", error: "" });
  } catch (error) {
    if (n !== detailRead || !owner.current() || !detailUsers) return;
    if (error instanceof ApiError && (error.status === 404 || error.status === 403)) {
      indexRead++;
      clearIndex("unavailable");
    }
    if (error instanceof ApiError && error.status === 404) {
      publishList({ ...blank(), status: "unsupported" });
    } else {
      publishList({ ...list, status: list.status === "ready" ? "ready" : "failed", error: errorText(error) });
    }
  }
}

function refresh() {
  if (detailUsers) void reloadStarred();
  else void readIndex();
}

function resetOwner() {
  generation++;
  manager = shownManager();
  pending.clear();
  pendingSeq.clear();
  clearIndex("pending");
  publishList(blank());
  refresh();
}

export function startStarred() {
  if (stop) return;
  manager = shownManager();
  stop = [
    onHubEvent("hello", refresh),
    onHubEvent("assistant_starred", refresh),
    onManagerChoice(() => { if (manager !== shownManager()) resetOwner(); }),
    onDefaultManager((previous) => { if (!previous.settled && manager === shownManager()) refresh(); }),
    subscribeCredentialOwner(resetOwner),
  ];
  void readIndex();
}

export function useStarredList(): List {
  useEffect(() => {
    startStarred();
    if (detailUsers++ === 0) void reloadStarred();
    return () => {
      if (--detailUsers === 0) {
        detailRead++;
        publishList(blank()); // keep only the index when no list is being shown
      }
    };
  }, []);
  return useSyncExternalStore((l) => (listeners.add(l), () => listeners.delete(l)), () => list, () => list);
}

function bounded(input: StarInput): StarInput {
  const seq = typeof input.seq === "number" && Number.isSafeInteger(input.seq) && input.seq > 0 ? input.seq : undefined;
  return { ...input, seq, ...starSnapshot(input.text, input.omitted_chars) };
}

/** Preflight positional originals before leaving the snapshot page. The destination checks again when landing. */
export async function checkStarSource(star: Star): Promise<"verified" | "unavailable" | "failed" | "retired"> {
  const proof = starProof(star.item_id, star.source_fingerprint);
  if (proof === undefined) return "unavailable";
  if (!proof) return "verified";
  const owner = request();
  try {
    const item = await fullItem(star.machine_id, star.session_id, star.item_id);
    if (!owner.current()) return "retired";
    return item.id === star.item_id && starProof(item.id, item.source_fingerprint) === proof
      ? "verified" : "unavailable";
  } catch (error) {
    if (!owner.current()) return "retired";
    return error instanceof ApiError && error.status === 404 ? "unavailable" : "failed";
  }
}

export async function addStar(input: StarInput, loadText?: () => Promise<string>): Promise<void> {
  const key = starKey(input);
  if (pending.has(key) || !knowsManager() || !getToken()) return;
  const owner = request();
  pending.set(key, "add");
  if (typeof input.seq === "number" && Number.isSafeInteger(input.seq) && input.seq > 0) pendingSeq.set(key, input.seq);
  publishRows();
  try {
    const text = loadText ? await loadText() : input.text;
    if (!owner.current()) return;
    const { star } = await api<{ star: Star }>(PATH, { ...owner.options, method: "POST", json: bounded({ ...input, text }) });
    if (!owner.current()) return;
    indexRead++;
    detailRead++;
    index.set(starKey(star), star);
    if (list.status === "ready") publishList({ ...list, stars: list.stars.some((s) => s.id === star.id) ? list.stars : [star, ...list.stars] });
    toast(t("starred.saved"), "ok");
  } catch (error) {
    if (owner.current()) toast(errorText(error), "error");
  } finally {
    if (owner.current()) {
      pending.delete(key);
      pendingSeq.delete(key);
      publishRows();
      refresh();
    }
  }
}

export async function removeStar(ref: Ref): Promise<boolean> {
  const key = [...index].find(([, saved]) => saved.id === ref.id)?.[0] ?? starKey(ref);
  if (pending.has(key) || !knowsManager() || !getToken()) return false;
  const owner = request();
  pending.set(key, "remove");
  publishRows();
  try {
    const { removed } = await api<{ removed: Star | null }>(`${PATH}/${encodeURIComponent(ref.id)}`, { ...owner.options, method: "DELETE" });
    if (!owner.current()) return false;
    indexRead++;
    detailRead++;
    if (index.get(key)?.id === ref.id) index.delete(key);
    if (list.status === "ready") publishList({ ...list, stars: list.stars.filter((s) => s.id !== ref.id) });
    if (removed) toast(t("starred.removed"), "info", {
      label: t("starred.undo"),
      run: () => { if (owner.current()) void addStar(removed); },
    });
    return true;
  } catch (error) {
    if (owner.current()) toast(errorText(error), "error");
    return false;
  } finally {
    if (owner.current()) {
      pending.delete(key);
      publishRows();
      refresh();
    }
  }
}

export function resetStarredForTest() {
  stop?.forEach((off) => off());
  stop = undefined;
  generation++;
  detailUsers = 0;
  pending.clear();
  pendingSeq.clear();
  clearIndex("pending");
  publishList(blank());
}
