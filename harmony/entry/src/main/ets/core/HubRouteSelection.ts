import type { MeshRouteCandidate, RankedProbeAttempt, RankReachableResult } from './MeshPairing';

export const HUB_ROUTE_STAGGER_MS: number = 200;

export interface RouteMeasurement<T> extends RankedProbeAttempt<T> {
  readonly rttMs: number;
}

export interface RouteSelection<T> extends RankReachableResult<T> {
  readonly attempts: RouteMeasurement<T>[];
}

export interface RouteClock {
  now(): number;
  setTimer(callback: () => void, delayMs: number): number;
  clearTimer(timer: number): void;
}

export type RouteProbe<T> = (
  candidate: MeshRouteCandidate,
  registerCancel: (cancel: () => void) => void
) => Promise<T>;

const defaultClock: RouteClock = {
  now: (): number => Date.now(),
  setTimer: (callback: () => void, delayMs: number): number => setTimeout(callback, delayMs),
  clearTimer: (timer: number): void => clearTimeout(timer)
};

interface PendingProbe {
  readonly started: number;
  cancel?: () => void;
  abandoned: boolean;
}

/** A probe resolves only after transport and hub identity verification, with its own timeout. */
async function measureProbe<T>(
  candidate: MeshRouteCandidate, probe: RouteProbe<T>, request: PendingProbe, clock: RouteClock
): Promise<RouteMeasurement<T>> {
  const registerCancel = (cancel: () => void): void => {
    if (request.abandoned) cancel();
    else request.cancel = cancel;
  };
  try {
    const value = await probe(candidate, registerCancel);
    return { candidate, ok: true, value, rttMs: Math.max(0, clock.now() - request.started) };
  } catch (error) {
    return {
      candidate,
      ok: false,
      error: error instanceof Error ? error : new Error('hub_unavailable'),
      rttMs: Math.max(0, clock.now() - request.started)
    };
  }
}

/** Give candidates a head start in the supplied order, then compare only overlapping verified RTTs. */
export function raceHubRoutes<T>(
  candidates: readonly MeshRouteCandidate[], probe: RouteProbe<T>, admit: () => boolean, clock: RouteClock = defaultClock
): Promise<RouteSelection<T>> {
  return collectMeasurements(candidates, probe, admit, clock, true);
}

/** Measure every eligible candidate concurrently for comparable periodic recheck samples. */
export async function measureHubRoutes<T>(
  candidates: readonly MeshRouteCandidate[], probe: RouteProbe<T>, admit: () => boolean, clock: RouteClock = defaultClock
): Promise<RouteMeasurement<T>[]> {
  const result = await collectMeasurements(candidates, probe, admit, clock, false);
  return result.attempts;
}

function collectMeasurements<T>(
  candidates: readonly MeshRouteCandidate[], probe: RouteProbe<T>, admit: () => boolean, clock: RouteClock, racing: boolean
): Promise<RouteSelection<T>> {
  return new Promise<RouteSelection<T>>((resolve, reject) => {
    const pending = new Map<number, PendingProbe>();
    const completed = new Map<number, RouteMeasurement<T>>();
    let timer = -1;
    let settled = false;
    let nextIndex = 0;
    let nextStart = 0;
    let compareUntil = 0;
    let best: RouteMeasurement<T> | undefined;

    const clearTimer = (): void => {
      if (timer !== -1) clock.clearTimer(timer);
      timer = -1;
    };

    const finish = (): void => {
      settled = true;
      clearTimer();
      for (const request of pending.values()) {
        request.abandoned = true;
        try { request.cancel?.(); } catch (_) {}
      }
      pending.clear();
      if (!admit()) {
        reject(new Error('request_updated'));
        return;
      }
      const attempts: RouteMeasurement<T>[] = [];
      for (let i = 0; i < candidates.length; i++) {
        const measurement = completed.get(i);
        if (measurement) attempts.push(measurement);
      }
      resolve({ winner: best?.candidate, value: best?.value, attempts });
    };

    const startNext = (): void => {
      const index = nextIndex++;
      const request: PendingProbe = { started: clock.now(), abandoned: false };
      nextStart = request.started + HUB_ROUTE_STAGGER_MS;
      pending.set(index, request);
      measureProbe(candidates[index], probe, request, clock).then((measurement: RouteMeasurement<T>): void => {
        if (settled) return;
        pending.delete(index);
        const now = clock.now();
        if (!admit() || (best && now > compareUntil)) {
          finish();
          return;
        }
        completed.set(index, measurement);
        if (racing && measurement.ok) {
          if (!best) compareUntil = now + HUB_ROUTE_STAGGER_MS;
          if (!best || measurement.rttMs < best.rttMs) best = measurement;
        } else if (index === nextIndex - 1) {
          nextStart = now;
        }
        advance();
      });
    };

    const advance = (): void => {
      clearTimer();
      if (!admit()) {
        finish();
        return;
      }
      const now = clock.now();
      if (racing && !best && nextIndex < candidates.length && (pending.size === 0 || now >= nextStart)) {
        startNext();
      }
      if (pending.size === 0) {
        finish();
        return;
      }
      if (best) {
        let latestStart = 0;
        for (const request of pending.values()) latestStart = Math.max(latestStart, request.started);
        // After this point even the most recently started probe cannot beat the best RTT.
        const deadline = Math.min(compareUntil, latestStart + best.rttMs);
        if (deadline <= now) finish();
        else timer = clock.setTimer(finish, deadline - now);
      } else if (racing && nextIndex < candidates.length) {
        timer = clock.setTimer(advance, Math.max(0, nextStart - clock.now()));
      }
    };

    if (!racing && admit()) {
      while (nextIndex < candidates.length) startNext();
    }
    advance();
  });
}
