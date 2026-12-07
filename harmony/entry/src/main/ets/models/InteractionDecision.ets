import { Decision, DecisionField, Wire } from './Wire';
import type {
  OutboundSenderState,
  PermissionAnsweredEcho,
  SenderOption
} from '../core/OutboundSenders';
import {
  canUsePermissionOwnerPhrase,
  isPermissionEditedTextBlank,
  isPermissionTextEdited,
  MAX_DENY_REASON_LENGTH,
  outboundSenderErrorKey,
  parseSenderOptions,
  permissionAnsweredEcho,
  permissionOccurrenceKey,
  permissionOffersAlways,
  resolveOutboundSenderState
} from '../core/OutboundSenders';
import type {
  DelegatedQuestion,
  DelegatedQuestionOption,
  InteractionReansweredPayload,
  InteractionResolutionInfo
} from '../core/DelegateDecisions';

export { outboundSenderErrorKey };

export const SECRET_HANDOFF_TOOL: string = 'secret_handoff';
export const SECRET_RUN_TOOL: string = 'secret_run';
export const SECRET_HANDOFF_FEATURE: string = 'secret_handoff';
export const SECRET_RUN_ENV_FEATURE: string = 'secret_run_env';
export const SECRET_HANDOFF_REFUSED_CODE: string = 'secret_handoff_elsewhere';
export const SECRET_RUN_ENV_REFUSED_CODE: string = 'secret_run_env_elsewhere';
export const SESSION_REVIEW_TOOL: string = 'persona_session_review';
export const DELEGATED_KEPT_MAX: number = 50;

export function secretResolveFeaturesHeader(
  kind: string,
  toolName: string,
  toolInput: Record<string, Object> | undefined,
  allow: boolean,
  fromCard: boolean
): string | undefined {
  if (kind !== 'permission' || !allow || !fromCard) return undefined;
  if (toolName === SECRET_HANDOFF_TOOL) return SECRET_HANDOFF_FEATURE;
  if (toolName === SECRET_RUN_TOOL && toolInput && Wire.text(toolInput, 'delivery') === 'env') {
    return SECRET_RUN_ENV_FEATURE;
  }
  return undefined;
}

export function extractOwnerApprovalPhrase(raw: Record<string, Object>): string {
  const nested = Wire.object(raw, 'interaction');
  const ix = Object.keys(nested).length > 0 ? nested : raw;
  if (Wire.text(ix, 'kind') !== 'permission' || !Wire.bool(ix, 'owner_proposal')) return '';
  if (Wire.text(ix, 'approval_batch_id').trim()) return '';
  const phrases = ix['owner_approval_phrases'];
  if (!Array.isArray(phrases)) return '';
  for (const entry of phrases as Object[]) {
    if (typeof entry === 'string' && entry.trim().length > 0) return entry;
  }
  return '';
}

export function buildOwnerApprovalReplyBody(
  interactionId: string,
  createdAt: string,
  phrase: string,
  eventId: string
): Record<string, Object> {
  const body = Wire.payload(['text', 'client_msg_id', 'approval_reply_to'], [phrase, eventId, interactionId]);
  if (createdAt) body['approval_reply_created_at'] = createdAt;
  return body;
}

function answersInRecord(value: Object | undefined): Record<string, string> {
  const rec = Wire.record(value);
  const out: Record<string, string> = Wire.payload([], []) as Record<string, string>;
  Object.keys(rec).forEach((key: string) => {
    const val = rec[key];
    if (typeof val === 'string') out[key] = val;
  });
  return out;
}

export function parseResolutionInfo(raw: Record<string, Object>): InteractionResolutionInfo {
  const res = Wire.object(raw, 'resolution');
  const source = Object.keys(res).length > 0 ? res : raw;
  return {
    answered_by: Wire.text(source, 'answered_by'),
    reason: typeof source['reason'] === 'string' ? (source['reason'] as string) : '',
    answers: answersInRecord(source['answers'])
  };
}

export function parseDelegatedQuestions(raw: Record<string, Object>): DelegatedQuestion[] {
  const nested = Wire.object(raw, 'interaction');
  const ix = Object.keys(nested).length > 0 ? nested : raw;
  const questions: DelegatedQuestion[] = [];
  for (const row of Wire.rows(ix, 'questions')) {
    const question = Wire.text(row, 'question');
    if (!question) continue;
    const options: DelegatedQuestionOption[] = [];
    for (const opt of Wire.rows(row, 'options')) {
      const label = typeof opt['label'] === 'string' ? (opt['label'] as string) : '';
      if (!label) continue;
      const desc = typeof opt['description'] === 'string' ? (opt['description'] as string) : '';
      options.push({ label, description: desc });
    }
    questions.push({
      question,
      header: Wire.text(row, 'header'),
      multiSelect: Wire.bool(row, 'multi_select'),
      options
    });
  }
  return questions;
}

export function parseInteractionReansweredEvent(frame: Record<string, Object>): InteractionReansweredPayload | undefined {
  if (Wire.text(frame, 'type') !== 'interaction_reanswered') return undefined;
  const id = Wire.text(frame, 'id');
  if (!id) return undefined;
  const res = Wire.object(frame, 'resolution');
  return { id, answers: answersInRecord(res['answers']) };
}

export function reanswerErrorKey(status: number, code: string, userMessage: string = ''): string {
  if (status === 403) return 'delegate_error_answer_only';
  if (status === 409) return 'delegate_error_not_delegated';
  if (status === 400) return 'delegate_error_no_answer';
  if (status === 502) return userMessage || 'delegate_error_not_sent';
  if (status === 503 && code === 'assistant_offline') return 'delegate_error_assistant_offline';
  if (status === 404 && (!code || code === 'http_error')) return 'delegate_error_unsupported';
  return userMessage || 'delegate_error_failed';
}

/** A key is the value sent to a screen dialog; label is only what the person sees. */
export class InteractionChoice {
  key: string = '';
  label: string = '';
  detail: string = '';
  kind: string = 'plain';
  checked: boolean = false;
  recommended: boolean = false;
}

export function interactionPlanTitle(plan: string, fallback: string): string {
  for (const line of plan.split('\n')) {
    const title = line.trim().replace(/^[#* ]+|[#* ]+$/g, '');
    if (title) return title;
  }
  return fallback;
}

/** One field in the deliberately bounded MCP elicitation JSON Schema subset. */
export class InteractionSchemaField {
  key: string = '';
  title: string = '';
  description: string = '';
  type: string = '';
  format: string = '';
  required: boolean = false;
  secret: boolean = false;
  choices: Object[] = [];
  choiceLabels: string[] = [];
  defaultValue: Object | undefined = undefined;
  schema: Record<string, Object> = Wire.payload([], []);
}

export class InteractionValidation {
  supported: boolean = false;
  valid: boolean = false;
  content: Record<string, Object> = Wire.payload([], []);
  errors: Record<string, string> = Wire.payload([], []) as Record<string, string>;
}

const ROOT_SCHEMA_KEYS: string[] = ['type', 'properties', 'required', 'title', 'description', 'additionalProperties', '$schema'];
const FIELD_SCHEMA_KEYS: string[] = ['type', 'title', 'description', 'default', 'enum', 'enumNames', 'minLength', 'maxLength',
  'format', 'minimum', 'maximum', 'exclusiveMinimum', 'exclusiveMaximum', 'multipleOf', 'items', 'minItems', 'maxItems',
  'uniqueItems', 'writeOnly'];

function rawInteraction(request: Decision): Record<string, Object> {
  const root = Wire.parse(request.raw);
  const nested = Wire.object(root, 'interaction');
  return Object.keys(nested).length > 0 ? nested : root;
}

export function interactionRawData(request: Decision): Record<string, Object> {
  return rawInteraction(request);
}

export function interactionToolInput(request: Decision): Record<string, Object> {
  return Wire.object(rawInteraction(request), 'tool_input');
}

export function interactionIsSecretHandoff(request: Decision): boolean {
  return request.kind === 'permission' && interactionToolName(request) === SECRET_HANDOFF_TOOL;
}

export function interactionIsSecretRun(request: Decision): boolean {
  return request.kind === 'permission' && interactionToolName(request) === SECRET_RUN_TOOL;
}

export function interactionIsSessionReview(request: Decision): boolean {
  return request.kind === 'question' && interactionToolName(request) === SESSION_REVIEW_TOOL;
}

export function interactionSummary(request: Decision): string {
  return Wire.text(rawInteraction(request), 'summary').trim();
}

export function interactionReviewKind(request: Decision): string {
  return Wire.text(rawInteraction(request), 'review_kind').trim();
}

export function interactionReviewReport(request: Decision): string {
  return Wire.text(rawInteraction(request), 'review_report');
}

export function interactionReviewCount(request: Decision): number | undefined {
  const value = rawInteraction(request)['review_count'];
  return typeof value === 'number' && Number.isFinite(value as number) ? Math.trunc(value as number) : undefined;
}

export function interactionBlockingCount(request: Decision): number | undefined {
  const value = rawInteraction(request)['blocking_count'];
  return typeof value === 'number' && Number.isFinite(value as number) ? Math.trunc(value as number) : undefined;
}

export function interactionReviewerSessionId(request: Decision): string {
  return Wire.text(rawInteraction(request), 'reviewer_session_id').trim();
}

export function interactionReviewerLauncher(request: Decision): string {
  return Wire.text(rawInteraction(request), 'reviewer_launcher').trim();
}

export function interactionReviewerModel(request: Decision): string {
  return Wire.text(rawInteraction(request), 'reviewer_model').trim();
}

export function interactionReviewerLabel(request: Decision): string {
  const launcher = interactionReviewerLauncher(request);
  const model = interactionReviewerModel(request);
  if (launcher && model && model !== launcher) return launcher + ' (' + model + ')';
  return launcher || model;
}

export function interactionReviewContentHash(request: Decision): string {
  return Wire.text(rawInteraction(request), 'review_content_hash').trim();
}

export function interactionSessionReviewUid(request: Decision): string {
  const data = rawInteraction(request);
  const machine = request.machine || Wire.text(data, 'machine_id');
  const session = request.session || Wire.text(data, 'session_id');
  return [machine, session, request.id, interactionCreatedAt(request), interactionReviewContentHash(request)].join('|');
}

export function interactionSenderOptions(request: Decision): SenderOption[] {
  if (request.kind !== 'permission') return [];
  return parseSenderOptions(rawInteraction(request)['sender_options']);
}

export function interactionHasSenderOptions(request: Decision): boolean {
  return interactionSenderOptions(request).length > 0;
}

export function interactionDefaultSender(request: Decision): string {
  if (request.kind !== 'permission') return '';
  return Wire.text(rawInteraction(request), 'default_sender').trim();
}

export function interactionHasEditableText(request: Decision): boolean {
  if (request.kind !== 'permission') return false;
  const data = rawInteraction(request);
  return Wire.has(data, 'editable_text') && typeof data['editable_text'] === 'string';
}

export function interactionEditableText(request: Decision): string {
  if (!interactionHasEditableText(request)) return '';
  return Wire.text(rawInteraction(request), 'editable_text');
}

export function interactionCreatedAt(request: Decision): string {
  const outer = rawRecord(request);
  const inner = Wire.object(outer, 'interaction');
  return Wire.text(inner, 'created_at', Wire.text(outer, 'created_at'));
}

export function interactionOccurrenceKey(request: Decision): string {
  const data = rawInteraction(request);
  const machine = request.machine || Wire.text(data, 'machine_id');
  const session = request.session || Wire.text(data, 'session_id');
  return permissionOccurrenceKey(
    machine,
    session,
    request.id,
    interactionCreatedAt(request),
    interactionSenderOptions(request),
    interactionDefaultSender(request),
    interactionHasEditableText(request),
    interactionEditableText(request)
  );
}

export function interactionSenderState(
  request: Decision,
  explicitKey: string = '',
  loading: boolean = false
): OutboundSenderState {
  return resolveOutboundSenderState(
    interactionSenderOptions(request),
    interactionDefaultSender(request),
    explicitKey,
    loading,
    interactionOccurrenceKey(request)
  );
}

export function interactionRequiresCardInput(request: Decision): boolean {
  const data = rawInteraction(request);
  const tool = Wire.text(data, 'tool_name');
  if (tool === SECRET_HANDOFF_TOOL || tool === SECRET_RUN_TOOL || Wire.bool(data, 'requires_input')) return true;
  if (request.kind === 'question') {
    return !!request.contextView || Wire.rows(data, 'questions').some((question: Record<string, Object>) =>
      !!Wire.text(question, 'body').trim());
  }
  if (request.kind === 'permission' && (interactionHasSenderOptions(request) || interactionHasEditableText(request))) return true;
  return request.kind === 'permission' && request.fields.some((field: DecisionField) => field.required);
}

export function interactionAlwaysLabel(request: Decision): string {
  return Wire.text(rawInteraction(request), 'always_label').trim();
}

export function interactionOwnerApprovalPhrase(request: Decision): string {
  return extractOwnerApprovalPhrase(rawInteraction(request));
}

export function interactionReason(request: Decision): string {
  return Wire.text(rawInteraction(request), 'reason').trim();
}

export function interactionRawScreenText(request: Decision): string {
  return Wire.text(rawInteraction(request), 'screen');
}

export function interactionScreenSecret(request: Decision): boolean {
  return Wire.bool(rawInteraction(request), 'secret');
}

export function interactionHasScreenDialog(request: Decision): boolean {
  return Object.keys(screenDialog(request)).length > 0;
}

export function interactionIsDelegated(request: Decision): boolean { return Wire.bool(rawInteraction(request),'delegating'); }

/** A delegated question may still be answered by its owner. Other routed cards stay with the task supervisor until escalation. */
export function supervisorHoldsCard(kind:string, delegating:boolean):boolean {
  return delegating && kind !== 'question';
}
export function interactionSupervisorHeld(request: Decision): boolean {
  return supervisorHoldsCard(request.kind,interactionIsDelegated(request));
}

/** Main's attention tray contains questions and owner proposals that actually await the person. */
export function directUserRequest(request: Decision): boolean {
  const data = rawInteraction(request);
  if (Wire.bool(data,'delegating')) return false;
  if (request.kind === 'question') return true;
  return request.kind === 'elicitation' || request.kind === 'permission' && Wire.bool(data, 'owner_proposal');
}

function rawRecord(request: Decision): Record<string, Object> { return Wire.parse(request.raw); }

/** Permission prompts hold a tool call open. Other pending cards follow in reverse creation order. */
export function agentPendingCards(requests: Decision[], fallback?: Decision): Decision[] {
  const visible = (requests.length ? requests : fallback ? [fallback] : [])
    .filter((r: Decision) => !['resolved', 'closed', 'dismissed', 'expired', 'cancelled', 'ended'].includes(r.status));
  const dates = new Map<Decision, number>();
  for (const r of visible) {
    const outer = rawRecord(r), inner = Wire.object(outer, 'interaction');
    const time = Wire.text(inner, 'created_at', Wire.text(outer, 'created_at'));
    const stamp = Date.parse(time), fraction = time.match(/:\d{2}\.\d{3}(\d+)/);
    dates.set(r, Number.isFinite(stamp) ? stamp + (fraction ? Number('0.' + fraction[1]) : 0) : Number.NEGATIVE_INFINITY);
  }
  // Stable sorting after reversal puts the later entry first when dates are absent or identical.
  return visible.reverse().sort((a: Decision, b: Decision): number => {
    if ((a.kind === 'permission') !== (b.kind === 'permission')) return a.kind === 'permission' ? -1 : 1;
    const left = dates.get(a)!, right = dates.get(b)!;
    return left === right ? 0 : right > left ? 1 : -1;
  });
}

/** The exact tool name is protocol data; it does not use the localized card title. */
export function interactionToolName(request: Decision): string {
  return Wire.text(rawInteraction(request), 'tool_name');
}

/** Whether the Hub forbids handing this interaction card back to the computer terminal (#16534). */
export function interactionNoHandBack(request: Decision): boolean {
  const data = rawInteraction(request);
  if (Wire.bool(data, 'no_hand_back')) return true;
  if (Wire.has(data, 'can_hand_back')) return !Wire.bool(data, 'can_hand_back');
  return false;
}

/** Whether this interaction card may be handed back ("Handle in Terminal on Computer" / dismiss). */
export function interactionCanHandBack(request: Decision): boolean {
  return interactionToolName(request) !== 'ask_user' && !interactionNoHandBack(request);
}

export function interactionQuestionHeader(request:Decision, key:string):string {
  const question=Wire.rows(rawInteraction(request),'questions').find((item:Record<string,Object>) => Wire.text(item,'question')===key);
  return question ? Wire.text(question,'header') : '';
}

export type QuestionTextFormat = 'plain' | 'markdown';

export interface InteractionQuestionBody {
  body: string;
  bodyFormat: QuestionTextFormat;
}

export interface InteractionQuestionPresentation {
  format: QuestionTextFormat;
  bodies: Map<string, InteractionQuestionBody>;
}

/** Decode question presentation from the retained wire payload, keyed by the exact question text. */
export function interactionQuestionPresentation(request: Decision): InteractionQuestionPresentation {
  const bodies = new Map<string, InteractionQuestionBody>();
  if (request.kind !== 'question') return { format: 'plain', bodies };
  const data = rawInteraction(request);
  for (const question of Wire.rows(data, 'questions')) {
    const body = Wire.text(question, 'body');
    if (body.trim()) {
      bodies.set(Wire.text(question, 'question'), {
        body,
        bodyFormat: Wire.text(question, 'body_format').trim() === 'markdown' ? 'markdown' : 'plain'
      });
    }
  }
  return { format: Wire.text(data, 'format') === 'markdown' ? 'markdown' : 'plain', bodies };
}

export interface QuestionBodyDisclosure {
  height: number | undefined;
  action: 'agent_expand' | 'agent_collapse' | undefined;
}

/** The natural height accounts for wrapping, Markdown blocks and the system text size. */
export function questionBodyDisclosure(naturalHeight: number, limit: number, expanded: boolean): QuestionBodyDisclosure {
  if (naturalHeight <= 0 || !Number.isFinite(naturalHeight)) return { height: undefined, action: undefined };
  if (naturalHeight <= limit) return { height: naturalHeight, action: undefined };
  return expanded ? { height: naturalHeight, action: 'agent_collapse' } : { height: limit, action: 'agent_expand' };
}

export function interactionCardAgent(request:Decision, session:Record<string,Object>):string {
  const data=rawInteraction(request), agent=Wire.text(data,'agent'), label=Wire.text(data,'agent_label');
  if (Wire.text(data,'tool_name')==='ask_user') return 'Persona';
  if (!agent || agent==='claude') return 'Claude';
  if (agent==='codex') return 'Codex';
  if (agent==='paseo' && (!label || label.toLowerCase()==='paseo')) return Wire.text(session,'agent_label') || Wire.text(session,'launcher') || label || agent;
  return label || agent;
}

export function interactionPermissionTool(request:Decision):string {
  const data=rawInteraction(request);
  return Wire.text(data,'tool_title') || Wire.text(data,'tool_name');
}

export function interactionPermissionSubject(request:Decision):string {
  const data=rawInteraction(request), input=Wire.object(data,'tool_input'), summary=Wire.text(data,'summary').trim();
  if (summary) return summary;
  const tool=Wire.text(data,'tool_name');
  if (['secret_run','secret_handoff'].includes(tool)) return '';
  const hidden=request.fields.filter((field:DecisionField) => field.kind==='secret').map((field:DecisionField) => field.key);
  const first=tool==='Bash' ? ['command'] : ['Read','Edit','Write','MultiEdit','NotebookEdit'].includes(tool) ? ['file_path','notebook_path'] :
    tool==='WebFetch' ? ['url'] : tool==='WebSearch' ? ['query'] : [];
  for (const field of first.concat(['description','command','path','url','query','prompt'])) {
    const value=hidden.includes(field) ? '' : Wire.text(input,field);
    if (value.trim()) return value;
  }
  return Object.keys(input).filter((key:string) => !hidden.includes(key)).sort().map((key:string) => key+': '+(typeof input[key]==='string' ? String(input[key]) : JSON.stringify(input[key]))).join('\n');
}

export function interactionSessionAllowance(request:Decision):boolean {
  const data=rawInteraction(request), agent=Wire.text(data,'agent');
  if (request.kind!=='permission' || ['secret_run','secret_handoff'].includes(Wire.text(data,'tool_name'))) return false;
  if (interactionHasSenderOptions(request) || interactionHasEditableText(request)) return false;
  if (Wire.has(data,'always_honored')) return Wire.bool(data,'always_honored');
  if (agent && agent!=='claude') return !!Wire.text(data,'always_label').trim();
  return !!request.session;
}

export function interactionPermissionOffersAlways(
  request: Decision,
  editedText: string | undefined = undefined,
  denyReason: string = ''
): boolean {
  const hasSenders = interactionHasSenderOptions(request);
  const hasEditable = interactionHasEditableText(request);
  const textEdited = isPermissionTextEdited(hasEditable, interactionEditableText(request), editedText);
  return permissionOffersAlways(
    hasSenders,
    hasEditable,
    textEdited,
    denyReason.trim().length > 0,
    interactionSessionAllowance(request)
  );
}

export function interactionCanUseOwnerApprovalPhrase(
  request: Decision,
  selectedSender: string = '',
  editedText: string | undefined = undefined,
  denyReason: string = ''
): boolean {
  const phrase = interactionOwnerApprovalPhrase(request);
  if (!phrase) return false;
  const hasSenders = interactionHasSenderOptions(request);
  const hasEditable = interactionHasEditableText(request);
  const originalEditable = interactionEditableText(request);
  const textEdited = isPermissionTextEdited(hasEditable, originalEditable, editedText);
  const blankEdit = isPermissionEditedTextBlank(hasEditable, originalEditable, editedText);
  const state = interactionSenderState(request, selectedSender);
  const canAllow = state.canSend && !blankEdit && denyReason.trim().length === 0;
  return canUsePermissionOwnerPhrase(
    phrase,
    canAllow,
    hasSenders,
    interactionDefaultSender(request),
    state.selectedKey,
    textEdited
  );
}

export function interactionPermissionAnsweredEcho(request: Decision): PermissionAnsweredEcho | undefined {
  if (request.kind !== 'permission') return undefined;
  const resolution = interactionHistoryResolution(request);
  return permissionAnsweredEcho(
    interactionSenderOptions(request),
    interactionDefaultSender(request),
    resolution
  );
}

// A host-provided scope is literal text. Built-in scopes use the same descriptions as the iPhone.
export function interactionAllowanceScope(request:Decision):string {
  const data=rawInteraction(request), label=Wire.text(data,'always_label').trim();
  if (label) return label;
  const agent=Wire.text(data,'agent');
  if (agent && agent!=='claude') return '';
  const keys=Wire.strings(data,'always_keys'), tool=Wire.text(data,'tool_name');
  if (keys.length && keys.every((v:string) => v.startsWith('tool:Read(') && v.endsWith('/**)'))) return 'decision_scope_reads';
  if (keys.length && keys.every((v:string) => v.startsWith('tool:Edit(') && v.endsWith('/**)'))) return 'decision_scope_edits';
  if (!keys.length || keys.every((v:string) => v==='tool:'+tool)) return tool==='Bash' ? 'decision_scope_commands' : 'decision_scope_tool';
  return 'decision_scope_custom';
}

/** Only the assistant's own ask_user question is non-blocking in a Persona conversation. */
export function isPersonaAskUserQuestion(request: Decision, selectedKind: string): boolean {
  return selectedKind === 'conversation' && request.kind === 'question' && interactionToolName(request) === 'ask_user';
}

/** Later only collapses an open ask_user question in an editable Persona conversation. */
export function interactionCanDefer(request: Decision, selectedKind: string, readOnly: boolean, busy: boolean): boolean {
  return !readOnly && !busy && request.status === 'open' && isPersonaAskUserQuestion(request, selectedKind);
}

/** Keep every other open request blocking, even when an ask_user question precedes it. */
export function firstBlockingDecision(requests: Decision[], selectedKind: string): Decision | undefined {
  return requests.find((request: Decision): boolean =>
    !isPersonaAskUserQuestion(request, selectedKind) && !['resolved', 'closed', 'dismissed', 'expired', 'cancelled', 'ended'].includes(request.status));
}

export interface DisplayAnswerOption {
  text: string;
  recommended: boolean;
}

export interface QuestionAnswerOptionInput {
  label: string;
}

export interface QuestionAnswerItemInput {
  question: string;
  multi_select?: boolean;
  options?: QuestionAnswerOptionInput[];
}

export interface QuestionAnswerInteractionInput {
  kind: string;
  questions: QuestionAnswerItemInput[];
}

export interface QuestionAnswerOperationInput {
  action: 'pick_option' | 'advance' | 'submit';
  page: number;
  picks: Record<string, string[]>;
  other: Record<string, string>;
  sending: boolean;
  option_index?: number;
}

export interface QuestionAnswerInput {
  interaction: QuestionAnswerInteractionInput;
  operation: QuestionAnswerOperationInput;
}

export interface QuestionAnswerResolution {
  answers: Record<string, string>;
}

export interface QuestionAnswerTransition {
  allowed: boolean;
  page: number;
  picks: Record<string, string[]>;
  other: Record<string, string>;
  resolution: QuestionAnswerResolution | null;
}

export interface InteractionAnswerCoreHooks {
  projectAnswer?: (input: string) => string;
  displayAnswer?: (label: string) => string;
}

const MAX_DISPLAY_OPTION_CACHE: number = 128;
const displayOptionCache: Map<string, DisplayAnswerOption> = new Map<string, DisplayAnswerOption>();
let interactionAnswerCoreHooks: InteractionAnswerCoreHooks = {};

/** Binds optional native Rust projection hooks (`libpersona_core_ohos.so`) into `InteractionDecision`. */
export function bindInteractionAnswerCoreHooks(hooks: InteractionAnswerCoreHooks): void {
  const next: InteractionAnswerCoreHooks = {};
  if (hooks.projectAnswer) next.projectAnswer = hooks.projectAnswer;
  if (hooks.displayAnswer) next.displayAnswer = hooks.displayAnswer;
  interactionAnswerCoreHooks = next;
  displayOptionCache.clear();
}

/** Clears disposable option-label display cache on memory pressure. */
export function clearInteractionDecisionCaches(): void {
  displayOptionCache.clear();
}

function isAppleDisplayWhitespace(code: number): boolean {
  return (
    code === 0x20 ||
    code === 0x09 ||
    code === 0x00a0 ||
    code === 0x1680 ||
    (code >= 0x2000 && code <= 0x200b) ||
    code === 0x202f ||
    code === 0x205f ||
    code === 0x3000
  );
}

function isAppleAnswerWhitespace(code: number): boolean {
  return (
    isAppleDisplayWhitespace(code) ||
    code === 0x0a ||
    code === 0x0b ||
    code === 0x0c ||
    code === 0x0d ||
    code === 0x0085 ||
    code === 0x2028 ||
    code === 0x2029
  );
}

function trimDisplayLabel(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && isAppleDisplayWhitespace(text.charCodeAt(start))) start++;
  while (end > start && isAppleDisplayWhitespace(text.charCodeAt(end - 1))) end--;
  return text.slice(start, end);
}

function trimAnswerText(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && isAppleAnswerWhitespace(text.charCodeAt(start))) start++;
  while (end > start && isAppleAnswerWhitespace(text.charCodeAt(end - 1))) end--;
  return text.slice(start, end);
}

function displayAnswerOptionFallback(label: string): DisplayAnswerOption {
  const suffixes: string[] = [' (Recommended)', '(Recommended)', '（推荐）', '(推荐)'];
  for (let i = 0; i < suffixes.length; i++) {
    const suffix = suffixes[i];
    if (label.endsWith(suffix)) {
      return { text: trimDisplayLabel(label.slice(0, label.length - suffix.length)), recommended: true };
    }
  }
  return { text: label, recommended: false };
}

/**
 * Display-only suffix removal matching `persona_core::answer::display`.
 * Delegates to `libpersona_core_ohos.so` (`coreDisplayAnswer`) when registered.
 */
export function displayAnswerOption(label: string): DisplayAnswerOption {
  const cached = displayOptionCache.get(label);
  if (cached !== undefined) {
    return { text: cached.text, recommended: cached.recommended };
  }
  const hook = interactionAnswerCoreHooks.displayAnswer;
  let resolved: DisplayAnswerOption | undefined;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(label)) as Record<string, Object>;
      if (typeof parsed?.['text'] === 'string' && typeof parsed?.['recommended'] === 'boolean') {
        resolved = { text: parsed['text'] as string, recommended: parsed['recommended'] as boolean };
      }
    } catch (_) {}
  }
  const entry = resolved ?? displayAnswerOptionFallback(label);
  if (displayOptionCache.size >= MAX_DISPLAY_OPTION_CACHE) {
    const oldest: string | undefined = displayOptionCache.keys().next().value;
    if (oldest !== undefined) displayOptionCache.delete(oldest);
  }
  displayOptionCache.set(label, entry);
  return { text: entry.text, recommended: entry.recommended };
}

/** Display only. The original label is the answer sent to the asking agent. */
export function recommendedOptionTitle(value: string): string | undefined {
  const display = displayAnswerOption(value);
  return display.recommended ? display.text : undefined;
}

function clonePicksRecord(source: Record<string, string[]>): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  const keys = Object.keys(source);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const values = source[key];
    if (Array.isArray(values)) {
      const unique: string[] = [];
      for (let j = 0; j < values.length; j++) {
        if (!unique.includes(values[j])) unique.push(values[j]);
      }
      unique.sort();
      out[key] = unique;
    }
  }
  return out;
}

function cloneStringRecord(source: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  const keys = Object.keys(source);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    out[key] = source[key];
  }
  return out;
}

function resolveQuestionAnswerFallback(
  question: QuestionAnswerItemInput,
  picks: Record<string, string[]>,
  other: Record<string, string>
): string | undefined {
  const rawOther = other[question.question];
  if (typeof rawOther === 'string') {
    const custom = trimAnswerText(rawOther);
    if (custom.length > 0) return custom;
  }
  const picked = picks[question.question];
  if (!picked || picked.length === 0) return undefined;
  const options = question.options || [];
  const ordered: string[] = [];
  for (let i = 0; i < options.length; i++) {
    const label = options[i].label;
    if (picked.includes(label)) ordered.push(label);
  }
  return ordered.join(', ');
}

function projectQuestionAnswerFallback(input: QuestionAnswerInput): QuestionAnswerTransition | undefined {
  if (input.interaction.kind !== 'question') return undefined;
  const questions = input.interaction.questions || [];
  const op = input.operation;
  const next: QuestionAnswerTransition = {
    allowed: false,
    page: op.page,
    picks: clonePicksRecord(op.picks || {}),
    other: cloneStringRecord(op.other || {}),
    resolution: null
  };
  if (op.sending) return next;
  if (op.action === 'pick_option') {
    if (op.page < 0 || op.page >= questions.length) return undefined;
    const question = questions[op.page];
    const options = question.options || [];
    if (op.option_index === undefined || op.option_index < 0 || op.option_index >= options.length) return undefined;
    const label = options[op.option_index].label;
    next.allowed = true;
    const current = next.picks[question.question] ? next.picks[question.question].slice() : [];
    if (question.multi_select === true) {
      const idx = current.indexOf(label);
      if (idx >= 0) current.splice(idx, 1);
      else current.push(label);
      current.sort();
      next.picks[question.question] = current;
      return next;
    }
    next.picks[question.question] = [label];
    next.other[question.question] = '';
    if (questions.length > 1) {
      next.page = Math.min(op.page + 1, questions.length - 1);
      return next;
    }
  } else {
    if (op.page < 0 || op.page >= questions.length) return undefined;
    const question = questions[op.page];
    if (resolveQuestionAnswerFallback(question, next.picks, next.other) === undefined) return next;
    next.allowed = true;
    let allAnswered = true;
    for (let i = 0; i < questions.length; i++) {
      if (resolveQuestionAnswerFallback(questions[i], next.picks, next.other) === undefined) {
        allAnswered = false;
        break;
      }
    }
    if (op.action === 'advance' && op.page + 1 < questions.length && !allAnswered) {
      next.page = op.page + 1;
      return next;
    }
  }
  for (let i = 0; i < questions.length; i++) {
    if (resolveQuestionAnswerFallback(questions[i], next.picks, next.other) === undefined) {
      next.page = i;
      return next;
    }
  }
  const answers: Record<string, string> = {};
  for (let i = 0; i < questions.length; i++) {
    const resolved = resolveQuestionAnswerFallback(questions[i], next.picks, next.other);
    if (resolved === undefined) return undefined;
    answers[questions[i].question] = resolved;
  }
  next.resolution = { answers };
  return next;
}

function isPlainJsonObject(value: Object | undefined | null): boolean {
  return value !== undefined && value !== null && typeof value === 'object' && !Array.isArray(value);
}

/**
 * Pure question-answer state transition matching `persona_core::answer::project`.
 * Delegates to `libpersona_core_ohos.so` (`coreProjectAnswer`) when registered.
 * Returns `undefined` when the core reports a semantic no-transition error; falls back to TS on bridge errors.
 */
export function projectQuestionAnswer(input: QuestionAnswerInput): QuestionAnswerTransition | undefined {
  const hook = interactionAnswerCoreHooks.projectAnswer;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify(input))) as Record<string, Object>;
      if (parsed &&
          typeof parsed['allowed'] === 'boolean' &&
          typeof parsed['page'] === 'number' &&
          isPlainJsonObject(parsed['picks']) &&
          isPlainJsonObject(parsed['other'])) {
        return parsed as Object as QuestionAnswerTransition;
      }
    } catch (error) {
      const msg = error instanceof Error ? error.message : String(error);
      if (msg.includes('no transition')) return undefined;
    }
  }
  return projectQuestionAnswerFallback(input);
}

/** Projects one question-form action on a `Decision` via `coreProjectAnswer`. */
export function projectDecisionQuestionStep(
  request: Decision,
  operation: QuestionAnswerOperationInput
): QuestionAnswerTransition | undefined {
  const data = rawInteraction(request);
  const questions: QuestionAnswerItemInput[] = Wire.rows(data, 'questions').map(
    (question: Record<string, Object>): QuestionAnswerItemInput => ({
      question: Wire.text(question, 'question'),
      multi_select: Wire.bool(question, 'multi_select'),
      options: Wire.rows(question, 'options').map(
        (opt: Record<string, Object>): QuestionAnswerOptionInput => ({ label: Wire.text(opt, 'label') })
      )
    })
  );
  return projectQuestionAnswer({
    interaction: { kind: request.kind, questions },
    operation
  });
}

function decisionField(key: string, title: string, required: boolean, kind: string, choices: string[] = []): DecisionField {
  const field = new DecisionField();
  field.key = key; field.title = title; field.required = required; field.kind = kind; field.choices = choices;
  return field;
}

function schemaProperties(schema: Record<string, Object>): Record<string, Object> {
  return Wire.object(schema, 'properties');
}

function schemaEnum(schema: Record<string, Object>): Object[] {
  const value = schema['enum'];
  if (!Array.isArray(value)) return [];
  return (value as Object[]).filter((item: Object) => item !== null && typeof item !== 'object');
}

function schemaChoiceLabels(schema: Record<string, Object>, choices: Object[]): string[] {
  const values = schema['enumNames'];
  if (!Array.isArray(values)) return choices.map((item: Object) => String(item));
  const labels = (values as Object[]).map((item: Object) => typeof item === 'string' ? item as string : '');
  return choices.map((item: Object, index: number) => labels[index] || String(item));
}

function schemaRequired(schema: Record<string, Object>): string[] {
  return Wire.strings(schema, 'required');
}

function schemaFields(request: Decision): InteractionSchemaField[] {
  const schema = Wire.object(Wire.object(rawInteraction(request), 'elicitation'), 'requested_schema');
  const properties = schemaProperties(schema), required = schemaRequired(schema), result: InteractionSchemaField[] = [];
  Object.keys(properties).forEach((key: string) => {
    const item = Wire.record(properties[key]);
    const field = new InteractionSchemaField();
    field.key = key;
    field.title = Wire.text(item, 'title', key);
    field.description = Wire.text(item, 'description');
    field.type = Wire.text(item, 'type');
    field.format = Wire.text(item, 'format');
    field.required = required.includes(key);
    field.secret = Wire.bool(item, 'writeOnly') || field.format === 'password';
    field.schema = item;
    field.defaultValue = item['default'];
    if (field.type === 'array') {
      const arrayItem = Wire.object(item, 'items');
      field.choices = schemaEnum(arrayItem);
      field.choiceLabels = schemaChoiceLabels(arrayItem, field.choices);
    } else {
      field.choices = schemaEnum(item);
      field.choiceLabels = schemaChoiceLabels(item, field.choices);
    }
    result.push(field);
  });
  return result;
}

function supportedField(schema: Record<string, Object>): boolean {
  if (Object.keys(schema).some((key: string) => !FIELD_SCHEMA_KEYS.includes(key))) return false;
  if (['minLength', 'maxLength', 'minItems', 'maxItems'].some((key: string) =>
    Wire.has(schema, key) && (!Number.isInteger(schema[key] as number) || (schema[key] as number) < 0))) return false;
  if (['minimum', 'maximum', 'exclusiveMinimum', 'exclusiveMaximum', 'multipleOf'].some((key: string) =>
    Wire.has(schema, key) && (typeof schema[key] !== 'number' || !Number.isFinite(schema[key] as number)))) return false;
  if (['writeOnly', 'uniqueItems'].some((key: string) => Wire.has(schema, key) && typeof schema[key] !== 'boolean')) return false;
  if (!['', 'email', 'uri', 'date', 'date-time', 'password'].includes(Wire.text(schema, 'format'))) return false;
  const enumValue = schema['enum'];
  if (enumValue !== undefined && (!Array.isArray(enumValue) || (enumValue as Object[]).length === 0 ||
    (enumValue as Object[]).some((item: Object) => item === null || typeof item === 'object'))) return false;
  const type = Wire.text(schema, 'type');
  if (['string', 'number', 'integer', 'boolean'].includes(type)) return true;
  if (type !== 'array') return false;
  const item = Wire.object(schema, 'items');
  return Wire.text(item, 'type') === 'string' && Array.isArray(item['enum']) && supportedField(item);
}

function supportedSchema(schema: Record<string, Object>): boolean {
  if (Wire.text(schema, 'type') !== 'object' || !Array.isArray(schema['required']) && Wire.has(schema, 'required')) return false;
  if (!Wire.has(schema, 'properties') || Array.isArray(schema['properties'])) return false;
  if (Object.keys(schema).some((key: string) => !ROOT_SCHEMA_KEYS.includes(key))) return false;
  const properties = schemaProperties(schema), required = schemaRequired(schema);
  if (required.length !== (Array.isArray(schema['required']) ? (schema['required'] as Object[]).length : 0)) return false;
  if (required.some((key: string) => !Object.keys(properties).includes(key))) return false;
  return Object.keys(properties).every((key: string) => supportedField(Wire.record(properties[key])));
}

function requestStatus(request: Decision): string {
  const outer = rawRecord(request);
  return Wire.text(outer, 'status', request.status);
}

function screenDialog(request: Decision): Record<string, Object> {
  return Wire.object(rawInteraction(request), 'dialog');
}

function screenOptionKind(label: string, supplied: string): string {
  if (supplied) return supplied;
  const lowered = label.toLowerCase();
  if (lowered.startsWith('type something')) return 'type_something';
  if (lowered.startsWith('chat about this')) return 'chat';
  return 'plain';
}

function optionFrom(data: Record<string, Object>): InteractionChoice {
  const choice = new InteractionChoice();
  choice.key = Wire.text(data, 'key');
  choice.label = Wire.text(data, 'label');
  choice.detail = Wire.text(data, 'detail', Wire.text(data, 'description'));
  choice.kind = screenOptionKind(choice.label, Wire.text(data, 'kind'));
  choice.checked = Wire.bool(data, 'checked');
  choice.recommended = recommendedOptionTitle(choice.label) !== undefined;
  return choice;
}

function fallbackScreenOptions(request: Decision): InteractionChoice[] {
  const lines = Wire.text(rawInteraction(request), 'screen').split('\n');
  const rows: InteractionChoice[] = [];
  lines.forEach((line: string, index: number) => {
    const match = /^\s*(?:[❯>]\s*)?([1-9])\.\s+(.+)$/.exec(line);
    if (match) {
      const row = new InteractionChoice();
      row.key = match[1]; row.label = match[2].trim(); row.kind = screenOptionKind(row.label, '');
      row.recommended = recommendedOptionTitle(row.label) !== undefined; rows.push(row);
    }
  });
  let start = -1;
  rows.forEach((row: InteractionChoice, index: number) => { if (row.key === '1') start = index; });
  if (start < 0) return [];
  const result: InteractionChoice[] = [rows[start]];
  for (let index = start + 1; index < rows.length; index++) {
    if (Number(rows[index].key) !== Number(result[result.length - 1].key) + 1) break;
    result.push(rows[index]);
  }
  return result.length > 1 ? result : [];
}

function questionOptions(data: Record<string, Object>, key: string): InteractionChoice[] {
  const question = Wire.rows(data, 'questions').find((item: Record<string, Object>) => Wire.text(item, 'question') === key);
  if (!question) return [];
  return Wire.rows(question, 'options').map((item: Record<string, Object>) => {
    const choice = optionFrom(item);
    choice.key = choice.label;
    choice.kind = Wire.text(item, 'action');
    return choice;
  });
}

function hasValue(values: Record<string, Object>, key: string): boolean {
  return Wire.has(values, key) && values[key] !== undefined && values[key] !== null;
}

function equalJson(left: Object, right: Object): boolean { return JSON.stringify(left) === JSON.stringify(right); }

function validDate(value: string): boolean {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) return false;
  const year = Number(match[1]), month = Number(match[2]), day = Number(match[3]);
  if (month < 1 || month > 12) return false;
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return day >= 1 && day <= days[month - 1];
}

function validDateTime(value: string): boolean {
  const match = /^(\d{4}-\d{2}-\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-](\d{2}):(\d{2}))$/i.exec(value);
  if (!match || !validDate(match[1])) return false;
  const hour = Number(match[2]), minute = Number(match[3]), second = Number(match[4]);
  if (hour >= 24 || minute >= 60 || second >= 60) return false;
  if (match[5].toUpperCase() === 'Z') return true;
  return Number(match[6]) < 24 && Number(match[7]) < 60;
}

function schemaError(field: InteractionSchemaField, value: Object): boolean {
  const schema = field.schema;
  if (field.type === 'string') {
    if (typeof value !== 'string') return true;
    const text = value as string, length = Array.from(text).length;
    if (Wire.has(schema, 'minLength') && length < Wire.number(schema, 'minLength')) return true;
    if (Wire.has(schema, 'maxLength') && length > Wire.number(schema, 'maxLength')) return true;
    if (field.format === 'email' && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(text)) return true;
    if (field.format === 'uri' && !/^[A-Za-z][A-Za-z0-9+.-]*:[^\s]*$/.test(text)) return true;
    if (field.format === 'date' && !validDate(text)) return true;
    if (field.format === 'date-time' && !validDateTime(text)) return true;
  } else if (field.type === 'number' || field.type === 'integer') {
    if (typeof value !== 'number' || !Number.isFinite(value as number)) return true;
    const number = value as number;
    if (field.type === 'integer' && !Number.isInteger(number)) return true;
    if (Wire.has(schema, 'minimum') && number < Wire.number(schema, 'minimum')) return true;
    if (Wire.has(schema, 'maximum') && number > Wire.number(schema, 'maximum')) return true;
    if (Wire.has(schema, 'exclusiveMinimum') && number <= Wire.number(schema, 'exclusiveMinimum')) return true;
    if (Wire.has(schema, 'exclusiveMaximum') && number >= Wire.number(schema, 'exclusiveMaximum')) return true;
    if (Wire.has(schema, 'multipleOf')) {
      const multiple = Wire.number(schema, 'multipleOf');
      const quotient = number / multiple;
      if (multiple <= 0 || Math.abs(quotient - Math.round(quotient)) >= 1e-9 * Math.max(1, Math.abs(quotient))) return true;
    }
  } else if (field.type === 'boolean') {
    if (typeof value !== 'boolean') return true;
  } else if (field.type === 'array') {
    if (!Array.isArray(value)) return true;
    const values = value as Object[];
    if (values.some((entry: Object) => typeof entry !== 'string' || !field.choices.some((choice: Object) => equalJson(choice, entry)))) return true;
    if (values.some((entry: Object, index: number) => values.slice(0, index).some((other: Object) => equalJson(entry, other)))) return true;
    if (Wire.has(schema, 'minItems') && values.length < Wire.number(schema, 'minItems')) return true;
    if (Wire.has(schema, 'maxItems') && values.length > Wire.number(schema, 'maxItems')) return true;
  } else return true;
  if (field.type !== 'array' && field.choices.length > 0 && !field.choices.some((choice: Object) => equalJson(choice, value))) return true;
  return false;
}

function convertedValue(field: InteractionSchemaField, value: Object): Object | undefined {
  if (field.type === 'number' || field.type === 'integer') {
    const text = String(value).trim();
    if (typeof value !== 'number' && !text) return undefined;
    if (typeof value !== 'number' && !/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(text)) return undefined;
    const parsed = typeof value === 'number' ? value as number : Number(text);
    if (!Number.isFinite(parsed)) return undefined;
    return schemaError(field, parsed) ? undefined : parsed;
  }
  return schemaError(field, value) ? undefined : value;
}

function historyResolution(request: Decision): Record<string, Object> {
  if (request.resolution && Object.keys(request.resolution).length > 0) {
    return request.resolution;
  }
  return Wire.object(rawRecord(request), 'resolution');
}

/** Convert an incoming event or a history record into the existing Wire.Decision model. */
export function decodeInteractionDecision(input: Record<string, Object>): Decision {
  const data = Wire.object(input, 'interaction');
  const interaction = Object.keys(data).length > 0 ? data : input;
  const decision = new Decision();
  decision.id = Wire.text(interaction, 'id');
  decision.machine = Wire.text(interaction, 'machine_id');
  decision.session = Wire.text(interaction, 'session_id');
  decision.kind = Wire.text(interaction, 'kind');
  decision.prompt = Wire.text(interaction, 'summary', Wire.text(interaction, 'plan', Wire.text(interaction, 'prompt', Wire.text(interaction, 'question'))));
  if (decision.kind === 'elicitation') decision.prompt = Wire.text(Wire.object(interaction, 'elicitation'), 'message', decision.prompt);
  decision.status = Wire.text(input, 'status', Wire.text(interaction, 'status', 'open'));
  decision.raw = JSON.stringify(input);
  if (decision.kind === 'question') {
    const context = Wire.object(interaction, 'context_view');
    if (Object.keys(context).length > 0) decision.contextView = context;
    decision.fields = Wire.rows(interaction, 'questions').map((question: Record<string, Object>) =>
      decisionField(Wire.text(question, 'question'), Wire.text(question, 'question'), true,
        Wire.bool(question, 'multi_select') ? 'multi_choice' : 'choice', Wire.rows(question, 'options').map((option: Record<string, Object>) => Wire.text(option, 'label'))));
  } else if (decision.kind === 'permission') {
    decision.fields = Wire.rows(interaction, 'fields').map((source: Record<string, Object>) =>
      decisionField(Wire.text(source, 'key'), Wire.text(source, 'label', Wire.text(source, 'key')), !Wire.bool(source, 'optional'),
        Wire.bool(source, 'secret') ? 'secret' : 'text'));
  } else if (decision.kind === 'screen') {
    decision.revision = Wire.text(Wire.object(interaction, 'dialog'), 'rev');
    decision.options = interactionScreenOptions(decision).map((option: InteractionChoice) => option.label);
  } else if (decision.kind === 'elicitation') {
    decision.fields = schemaFields(decision).map((field: InteractionSchemaField) =>
      decisionField(field.key, field.title, field.required, field.type === 'array' ? 'multi_choice' : field.secret ? 'secret' : field.type,
        field.choiceLabels));
  }
  return decision;
}

/** Full question metadata, including descriptions and exact answer labels. */
export function interactionQuestionOptions(request: Decision, question: string): InteractionChoice[] {
  return questionOptions(rawInteraction(request), question);
}

/** Screen options retain the key shown by the terminal separately from the user-facing label. */
export function interactionScreenOptions(request: Decision): InteractionChoice[] {
  const dialog = screenDialog(request);
  const options = Wire.rows(dialog, 'options');
  if (options.length > 0) return options.map((item: Record<string, Object>) => optionFrom(item));
  return fallbackScreenOptions(request);
}

export function interactionScreenMulti(request: Decision): boolean { return Wire.bool(screenDialog(request), 'multi'); }
export function interactionScreenSubmitLabel(request: Decision): string { return Wire.text(screenDialog(request), 'submit', 'submit'); }
export function interactionScreenQuestion(request: Decision): string { return Wire.text(screenDialog(request), 'question', request.prompt); }
export function interactionSkipReason(request: Decision): string {
  if (Wire.bool(rawInteraction(request), 'can_cancel')) return '';
  if (request.kind === 'plan') return 'decision_skip_plan';
  if (request.kind === 'permission') return 'decision_skip_permission';
  if (request.kind === 'screen') {
    return Object.keys(Wire.object(screenDialog(request), 'command_ask')).length ? 'decision_skip_permission' : 'decision_skip_terminal';
  }
  return '';
}
export function interactionScreenCanCancel(request: Decision): boolean { return request.kind === 'question' && Wire.bool(rawInteraction(request), 'can_cancel'); }

export function interactionSchemaFields(request: Decision): InteractionSchemaField[] { return schemaFields(request); }

export function interactionElicitationSupported(request: Decision): boolean {
  if (request.kind !== 'elicitation' || Wire.text(Wire.object(rawInteraction(request), 'elicitation'), 'mode') !== 'form') return false;
  return supportedSchema(Wire.object(Wire.object(rawInteraction(request), 'elicitation'), 'requested_schema'));
}

export function interactionElicitationMessage(request: Decision): string {
  return Wire.text(Wire.object(rawInteraction(request), 'elicitation'), 'message', request.prompt);
}

export function interactionElicitationMode(request: Decision): string {
  return Wire.text(Wire.object(rawInteraction(request), 'elicitation'), 'mode');
}

export function interactionPermissionFieldPlaceholder(request: Decision, key: string): string {
  const field = Wire.rows(rawInteraction(request), 'fields').find((item: Record<string, Object>) => Wire.text(item, 'key') === key);
  return field ? Wire.text(field, 'placeholder', Wire.text(field, 'label', key)) : key;
}

export function interactionElicitationDefaults(request: Decision): Record<string, Object> {
  const values = Wire.payload([], []);
  schemaFields(request).forEach((field: InteractionSchemaField) => {
    if (!field.secret && field.defaultValue !== undefined) values[field.key] = field.defaultValue;
  });
  return values;
}

export function validateInteractionElicitation(request: Decision, values: Record<string, Object>): InteractionValidation {
  const result = new InteractionValidation();
  result.supported = interactionElicitationSupported(request);
  if (!result.supported) return result;
  schemaFields(request).forEach((field: InteractionSchemaField) => {
    if (!hasValue(values, field.key)) {
      if (field.required) result.errors[field.key] = 'required';
      return;
    }
    const converted = convertedValue(field, values[field.key]);
    if (converted === undefined) result.errors[field.key] = 'invalid';
    else result.content[field.key] = converted;
  });
  result.valid = Object.keys(result.errors).length === 0;
  return result;
}

/** Exact URL safe to open; user-info and non-HTTP(S) schemes are refused. */
export function interactionElicitationUrl(request: Decision): string {
  const elicitation = Wire.object(rawInteraction(request), 'elicitation');
  if (Wire.text(elicitation, 'mode') !== 'url') return '';
  const raw = Wire.text(elicitation, 'url').trim();
  if (!raw || raw.length > 8192 || /[\\\r\n]/.test(raw)) return '';
  const match = /^(https?):\/\/([^/?#\s]+)(?:[/?#].*)?$/i.exec(raw);
  if (!match || match[2].includes('@')) return '';
  const authority = match[2], portMatch = /:(\d+)$/.exec(authority);
  if (authority.includes(':') && !authority.startsWith('[') && !portMatch) return '';
  if (portMatch && Number(portMatch[1]) > 65535) return '';
  const hostname = authority.replace(/:\d+$/, '').replace(/^\[|\]$/g, '');
  return hostname ? raw : '';
}

export function recordedPlanMode(request:Decision):string {
  const mode=Wire.text(rawInteraction(request),'plan_then');
  return ['default','acceptEdits','auto','bypassPermissions'].includes(mode) ? mode : '';
}

export function interactionIsOpen(request: Decision): boolean {
  return !!request.id && request.status === 'open' && requestStatus(request) === 'open';
}

export function interactionCanSubmit(request: Decision, readOnly: boolean = false): boolean {
  return !readOnly && interactionIsOpen(request) && !interactionSupervisorHeld(request);
}

/** Build the documented proto.Resolution JSON body. Screen labels are resolved to keys before the request is sent. */
export function interactionResolution(request: Decision, action: string, values: Record<string, Object>, expectedRevision: string = request.revision): Record<string, Object> {
  if (!interactionCanSubmit(request)) throw new Error('not_pending');
  const data = rawInteraction(request);
  if (action === 'dismiss') {
    if (!interactionCanHandBack(request)) throw new Error('unsupported');
    return Wire.payload(['dismiss'], [true]);
  }
  if (request.kind === 'question') {
    if (action === 'cancel') {
      if (!Wire.bool(data, 'can_cancel')) throw new Error('unsupported');
      return Wire.payload(['cancel'], [true]);
    }
    const questions = Wire.rows(data, 'questions');
    if (questions.length === 0) throw new Error('request_updated');
    const other: Record<string, string> = {};
    const mappedQuestions: QuestionAnswerItemInput[] = questions.map(
      (question: Record<string, Object>): QuestionAnswerItemInput => {
        const key = Wire.text(question, 'question');
        if (hasValue(values, key)) other[key] = String(values[key]);
        return {
          question: key,
          multi_select: Wire.bool(question, 'multi_select'),
          options: Wire.rows(question, 'options').map(
            (opt: Record<string, Object>): QuestionAnswerOptionInput => ({ label: Wire.text(opt, 'label') })
          )
        };
      }
    );
    const transition = projectQuestionAnswer({
      interaction: { kind: 'question', questions: mappedQuestions },
      operation: { action: 'submit', page: 0, picks: {}, other, sending: false }
    });
    const projectedAnswers = transition?.allowed ? transition.resolution?.answers : undefined;
    if (!projectedAnswers || Object.keys(projectedAnswers).length !== questions.length) {
      throw new Error('required');
    }
    const answers = Wire.payload([], []);
    questions.forEach((question: Record<string, Object>) => {
      const key = Wire.text(question, 'question');
      const resolved = projectedAnswers[key];
      if (typeof resolved === 'string' && resolved.length > 0) answers[key] = resolved;
    });
    if (Object.keys(answers).length !== questions.length) throw new Error('required');
    return Wire.payload(['answers'], [answers]);
  }
  if (request.kind === 'plan') {
    if (action !== 'approve' && action !== 'deny' && action !== 'reject') throw new Error('unsupported');
    const approved = action === 'approve';
    const body = Wire.payload(['approve'], [approved]);
    const mode=Wire.text(values,'mode'), recorded=recordedPlanMode(request);
    if (approved && mode) {
      if (recorded ? mode!==recorded : !['bypassPermissions','acceptEdits'].includes(mode)) throw new Error('request_updated');
      body['mode']=mode;
    }
    if (!approved) body['feedback'] = Wire.text(values, 'feedback');
    return body;
  }
  if (request.kind === 'permission') {
    const tool = Wire.text(data, 'tool_name');
    if (tool === 'secret_handoff') {
      const alwaysHandoff = action === 'allow_always';
      if (alwaysHandoff && !Wire.text(data, 'always_label').trim()) throw new Error('unsupported');
      if (!alwaysHandoff && action !== 'allow' && action !== 'approve' && action !== 'deny') throw new Error('unsupported');
      const allowed = alwaysHandoff || action === 'allow' || action === 'approve';
      if (allowed && Wire.rows(Wire.object(data, 'tool_input'), 'variables').filter((row: Record<string, Object>) => !!Wire.text(row, 'name')).length === 0) {
        throw new Error('required');
      }
      const body = Wire.payload(['allow'], [allowed]);
      if (alwaysHandoff) body['always'] = true;
      return body;
    }
    const senderOptions = interactionSenderOptions(request);
    const hasSenders = senderOptions.length > 0;
    const defaultSender = interactionDefaultSender(request);
    const hasEditable = interactionHasEditableText(request);
    const originalEditable = interactionEditableText(request);
    const rawEditedText = typeof values['edited_text'] === 'string' ? (values['edited_text'] as string) : undefined;
    const textEdited = isPermissionTextEdited(hasEditable, originalEditable, rawEditedText);
    const rawSelectedSender = typeof values['selected_sender'] === 'string' ? (values['selected_sender'] as string).trim() : '';

    const sessionAllowance=action==='allow_session';
    if (sessionAllowance) {
      if (!interactionSessionAllowance(request) || hasSenders || hasEditable || textEdited || !!rawSelectedSender ||
        (!hasEditable && values['edited_text'] !== undefined)) {
        throw new Error('unsupported');
      }
    }
    if (!sessionAllowance && action !== 'allow' && action !== 'approve' && action !== 'deny') throw new Error('unsupported');
    const allowed = sessionAllowance || action === 'allow' || action === 'approve';
    const body = Wire.payload(['allow'], [allowed]);
    if (sessionAllowance) body['always']=true;
    if (allowed) {
      const fields = Wire.rows(data, 'fields'), filled = Wire.payload([], []);
      fields.forEach((field: Record<string, Object>) => {
        const key = Wire.text(field, 'key'), value = values[key];
        if (hasValue(values, key) && String(value).trim()) filled[key] = String(value);
        else if (!Wire.bool(field, 'optional')) throw new Error('required');
      });
      if (tool === 'secret_run' && fields.length === 0) throw new Error('required');
      if (fields.length > 0) body['values'] = filled;
      if (!sessionAllowance) {
        if (hasSenders) {
          const candidateKey = Wire.has(values, 'selected_sender') ? rawSelectedSender : defaultSender;
          if (!candidateKey) throw new Error('invalid_sender_selection');
          const matched = senderOptions.find((opt: SenderOption) => opt.key === candidateKey);
          if (!matched || matched.disabled) throw new Error('invalid_sender_selection');
          body['selected_sender'] = matched.key;
        } else if (rawSelectedSender) {
          throw new Error('unsupported');
        }
        if (hasEditable) {
          if (textEdited) {
            if (fields.length > 0) throw new Error('unsupported');
            const editedCandidate = rawEditedText || '';
            if (!editedCandidate.trim()) throw new Error('required');
            body['edited_text'] = editedCandidate;
          }
        } else if (values['edited_text'] !== undefined) {
          throw new Error('unsupported');
        }
      }
    } else if (tool !== 'secret_run') {
      const reason = (Wire.text(values, 'message') || Wire.text(values, 'feedback')).trim();
      if (reason.length > MAX_DENY_REASON_LENGTH) throw new Error('invalid_deny_reason');
      if (reason) body['message'] = reason;
    }
    return body;
  }
  if (request.kind === 'screen') {
    const dialog = screenDialog(request), revision = Wire.text(dialog, 'rev');
    if (revision && (request.revision !== revision || expectedRevision !== revision)) throw new Error('request_updated');
    if (action === 'keys') {
      const keys = Wire.strings(values, 'keys');
      if (keys.length === 0) throw new Error('required');
      const body = Wire.payload(['keys'], [keys]);
      const rawText = typeof values['text'] === 'string' ? (values['text'] as string) : '';
      if (rawText.length > 0) body['text'] = rawText;
      return body;
    }
    if (action === 'submit') {
      if (!Wire.bool(dialog, 'multi')) throw new Error('unsupported');
      const selected = Wire.strings(values, 'options');
      const allowed = interactionScreenOptions(request).filter((item: InteractionChoice) => item.kind === 'plain').map((item: InteractionChoice) => item.key);
      if (selected.some((key: string) => !allowed.includes(key))) throw new Error('request_updated');
      if (selected.length === 0 && !Wire.text(values, 'text').trim()) throw new Error('required');
      const body = Wire.payload(['options'], [selected]);
      const text = Wire.text(values, 'text').trim(); if (text) body['text'] = text;
      return body;
    }
    const choice = interactionScreenOptions(request).find((item: InteractionChoice) => item.key === action || item.label === action);
    if (!choice || !choice.key) throw new Error('request_updated');
    if (choice.kind === 'unknown') throw new Error('unsupported');
    const typed = Wire.text(values, 'text').trim();
    if (choice.kind === 'type_something' && !typed) throw new Error('required');
    if (dialog && Object.keys(dialog).length > 0) {
      const body = Wire.payload(['option'], [choice.key]); if (choice.kind === 'type_something') body['text'] = typed;
      return body;
    }
    if (choice.kind === 'type_something') return Wire.payload(['pre_keys', 'text', 'keys'], [[choice.key, 'ctrl+e', 'ctrl+u'], typed, ['enter']]);
    return Wire.payload(['keys'], [[choice.key]]);
  }
  if (request.kind === 'elicitation') {
    const elicitation = Wire.object(data, 'elicitation'), mode = Wire.text(elicitation, 'mode');
    if (!['accept', 'decline', 'cancel'].includes(action)) throw new Error('unsupported');
    if (action !== 'accept') return Wire.payload(['action'], [action]);
    if (mode === 'url') {
      const target = interactionElicitationUrl(request);
      if (!target || Wire.text(values, 'opened_url') !== target) throw new Error('required');
      return Wire.payload(['action'], ['accept']);
    }
    if (mode !== 'form') throw new Error('unsupported');
    const validation = validateInteractionElicitation(request, values);
    if (!validation.valid) throw new Error(validation.supported ? 'required' : 'unsupported');
    return Wire.payload(['action', 'content'], ['accept', validation.content]);
  }
  throw new Error('unsupported');
}

/** A redacted, localized-neutral outcome for history; it never exposes secret permission/form values. */
export function interactionHistoryResolution(request: Decision): Record<string, Object> {
  const result = historyResolution(request), safe = Wire.payload([], []);
  if (request.kind === 'question') {
    const answers = Wire.object(result, 'answers');
    Object.keys(answers).forEach((key: string) => { if (typeof answers[key] === 'string') safe[key] = answers[key]; });
  } else if (request.kind === 'plan') {
    if (Wire.has(result, 'approve')) safe['approve'] = result['approve'];
    if (Wire.text(result, 'feedback')) safe['feedback'] = Wire.text(result, 'feedback');
  } else if (request.kind === 'permission') {
    if (Wire.has(result, 'allow')) safe['allow'] = result['allow'];
    if (result['always'] === true) safe['always'] = true;
    const selectedSender = Wire.text(result, 'selected_sender');
    if (selectedSender) safe['selected_sender'] = selectedSender;
    const editedText = Wire.text(result, 'edited_text');
    if (editedText) safe['edited_text'] = editedText;
    const message = Wire.text(result, 'message') || Wire.text(result, 'feedback');
    if (message) safe['message'] = message;
  } else if (request.kind === 'screen') {
    const key = Wire.text(result, 'option'), choice = interactionScreenOptions(request).find((item: InteractionChoice) => item.key === key);
    if (choice) safe['option_label'] = choice.label;
    const labels = Wire.strings(result, 'options').map((option: string) => interactionScreenOptions(request).find((item: InteractionChoice) => item.key === option)?.label || '');
    if (labels.length > 0) safe['options_labels'] = labels;
    if (Wire.text(result, 'text')) safe['text'] = Wire.text(result, 'text');
  } else if (request.kind === 'elicitation') {
    if (Wire.text(result, 'action')) safe['action'] = Wire.text(result, 'action');
  }
  return safe;
}
