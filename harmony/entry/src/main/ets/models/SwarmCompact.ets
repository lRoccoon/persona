import { summarizeSwarmBoard, type SwarmBoardCounts, type SwarmBoardTarget } from '../core/SwarmBoard';
import { nextSwarmPollDelayMs, resolveFoldSwarmTarget, swarmSelectionDigest,
  type SwarmSelectionInput } from '../core/SwarmFoldInspector';
import type { ClientModel } from './ClientModel';
import { SwarmBoardModel } from './SwarmBoardModel';

function selection(owner: ClientModel): SwarmSelectionInput | null {
  const row = owner.selected;
  if (!owner.connected || !owner.owns(owner.connectionGeneration(), owner.scope()) ||
    (row.group && row.group !== owner.profile.id) || (row.manager && row.manager !== owner.profile.manager)) return null;
  const live = row.kind === 'conversation' ? owner.revisionConversationRow(row) || row : owner.revisionSessionRow(row);
  if ((live.group && live.group !== owner.profile.id) || (live.manager && live.manager !== owner.profile.manager)) return null;
  return { kind: live.kind, id: live.id, session: live.session, machine: live.machine, data: live.readData() };
}

export function compactSwarmDigest(owner: ClientModel | undefined): string {
  if (!owner) return '';
  return swarmSelectionDigest(owner.scope(), owner.connectionGeneration(), owner.connected, selection(owner), owner.demo) +
    ':' + String(owner.turnWorking());
}

// One owner for the phone status and its expanded detail. A closed sheet reads only the
// roster; opening it starts a fresh tail, then uses the same bounded cursor as the inspector.
@ObservedV2
export class SwarmCompact {
  readonly model: SwarmBoardModel = new SwarmBoardModel();
  @Trace expanded: boolean = false;
  @Trace private owner: ClientModel | undefined = undefined;
  @Trace private rememberedKey: string = '';
  @Trace private rememberedPresent: boolean = false;
  private identity: string = '';
  private target: SwarmBoardTarget | null = null;
  private timer: number = -1;
  private serial: number = 0;

  private key(owner: ClientModel, target: SwarmBoardTarget | null): string {
    return target ? JSON.stringify([owner.scope(), owner.connectionGeneration(), owner.target(), owner.selected.session, owner.demo,
      target.mid, target.sid, target.assistant]) : '';
  }

  private current(owner: ClientModel): boolean {
    return owner === this.owner && this.identity === this.key(owner, resolveFoldSwarmTarget(selection(owner))) && owner.connected &&
      owner.owns(owner.connectionGeneration(), owner.scope());
  }

  counts(owner: ClientModel): SwarmBoardCounts | undefined {
    const board = this.model.board;
    if (!board || !board.present || !this.current(owner) || this.model.forbidden || this.model.unavailable) return undefined;
    return summarizeSwarmBoard(board);
  }

  hasPeerSwarm(owner: ClientModel): boolean {
    if (this.counts(owner)) return true;
    const target = resolveFoldSwarmTarget(selection(owner));
    const k = this.key(owner, target);
    return !!k && k === this.rememberedKey && this.rememberedPresent && owner.connected &&
      owner.owns(owner.connectionGeneration(), owner.scope());
  }

  bind(owner: ClientModel | undefined): void {
    const target = owner ? resolveFoldSwarmTarget(selection(owner)) : null;
    if (!owner || !target) {
      this.dispose();
      return;
    }
    if (!this.current(owner)) {
      this.dispose();
      this.owner = owner;
      this.identity = this.key(owner, target);
      this.target = target;
    } else if (this.model.unavailable || this.model.forbidden || this.model.refreshing || this.model.errorCode) {
      return;
    }
    this.read(this.expanded);
  }

  expand(owner: ClientModel): void {
    if (this.expanded || !this.counts(owner)) return;
    this.expanded = true;
    this.read(false);
  }

  collapse(owner: ClientModel): void {
    if (!this.expanded || !this.current(owner)) return;
    this.expanded = false;
    this.cancel();
    this.model.detach();
    this.schedule(owner);
  }

  dispose(): void {
    this.cancel();
    this.owner = undefined;
    this.identity = '';
    this.target = null;
    this.expanded = false;
    this.model.reset();
  }

  private cancel(): void {
    this.serial++;
    if (this.timer !== -1) clearTimeout(this.timer);
    this.timer = -1;
  }

  private read(incremental: boolean): void {
    const owner = this.owner;
    if (!owner || !this.current(owner) || !this.target) return;
    this.cancel();
    const serial = this.serial;
    void this.model.refreshBoard(owner, this.target, incremental, this.expanded ? 200 : 0, owner.demo, !this.expanded)
      .then((): void => {
        if (serial !== this.serial || !this.current(owner)) return;
        this.rememberedKey = this.identity;
        this.rememberedPresent = !!this.model.board?.present && !this.model.forbidden && !this.model.unavailable;
        if (!this.model.board?.present) this.expanded = false;
        this.schedule(owner);
      });
  }

  private schedule(owner: ClientModel): void {
    if (this.model.unavailable || this.model.forbidden) return;
    const board = this.model.board;
    let delay = nextSwarmPollDelayMs({
      visible: true, connected: owner.connected, hasTarget: !!this.target, unavailable: this.model.unavailable,
      forbidden: this.model.forbidden, present: !!board?.present, active: !!board?.active,
      errorCode: this.model.errorCode, consecutiveErrors: this.model.consecutiveErrors,
      recoveryFailed: this.model.recoveryFailed, hasMore: this.model.hasPendingCatchup
    });
    // Like the web title, rediscover a swarm started partway through a reply.
    if (!this.expanded && !this.model.errorCode) delay = board?.active ? 10000 : owner.turnWorking() ? 8000 : -1;
    if (delay < 0) return;
    const serial = this.serial;
    this.timer = setTimeout((): void => {
      if (serial === this.serial && this.current(owner)) this.read(this.expanded);
    }, delay);
  }
}
