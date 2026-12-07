import { connection } from '@kit.NetworkKit';
import { netHandover, netQuality } from '@kit.NetworkBoostKit';
import type { rcp } from '@kit.RemoteCommunicationKit';

export type NetBearerKind = 'wifi' | 'cellular' | 'ethernet' | 'other' | 'none';
export type NetResilienceEventKind =
  'available' | 'lost' | 'bearer_change' | 'handover_start' | 'handover_complete' | 'quality_change';

export interface NetResilienceEvent {
  kind: NetResilienceEventKind;
  online: boolean;
  bearer: NetBearerKind;
  previousBearer: NetBearerKind;
  shouldReconnect: boolean;
  shouldProbeDirect: boolean;
  pathTypeChanged: boolean;
  scene: string;
  preferredPath: rcp.SessionPathPreference;
}

export type NetResilienceListener = (event: NetResilienceEvent) => void;

const DEFAULT_COALESCE_MS: number = 150;

export function classifyNetBearers(bearerTypes: readonly connection.NetBearType[] | undefined): NetBearerKind {
  if (!bearerTypes || bearerTypes.length === 0) return 'none';
  if (bearerTypes.includes(connection.NetBearType.BEARER_WIFI)) return 'wifi';
  if (bearerTypes.includes(connection.NetBearType.BEARER_ETHERNET)) return 'ethernet';
  if (bearerTypes.includes(connection.NetBearType.BEARER_CELLULAR)) return 'cellular';
  return 'other';
}

export function resolveRcpSessionPathPreference(
  scene: string,
  bearer: NetBearerKind,
  mptcpSupported: boolean = true
): rcp.SessionPathPreference {
  if (scene === 'frequentHandover' && mptcpSupported) return 'mptcp';
  if (scene === 'weakSignal' && bearer === 'wifi') return 'cellular-if-could';
  return 'auto';
}

/**
 * Monitors OS network reachability (`connection.createNetConnection`) and guarded
 * HarmonyOS `@kit.NetworkBoostKit` (`netHandover`, `netQuality`) events so Wi-Fi <-> 5G
 * transitions and link recovery trigger immediate Hub reconnect and SSH direct-route probes
 * instead of sitting out exponential backoff or 120s `watchDirect` polls.
 */
@ObservedV2
export class NativeNetResilience {
  @Trace online: boolean = true;
  @Trace bearer: NetBearerKind = 'none';
  @Trace scene: string = 'normal';
  @Trace preferredPath: rcp.SessionPathPreference = 'auto';
  @Trace handoverCount: number = 0;
  @Trace boostAvailable: boolean = false;
  @Trace started: boolean = false;

  private netCon: connection.NetConnection | undefined;
  private listeners: Set<NetResilienceListener> = new Set();
  private handoverCb: ((info: netHandover.HandoverInfo) => void) | undefined;
  private sceneCb: ((scenes: Array<netQuality.NetworkScene>) => void) | undefined;
  private qosCb: ((qosList: Array<netQuality.NetworkQos>) => void) | undefined;
  private coalesceMs: number = DEFAULT_COALESCE_MS;
  private pendingTimer: number = -1;
  private pendingEvent: NetResilienceEvent | undefined;
  private seenAvailable: boolean = false;

  setCoalesceMs(ms: number): void {
    this.coalesceMs = Math.max(0, Math.floor(ms));
  }

  subscribe(listener: NetResilienceListener): () => void {
    this.listeners.add(listener);
    return (): void => { this.listeners.delete(listener); };
  }

  start(): void {
    if (this.started) return;
    this.started = true;
    this.startNetConnection();
    this.startNetworkBoost();
  }

  stop(): void {
    if (!this.started) return;
    this.started = false;
    this.clearPendingTimer();
    this.stopNetworkBoost();
    this.stopNetConnection();
  }

  private clearPendingTimer(): void {
    if (this.pendingTimer !== -1) {
      clearTimeout(this.pendingTimer);
      this.pendingTimer = -1;
    }
    this.pendingEvent = undefined;
  }

  private startNetConnection(): void {
    try {
      const netCon = connection.createNetConnection();
      this.netCon = netCon;
      netCon.on('netAvailable', (_handle: connection.NetHandle): void => {
        if (!this.started || this.netCon !== netCon) return;
        this.handleNetAvailable();
      });
      netCon.on('netLost', (_handle: connection.NetHandle): void => {
        if (!this.started || this.netCon !== netCon) return;
        this.handleNetLost();
      });
      netCon.on('netCapabilitiesChange', (info: connection.NetCapabilityInfo): void => {
        if (!this.started || this.netCon !== netCon) return;
        const nextBearer = classifyNetBearers(info?.netCap?.bearerTypes);
        this.handleCapabilitiesChange(nextBearer);
      });
      netCon.register((_error): void => {});
    } catch (_) {
      this.netCon = undefined;
    }
  }

  private stopNetConnection(): void {
    const netCon = this.netCon;
    this.netCon = undefined;
    if (!netCon) return;
    try {
      netCon.unregister((_error): void => {});
    } catch (_) {}
  }

  private startNetworkBoost(): void {
    let anyRegistered = false;
    try {
      const cb = (info: netHandover.HandoverInfo): void => {
        if (!this.started) return;
        this.handleHandover(info);
      };
      netHandover.on('handoverChange', cb);
      this.handoverCb = cb;
      anyRegistered = true;
    } catch (_) {
      this.handoverCb = undefined;
    }

    try {
      const sceneCb = (scenes: Array<netQuality.NetworkScene>): void => {
        if (!this.started) return;
        this.handleNetScenes(scenes);
      };
      netQuality.on('netSceneChange', sceneCb);
      this.sceneCb = sceneCb;
      anyRegistered = true;
    } catch (_) {
      this.sceneCb = undefined;
    }

    try {
      const qosCb = (qosList: Array<netQuality.NetworkQos>): void => {
        if (!this.started) return;
        this.handleNetQos(qosList);
      };
      netQuality.on('netQosChange', qosCb);
      this.qosCb = qosCb;
      anyRegistered = true;
    } catch (_) {
      this.qosCb = undefined;
    }
    this.boostAvailable = anyRegistered;
  }

  private stopNetworkBoost(): void {
    if (this.handoverCb) {
      const cb = this.handoverCb;
      this.handoverCb = undefined;
      try {
        netHandover.off('handoverChange', cb);
      } catch (_) {}
    }
    if (this.sceneCb) {
      const cb = this.sceneCb;
      this.sceneCb = undefined;
      try {
        netQuality.off('netSceneChange', cb);
      } catch (_) {}
    }
    if (this.qosCb) {
      const cb = this.qosCb;
      this.qosCb = undefined;
      try {
        netQuality.off('netQosChange', cb);
      } catch (_) {}
    }
    this.boostAvailable = false;
  }

  /** Exposed internally and for deterministic host tests. */
  handleNetAvailable(): void {
    const wasOffline = !this.online;
    const isInitial = !this.seenAvailable;
    this.seenAvailable = true;
    this.online = true;
    const preferred = resolveRcpSessionPathPreference(this.scene, this.bearer, this.boostAvailable);
    this.preferredPath = preferred;
    this.enqueueEvent({
      kind: 'available',
      online: true,
      bearer: this.bearer,
      previousBearer: this.bearer,
      shouldReconnect: wasOffline || !isInitial,
      shouldProbeDirect: true,
      pathTypeChanged: false,
      scene: this.scene,
      preferredPath: preferred
    });
  }

  handleNetLost(): void {
    const previousBearer = this.bearer;
    this.online = false;
    this.bearer = 'none';
    this.preferredPath = 'auto';
    this.enqueueEvent({
      kind: 'lost',
      online: false,
      bearer: 'none',
      previousBearer: previousBearer,
      shouldReconnect: false,
      shouldProbeDirect: false,
      pathTypeChanged: previousBearer !== 'none',
      scene: this.scene,
      preferredPath: 'auto'
    });
  }

  handleCapabilitiesChange(nextBearer: NetBearerKind): void {
    const previousBearer = this.bearer;
    const wasOffline = !this.online;
    if (nextBearer !== 'none') this.online = true;
    this.bearer = nextBearer;
    const bearerChanged = previousBearer !== 'none' && nextBearer !== 'none' && previousBearer !== nextBearer;
    const initialBearerKnown = previousBearer === 'none' && nextBearer !== 'none';
    const preferred = resolveRcpSessionPathPreference(this.scene, nextBearer, this.boostAvailable);
    this.preferredPath = preferred;
    if (!bearerChanged && !wasOffline && !initialBearerKnown) return;
    this.enqueueEvent({
      kind: 'bearer_change',
      online: this.online,
      bearer: nextBearer,
      previousBearer: previousBearer,
      shouldReconnect: bearerChanged || wasOffline,
      shouldProbeDirect: nextBearer !== 'none',
      pathTypeChanged: bearerChanged,
      scene: this.scene,
      preferredPath: preferred
    });
  }

  handleHandover(info: netHandover.HandoverInfo | undefined): void {
    if (!info) return;
    if (info.handoverStart) {
      const preferred = resolveRcpSessionPathPreference('frequentHandover', this.bearer, true);
      this.preferredPath = preferred;
      this.enqueueEvent({
        kind: 'handover_start',
        online: this.online,
        bearer: this.bearer,
        previousBearer: this.bearer,
        shouldReconnect: false,
        shouldProbeDirect: false,
        pathTypeChanged: false,
        scene: this.scene,
        preferredPath: preferred
      });
    }
    if (info.handoverComplete) {
      const complete = info.handoverComplete;
      this.handoverCount++;
      this.online = true;
      const pathChanged = complete.pathTypeChanged === true ||
        complete.reEstAction === netHandover.ReEstAction.QUERY_DNS;
      const preferred = resolveRcpSessionPathPreference(this.scene, this.bearer, true);
      this.preferredPath = preferred;
      this.enqueueEvent({
        kind: 'handover_complete',
        online: true,
        bearer: this.bearer,
        previousBearer: this.bearer,
        shouldReconnect: true,
        shouldProbeDirect: true,
        pathTypeChanged: pathChanged,
        scene: this.scene,
        preferredPath: preferred
      });
    }
  }

  handleNetScenes(scenes: Array<netQuality.NetworkScene> | undefined): void {
    if (!scenes || scenes.length === 0) return;
    const primary = scenes[0];
    const nextScene = typeof primary?.scene === 'string' ? primary.scene : 'normal';
    const nextPreferred = resolveRcpSessionPathPreference(nextScene, this.bearer, true);
    if (nextScene === this.scene && nextPreferred === this.preferredPath) return;
    this.scene = nextScene;
    this.preferredPath = nextPreferred;
    this.enqueueEvent({
      kind: 'quality_change',
      online: this.online,
      bearer: this.bearer,
      previousBearer: this.bearer,
      shouldReconnect: false,
      shouldProbeDirect: false,
      pathTypeChanged: false,
      scene: nextScene,
      preferredPath: nextPreferred
    });
  }

  handleNetQos(qosList: Array<netQuality.NetworkQos> | undefined): void {
    if (!qosList || qosList.length === 0) return;
    const first = qosList[0];
    const rttMs = typeof first?.rttMs === 'number' ? first.rttMs : 0;
    if (rttMs >= 800 && this.scene === 'normal') {
      this.scene = 'congestion';
      const nextPreferred = resolveRcpSessionPathPreference(this.scene, this.bearer, true);
      if (nextPreferred !== this.preferredPath) {
        this.preferredPath = nextPreferred;
      }
    }
  }

  private mergeEvents(existing: NetResilienceEvent, incoming: NetResilienceEvent): NetResilienceEvent {
    // Lost overrides reconnect/probe signals; trailing quality_change must never downgrade a
    // coalesced handover_complete / bearer_change / available event within the debounce window.
    const shouldReconnect = incoming.kind === 'lost' ? false : (existing.shouldReconnect || incoming.shouldReconnect);
    const shouldProbeDirect = incoming.kind === 'lost' ? false : (existing.shouldProbeDirect || incoming.shouldProbeDirect);
    const preserveKind = incoming.kind === 'quality_change' &&
      (existing.kind === 'handover_complete' || existing.kind === 'bearer_change' || existing.kind === 'available');
    return {
      kind: preserveKind ? existing.kind : incoming.kind,
      online: incoming.online,
      bearer: incoming.bearer,
      previousBearer: existing.previousBearer,
      shouldReconnect: shouldReconnect,
      shouldProbeDirect: shouldProbeDirect,
      pathTypeChanged: existing.pathTypeChanged || incoming.pathTypeChanged,
      scene: incoming.scene,
      preferredPath: incoming.preferredPath
    };
  }

  private enqueueEvent(event: NetResilienceEvent): void {
    if (this.coalesceMs <= 0) {
      this.dispatch(event);
      return;
    }
    this.pendingEvent = this.pendingEvent ? this.mergeEvents(this.pendingEvent, event) : event;
    if (this.pendingTimer === -1) {
      this.pendingTimer = setTimeout((): void => {
        this.pendingTimer = -1;
        const toSend = this.pendingEvent;
        this.pendingEvent = undefined;
        if (toSend) this.dispatch(toSend);
      }, this.coalesceMs);
    }
  }

  private dispatch(event: NetResilienceEvent): void {
    for (const listener of this.listeners) {
      try {
        listener(event);
      } catch (_) {}
    }
  }
}

export const nativeNetResilience: NativeNetResilience = new NativeNetResilience();
