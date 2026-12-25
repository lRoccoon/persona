import { t } from "../i18n";
import { findLeadingContextBlocks } from "./compatibility";
import type { Injected, Item, MessageSource } from "./types";

const RELAY_TITLE = /\btitle="来自对话「(.*?)」"/u; // i18n-ignore: canonical relay template
const RELAY_BODY = /^这条消息不是用户本人发的，是 Persona 的另一段对话（([^\s（）]+)）用 ([a-z][a-z0-9_]*) 发来的，第 ([0-9]+) 跳（最多 ([0-9]+) 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ([^\s；]+)；只是确认收到就不要回，免得两段对话来回发。$/u; // i18n-ignore: canonical relay template
const A2A_DELIVERY_PREFIX = "persona-a2a-";
const SEGMENT_ONCE_PREFIX = "segment-once:";
const SEGMENT_ONCE_RELAY_PREFIX = "segment-once:relay-";

function* leadingContexts(raw: string): Generator<{ attrs: string; text: string }> {
  for (const block of findLeadingContextBlocks(raw).blocks) {
    yield { attrs: block.attrs, text: block.body.trim() };
  }
}

function sourceMetadata(raw: string): { found: boolean; source?: MessageSource; relayId?: string } {
  for (const context of leadingContexts(raw)) {
    if (!/\bkind="message-source"/.test(context.attrs)) continue;
    try {
      const data: unknown = JSON.parse(context.text);
      if (!data || typeof data !== "object" || Array.isArray(data)) return { found: true };
      const meta = data as Record<string, unknown>;
      if (meta.author === "user" || typeof meta.kind !== "string" || !meta.kind.trim()) return { found: true };
      return { found: true, relayId: typeof meta.relay_id === "string" ? meta.relay_id : undefined, source: {
        kind: meta.kind,
        ...(typeof meta.reaction_id === "string" ? { reaction_id: meta.reaction_id } : {}),
        ...(typeof meta.conversation_id === "string" ? { conversation_id: meta.conversation_id } : {}),
        ...(typeof meta.title === "string" ? { title: meta.title } : {}),
        ...(typeof meta.push === "string" ? { push: meta.push } : {}),
        ...(typeof meta.schedule_run_id === "string" ? { schedule_run_id: meta.schedule_run_id } : {}),
        ...(typeof meta.task_result_turn_id === "string" ? { task_result_turn_id: meta.task_result_turn_id } : {}),
        ...(typeof meta.owner_subscribed === "boolean" ? { owner_subscribed: meta.owner_subscribed } : {}),
        ...(typeof meta.owner_quoted === "boolean" ? { owner_quoted: meta.owner_quoted } : {}),
      } };
    } catch { return { found: true }; }
  }
  return { found: false };
}

/** The first leading metadata block protects user quotations and malformed explicit metadata from guessing. */
export function userSourceSentinel(text: string): boolean {
  const metadata = sourceMetadata(text);
  return metadata.found && !metadata.source;
}

/** Explicit persisted message-source metadata kind, when present (empty kind indicates user sentinel or malformed block). */
export function sourceMetadataKind(text: string): { found: boolean; kind?: string; relayId?: string } {
  const metadata = sourceMetadata(text);
  return { found: metadata.found, kind: metadata.source?.kind, ...(metadata.relayId && { relayId: metadata.relayId }) };
}

const unescape = (value: string) => value.replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");

/** Legacy identity requires the complete leading machine template, including matching sender/reply ids. */
export function legacyConversationSource(raw: string): MessageSource | undefined {
  for (const context of leadingContexts(raw)) {
    const title = RELAY_TITLE.exec(context.attrs);
    const body = RELAY_BODY.exec(context.text);
    if (/\bkind="context"/.test(context.attrs) && title && body && body[1] === body[5]) return { kind: "conversation", conversation_id: body[1], title: unescape(title[1]) };
  }
}

/** Only the verified relay control envelope is omitted; selected/knowledge contexts remain inspectable. */
export function isRelayContext(context: { kind: string; title?: string; text: string }): boolean {
  const body = RELAY_BODY.exec(context.text.trim());
  return context.kind === "context" && /^来自对话「.*」$/u.test(context.title ?? "") && Boolean(body && body[1] === body[5]); // i18n-ignore: canonical relay title
}

// The quote block the hub renders right after a relay's own context (prompts.ParseRelayQuoteID): its attributes carry
// only the kind and the owner's message id, in that order, so ordinary words a model pasted into its text never pass.
const OWNER_REQUEST_ATTRS = /^\s*kind="owner-request"\s+message_id="[^"]*"\s*$/;

/** Whether the input carries the canonical owner-request quote a relayed request adds: a `<persona-context
 *  kind="owner-request" message_id="…">` block directly after the relay envelope, as the hub renders it. That marks the
 *  owner's own directed words inside another conversation's `conversation_send`, so the round is not background news. */
export function hasOwnerRequestContext(raw: string): boolean {
  let relay = false;
  for (const context of leadingContexts(raw)) {
    if (relay) return OWNER_REQUEST_ATTRS.test(context.attrs);
    const title = RELAY_TITLE.exec(context.attrs);
    const body = RELAY_BODY.exec(context.text);
    relay = /\bkind="context"/.test(context.attrs) && Boolean(title && body && body[1] === body[5]);
  }
  return false;
}

function sourceFromInjected(injected: Injected | null | undefined): MessageSource | undefined {
  if (!injected) return undefined;
  if (injected.state === "supervise") return { kind: "supervision", title: injected.title };
  if (injected.kind === "followup") return {
    kind: injected.state === "daily" || injected.state === "interval" ? "patrol" : "followup",
    title: injected.title,
  };
  if (injected.kind === "extension_event") return { kind: "extension" };
  return undefined;
}

/** Explicit provenance wins, then durable metadata, injected compatibility, and complete legacy relay templates. */
export function sourceOf(item: Item, injected: Injected | null): MessageSource | undefined {
  if (item.source && typeof item.source.kind === "string" && item.source.kind.trim()) return item.source;
  if (item.from) return undefined;
  const raw = item.text ?? "";
  if (item.client_msg_id) {
    if (item.client_msg_id.startsWith(A2A_DELIVERY_PREFIX)) {
      const metadata = sourceMetadata(raw);
      if (metadata.found && metadata.relayId === item.client_msg_id && metadata.source?.kind === "conversation") return metadata.source;
    }
    if (item.client_msg_id.startsWith(SEGMENT_ONCE_RELAY_PREFIX)) {
      const metadata = sourceMetadata(raw);
      if (metadata.found && metadata.source && (!metadata.relayId || item.client_msg_id === `${SEGMENT_ONCE_PREFIX}${metadata.relayId}`)
          && (metadata.source.kind === "supervision" || Boolean(metadata.relayId) && (
            metadata.source.kind === "notice" && metadata.source.owner_subscribed === true ||
            metadata.source.kind === "reaction" && metadata.source.reaction_id === metadata.relayId
          ))) {
        return metadata.source;
      }
    }
    return sourceFromInjected(item.injected);
  }
  const metadata = sourceMetadata(raw);
  if (metadata.source?.kind === "reaction" && metadata.relayId && metadata.source.reaction_id !== metadata.relayId) return undefined;
  if (metadata.found) return metadata.source;
  return sourceFromInjected(injected) ?? legacyConversationSource(raw);
}

/** Hub placeholders carry no useful identity. Drop any leading mention mark on a source's display title. */
export function specificSourceTitle(value: unknown): string | undefined {
  const title = typeof value === "string" ? value.trim().replace(/^(?:@\s*)+/, "") : "";
  return title && !/^(persona|supervision|督办巡检|進捗チェック)$/iu.test(title) ? title : undefined; // i18n-ignore: generic persisted titles
}

export function displaySourceTitle(source: MessageSource | undefined): string | undefined {
  // Older hubs prefix the task title in notices sent on the task's behalf.
  const title = source?.title;
  return specificSourceTitle(source?.kind === "notice" && typeof title === "string" ? title.trimStart().replace(/^Task\s+/, "") : title);
}

/** The fallback's hub-written header identifies the task. Only the envelope's first fields identify the Inbox event. */
export function inboxForwardFallback(text: string): { taskId: string; eventId?: string } | undefined {
  const header = /^Inbox auto-forward fallback for task ".*" \(([^\s()]+)\)(?:\r?\n|$)/.exec(text);
  if (!header) return undefined;
  const marker = "\n<persona-untrusted-inbox-event>";
  const start = text.indexOf(marker, header[0].length - 1);
  const eventId = start < 0 ? undefined : /^\r?\nsource: [^\r\n]+\r?\ninbox_item_id: (\S+)/.exec(text.slice(start + marker.length, start + marker.length + 512))?.[1];
  return { taskId: header[1], eventId };
}

export function sourceLabel(source: MessageSource): string {
  return displaySourceTitle(source) ?? (source.kind === "notice" ? t("chat-lines.bg_cat_notice")
    : t(`chat-messages.source_${["conversation", "patrol", "followup", "supervision", "scheduled_task", "extension"].includes(source.kind) ? source.kind : "other"}`));
}

/** Equal titles alone must not merge different originating conversations. */
export function sourceKey(source: MessageSource): string {
  return JSON.stringify([source.kind, source.conversation_id ?? "", source.title ?? ""]);
}
