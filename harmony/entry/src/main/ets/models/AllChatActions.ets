import type { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { memberKey, memberRowKey, reportedTags, sameTags, tagsStillMatch, withConversationTags } from './ConversationMembership';
import type { RosterMembershipRead } from './ConversationMembership';
import type { HubRepository } from './HubRepository';
import type { MutationRecord } from './MutationStore';
import { HttpFailure } from '../platform/HubTransport';
import { GROUP_COLORS, GROUPS_MAX, conversationGroupOf, groupNameError, makeConversationGroup, movedConversationTags, readConversationGroups } from '../core/ConversationGroups.ts';
import type { ConversationGroup, GroupColor } from '../core/ConversationGroups.ts';
import {
  applyGroupMoveToSidebarConfig,
  applyPinChangeToSidebarConfig,
  conversationPinPath,
  conversationPinsSupported,
  isConversationPinned,
  isDirectionLeader,
  mapConversationPinErrorCode,
  removeConversationFromSidebarConfig,
  restoreConversationToSidebarConfig,
  restoreSidebarConfigGroups,
  rollbackConversationInSidebarConfig,
  stripConversationGroupTags,
  syncSidebarConfigGroups
} from '../core/ConversationPins.ts';
import { generateClientUuidV4 } from '../core/PinnedProgressModel.ts';

export class ChatActionTarget {
  client: ClientModel;
  generation: number;
  scope: string;
  machine: string;
  session: string;
  readonly membership: string;
  key: string;
  constructor(client: ClientModel,row: ResourceRow) {
    this.client=client; this.generation=client.connectionGeneration(); this.scope=client.scope();
    this.membership=memberRowKey(client.profile.id, client.profile.manager || client.rosterDefaultId, row);
    this.machine=row.machine; this.session=row.session || row.id;
    this.key=JSON.stringify([this.scope,this.generation,this.machine,this.session]);
  }
}

export class FilingUndo {
  target: ChatActionTarget;
  previous: string | null;
  kind: string;
  archivedRow: ResourceRow | undefined;
  sidebar: string;
  constructor(target: ChatActionTarget,previous: string | null) {
    this.target=target; this.previous=previous; this.kind='archive'; this.archivedRow=undefined; this.sidebar='';
  }
}

/** Result of one undo attempt. `current` is false when a newer mutation superseded its acknowledgement. */
export class UndoOutcome {
  readonly succeeded: boolean;
  readonly current: boolean;
  constructor(succeeded: boolean,current: boolean) {
    this.succeeded=succeeded; this.current=current;
  }
}

class WriteGate {
  current: boolean = false;
}

// The Hub owns each write. A held gesture or late response cannot act on another manager's rows.
@ObservedV2
export class AllChatActions {
  @Trace hidden: string[] = [];
  @Trace pending: string[] = [];
  @Trace notice: string = '';
  @Trace detail: string = '';
  @Trace failure: boolean = false;
  @Trace undo: FilingUndo | undefined = undefined;
  private client: ClientModel | undefined = undefined;
  private scope: string = '';
  private generation: number = -1;
  private bindingEpoch: number = 0;
  private mutationEpoch: number = 0;

  bind(client: ClientModel): void {
    if (this.client!==client || this.scope!==client.scope() || this.generation!==client.connectionGeneration()) {
      this.close(); this.client=client; this.scope=client.scope(); this.generation=client.connectionGeneration();
    }
  }

  close(): void {
    this.bindingEpoch++;
    this.mutationEpoch++;
    this.client=undefined;
    this.hidden=[]; this.pending=[]; this.clearNotice();
  }
  clearNotice(): void { this.notice=''; this.detail=''; this.failure=false; this.undo=undefined; }

  private boundTo(target: ChatActionTarget, bindEpoch: number): boolean {
    return bindEpoch === this.bindingEpoch && this.client===target.client && this.scope===target.scope && this.generation===target.generation;
  }

  private current(target: ChatActionTarget): boolean {
    return this.client===target.client && this.scope===target.scope && this.generation===target.generation &&
      target.client.connected && !target.client.demo && target.client.owns(target.generation,target.scope);
  }

  private same(target: ChatActionTarget,row: ResourceRow): boolean {
    return (row.session || row.id)===target.session && row.machine===target.machine &&
      (!row.group || row.group===target.client.profile.id) && (!row.manager || row.manager===target.client.profile.manager);
  }

  row(target: ChatActionTarget): ResourceRow | undefined {
    if (!this.current(target) || !target.session) return undefined;
    const client=target.client, config=Wire.parse(client.sidebarConfig);
    if (target.session===Wire.text(config,'background_supervisor') ||
        target.session===client.mainId && (!client.mainMachineId || client.mainMachineId===target.machine)) return undefined;
    return client.conversations.find((row: ResourceRow) =>
      this.same(target, row) && (!Wire.bool(row.readData(), 'archived') || this.hidden.includes(target.key))
    );
  }

  // Pin and archive mutations are keyed by logical conversation ID in the active manager.
  canChangeChat(target: ChatActionTarget): boolean {
    return !!this.row(target) && !target.client.conversations.some((row: ResourceRow) =>
      (row.session || row.id)===target.session && row.machine!==target.machine &&
      (!row.group || row.group===target.client.profile.id) && (!row.manager || row.manager===target.client.profile.manager));
  }
  supportsConversationPins(client?: ClientModel): boolean {
    const owner = client || this.client;
    if (!owner) return false;
    return owner.demo || conversationPinsSupported(Wire.parse(owner.sidebarConfig));
  }
  isDirection(target: ChatActionTarget): boolean {
    return isDirectionLeader(Wire.parse(target.client.sidebarConfig), target.session);
  }
  isExternalDirection(target: ChatActionTarget): boolean {
    const row = this.row(target);
    return !!row && Wire.bool(row.readData(), 'external');
  }
  isPinnedConversation(target: ChatActionTarget): boolean {
    const row = this.row(target);
    return isConversationPinned(Wire.parse(target.client.sidebarConfig), target.session, row ? Wire.strings(row.readData(), 'tags') : undefined);
  }
  private isOrdinaryEligible(target: ChatActionTarget): boolean {
    const row = this.row(target);
    if (!row || !this.canChangeChat(target)) return false;
    const data = row.readData();
    const origin = Wire.text(data, 'origin').trim();
    if (origin === 'aside' || Wire.bool(data, 'deleted') || Wire.bool(data, 'external') ||
      Wire.bool(data, 'is_subagent') || target.session.includes('@')) return false;
    return target.client.viewerRole === undefined || target.client.viewerRole === 'full';
  }
  canPinConversation(target: ChatActionTarget): boolean {
    return this.supportsConversationPins(target.client) && this.isOrdinaryEligible(target) &&
      !this.isPinnedConversation(target) && !this.isExternalDirection(target);
  }
  canUnpinConversation(target: ChatActionTarget): boolean {
    return this.supportsConversationPins(target.client) && this.isOrdinaryEligible(target) &&
      this.isPinnedConversation(target) && !this.isExternalDirection(target);
  }
  private permitted(target: ChatActionTarget,path: string): boolean {
    return this.current(target) && !this.pending.includes(target.key) && !target.client.operationBlocked(path);
  }

  private targetManager(target: ChatActionTarget): string {
    return (target.client.profile.manager || target.client.rosterDefaultId || '').trim();
  }

  private async write(target: ChatActionTarget,path: string,method: string,body: Record<string,Object>,admit: () => boolean,
    acknowledge: (response: Record<string,Object>,epoch: number) => void,
    dispatch?: (admitCheck: () => boolean) => Promise<Record<string,Object>>,
    gate?: WriteGate): Promise<boolean> {
    if (!this.permitted(target,path) || !admit()) return false;
    const bindEpoch = this.bindingEpoch;
    const epoch = ++this.mutationEpoch;
    this.pending=[...this.pending,target.key]; this.clearNotice();
    const manager = this.targetManager(target);
    const headers: Record<string, string> | undefined = manager ? { 'X-Persona-Manager': manager } : undefined;
    const isPinRoute = path.endsWith('/pin');
    try {
      const admitCheck = (): boolean => this.boundTo(target, bindEpoch) && this.current(target) && admit();
      const result = dispatch
        ? await dispatch(admitCheck)
        : await target.client.repo().call(path, method, body, '', admitCheck, false, undefined, false, undefined, headers);
      if (this.boundTo(target, bindEpoch) && this.current(target)) {
        if (gate) gate.current = epoch === this.mutationEpoch;
        acknowledge(result, epoch);
        return true;
      }
      if (target.client.connected && target.client.owns(target.generation,target.scope)) target.client.refresh().catch(() => {});
      return false;
    } catch (problem) {
      if (this.boundTo(target, bindEpoch) && this.current(target) && (!gate || epoch === this.mutationEpoch)) {
        if (gate) gate.current = true;
        const error=problem as Error, data=error as Object as Record<string,Object>;
        const code=typeof data['code']==='string' ? String(data['code']) : error.message;
        const status=typeof data['status']==='number' ? Number(data['status']) : 0;
        if (data['resultUnknown']===true || data['resultPending']===true) {
          this.notice='result_unknown';
        } else {
          this.notice=mapConversationPinErrorCode(code, status, isPinRoute);
          if (this.notice==='phone_chat_pins_unavailable' || code==='configuration_conflict' || status===409) {
            target.client.refreshAssistantSettings?.().catch(() => {});
          }
        }
        this.failure=true;
      }
      return false;
    } finally { if (this.boundTo(target, bindEpoch)) this.pending=this.pending.filter((key:string) => key!==target.key); }
  }

  async archive(target: ChatActionTarget, extraAdmit?: () => boolean): Promise<FilingUndo | undefined> {
    const path='/api/v1/assistant/conversations/'+encodeURIComponent(target.session)+'/archive';
    const admit = (): boolean => this.canChangeChat(target) && (!extraAdmit || extraAdmit());
    if (!admit() || !this.permitted(target,path)) return undefined;
    const bindEpoch = this.bindingEpoch;
    this.hidden=[...this.hidden,target.key];
    let archivedOk=false;
    const created: FilingUndo[] = [];
    target.client.setConversationArchived?.(target.machine,target.session,true);
    try {
      await this.write(target,path,'POST',{},admit,(_result:Record<string,Object>) => {
        archivedOk=true;
        const archivedRow=target.client.conversations.find((r:ResourceRow) => this.same(target,r));
        const sidebar=target.client.sidebarConfig;
        target.client.conversations=target.client.conversations.filter((r:ResourceRow) => !this.same(target,r));
        target.client.sidebarConfig=JSON.stringify(removeConversationFromSidebarConfig(Wire.parse(target.client.sidebarConfig), target.session));
        this.notice='phone_chat_archived';
        const entry=new FilingUndo(target,null);
        entry.kind='archive'; entry.archivedRow=archivedRow; entry.sidebar=sidebar;
        this.undo=entry;
        created.push(entry);
        target.client.refresh().catch(() => {});
      });
      if (!archivedOk && this.boundTo(target, bindEpoch) && !target.client.demo && target.client.owns(target.generation, target.scope)) {
        target.client.setConversationArchived?.(target.machine,target.session,false);
      }
      return created[0];
    } finally { if (this.boundTo(target, bindEpoch)) this.hidden=this.hidden.filter((key:string) => key!==target.key); }
  }

  async pinConversation(target: ChatActionTarget, extraAdmit?: () => boolean): Promise<boolean> {
    const path = conversationPinPath(target.session);
    const manager = this.targetManager(target);
    const repo = target.client.repo();
    const admit = (): boolean => this.canPinConversation(target) && (!extraAdmit || extraAdmit());
    return this.write(target, path, 'POST', {}, admit, (_result: Record<string, Object>) => {
      const next = applyPinChangeToSidebarConfig(Wire.parse(target.client.sidebarConfig), target.session, target.machine, true);
      target.client.sidebarConfig = JSON.stringify(next);
      // Pinning atomically moves a grouped chat out of its custom group into Pinned.
      let tagsChanged = false;
      const updatedRows = target.client.conversations.map((item: ResourceRow): ResourceRow => {
        if (!this.same(target, item)) return item;
        const stripped = stripConversationGroupTags(next, Wire.strings(item.readData(), 'tags'));
        const updated = withConversationTags(item, stripped);
        if (updated !== item) tagsChanged = true;
        return updated;
      });
      if (tagsChanged) {
        target.client.conversations = updatedRows;
        if (target.membership) target.client.rosterMembershipRead?.forget(target.membership);
      }
      this.notice = 'phone_chat_pinned_ordinary';
      target.client.refreshAssistantSettings?.().catch(() => {});
      target.client.refresh().catch(() => {});
    }, typeof repo.pinConversation === 'function'
      ? (admitCheck: () => boolean): Promise<Record<string, Object>> => repo.pinConversation(target.session, manager, admitCheck)
      : undefined);
  }

  async unpinConversation(target: ChatActionTarget, extraAdmit?: () => boolean): Promise<boolean> {
    const path = conversationPinPath(target.session);
    const manager = this.targetManager(target);
    const repo = target.client.repo();
    const admit = (): boolean => this.canUnpinConversation(target) && (!extraAdmit || extraAdmit());
    return this.write(target, path, 'DELETE', {}, admit, (_result: Record<string, Object>) => {
      const next = applyPinChangeToSidebarConfig(Wire.parse(target.client.sidebarConfig), target.session, target.machine, false);
      target.client.sidebarConfig = JSON.stringify(next);
      this.notice = 'phone_chat_unpinned_ordinary';
      target.client.refreshAssistantSettings?.().catch(() => {});
      target.client.refresh().catch(() => {});
    }, typeof repo.unpinConversation === 'function'
      ? (admitCheck: () => boolean): Promise<Record<string, Object>> => repo.unpinConversation(target.session, manager, admitCheck)
      : undefined);
  }

  private async undoArchive(undo: FilingUndo): Promise<UndoOutcome> {
    const target=undo.target;
    const path='/api/v1/assistant/conversations/'+encodeURIComponent(target.session)+'/unarchive';
    if (!this.current(target)) {
      if (this.undo===undo) this.undo=undefined;
      return new UndoOutcome(false,false);
    }
    if (target.client.operationBlocked(path)) {
      if (this.undo===undo) this.undo=undefined;
      this.notice='pending_action'; this.failure=true;
      return new UndoOutcome(false,true);
    }
    const admit=(): boolean => this.current(target) && !target.client.operationBlocked(path);
    const gate=new WriteGate();
    const ok=await this.write(target,path,'POST',{},admit,(_result:Record<string,Object>) => {
      const row=undo.archivedRow;
      if (row && !target.client.conversations.some((item:ResourceRow) => this.same(target,item))) {
        const data=row.data();
        data['archived']=false;
        const restored=ResourceRow.from(data,row.kind);
        restored.group=row.group; restored.manager=row.manager; restored.machine=row.machine;
        restored.session=row.session || row.id;
        target.client.conversations=target.client.conversations.concat([restored]);
      }
      // Restore only this conversation's sidebar membership from its pre-archive snapshot, so a
      // stale acknowledgement can never bring back a conversation a newer archive removed.
      target.client.sidebarConfig=JSON.stringify(restoreConversationToSidebarConfig(
        Wire.parse(target.client.sidebarConfig),
        Wire.parse(undo.sidebar || target.client.sidebarConfig),
        target.session));
      target.client.setConversationArchived?.(target.machine,target.session,false);
      // A newer mutation owns the notice, failure and undo state; a stale acknowledgement must not clobber them.
      if (gate.current) {
        this.notice='unarchived_toast';
        if (this.undo===undo) this.undo=undefined;
      }
      target.client.refresh().catch(() => {});
    },undefined,gate);
    if (!ok && this.undo===undo) this.undo=undefined;
    return new UndoOutcome(ok,gate.current);
  }

  /** Runs the exact captured undo entry only while it is still the current one. */
  async undoEntry(entry: FilingUndo | undefined): Promise<UndoOutcome> {
    if (!entry || this.undo!==entry) return new UndoOutcome(false,false);
    if (entry.kind==='archive') return await this.undoArchive(entry);
    return new UndoOutcome(false,false);
  }

  async undoMove(): Promise<boolean> {
    const entry=this.undo;
    if (!entry) return false;
    const outcome=await this.undoEntry(entry);
    return outcome.succeeded;
  }
}

/** Captured by each menu, sheet and Undo action. A reconnect creates a different owner. */
export class GroupOwner {
  readonly client: ClientModel;
  readonly generation: number;
  readonly scope: string;
  readonly manager: string;
  readonly repo: HubRepository;

  constructor(client: ClientModel) {
    this.client = client;
    this.generation = client.connectionGeneration();
    this.scope = client.scope();
    this.manager = client.profile.manager || client.rosterDefaultId;
    this.repo = client.repo();
  }

  active(): boolean {
    try {
      return this.client.connected && this.client.owns(this.generation, this.scope) &&
        this.client.repo() === this.repo && (this.client.profile.manager || this.client.rosterDefaultId) === this.manager;
    } catch (_) { return false; }
  }

  request(path: string, method: string, body: Record<string, Object>, admit: () => boolean,
    acknowledged?: (result: Record<string, Object>) => boolean, operationId: string = ''): Promise<Record<string, Object>> {
    const headers: Record<string, string> = {};
    if (this.manager) headers['X-Persona-Manager'] = this.manager;
    return this.repo.call(path, method, body, operationId, admit, false, acknowledged, false, undefined, headers);
  }
}

/** The immutable group list and Hub identity captured when a group gesture starts. */
export interface GroupActionSnapshot {
  readonly owner: GroupOwner;
  readonly groups: ConversationGroup[];
}

export function makeGroupActionSnapshot(owner: GroupOwner, groups: readonly ConversationGroup[]): GroupActionSnapshot {
  return {
    owner,
    groups: groups.map((group: ConversationGroup): ConversationGroup => makeConversationGroup(group.tag, group.color))
  };
}

export function recoloredGroupSnapshot(snapshot: GroupActionSnapshot, tag: string, color: GroupColor): GroupActionSnapshot {
  return { owner: snapshot.owner, groups: snapshot.groups.map((group): ConversationGroup =>
    group.tag === tag ? makeConversationGroup(tag, color) : group) };
}

export class GroupEditorTarget {
  readonly snapshot: GroupActionSnapshot;
  readonly tag: string;
  readonly chat?: ChatActionTarget;
  constructor(snapshot: GroupActionSnapshot, tag: string, chat?: ChatActionTarget) {
    this.snapshot = snapshot;
    this.tag = tag;
    this.chat = chat;
  }
}

interface GroupSlotMove {
  readonly sessionId: string;
  readonly grouped: boolean;
}

const groupSettingsPath = '/api/v1/assistant';
const groupSettingsWritePath = '/api/v1/assistant/conversation-groups';
const groupRenamePath = '/api/v1/assistant/conversation-groups/rename';

function membershipKey(owner: GroupOwner, row: ResourceRow): string {
  return memberRowKey(owner.client.profile.id, owner.manager, row);
}

@ObservedV2
export class ConversationGroupActions {
  @Trace owner?: GroupOwner;
  @Trace groups: ConversationGroup[] = [];
  @Trace supported: boolean = false;
  @Trace busy: boolean = false;
  @Trace loadFailed: boolean = false;
  @Trace editor?: GroupEditorTarget;
  @Trace private pendingTags: Map<string, string[]> = new Map();
  private readSequence: number = 0;
  private seenRevision: number = -1;
  private indexedRows: readonly ResourceRow[] | undefined;
  private rowsBySession: Map<string, ResourceRow[]> = new Map();

  close(): void {
    this.readSequence++;
    this.owner = undefined;
    this.editor = undefined;
    this.groups = [];
    this.supported = false;
    this.busy = false;
    this.loadFailed = false;
    this.pendingTags = new Map();
    this.seenRevision = -1;
    this.indexedRows = undefined;
    this.rowsBySession = new Map();
  }

  /** Build the scoped session index once per immutable conversation snapshot for row-menu guards. */
  private indexRows(rows: readonly ResourceRow[]): void {
    if (rows === this.indexedRows) return;
    const bySession = new Map<string, ResourceRow[]>();
    const owner = this.owner;
    for (const row of rows) {
      const id = row.session || row.id;
      if (!owner || !membershipKey(owner, row)) continue;
      const matches = bySession.get(id);
      if (matches) matches.push(row);
      else bySession.set(id, [row]);
    }
    this.indexedRows = rows;
    this.rowsBySession = bySession;
  }

  bind(client: ClientModel): void {
    if (!client.connected || client.demo) { if (this.owner) this.close(); return; }
    if (!this.owner || this.owner.client !== client || !this.owner.active()) {
      this.close();
      this.owner = new GroupOwner(client);
    }
    this.indexRows(client.conversations);
    // Do not consume a settings event while an optimistic write is in flight. The sidebar binds again when busy clears.
    if (this.busy || this.seenRevision === client.assistantSettingsRevision) return;
    this.seenRevision = client.assistantSettingsRevision;
    void this.refresh(this.owner);
  }

  // Resolve only the three conditional group routes. Never replay a journal body.
  private async groupReceipts(owner: GroupOwner, valid: () => boolean): Promise<MutationRecord[]> {
    const journal = owner.repo.mutations;
    const unknown: MutationRecord[] = [];
    if (!journal || !owner.manager) return unknown;
    for (const record of journal.blocked()) {
      const groupRoute = record.method === 'POST' ? record.path === groupRenamePath :
        record.method === 'PUT' && (record.path === groupSettingsWritePath ||
          /^\/api\/v1\/assistant\/conversations\/[^/?#]+\/group$/.test(record.path));
      if (!groupRoute || (record.manager && record.manager !== owner.manager) ||
        (record.state !== 'unknown' && !record.confirmedPending)) continue;
      const current = (): boolean => valid() && journal.record(record.id) === record &&
        (record.state === 'unknown' || record.confirmedPending);
      if (!current()) continue;
      // Offline dispatch can leave no Hub row. A conditional profile read can
      // retire an uncertain local write, never an in-flight or confirmed pending one.
      const reviewable = (): boolean => current() && record.state === 'unknown' &&
        !record.confirmedPending && !record.requiresReceipt;
      if (!owner.client.features.includes('client_ops')) {
        if (reviewable()) unknown.push(record);
        continue;
      }
      try {
        const result = await owner.request('/api/v1/ops/' + encodeURIComponent(record.id), 'GET', {}, current);
        if (!current()) continue;
        const id = Wire.text(result, 'id');
        const query = Wire.text(Wire.object(result, 'target'), 'query');
        if ((id && id !== record.id) || (query && query !== 'manager=' + encodeURIComponent(owner.manager))) continue;
        const state = Wire.text(result, 'state');
        if (!['pending', 'unknown', 'done', 'failed'].includes(state)) continue;
        if (record.state !== state || (state === 'unknown' && record.requiresReceipt)) {
          await journal.finish(record, state, current);
        }
        if (state === 'unknown' && current()) unknown.push(record);
      } catch (error) {
        if (error instanceof HttpFailure && error.status === 404 && reviewable()) unknown.push(record);
      }
    }
    if (valid()) owner.client.unresolvedWrites = journal.blocked();
    return unknown;
  }

  async refresh(owner: GroupOwner): Promise<boolean> {
    if (!this.current(owner) || this.busy) return false;
    const seq = ++this.readSequence, roster = owner.client.rosterMembershipRead;
    roster?.trackPublications();
    const before = new Map<string, string>();
    for (const row of owner.client.conversations) {
      const key = membershipKey(owner, row);
      if (key) before.set(key, row.raw);
    }
    const valid = (): boolean => this.current(owner) && seq === this.readSequence;
    try {
      const unknown: MutationRecord[] = owner.repo.mutations?.blocked().length ? await this.groupReceipts(owner, valid) : [];
      if (!valid()) return false;
      const result = await owner.request(groupSettingsPath, 'GET', {}, valid);
      if (!valid()) return false;
      const manager = Wire.text(result, 'manager');
      if (manager && manager !== owner.manager) throw new Error('request_updated');
      const snapshot = readConversationGroups(result);
      if (owner.manager) this.acceptMembership(owner, before, result, snapshot.supported, roster);
      this.syncSidebarGroups(owner, snapshot.groups, result);
      this.groups = snapshot.groups;
      this.supported = snapshot.supported;
      this.loadFailed = false;
      if (!snapshot.supported) this.editor = undefined;
      // This read follows the receipt check. It authorizes a new compare-and-set,
      // never a claim that the earlier mutation succeeded.
      const journal = owner.repo.mutations;
      if (journal && snapshot.supported && manager === owner.manager && unknown.length > 0) {
        for (const record of unknown) {
          if (!valid()) return false;
          await journal.acknowledge(record.id, () => valid() && journal.record(record.id) === record);
        }
        if (!valid()) return false;
        owner.client.unresolvedWrites = journal.blocked();
      }
      return true;
    } catch (_) {
      if (valid()) { this.loadFailed = true; this.supported = false; }
      return false;
    }
  }

  /** The group GET owns membership, not roster identity, order or any other conversation fields. */
  private acceptMembership(owner: GroupOwner, before: Map<string, string>, result: Record<string, Object>, complete: boolean,
    roster?: RosterMembershipRead): void {
    const membership = new Map<string, string[]>(), defaultMachine = Wire.text(result, 'machine_id');
    for (const item of Wire.rows(result, 'conversations')) {
      const manager = Wire.text(item, 'manager') || Wire.text(item, 'manager_id');
      const machine = Wire.text(item, 'machine_id') || defaultMachine, session = Wire.text(item, 'session_id');
      if (!machine || !session || (manager && manager !== owner.manager)) continue;
      const tags = reportedTags(item, complete);
      if (tags) membership.set(memberKey(owner.client.profile.id, owner.manager, machine, session), tags);
    }
    if (!membership.size) return;
    const client = owner.client, waiting = new Set(membership.keys());
    let changed = false;
    const rows = client.conversations.map(row => {
      const key = membershipKey(owner, row), next = membership.get(key), original = before.get(key);
      if (!next) return row;
      waiting.delete(key);
      // The overlapping roster may have published between dispatch and reply. That is not a later local edit.
      if (!roster?.didPublish(row) && (original === undefined ||
          !tagsStillMatch(row, original) && !sameTags(reportedTags(row.readData(), true), next))) return row;
      roster?.observe(key, next);
      const updated = withConversationTags(row, next);
      if (updated !== row) changed = true;
      return updated;
    });
    // A cold roster can still introduce this row. Remember its tags without creating or reviving the chat.
    if (roster) for (const key of waiting) roster.observe(key, membership.get(key)!);
    if (changed) client.conversations = rows;
  }

  /** Keep sidebarConfig's group list (and fresh pins/leaders when returned) aligned with scoped group reads. */
  private syncSidebarGroups(owner: GroupOwner, groups: readonly ConversationGroup[], result?: Record<string, Object>): void {
    const client = owner.client;
    const current = Wire.parse(client.sidebarConfig);
    const shouldWriteGroups = groups.length > 0 || Wire.has(current, 'conversation_groups') || (!!result && Wire.has(result, 'conversation_groups'));
    const wireGroups = shouldWriteGroups
      ? groups.map((group: ConversationGroup): Record<string, Object> => Wire.payload(['tag', 'color'], [group.tag, group.color]))
      : undefined;
    const next = syncSidebarConfigGroups(current, wireGroups, result);
    const serialized = JSON.stringify(next);
    if (client.sidebarConfig !== serialized) client.sidebarConfig = serialized;
  }

  private groupedSessionIds(owner: GroupOwner, groups: readonly ConversationGroup[]): Set<string> {
    const ids = new Set<string>();
    if (!groups.length) return ids;
    for (const row of owner.client.conversations) {
      if (!membershipKey(owner, row)) continue;
      if (conversationGroupOf(this.tags(row), groups)) {
        const id = row.session || row.id;
        if (id) ids.add(id);
      }
    }
    return ids;
  }

  private ownedBy(owner: GroupOwner | undefined): boolean {
    if (!owner || owner !== this.owner) return false;
    try {
      return owner.client.owns(owner.generation, owner.scope) &&
        owner.client.repo() === owner.repo &&
        (owner.client.profile.manager || owner.client.rosterDefaultId) === owner.manager;
    } catch (_) { return false; }
  }

  current(owner: GroupOwner | undefined): boolean { return !!owner && owner === this.owner && owner.active(); }

  editable(owner: GroupOwner | undefined): boolean {
    return this.current(owner) && this.supported && !!owner?.manager && owner.client.viewerRole === 'full';
  }

  actionSnapshot(): GroupActionSnapshot | undefined {
    const owner = this.owner;
    return owner && this.editable(owner) && !this.busy ? makeGroupActionSnapshot(owner, this.groups) : undefined;
  }

  chatRow(owner: GroupOwner, target: ChatActionTarget): ResourceRow | undefined {
    if (!this.current(owner) || owner.client !== target.client || owner.generation !== target.generation ||
        owner.scope !== target.scope || !target.membership) return undefined;
    const client = owner.client, id = target.session, config = Wire.parse(client.sidebarConfig);
    if (!id || id.includes('@') || (id === client.mainId && (!client.mainMachineId || client.mainMachineId === target.machine)) ||
        id === Wire.text(config, 'background_supervisor')) return undefined;
    this.indexRows(client.conversations);
    const matches = this.rowsBySession.get(id) || [];
    if (matches.length !== 1) return undefined;
    const row = matches[0], data = row.readData();
    return membershipKey(owner, row) === target.membership && !Wire.bool(data, 'archived') &&
      !Wire.bool(data, 'deleted') && !Wire.bool(data, 'external') && !Wire.bool(data, 'is_subagent') &&
      Wire.text(data, 'origin').trim() !== 'aside' ? row : undefined;
  }

  tags(row: ResourceRow): string[] {
    const pending = this.owner && this.pendingTags.size ? this.pendingTags.get(membershipKey(this.owner, row)) : undefined;
    return pending || Wire.strings(row.readData(), 'tags');
  }

  private async write(snapshot: GroupActionSnapshot, path: string, method: string, body: Record<string, Object>,
    groups: ConversationGroup[], tags: Map<string, string[]>, admit: () => boolean,
    slotMove?: GroupSlotMove): Promise<string> {
    const owner = snapshot.owner;
    if (!this.editable(owner) || this.busy || !admit()) return 'request_updated';
    if (owner.client.operationBlocked(path)) {
      // A pending receipt can turn unknown after the last sidebar bind. Recheck
      // on explicit intent, but never dispatch using the pre-refresh snapshot.
      if (owner.repo.mutations?.blocked().some((r: MutationRecord) => r.path === path &&
        (r.state === 'unknown' || r.confirmedPending))) {
        await this.refresh(owner);
        if (!this.current(owner) || !owner.client.operationBlocked(path)) return 'request_updated';
      }
      return 'pending_action';
    }
    // The pre-optimistic display is only a rollback target, never the write precondition.
    const previous = this.groups;
    const previousSidebar = owner.client.sidebarConfig;
    const operationId = generateClientUuidV4();
    const originalRows = new Map<string, string>();
    if (tags.size) for (const row of owner.client.conversations) {
      const key = membershipKey(owner, row);
      if (tags.has(key)) originalRows.set(key, row.raw);
    }
    const requestSequence = ++this.readSequence;
    const existingGroupedIds = slotMove ? this.groupedSessionIds(owner, previous) : undefined;
    this.groups = groups;
    this.pendingTags = tags;
    if (slotMove) {
      const nextSidebar = applyGroupMoveToSidebarConfig(Wire.parse(previousSidebar), slotMove.sessionId, slotMove.grouped, existingGroupedIds);
      nextSidebar['conversation_groups'] = groups.map((group: ConversationGroup): Record<string, Object> =>
        Wire.payload(['tag', 'color'], [group.tag, group.color]));
      const serialized = JSON.stringify(nextSidebar);
      if (owner.client.sidebarConfig !== serialized) owner.client.sidebarConfig = serialized;
    }
    this.busy = true;
    const valid = (): boolean => this.editable(owner) && this.readSequence === requestSequence && admit();
    try {
      const acknowledged = (result: Record<string, Object>): boolean =>
        result['ok'] === true && typeof result['changed'] === 'boolean' &&
        result['state'] !== 'pending' && result['state'] !== 'unknown' && result['delivered'] !== 'unknown';
      // Every route compares the exact ordered snapshot that produced the rendered action. Keep an explicit [] when empty.
      body['expected_conversation_groups'] = snapshot.groups;
      const answer = await owner.request(path, method, body, valid, acknowledged, operationId);
      if (!this.current(owner) || this.readSequence !== requestSequence) return 'request_updated';
      if (!acknowledged(answer)) throw new Error('result_unknown');
      this.syncSidebarGroups(owner, groups);
      if (tags.size || path === groupRenamePath) {
        // A receipt never supplies replacement tags for a roster read. Reconcile on the next bind, even for an
        // apparently empty rename: a peer may have tagged a chat we have not seen yet.
        this.seenRevision = -1;
        const roster = owner.client.rosterMembershipRead;
        if (roster) for (const key of tags.keys()) roster.forget(key);
        if (tags.size && answer['changed'] === true) {
          let changed = false;
          const rows = owner.client.conversations.map(row => {
            const key = membershipKey(owner, row), next = tags.get(key), original = originalRows.get(key);
            if (!next || original === undefined || !tagsStillMatch(row, original)) return row;
            const updated = withConversationTags(row, next);
            if (updated !== row) changed = true;
            return updated;
          });
          if (changed) owner.client.conversations = rows;
        } else if (slotMove && answer['changed'] === false) {
          // A no-op receipt must not leave a predicted pin/leader transition behind.
          owner.client.sidebarConfig = JSON.stringify(rollbackConversationInSidebarConfig(
            Wire.parse(owner.client.sidebarConfig), Wire.parse(previousSidebar), slotMove.sessionId));
        }
      }
      return '';
    } catch (problem) {
      if (!this.ownedBy(owner) || this.readSequence !== requestSequence) return 'request_updated';
      this.groups = previous;
      if (slotMove) {
        const rolled = rollbackConversationInSidebarConfig(
          Wire.parse(owner.client.sidebarConfig), Wire.parse(previousSidebar), slotMove.sessionId);
        owner.client.sidebarConfig = JSON.stringify(restoreSidebarConfigGroups(rolled, Wire.parse(previousSidebar)));
      }
      if (!this.current(owner)) {
        this.seenRevision = -1;
        return 'request_updated';
      }
      const data = problem as Object as Record<string, Object>;
      const status = Wire.number(data, 'status');
      const code = Wire.text(data, 'code', (problem as Error).message);
      // A journal refusal happens before this request reaches the transport, even when the earlier result is unknown.
      if (code === 'pending_action') return 'pending_action';
      const uncertain = code === 'result_unknown' || data['resultUnknown'] === true || data['resultPending'] === true;
      const conflict = code === 'configuration_conflict' || code === 'groups_changed' || code === 'conversation_groups_changed';
      // Refresh the display on the next sidebar bind, never as input to this operation or an automatic retry.
      if (uncertain || conflict || status === 409 || status === 404) this.seenRevision = -1;
      if (uncertain) return 'result_unknown';
      if (status === 401 || status === 403) return 'permission_denied';
      if (code === 'request_updated' || conflict) return 'request_updated';
      if (status === 409) {
        const wire = Wire.parse(Wire.text(data, 'rawBody'));
        // Older services put both duplicate-name and snapshot refusals under the generic conflict code.
        const detail = Wire.text(wire, 'error') || Wire.text(data, 'userMessage');
        if (detail.toLowerCase().includes('conversation groups changed')) return 'request_updated';
        if (path === groupRenamePath && (code === 'group_exists' || code === 'conversation_group_exists' ||
            (code === 'conflict' && !!detail && detail.toLowerCase() !== 'conflict'))) return 'conversation_groups_name_taken';
        return 'request_updated';
      }
      if (path === groupRenamePath && status === 404) return 'conversation_groups_missing';
      return 'conversation_groups_save_failed';
    } finally {
      if (this.owner === owner && this.readSequence === requestSequence) {
        this.pendingTags = new Map();
        this.busy = false;
      }
    }
  }

  private save(snapshot: GroupActionSnapshot, groups: ConversationGroup[]): Promise<string> {
    return this.write(snapshot, groupSettingsWritePath, 'PUT', { 'conversation_groups': groups }, groups, new Map(), () => true);
  }

  async step(snapshot: GroupActionSnapshot, tag: string, delta: -1 | 1): Promise<string> {
    const index = snapshot.groups.findIndex(group => group.tag === tag), to = index + delta;
    if (index < 0 || to < 0 || to >= snapshot.groups.length) return 'request_updated';
    const next = snapshot.groups.slice();
    next.splice(to, 0, next.splice(index, 1)[0]);
    return this.save(snapshot, next);
  }

  async ungroup(snapshot: GroupActionSnapshot, tag: string): Promise<string> {
    if (!snapshot.groups.some(group => group.tag === tag)) return 'conversation_groups_missing';
    return this.save(snapshot, snapshot.groups.filter(group => group.tag !== tag));
  }

  /** Undo compares the exact post-Ungroup list and restores its original order/colors, not today's list. */
  async restore(original: GroupActionSnapshot, removed: string): Promise<string> {
    if (!original.groups.some(group => group.tag === removed)) return 'request_updated';
    const after = makeGroupActionSnapshot(original.owner, original.groups.filter(group => group.tag !== removed));
    return this.save(after, original.groups);
  }

  async recolor(snapshot: GroupActionSnapshot, tag: string, choice: GroupColor): Promise<string> {
    if (!GROUP_COLORS.includes(choice) || !snapshot.groups.some(group => group.tag === tag)) return 'conversation_groups_missing';
    return this.save(snapshot, recoloredGroupSnapshot(snapshot, tag, choice).groups);
  }

  async move(snapshot: GroupActionSnapshot, target: ChatActionTarget, raw: string, choice?: GroupColor): Promise<string> {
    const owner = snapshot.owner, row = this.chatRow(owner, target), tag = raw.trim();
    if (!row || !this.editable(owner)) return 'request_updated';
    const creating = choice !== undefined;
    const exists = snapshot.groups.some(group => group.tag === tag);
    if (creating && exists) return 'conversation_groups_name_taken';
    if (creating && snapshot.groups.length >= GROUPS_MAX) return 'conversation_groups_full';
    if (creating && (!GROUP_COLORS.includes(choice!) || groupNameError(tag))) return groupNameError(tag) || 'request_updated';
    if (!creating && tag && !exists) return 'conversation_groups_missing';
    const tags = movedConversationTags(this.tags(row), snapshot.groups, tag);
    if (!tags) return 'conversation_groups_tags_full';
    const next = creating ? snapshot.groups.concat([makeConversationGroup(tag, choice!)]) : snapshot.groups;
    const body = Wire.payload(['group'], [tag]);
    if (creating) body['color'] = choice!;
    const pending = new Map<string, string[]>();
    pending.set(membershipKey(owner, row), tags);
    return this.write(snapshot, groupSettingsPath + '/conversations/' + encodeURIComponent(target.session) + '/group',
      'PUT', body, next, pending, () => !!this.chatRow(owner, target),
      { sessionId: target.session, grouped: tag.length > 0 });
  }

  async rename(snapshot: GroupActionSnapshot, from: string, raw: string): Promise<string> {
    const owner = snapshot.owner, to = raw.trim(), invalid = groupNameError(to);
    if (invalid) return invalid;
    if (!this.editable(owner)) return 'request_updated';
    if (!snapshot.groups.some(group => group.tag === from)) return 'conversation_groups_missing';
    if (from === to) return '';
    if (snapshot.groups.some(group => group.tag === to)) return 'conversation_groups_name_taken';
    const groups = snapshot.groups.map((group): ConversationGroup => group.tag === from ? makeConversationGroup(to, group.color) : group);
    const pending = new Map<string, string[]>();
    for (const row of owner.client.conversations) {
      const key = membershipKey(owner, row);
      if (!key) continue;
      const tags = this.tags(row);
      if (tags.includes(from)) pending.set(key, Array.from(new Set(tags.map(tag => tag === from ? to : tag))));
    }
    return this.write(snapshot, groupRenamePath, 'POST', Wire.payload(['from', 'to'], [from, to]), groups, pending, () => true);
  }

  async create(snapshot: GroupActionSnapshot, raw: string, color: GroupColor): Promise<string> {
    const tag = raw.trim(), invalid = groupNameError(tag);
    if (invalid) return invalid;
    if (!GROUP_COLORS.includes(color)) return 'request_updated';
    if (snapshot.groups.some(group => group.tag === tag)) return 'conversation_groups_name_taken';
    if (snapshot.groups.length >= GROUPS_MAX) return 'conversation_groups_full';
    return this.save(snapshot, snapshot.groups.concat([makeConversationGroup(tag, color)]));
  }
}
