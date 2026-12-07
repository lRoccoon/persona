// Optimistic serialized writer for pinned Persona chat (direction leader) order (#25389).
// Mirrors lib/conversation-order-save.ts: rapid drags execute in order, older responses never
// overwrite newer optimistic moves, and failures roll back and reconcile with the hub.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, errorText } from "./api";
import { getState, patchAssistant, refreshAssistant } from "./store";
import type { AssistantInfo } from "./types";

let writes: Promise<unknown> = Promise.resolve();
let pending = 0;
let latest = 0;
let confirmed: string[] | undefined;
let confirmedManager: string | undefined;

const same = (a: readonly string[] | undefined, b: readonly string[]) =>
  !!a && a.length === b.length && a.every((id, i) => id === b[i]);

/** Appends any saved leader IDs not present in `visibleIds` in their original relative order. */
export function mergeHiddenLeaders(visibleIds: readonly string[], saved: readonly string[] | undefined): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const id of visibleIds) {
    if (id && !seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  for (const id of saved ?? []) {
    if (id && !seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  return out;
}

/** Computes the complete leader ID order after moving `fromId` before (`after=false`) or after (`after=true`) `targetId`. */
export function leaderOrderAfterDrop(
  visibleIds: readonly string[],
  saved: readonly string[] | undefined,
  fromId: string,
  targetId: string,
  after: boolean,
): string[] {
  const ids = [...visibleIds];
  const fromIndex = ids.indexOf(fromId);
  const targetIndex = ids.indexOf(targetId);
  if (fromIndex < 0 || targetIndex < 0 || fromIndex === targetIndex) {
    return mergeHiddenLeaders(ids, saved);
  }
  ids.splice(fromIndex, 1);
  const nextTargetIndex = ids.indexOf(targetId);
  ids.splice(after ? nextTargetIndex + 1 : nextTargetIndex, 0, fromId);
  return mergeHiddenLeaders(ids, saved);
}

/** Computes the complete leader ID order after stepping `id` up (`-1`) or down (`1`) by one slot. */
export function leaderOrderAfterStep(
  visibleIds: readonly string[],
  saved: readonly string[] | undefined,
  id: string,
  by: -1 | 1,
): string[] {
  const at = visibleIds.indexOf(id);
  const to = at + by;
  if (at < 0 || to < 0 || to >= visibleIds.length) {
    return mergeHiddenLeaders(visibleIds, saved);
  }
  return leaderOrderAfterDrop(visibleIds, saved, id, visibleIds[to], by > 0);
}

export async function saveLeaderOrder(order: string[]): Promise<void> {
  const assistant = getState().assistant;
  const manager = assistant?.manager;
  if (pending === 0 || confirmedManager !== manager) {
    confirmed = assistant?.leaders;
    confirmedManager = manager;
  }
  const seq = ++latest;
  pending++;
  patchAssistant({ leaders: order });
  // Keep rapid drags in invocation order. An older response must not overwrite a newer optimistic move.
  const write = writes.then(async () => {
    try {
      const answer = await api<AssistantInfo>("/assistant", { method: "PUT", json: { leader_order: order } });
      // Calibrate with the server's authoritative leaders (handles older hubs and concurrent pin/unpin changes).
      const saved = answer.leaders ?? [];
      if (confirmedManager === manager) confirmed = saved;
      const cur = getState().assistant;
      if (seq === latest && cur?.manager === manager && same(cur?.leaders, order)) {
        patchAssistant({ leaders: saved });
      }
    } catch (error) {
      const cur = getState().assistant;
      if (seq === latest && cur?.manager === manager) {
        if (same(cur?.leaders, order)) {
          patchAssistant({ leaders: confirmedManager === manager ? confirmed : undefined });
          await refreshAssistant().catch(() => {});
        }
        toast(t("conversation-order.leader_order_save_failed", { error: errorText(error) }), "error");
      }
      throw error;
    } finally {
      pending--;
    }
  });
  writes = write.catch(() => {});
  return write;
}
