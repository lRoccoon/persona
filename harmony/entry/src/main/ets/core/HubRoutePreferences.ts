import { canonicalUrlKey } from './MeshPairing.ts';
import type { MeshRouteCandidate } from './MeshPairing.ts';

export type HubRouteTransport = 'wifi' | 'cellular' | 'ethernet' | 'other';

const HISTORY_MS: number = 30 * 60 * 1000;
const HANDOFF_COOLDOWN_MS: number = 15 * 60 * 1000;
const MAX_ROUTES: number = 32;
const MIN_GAIN_MS: number = 50;
const MIN_GAIN_FRACTION: number = 0.25;

interface RouteSample {
  readonly rttMs: number;
  readonly measuredAt: number;
}

class RouteHistory {
  readonly samples: Map<string, RouteSample> = new Map();
  readonly deferred: Map<string, number> = new Map();
  preferred: string = '';
}

type RecheckReason = 'faster' | 'active_failed';

interface RecheckChallenge {
  readonly transport: HubRouteTransport;
  readonly active: string;
  readonly challenger: string;
  readonly reason: RecheckReason;
}

function materiallyFaster(challenger: number, active: number): boolean {
  const gain = active - challenger;
  return gain >= MIN_GAIN_MS && gain >= active * MIN_GAIN_FRACTION;
}

function verifiedSamples(samples: ReadonlyMap<string, number>): Map<string, number> {
  const valid = new Map<string, number>();
  for (const [address, rttMs] of samples) {
    const key = canonicalUrlKey(address);
    if (key && Number.isFinite(rttMs) && rttMs >= 0) valid.set(key, rttMs);
  }
  return valid;
}

/** In-memory hints for one hub. An address still needs fresh verification before use. */
export class HubRoutePreferences {
  private readonly histories: Map<HubRouteTransport, RouteHistory> = new Map();
  private readonly now: () => number;
  private previous: RecheckChallenge | undefined;

  constructor(now: () => number = (): number => Date.now()) {
    this.now = now;
  }

  order(transport: HubRouteTransport, candidates: readonly MeshRouteCandidate[]): MeshRouteCandidate[] {
    if (candidates.length < 2) return candidates.slice();
    const history = this.history(transport, this.now());
    return candidates.slice().sort((left: MeshRouteCandidate, right: MeshRouteCandidate): number => {
      const leftKey = canonicalUrlKey(left.url);
      const rightKey = canonicalUrlKey(right.url);
      if (leftKey === history.preferred) return rightKey === history.preferred ? 0 : -1;
      if (rightKey === history.preferred) return 1;
      const leftRtt = history.samples.get(leftKey)?.rttMs ?? Number.POSITIVE_INFINITY;
      const rightRtt = history.samples.get(rightKey)?.rttMs ?? Number.POSITIVE_INFINITY;
      return leftRtt === rightRtt ? 0 : leftRtt - rightRtt;
    });
  }

  observe(transport: HubRouteTransport, samples: ReadonlyMap<string, number>): void {
    const now = this.now();
    this.record(this.history(transport, now), verifiedSamples(samples), now);
  }

  prefer(transport: HubRouteTransport, address: string): void {
    const history = this.history(transport, this.now());
    const key = canonicalUrlKey(address);
    if (!history.samples.has(key)) return;
    history.deferred.delete(key);
    history.preferred = key;
  }

  /** A route that failed after health verification temporarily yields to other routes. */
  defer(transport: HubRouteTransport, address: string): void {
    const now = this.now();
    const history = this.history(transport, now);
    const key = canonicalUrlKey(address);
    history.deferred.delete(key);
    history.deferred.set(key, now);
    if (history.preferred === key) history.preferred = '';
    if (this.previous?.transport === transport && this.previous.challenger === key) this.resetRecheck();
    if (history.deferred.size > MAX_ROUTES) {
      history.deferred.delete(history.deferred.keys().next().value as string);
    }
  }

  isDeferred(transport: HubRouteTransport, address: string): boolean {
    return this.history(transport, this.now()).deferred.has(canonicalUrlKey(address));
  }

  /** Takes only successful probes from one round. Call once per completed recheck. */
  recheck(transport: HubRouteTransport, activeAddress: string, samples: ReadonlyMap<string, number>): string | undefined {
    const now = this.now();
    const history = this.history(transport, now);
    const verified = verifiedSamples(samples);
    this.record(history, verified, now);

    const active = canonicalUrlKey(activeAddress);
    const activeRtt = verified.get(active);
    const activeAverage = history.samples.get(active)?.rttMs;
    let challenger = '';
    let bestAverage = Number.POSITIVE_INFINITY;
    for (const [key, rttMs] of verified) {
      if (key === active || history.deferred.has(key)) continue;
      const average = history.samples.get(key)?.rttMs;
      if (average === undefined || average >= bestAverage) continue;
      if (activeRtt !== undefined && (activeAverage === undefined ||
        !materiallyFaster(rttMs, activeRtt) || !materiallyFaster(average, activeAverage))) continue;
      challenger = key;
      bestAverage = average;
    }

    if (!challenger) {
      this.resetRecheck();
      return undefined;
    }
    const reason: RecheckReason = activeRtt === undefined ? 'active_failed' : 'faster';
    const previous = this.previous;
    if (previous?.transport === transport && previous.active === active &&
      previous.challenger === challenger && previous.reason === reason) {
      this.resetRecheck();
      return challenger;
    }
    this.previous = { transport, active, challenger, reason };
    return undefined;
  }

  resetRecheck(): void { this.previous = undefined; }

  private history(transport: HubRouteTransport, now: number): RouteHistory {
    let history = this.histories.get(transport);
    if (!history) {
      history = new RouteHistory();
      this.histories.set(transport, history);
    }
    for (const [key, sample] of history.samples) {
      if (now - sample.measuredAt >= HISTORY_MS) history.samples.delete(key);
    }
    for (const [key, deferredAt] of history.deferred) {
      if (now - deferredAt >= HANDOFF_COOLDOWN_MS) history.deferred.delete(key);
    }
    if (!history.samples.has(history.preferred)) history.preferred = '';
    return history;
  }

  private record(history: RouteHistory, samples: Map<string, number>, now: number): void {
    for (const [key, rttMs] of samples) {
      const previous = history.samples.get(key);
      history.samples.delete(key);
      history.samples.set(key, { rttMs: previous ? (previous.rttMs + rttMs) / 2 : rttMs, measuredAt: now });
    }
    while (history.samples.size > MAX_ROUTES) {
      const oldest = history.samples.keys().next().value as string;
      history.samples.delete(oldest);
      if (oldest === history.preferred) history.preferred = '';
    }
  }
}
