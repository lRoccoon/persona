// Manager-scoped optimistic mutations load only when needed. Keep the menu imports compatible.
import { api, credentialOwner, enc, getToken, onCredentialChange } from "./api";
import { conversationPinsSupported } from "./assistant-conversation-pins";
import { currentHeaders, onDefaultManager, onManagerChoice, ownerHeaders, sameManager, shownManager } from "./manager-choice";
import { getState, patchAssistant, refreshAssistant } from "./store";
import type { AssistantInfo, ConversationPin, ConversationPinReceipt, EndAndPinReceipt, Session } from "./types";

export { canPinConversation, conversationPinsSupported } from "./assistant-conversation-pins";

/** Whether a real conversation-backed direction `s` can convert to an ordinary pin via `/end-and-pin` (legacy hubs only). */
export function canConvertDirectionToPin(
  s: Session,
  o: {
    assistant?: Pick<AssistantInfo, "conversation_pins_supported" | "conversation_pins_orthogonal" | "main" | "background_supervisor" | "manager"> | null;
    main?: boolean;
    leader?: boolean;
    builtIn?: boolean;
    external?: boolean;
    readOnly?: boolean;
  },
): boolean {
  if (!conversationPinsSupported(o.assistant, o.readOnly)) return false;
  if (o.assistant?.conversation_pins_orthogonal === true) return false;
  if (!o.leader || o.main || o.builtIn || o.external) return false;
  if (s.assistant === false || s.archived || s.deleted || s.space) return false;
  if (s.manager && o.assistant?.manager && !sameManager(s.manager, o.assistant.manager)) return false;
  return true;
}

// ── Manager- and Hub-scoped optimistic mutations ────────────────────────────────

interface PinScope {
  readonly owner: string;
  readonly token: string;
  readonly manager: string;
  readonly generation: number;
}

let scopeGeneration = 0;
const pendingByTarget = new Map<string, number>();

function resetPendingPins() {
  scopeGeneration++;
  pendingByTarget.clear();
}

onCredentialChange(resetPendingPins);
onManagerChoice(resetPendingPins);
onDefaultManager(resetPendingPins);

/** Tests only: resets in-flight pending state across test cases. */
export function resetConversationPinMutations() {
  resetPendingPins();
}

function captureScope(manager: string): PinScope {
  return {
    owner: credentialOwner(),
    token: getToken(),
    manager,
    generation: scopeGeneration,
  };
}

function isScopeCurrent(scope: PinScope): boolean {
  return scope.generation === scopeGeneration
    && scope.owner === credentialOwner()
    && scope.token === getToken()
    && scope.manager === shownManager();
}

function requestHeaders(s: Session, assistant: AssistantInfo | null): Record<string, string> | undefined {
  const manager = s.manager || assistant?.manager;
  return ownerHeaders(manager) ?? currentHeaders();
}

function samePins(a: readonly ConversationPin[] | undefined, b: readonly ConversationPin[] | undefined): boolean {
  if (!a && !b) return true;
  if (!a || !b || a.length !== b.length) return false;
  return a.every((item, i) => item.conversation_id === b[i]?.conversation_id && item.machine_id === b[i]?.machine_id);
}

function sameStrings(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  if (!a && !b) return true;
  if (!a || !b || a.length !== b.length) return false;
  return a.every((id, i) => id === b[i]);
}

function optimisticPinList(
  current: readonly ConversationPin[] | undefined,
  s: Session,
  pin: boolean,
): ConversationPin[] {
  const list = [...(current ?? [])];
  if (!pin) return list.filter((item) => item.conversation_id !== s.session_id);
  if (list.some((item) => item.conversation_id === s.session_id)) return list;
  return [{ conversation_id: s.session_id, machine_id: s.machine_id }, ...list];
}

/**
 * Pins or unpins an ordinary Persona conversation with immediate optimistic feedback,
 * rollback on error, and authoritative Manager reconciliation. Never writes `conversation_order`.
 */
export async function setConversationPinned(s: Session, pin: boolean): Promise<ConversationPinReceipt> {
  const st = getState();
  const assistant = st.assistant;
  if (!conversationPinsSupported(assistant, st.readOnlySession)) {
    throw new Error("conversation pins are not supported");
  }
  const manager = assistant?.manager || shownManager();
  const scope = captureScope(manager);
  const targetKey = `${manager}\u0000${s.session_id}`;
  const seq = (pendingByTarget.get(targetKey) ?? 0) + 1;
  pendingByTarget.set(targetKey, seq);

  const beforePins = assistant?.pinned_conversations;
  const nextPins = optimisticPinList(beforePins, s, pin);
  const patched = Boolean(assistant) && !samePins(beforePins, nextPins);
  if (patched) {
    patchAssistant({ pinned_conversations: nextPins });
  }

  try {
    const receipt = await api<ConversationPinReceipt>(`/assistant/conversations/${enc(s.session_id)}/pin`, {
      method: pin ? "POST" : "DELETE",
      ...(pin ? { json: {} } : {}),
      headers: requestHeaders(s, assistant),
      skipManagerSelection: true,
      isAuthContextCurrent: () => isScopeCurrent(scope),
    });
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (cur) {
        const reconciled = optimisticPinList(cur.pinned_conversations, s, receipt.pinned);
        if (!samePins(cur.pinned_conversations, reconciled)) {
          patchAssistant({ pinned_conversations: reconciled });
        }
      }
    }
    return receipt;
  } catch (error) {
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (patched && cur && samePins(cur.pinned_conversations, nextPins)) {
        patchAssistant({ pinned_conversations: beforePins });
      }
      await refreshAssistant().catch(() => {});
    }
    throw error;
  } finally {
    if (pendingByTarget.get(targetKey) === seq) {
      pendingByTarget.delete(targetKey);
    }
  }
}

/**
 * Atomically ends a real conversation-backed direction and pins it via `POST /api/v1/assistant/directions/{id}/end-and-pin`.
 * Never falls back to legacy `/directions/{id}/end`.
 */
export async function endDirectionAndPin(s: Session): Promise<EndAndPinReceipt> {
  const st = getState();
  const assistant = st.assistant;
  if (!conversationPinsSupported(assistant, st.readOnlySession)) {
    throw new Error("conversation pins are not supported");
  }
  const manager = assistant?.manager || shownManager();
  const scope = captureScope(manager);
  const targetKey = `${manager}\u0000${s.session_id}`;
  const seq = (pendingByTarget.get(targetKey) ?? 0) + 1;
  pendingByTarget.set(targetKey, seq);

  const beforeLeaders = assistant?.leaders;
  const beforePins = assistant?.pinned_conversations;
  const nextLeaders = (beforeLeaders ?? []).filter((id) => id !== s.session_id);
  const nextPins = optimisticPinList(beforePins, s, true);
  const patched = Boolean(assistant);
  if (patched) {
    patchAssistant({ leaders: nextLeaders, pinned_conversations: nextPins });
  }

  try {
    const receipt = await api<EndAndPinReceipt>(`/assistant/directions/${enc(s.session_id)}/end-and-pin`, {
      method: "POST",
      json: {},
      headers: requestHeaders(s, assistant),
      skipManagerSelection: true,
      isAuthContextCurrent: () => isScopeCurrent(scope),
    });
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (cur) {
        const reconciledLeaders = (cur.leaders ?? []).filter((id) => id !== s.session_id);
        const reconciledPins = optimisticPinList(cur.pinned_conversations, s, receipt.pinned);
        if (!sameStrings(cur.leaders, reconciledLeaders) || !samePins(cur.pinned_conversations, reconciledPins)) {
          patchAssistant({ leaders: reconciledLeaders, pinned_conversations: reconciledPins });
        }
      }
    }
    return receipt;
  } catch (error) {
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (patched && cur && sameStrings(cur.leaders, nextLeaders) && samePins(cur.pinned_conversations, nextPins)) {
        patchAssistant({ leaders: beforeLeaders, pinned_conversations: beforePins });
      }
      await refreshAssistant().catch(() => {});
    }
    throw error;
  } finally {
    if (pendingByTarget.get(targetKey) === seq) {
      pendingByTarget.delete(targetKey);
    }
  }
}
