import { entryIn, harmonyPlacementRows, harmonyPlacementScope, nativePlacementActions, placementBindingOperations,
  placementResetPatch, placementVisibilityPatch, projectUIPlacements, scopedOverride } from './UIPlacementProjection';
import type { NativePlacementActions, UIPlacementChoice, UIPlacementFormFactor, UIPlacementOption, UIPlacementRegion, UIPlacementRow } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import { applyResolvedCountRule, findResolvedRegion, resolveRegionWithFallback } from './UIPlacementResolve';
import type { HarmonyReleasedEntry, HarmonyReleasedRegion } from './UIPlacementResolve';
import type { UIPlacementEditorStatus, UIPlacementReads } from './UIPlacementReads';
import type { UIPlacementEntryChoices, UIPlacementID, UIPlacementOp, UIPlacementPatch, UIPlacementRegionID, UIPlacementTarget, UIPlacementVisibility } from '../models/UIPlacementsWire';

export type ConversationHeaderAction = 'core/conversation.new-chat' | 'core/conversation.share' |
  'core/conversation.ask-on-side' | 'core/conversation.export' | 'core/conversation.topics' |
  'core/conversation.files' | 'core/conversation.terminal' | 'core/conversation.pin' |
  'core/conversation.delete' | 'core/conversation.background-activity' | 'core/conversation.developer-share';

export interface ConversationHeaderBinding {
  id: ConversationHeaderAction;
  menuID?: string;
  menuIDs?: readonly string[];
  label: string;
  compactOnly: boolean;
  defaultVisibility: UIPlacementVisibility;
  unboundVisibility?: UIPlacementVisibility;
}

export const NEW_CHAT_PLACEMENT: ConversationHeaderAction = 'core/conversation.new-chat';
export const TOPICS_PLACEMENT: ConversationHeaderAction = 'core/conversation.topics';

const headerID = 'core/conversation.header';
const HEADER_ACTIONS: readonly ConversationHeaderBinding[] = [
  { id: NEW_CHAT_PLACEMENT, menuID: 'chat.actions.new_chat', label: 'new_chat', compactOnly: false, defaultVisibility: 'pinned' },
  { id: 'core/conversation.share', menuID: 'chat.actions.share', label: 'assistant_share_title', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.ask-on-side', menuID: 'chat.actions.ask_side', label: 'ask_on_side', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.export', menuID: 'chat.actions.export', label: 'export_chat', compactOnly: false, defaultVisibility: 'more' },
  { id: TOPICS_PLACEMENT, menuID: 'chat.actions.topics', label: 'topics_title', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.files', menuID: 'session.mode.files', label: 'files', compactOnly: true, defaultVisibility: 'more' },
  { id: 'core/conversation.terminal', menuID: 'session.mode.terminal', label: 'terminal', compactOnly: true, defaultVisibility: 'more' },
  { id: 'core/conversation.pin', menuID: 'chat.actions.pin_ordinary',
    menuIDs: ['chat.actions.pin_ordinary', 'chat.actions.unpin_ordinary'],
    label: 'phone_chat_pin_ordinary', compactOnly: false, defaultVisibility: 'hidden', unboundVisibility: 'more' },
  { id: 'core/conversation.delete', menuID: 'chat.actions.delete', label: 'removal_delete_conversation_action',
    compactOnly: false, defaultVisibility: 'hidden', unboundVisibility: 'more' },
  { id: 'core/conversation.background-activity', menuID: 'background-activity-menu', label: 'background_activity',
    compactOnly: false, defaultVisibility: 'hidden', unboundVisibility: 'more' },
  { id: 'core/conversation.developer-share', menuID: 'chat.actions.developer', label: 'sharing_developer',
    compactOnly: false, defaultVisibility: 'hidden', unboundVisibility: 'more' },
];

export function conversationHeaderBinding(menuID: string): ConversationHeaderBinding | undefined {
  return HEADER_ACTIONS.find((action: ConversationHeaderBinding) =>
    action.menuID === menuID || action.menuIDs?.includes(menuID) === true);
}

function headerActions(formFactor: UIPlacementFormFactor): ConversationHeaderBinding[] {
  return HEADER_ACTIONS.filter((action: ConversationHeaderBinding) => formFactor === 'compact' || !action.compactOnly);
}

function headerRegion(actions: ConversationHeaderBinding[]): UIPlacementRegion {
  return { id: headerID, entries: actions.map((action: ConversationHeaderBinding) => action.id), variants: [] };
}

export interface ConversationHeaderLayout {
  // Defaults cover entries that were already shown natively before the Hub accepted a binding.
  visibility: Map<ConversationHeaderAction, UIPlacementVisibility>;
  pinned: ConversationHeaderAction[];
  limit: number;
}

export function hasPinnedTopicsAction(header: ConversationHeaderLayout): boolean {
  if (header.limit <= 0) return false;
  let seen = 0;
  for (const id of header.pinned) {
    if (id === NEW_CHAT_PLACEMENT) continue;
    seen += 1;
    if (id === TOPICS_PLACEMENT) return true;
    if (seen >= header.limit) return false;
  }
  return false;
}

export function compactPinnedExtraCount(header: ConversationHeaderLayout): number {
  if (header.limit <= 0) return 0;
  let seen = 0;
  let extras = 0;
  for (const id of header.pinned) {
    if (id === NEW_CHAT_PLACEMENT) continue;
    seen += 1;
    if (id !== TOPICS_PLACEMENT) extras += 1;
    if (seen >= header.limit) break;
  }
  return extras;
}

export function conversationHeaderLayout(read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor): ConversationHeaderLayout {
  const actions = headerActions(formFactor);
  const capacity = formFactor === 'compact' ? 1 : 2;
  const scope = harmonyPlacementScope(formFactor);
  const released: HarmonyReleasedRegion = {
    regionId: headerID,
    countRule: 'overflow',
    limit: capacity,
    entries: actions.map((action: ConversationHeaderBinding): HarmonyReleasedEntry => ({
      id: action.id,
      visibility: action.unboundVisibility ?? action.defaultVisibility,
    })),
  };
  const serverResolved = findResolvedRegion(read?.resolved, scope, headerID);
  if (serverResolved) {
    const { bucket, fromServerResolved } = resolveRegionWithFallback(read, scope, released);
    const applied = applyResolvedCountRule(bucket, fromServerResolved);
    const visibility = new Map<ConversationHeaderAction, UIPlacementVisibility>();
    for (const entry of bucket.entries) visibility.set(entry.id as ConversationHeaderAction, entry.visibility);
    const pinned: ConversationHeaderAction[] = bucket.entries
      .filter((entry) => entry.visibility === 'pinned')
      .map((entry) => entry.id as ConversationHeaderAction);
    return {
      visibility,
      pinned,
      limit: Math.min(applied.limit ?? capacity, capacity),
    };
  }
  const projection = read ? projectUIPlacements(read.layout, read.recommendation, headerRegion(actions), formFactor) : undefined;
  const visibility = new Map<ConversationHeaderAction, UIPlacementVisibility>();
  for (const action of actions) visibility.set(action.id, action.unboundVisibility ?? action.defaultVisibility);
  const pinned: ConversationHeaderAction[] = [];
  for (const entry of projection?.entries ?? []) {
    const action = actions.find((candidate: ConversationHeaderBinding) => candidate.id === entry.id);
    if (action && entry.visibility) {
      visibility.set(action.id, entry.visibility);
      if (entry.visibility === 'pinned') pinned.push(action.id);
    }
  }
  if (visibility.get(NEW_CHAT_PLACEMENT) === 'pinned' && !pinned.includes(NEW_CHAT_PLACEMENT)) {
    pinned.unshift(NEW_CHAT_PLACEMENT);
  }
  // These are the additional native title slots available alongside navigation and More.
  return { visibility, pinned, limit: Math.min(projection?.limit ?? capacity, capacity) };
}

export function conversationHeaderRows(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus): UIPlacementRow[] {
  const actions = headerActions(formFactor);
  return harmonyPlacementRows(read, headerRegion(actions), formFactor, status,
    actions.map((entry: ConversationHeaderBinding) => ({
      id: entry.id, label: entry.label, defaultVisibility: entry.defaultVisibility,
      unboundVisibility: entry.unboundVisibility, fixedOrder: entry.id === NEW_CHAT_PLACEMENT,
    })));
}

export function conversationHeaderPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  id: ConversationHeaderAction, choice: UIPlacementChoice): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, headerRegion(headerActions(formFactor)), formFactor, id, choice);
}

/**
 * Visibility of an action in a managed region that has no dedicated layout
 * reader (header-overflow, header-actions, task detail, ...). An unadopted
 * `released` leaf preserves the native visibility; only an adopted or
 * overridden leaf governs. An unknown Hub or missing read leaves it unmanaged.
 */
export function regionActionVisibility(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  regionId: string,
  id: string,
): UIPlacementVisibility | undefined {
  const serverResolved = findResolvedRegion(read?.resolved, harmonyPlacementScope(formFactor),
    regionId as UIPlacementRegionID);
  if (serverResolved) {
    const entry = serverResolved.entries.find((candidate) => candidate.id === id);
    if (entry) return entry.source === 'released' ? undefined : entry.visibility;
    return undefined;
  }
  if (!read) return undefined;
  const region: UIPlacementRegion = {
    id: regionId as UIPlacementRegionID, entries: [id as UIPlacementID], variants: [],
  };
  return entryIn(projectUIPlacements(read.layout, read.recommendation, region, formFactor),
    id as UIPlacementID)?.visibility;
}

/** Visibility for a native chat title/peer menu identity bound to the header region. */
export function headerMenuActionVisible(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  menuID: string,
): boolean {
  const binding = conversationHeaderBinding(menuID);
  if (!binding) return true;
  return regionActionVisibility(read, formFactor, headerID, binding.id) !== 'hidden';
}

export type ConversationPlacementSection = 'header' | 'messages' | 'composer';

const messageActions: readonly UIPlacementOption[] = [
  { id: 'core/message.copy', label: 'copy', defaultVisibility: 'more' },
  { id: 'core/message.use-as-context', label: 'use_as_context', defaultVisibility: 'more' },
  { id: 'core/message.translate', label: 'reply_translate', defaultVisibility: 'pinned' },
  { id: 'core/message.turn-usage', label: 'reply_cost_title', defaultVisibility: 'pinned' },
  { id: 'core/message.edit', label: 'edit', defaultVisibility: 'more' },
  { id: 'core/message.star', label: 'star_message', defaultVisibility: 'more' },
  { id: 'core/message.fork', label: 'branch_chat', defaultVisibility: 'more' },
  { id: 'core/message.rewind-conversation', label: 'rewind_to_here', defaultVisibility: 'more' },
  { id: 'core/message.rewind-code', label: 'rewind_code_chat', defaultVisibility: 'more' },
  { id: 'core/message.quote', label: 'chat_lift_quote', defaultVisibility: 'more' },
  { id: 'core/message.forward', label: 'chat_forward_action', defaultVisibility: 'more' },
  { id: 'core/message.select-text', label: 'chat_lift_select', defaultVisibility: 'more' },
  { id: 'core/message.ask-on-side', label: 'side_question_action', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true },
  { id: 'core/message.send-to-main', label: 'side_send_to_main', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true },
  { id: 'core/message.react', label: 'message_react', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, visibilityOnly: true },
];

// Process blocks share the core/message.process-blocks region. The background-activity leaf is the unified
// non-user fold switch (#36137), not a vertical block; it registers hidden by default and the Interface
// Layout canvas binds its two states in a later phase.
export const BACKGROUND_ACTIVITY_PLACEMENT_ID: UIPlacementID = 'core/message.background-activity';
export const messageProcessBlocks: readonly UIPlacementOption[] = [
  { id: BACKGROUND_ACTIVITY_PLACEMENT_ID, label: 'background_activity', defaultVisibility: 'hidden' },
];

export const messageProcessBlocksRegion = 'core/message.process-blocks';

const backgroundActivityRegion: UIPlacementRegion = {
  id: messageProcessBlocksRegion,
  entries: [BACKGROUND_ACTIVITY_PLACEMENT_ID],
  variants: [],
};

/**
 * The governed `core/message.background-activity` visibility for a form factor. Undefined when the Hub snapshot
 * does not manage the leaf (an older Hub or a placements read without the process-blocks catalog entry).
 */
export function backgroundActivityPlacementVisibility(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementVisibility | undefined {
  if (!read) return undefined;
  const serverResolved = findResolvedRegion(read.resolved, harmonyPlacementScope(formFactor), messageProcessBlocksRegion);
  if (serverResolved) {
    const entry = serverResolved.entries.find((candidate) => candidate.id === BACKGROUND_ACTIVITY_PLACEMENT_ID);
    // Only an adopted or overridden entry governs folding; an unadopted `released` entry preserves legacy fallback.
    return entry && entry.source !== 'released' ? entry.visibility : undefined;
  }
  const projection = projectUIPlacements(read.layout, read.recommendation, backgroundActivityRegion, formFactor);
  return entryIn(projection, BACKGROUND_ACTIVITY_PLACEMENT_ID)?.visibility;
}

/**
 * Resolve the unified background fold default (#36137, Plan A): the governed placement leaf is authoritative —
 * `hidden` folds background rounds into the compact summary (the default), `pinned` expands every round. When the
 * connected Hub snapshot omits the managed leaf or carries an unsupported value, fall back to the legacy
 * `assistant.main_background_folded` profile value; when that is absent too, the product default is folded.
 */
export function backgroundActivityFolded(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  legacyMainBackgroundFolded: boolean | undefined,
): boolean {
  const visibility = backgroundActivityPlacementVisibility(read, formFactor);
  if (visibility === 'hidden') return true;
  if (visibility === 'pinned') return false;
  return legacyMainBackgroundFolded ?? true;
}

/**
 * Build the PATCH that flips the governed leaf between fold (`hidden`) and expand (`pinned`). Returns undefined
 * for an older Hub whose recommendation does not advertise the Harmony-bound leaf.
 */
export function backgroundActivityFoldPatch(
  read: UIPlacementRead,
  formFactor: UIPlacementFormFactor,
  folded: boolean,
): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, backgroundActivityRegion, formFactor,
    BACKGROUND_ACTIVITY_PLACEMENT_ID, folded ? 'hidden' : 'pinned');
}

/** A local preview is scoped to the session that owns the edit. Only a confirmed
 * response may update the profile value used after a reconnect or downgrade. */
export interface BackgroundFoldEdit {
  readonly folded: boolean;
  readonly patch?: UIPlacementPatch;
  readonly current: () => boolean;
}

export function beginBackgroundFoldEdit(reads: UIPlacementReads, read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor, folded: boolean, owns: () => boolean): BackgroundFoldEdit | undefined {
  const active = reads.captureWriteOwner(read);
  if (!active || !owns()) return undefined;
  const patch = read ? backgroundActivityFoldPatch(read, formFactor, folded) : undefined;
  if (!patch && backgroundActivityPlacementVisibility(read, formFactor) !== undefined) return undefined;
  return { folded, patch, current: (): boolean => active() && owns() };
}

/** Older Hubs omit `main_background_folded` only for the default folded (`true`) state.
 * An omitted field must never confirm expansion (`false`), nor may another manager confirm this edit. */
export function matchesLegacyFoldReply(reply: Record<string, Object>, manager: string, folded: boolean): boolean {
  const owner = reply['manager'], value = reply['main_background_folded'];
  return (!manager || owner === undefined || owner === '' || owner === manager) &&
    (value === folded || (value === undefined && folded === true));
}

export const modelID = 'core/composer.model';
const composerActions: readonly UIPlacementOption[] = [
  { id: 'core/composer.open-attachments', label: 'attach', defaultVisibility: 'pinned' },
  { id: modelID, label: 'model', defaultVisibility: 'pinned' },
  { id: 'module/voice/dictation', label: 'phone_chat_dictation', defaultVisibility: 'pinned' },
  { id: 'core/composer.expand', label: 'phone_chat_expand_editor', defaultVisibility: 'pinned' },
  { id: 'core/composer.attach-local', label: 'conversation_layout_attach_local', defaultVisibility: 'more' },
  { id: 'core/composer.reference-file', label: 'conversation_layout_reference_file', defaultVisibility: 'more' },
  { id: 'core/composer.reference-session', label: 'conversation_layout_reference_session', defaultVisibility: 'more' },
  { id: 'core/composer.reference-knowledge', label: 'knowledge', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, menuOnly: true },
  { id: 'core/composer.reference-todo', label: 'todos', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, menuOnly: true },
  { id: 'core/composer.reference-inbox', label: 'inbox', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, menuOnly: true },
  { id: 'core/composer.ask-on-side', label: 'ask_on_side', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, menuOnly: true },
  { id: 'core/composer.mention', label: 'mention_menu_action', defaultVisibility: 'hidden', unboundVisibility: 'more', fixedOrder: true, menuOnly: true },
  { id: 'core/composer.pin-conversation-model', label: 'wave61_pick_pin_label', defaultVisibility: 'hidden', unboundVisibility: 'pinned', fixedOrder: true, visibilityOnly: true },
];

function actionOptions(section: 'messages' | 'composer'): readonly UIPlacementOption[] {
  return section === 'messages' ? messageActions : composerActions;
}

function placementRegion(section: ConversationPlacementSection, formFactor: UIPlacementFormFactor): UIPlacementRegion {
  if (section === 'header') return headerRegion(headerActions(formFactor));
  return {
    id: section === 'messages' ? 'core/message.footer' : 'core/composer.actions',
    entries: actionOptions(section).map((action: UIPlacementOption) => action.id),
    variants: [],
  };
}

// These shipped actions run on this device and have no public Hub binding.
interface DeviceChatTool {
  id: string;
  label: string;
  section: 'messages' | 'composer';
}

const deviceChatTools: readonly DeviceChatTool[] = [
  { id: 'read-aloud', label: 'read_aloud', section: 'messages' },
  { id: 'ocr', label: 'vision_ocr_extract', section: 'composer' },
  { id: 'doc_scan', label: 'vision_scan_document', section: 'composer' },
];

export function deviceChatToolRows(formFactor: UIPlacementFormFactor, hidden: readonly string[], ready: boolean): UIPlacementRow[] {
  return deviceChatTools.map((tool: DeviceChatTool): UIPlacementRow => ({
    region: placementRegion(tool.section, formFactor), id: tool.id, label: tool.label, menuOnly: true,
    visibility: hidden.includes(tool.id) ? 'hidden' : 'more', canEdit: ready, canRestore: false,
  }));
}

export function conversationActionLayout(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  section: 'messages' | 'composer', hiddenDeviceTools: readonly string[] = []): NativePlacementActions {
  const layout = nativePlacementActions(read, placementRegion(section, formFactor), formFactor, actionOptions(section), section === 'messages');
  for (const tool of deviceChatTools) {
    if (tool.section === section) layout.visibility.set(tool.id, hiddenDeviceTools.includes(tool.id) ? 'hidden' : 'more');
  }
  return layout;
}

export type ComposerModelVariant = 'full' | 'compact';
export type ComposerModelChoice = ComposerModelVariant | 'restore';
export interface ComposerModelEditor {
  variant: ComposerModelVariant;
  choices: ComposerModelChoice[];
}

export function composerModelVariant(layout: NativePlacementActions): ComposerModelVariant {
  return entryIn(layout.presentation, modelID)?.variant === 'compact' ? 'compact' : 'full';
}

const modelPinID = 'core/composer.pin-conversation-model';
const modelPinRegion: UIPlacementRegion = {
  id: 'core/composer.actions',
  entries: [modelPinID],
  variants: [],
};

/**
 * Visibility of the model-sheet conversation pin switch. An unadopted `released` leaf keeps the
 * switch visible as it shipped; only an adopted or overridden placement governs it.
 */
export function composerModelPinVisibility(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementVisibility | undefined {
  const serverResolved = findResolvedRegion(read?.resolved, harmonyPlacementScope(formFactor), modelPinRegion.id);
  if (serverResolved) {
    const entry = serverResolved.entries.find((candidate) => candidate.id === modelPinID);
    if (entry && entry.source !== 'released') return entry.visibility;
    return undefined;
  }
  if (!read) return undefined;
  return entryIn(projectUIPlacements(read.layout, read.recommendation, modelPinRegion, formFactor), modelPinID)
    ?.visibility;
}

export function composerModelEditor(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor): ComposerModelEditor | undefined {
  if (!read?.entryPresentation || !read.recommendation.digest) return undefined;
  const layout = conversationActionLayout(read, formFactor, 'composer');
  const offered = layout.presentation?.entry_choices?.find((entry: UIPlacementEntryChoices) => entry.id === modelID)?.variants;
  if (!Array.isArray(offered)) return undefined;
  const choices: ComposerModelChoice[] = [];
  if (offered.includes('full')) choices.push('full');
  if (offered.includes('compact')) choices.push('compact');
  if (!choices.length) return undefined;
  const local = scopedOverride(read, placementRegion('composer', formFactor), formFactor);
  const variant = entryIn(local, modelID)?.variant;
  if ((variant === 'full' || variant === 'compact') && choices.includes(variant)) choices.push('restore');
  return { variant: composerModelVariant(layout), choices };
}

export function composerModelVariantPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  choice: ComposerModelChoice): UIPlacementPatch | undefined {
  if (!composerModelEditor(read, formFactor)?.choices.includes(choice)) return undefined;
  const region = placementRegion('composer', formFactor);
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: region.id, id: modelID };
  const operations: UIPlacementOp[] = [];
  if (choice === 'restore') {
    operations.push({ op: 'clear_override', target, leaf: 'entry_variant' });
  } else {
    operations.push(...placementBindingOperations(read, region, formFactor, target));
    operations.push({ op: 'set_entry_variant', target, variant: choice });
  }
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

export function conversationPlacementRows(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus, section: ConversationPlacementSection): UIPlacementRow[] {
  if (section === 'header') return conversationHeaderRows(read, formFactor, status);
  return harmonyPlacementRows(read, placementRegion(section, formFactor), formFactor, status, actionOptions(section),
    conversationActionLayout(read, formFactor, section));
}

export function conversationPlacementPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  section: ConversationPlacementSection, id: string, choice: UIPlacementChoice): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, placementRegion(section, formFactor), formFactor, id, choice);
}

export function conversationPlacementReset(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  section: ConversationPlacementSection): UIPlacementPatch | undefined {
  const reset = placementResetPatch(read, placementRegion(section, formFactor), formFactor);
  if (section !== 'composer') return reset;
  const style = composerModelVariantPatch(read, formFactor, 'restore');
  if (!reset) return style;
  if (style) reset.operations.push(...style.operations);
  return reset;
}
