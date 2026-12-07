import { request as httpRequest } from "node:http";
import { request as httpsRequest } from "node:https";
import type { TLSSocket } from "node:tls";
import { MAX_ALT_CANDIDATES, MAX_VIA_CANDIDATES, usesViaPairing, validateCandidateURL } from "./connect-input.js";
import type { HubConnectInput, ParseConnectOptions } from "./connect-input.js";
import { allowPinnedSessionRequest, isValidPin, verifyPinnedCertificate } from "./tls-pin.js";
import type { HubPin } from "./tls-pin.js";
import { parseHubAddress } from "./urls.js";
import type { HubAddress } from "./urls.js";

/** Timeout for each concurrent `GET /api/v1/health` probe (docs/protocol/multi-hub.md). */
export const PROBE_TIMEOUT_MS = 3_000;
/** Head start for each automatic candidate and maximum wait to compare overlapping probes. */
export const ROUTE_STAGGER_MS = 200;
/** Interval for comparing verified routes while the desktop is active. */
export const CENTER_RECHECK_MS = 5 * 60 * 1_000;
/** Minimum interval between automatic active-failure failover probes. */
export const FAILOVER_COOLDOWN_MS = 10_000;
/** Maximum bytes accepted from unauthenticated `GET /api/v1/health`. */
export const MAX_HEALTH_BYTES = 64 * 1024;

export interface SavedHubRoute {
  readonly primary: string;
  readonly hubId?: string;
  readonly alt?: readonly string[];
  readonly via?: readonly string[];
}

export interface RouteCandidate {
  readonly hub: HubAddress;
  readonly center: boolean;
  /** Original address position: 0 for primary `url`, 1..N for `alt`; 0 for `via` members. */
  readonly address: number;
  readonly hubId?: string;
  /** Accept a member whose `/api/v1/health` reports `center.hub_id == hubId` (#19592). */
  readonly allowCenter: boolean;
  /** SPKI pin for direct-TLS center endpoints; never set on `via` member candidates. */
  readonly pin?: HubPin;
}

export interface HealthIdentity {
  readonly hubId?: string;
  readonly hubName?: string;
  readonly centerHubId?: string;
}

export type ProbeOutcome = "answers" | "not_your_hub" | "unreachable" | "tls_error";

export interface ProbeResult {
  readonly outcome: ProbeOutcome;
  readonly identity?: HealthIdentity;
  readonly error?: unknown;
}

export interface TriedCandidate extends ProbeResult {
  readonly candidate: RouteCandidate;
  readonly rttMs?: number;
}

export interface RaceResult {
  readonly winner?: RouteCandidate;
  readonly identity?: HealthIdentity;
  readonly tried: readonly TriedCandidate[];
}

export type CandidateInspector = (candidate: RouteCandidate, signal: AbortSignal) => Promise<ProbeResult>;

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed || undefined;
}

function derToPem(raw: Buffer): string {
  const b64 = raw.toString("base64").match(/.{1,64}/g)?.join("\n") ?? "";
  return `-----BEGIN CERTIFICATE-----\n${b64}\n-----END CERTIFICATE-----\n`;
}

function isTLSError(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  const code = String((error as { code?: unknown }).code ?? "");
  const message = String((error as { message?: unknown }).message ?? "");
  const haystack = `${code} ${message}`;
  return /ERR_CERT_|ERR_SSL_|ERR_TLS_|DEPTH_ZERO_SELF_SIGNED_CERT|SELF_SIGNED_CERT_IN_CHAIN|UNABLE_TO_VERIFY_LEAF_SIGNATURE|CERT_HAS_EXPIRED|CERT_NOT_YET_VALID|HOSTNAME_MISMATCH|ERR_TLS_CERT_ALTNAME_INVALID/.test(haystack);
}

/** Pure classification of one `GET /api/v1/health` HTTP response against an optional expected `hub_id`
 *  (and `center.hub_id` on a member hub when `allowCenter` is true), matching iOS `HubRoute.healthOutcome`. */
export function classifyHealthResponse(
  status: number,
  body: string,
  expectedHubId?: string,
  allowCenter = false,
): ProbeResult {
  if (status !== 200) return { outcome: "unreachable" };
  let decoded: unknown;
  try { decoded = JSON.parse(body); } catch { return { outcome: "unreachable" }; }
  if (!decoded || typeof decoded !== "object" || Array.isArray(decoded)) {
    return { outcome: "unreachable" };
  }
  const obj = decoded as Record<string, unknown>;
  const gotHubId = nonEmptyString(obj.hub_id);
  const gotHubName = nonEmptyString(obj.hub_name);
  const centerObj = obj.center && typeof obj.center === "object" && !Array.isArray(obj.center)
    ? obj.center as Record<string, unknown>
    : undefined;
  const gotCenterHubId = nonEmptyString(centerObj?.hub_id);

  const identity: HealthIdentity = {
    ...(gotHubId ? { hubId: gotHubId } : {}),
    ...(gotHubName ? { hubName: gotHubName } : {}),
    ...(gotCenterHubId ? { centerHubId: gotCenterHubId } : {}),
  };

  const want = nonEmptyString(expectedHubId);
  if (want) {
    const matchesHub = gotHubId === want;
    const matchesCenter = allowCenter && gotCenterHubId === want;
    if (!matchesHub && !matchesCenter) {
      if (gotHubId || (allowCenter && gotCenterHubId)) {
        return { outcome: "not_your_hub", identity };
      }
      return { outcome: "unreachable", identity };
    }
  }
  return { outcome: obj.ok === true ? "answers" : "unreachable", identity };
}

/** Run an unauthenticated `GET /api/v1/health` probe against one candidate (no redirects, 64 KB cap, bounded timeout).
 *  Unpinned candidates (including all `via` members) enforce system CA trust; pinned direct-TLS center candidates verify
 *  the leaf certificate's SPKI SHA-256 hash against `candidate.pin`. */
export function inspectCandidate(
  candidate: RouteCandidate,
  signal?: AbortSignal,
  options?: { readonly timeoutMs?: number },
): Promise<ProbeResult> {
  const timeoutMs = options?.timeoutMs ?? PROBE_TIMEOUT_MS;
  if (signal?.aborted) {
    return Promise.resolve({ outcome: "unreachable" });
  }

  let healthURL: URL;
  try {
    healthURL = new URL("api/v1/health", candidate.hub.url);
  } catch (error) {
    return Promise.resolve({ outcome: "unreachable", error });
  }

  const pin = candidate.pin;
  if (pin) {
    if (!isValidPin(pin.fp) || !allowPinnedSessionRequest(healthURL.href, pin)) {
      const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
      return Promise.resolve({ outcome: "tls_error", error });
    }
  }

  return new Promise<ProbeResult>(resolve => {
    let settled = false;
    let pinVerified = !pin;
    let timeoutHandle: ReturnType<typeof setTimeout> | undefined;

    const finish = (result: ProbeResult) => {
      if (settled) return;
      settled = true;
      if (timeoutHandle) clearTimeout(timeoutHandle);
      signal?.removeEventListener("abort", onAbort);
      resolve(result);
    };

    const req = healthURL.protocol === "https:"
      ? httpsRequest(healthURL, {
          method: "GET",
          agent: false,
          rejectUnauthorized: !pin,
          headers: { accept: "application/json" },
        })
      : httpRequest(healthURL, {
          method: "GET",
          agent: false,
          headers: { accept: "application/json" },
        });

    const onAbort = () => {
      req.destroy();
      finish({ outcome: "unreachable" });
    };
    signal?.addEventListener("abort", onAbort, { once: true });

    timeoutHandle = setTimeout(() => {
      const error = Object.assign(new Error("ERR_CONNECTION_TIMED_OUT"), { code: "ERR_CONNECTION_TIMED_OUT" });
      req.destroy(error);
      finish({ outcome: "unreachable", error });
    }, timeoutMs);

    if (pin && healthURL.protocol === "https:") {
      req.on("socket", socket => {
        const tlsSocket = socket as TLSSocket;
        tlsSocket.once("secureConnect", () => {
          const peer = tlsSocket.getPeerCertificate(false);
          const verdict = peer && peer.raw && peer.raw.length > 0
            ? verifyPinnedCertificate({
                hostname: healthURL.hostname,
                certificateData: derToPem(peer.raw),
                verificationResult: tlsSocket.authorized ? "OK" : String(tlsSocket.authorizationError ?? "CERT_AUTHORITY_INVALID"),
              }, pin)
            : -2;
          if (verdict !== 0) {
            const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
            req.destroy(error);
            finish({ outcome: "tls_error", error });
            return;
          }
          pinVerified = true;
        });
      });
    }

    req.on("response", res => {
      if (!pinVerified) {
        const error = Object.assign(new Error("ERR_CERT_AUTHORITY_INVALID"), { code: "ERR_CERT_AUTHORITY_INVALID" });
        res.destroy();
        req.destroy(error);
        finish({ outcome: "tls_error", error });
        return;
      }
      const chunks: Buffer[] = [];
      let totalBytes = 0;
      res.on("data", (chunk: Buffer | string) => {
        const buf = typeof chunk === "string" ? Buffer.from(chunk, "utf8") : chunk;
        totalBytes += buf.length;
        if (totalBytes > MAX_HEALTH_BYTES) {
          res.destroy();
          req.destroy();
          finish({ outcome: "unreachable" });
          return;
        }
        chunks.push(buf);
      });
      res.on("end", () => {
        const body = Buffer.concat(chunks).toString("utf8");
        finish(classifyHealthResponse(res.statusCode ?? 0, body, candidate.hubId, candidate.allowCenter));
      });
      res.on("error", error => {
        finish({ outcome: isTLSError(error) ? "tls_error" : "unreachable", error });
      });
    });

    req.on("error", error => {
      finish({ outcome: isTLSError(error) ? "tls_error" : "unreachable", error });
    });

    req.end();
  });
}

/** Build pairing probe candidates in priority order: `url` (center, 0), `alt` (center, 1+), then `via` members. */
export function pairingCandidates(input: HubConnectInput): readonly RouteCandidate[] {
  const via = usesViaPairing(input) ? input.via : undefined;
  const allowCenter = via !== undefined;
  const out: RouteCandidate[] = [
    {
      hub: input.hub,
      center: true,
      address: 0,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter,
      ...(input.pin ? { pin: input.pin } : {}),
    },
  ];
  const altList = input.alt ?? [];
  for (let i = 0; i < altList.length; i++) {
    const altHub = altList[i]!;
    const altFP = input.altPins?.[altHub.url.origin];
    const altPin = altFP && isValidPin(altFP) ? { origin: altHub.url.origin, fp: altFP } : undefined;
    out.push({
      hub: altHub,
      center: true,
      address: i + 1,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter,
      ...(altPin ? { pin: altPin } : {}),
    });
  }
  for (const viaHub of via ?? []) {
    out.push({
      hub: viaHub,
      center: false,
      address: 0,
      ...(input.hubId ? { hubId: input.hubId } : {}),
      allowCenter: true,
    });
  }
  return out;
}

/** Build a persisted route record when at least one `alt` or `via` candidate exists alongside the primary hub. */
export function buildSavedHubRoute(input: {
  readonly primary: HubAddress;
  readonly hubId?: string;
  readonly alt?: readonly HubAddress[];
  readonly via?: readonly HubAddress[];
  readonly answeredMember?: HubAddress;
}): SavedHubRoute | undefined {
  const seen = new Set<string>([input.primary.url.href]);
  const alt: string[] = [];
  for (const item of input.alt ?? []) {
    if (alt.length >= MAX_ALT_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    alt.push(item.url.href);
  }
  const via: string[] = [];
  for (const item of [...(input.via ?? []), ...(input.answeredMember ? [input.answeredMember] : [])]) {
    if (via.length >= MAX_VIA_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    via.push(item.url.href);
  }
  if (alt.length === 0 && via.length === 0) return undefined;
  const cleanHubId = nonEmptyString(input.hubId);
  return {
    primary: input.primary.url.href,
    ...(cleanHubId ? { hubId: cleanHubId } : {}),
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
  };
}

/** Restore and validate a persisted `SavedHubRoute` from `desktop-state.json`. */
export function parseSavedHubRoute(
  raw: unknown,
  options?: { readonly expectedPrimary?: HubAddress; readonly allowLoopbackHTTP?: boolean },
): SavedHubRoute | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
  const record = raw as Record<string, unknown>;
  if (typeof record.primary !== "string") return undefined;
  let primary: HubAddress;
  try { primary = parseHubAddress(record.primary); } catch { return undefined; }
  if (options?.expectedPrimary && options.expectedPrimary.url.href !== primary.url.href) {
    return undefined;
  }
  const hubId = nonEmptyString(record.hubId);
  const seen = new Set<string>([primary.url.href]);
  const alt: string[] = [];
  if (Array.isArray(record.alt)) {
    for (const entry of record.alt) {
      if (alt.length >= MAX_ALT_CANDIDATES || typeof entry !== "string") continue;
      const valid = validateCandidateURL(entry, { allowHTTP: true, allowLoopbackHTTP: false });
      if (!valid || seen.has(valid.url.href)) continue;
      seen.add(valid.url.href);
      alt.push(valid.url.href);
    }
  }
  const via: string[] = [];
  if (Array.isArray(record.via)) {
    for (const entry of record.via) {
      if (via.length >= MAX_VIA_CANDIDATES || typeof entry !== "string") continue;
      const valid = validateCandidateURL(entry, {
        allowHTTP: false,
        allowLoopbackHTTP: options?.allowLoopbackHTTP ?? false,
      });
      if (!valid || seen.has(valid.url.href)) continue;
      seen.add(valid.url.href);
      via.push(valid.url.href);
    }
  }
  if (alt.length === 0 && via.length === 0) return undefined;
  return {
    primary: primary.url.href,
    ...(hubId ? { hubId } : {}),
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
  };
}

/** Build runtime routing candidates from a saved route: primary (center, 0), alt (center, 1+), via members (allowCenter). */
export function routeCandidates(
  route: SavedHubRoute,
  pins?: Readonly<Record<string, string>>,
  options?: ParseConnectOptions,
): readonly RouteCandidate[] {
  const primary = parseHubAddress(route.primary);
  const pinFor = (hub: HubAddress): HubPin | undefined => {
    const fp = pins?.[hub.url.origin];
    return fp && isValidPin(fp) && hub.url.protocol === "https:" ? { origin: hub.url.origin, fp } : undefined;
  };
  const seen = new Set<string>([primary.url.href]);
  const primaryPin = pinFor(primary);
  const out: RouteCandidate[] = [
    {
      hub: primary,
      center: true,
      address: 0,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: false,
      ...(primaryPin ? { pin: primaryPin } : {}),
    },
  ];
  let addressIndex = 1;
  for (const rawAlt of route.alt ?? []) {
    if (addressIndex > MAX_ALT_CANDIDATES) break;
    const altHub = validateCandidateURL(rawAlt, { allowHTTP: true, allowLoopbackHTTP: false });
    if (!altHub || seen.has(altHub.url.href)) continue;
    seen.add(altHub.url.href);
    const altPin = pinFor(altHub);
    out.push({
      hub: altHub,
      center: true,
      address: addressIndex++,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: false,
      ...(altPin ? { pin: altPin } : {}),
    });
  }
  let viaCount = 0;
  for (const rawVia of route.via ?? []) {
    if (viaCount >= MAX_VIA_CANDIDATES) break;
    const viaHub = validateCandidateURL(rawVia, {
      allowHTTP: false,
      allowLoopbackHTTP: options?.allowLoopbackHTTP ?? false,
    });
    if (!viaHub || seen.has(viaHub.url.href)) continue;
    seen.add(viaHub.url.href);
    viaCount++;
    out.push({
      hub: viaHub,
      center: false,
      address: 0,
      ...(route.hubId ? { hubId: route.hubId } : {}),
      allowCenter: true,
    });
  }
  return out;
}

const MAX_NETWORK_HISTORIES = 8;

interface RouteHistory {
  readonly samples: Map<string, number>;
  preferred?: string;
}

/** In-memory hints for one hub group. The next dial still verifies the selected candidate. */
export class HubRoutePreferences {
  private readonly histories = new Map<string, RouteHistory>();

  order(network: string, candidates: readonly RouteCandidate[]): readonly RouteCandidate[] {
    const history = this.histories.get(network);
    if (!history) return candidates;
    return [...candidates].sort((a, b) => {
      const aURL = a.hub.url.href;
      const bURL = b.hub.url.href;
      const aPreferred = aURL === history.preferred;
      const bPreferred = bURL === history.preferred;
      if (aPreferred !== bPreferred) return aPreferred ? -1 : 1;
      const aRtt = history.samples.get(aURL) ?? Infinity;
      const bRtt = history.samples.get(bURL) ?? Infinity;
      return aRtt === bRtt ? 0 : aRtt - bRtt;
    });
  }

  record(network: string, tried: readonly TriedCandidate[]): void {
    const history = this.histories.get(network) ?? { samples: new Map<string, number>() };
    for (const { candidate, rttMs } of tried) {
      if (rttMs === undefined) continue;
      const url = candidate.hub.url.href;
      const previous = history.samples.get(url);
      history.samples.set(url, previous === undefined ? rttMs : (previous + rttMs) / 2);
    }
    this.histories.delete(network);
    this.histories.set(network, history);
    if (this.histories.size > MAX_NETWORK_HISTORIES) {
      const oldest = this.histories.keys().next().value!;
      this.histories.delete(oldest);
    }
  }

  prefer(network: string, candidate: RouteCandidate): void {
    const history = this.histories.get(network);
    if (history) history.preferred = candidate.hub.url.href;
  }

  smoothedRtt(network: string, candidate: RouteCandidate): number {
    return this.histories.get(network)?.samples.get(candidate.hub.url.href) ?? Infinity;
  }
}

interface ProbeClock {
  readonly now?: () => number;
  readonly setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  readonly clearTimer?: (handle: ReturnType<typeof setTimeout>) => void;
}

interface RaceOptions extends ProbeClock {
  readonly inspect?: CandidateInspector;
  readonly signal?: AbortSignal;
  readonly preferences?: HubRoutePreferences;
  readonly network?: string | (() => string);
}

async function measureCandidate(
  candidate: RouteCandidate,
  inspect: CandidateInspector,
  signal: AbortSignal,
  now: () => number,
  started = now(),
): Promise<TriedCandidate> {
  try {
    const result = await inspect(candidate, signal);
    return { candidate, ...result, ...(result.outcome === "answers" ? { rttMs: now() - started } : {}) };
  } catch (error) {
    return { candidate, outcome: isTLSError(error) ? "tls_error" : "unreachable", error };
  }
}

/** Start the next probe on failure or after a head start. Compare only overlapping probes once one verifies. */
export function raceCandidates(candidates: readonly RouteCandidate[], options?: RaceOptions): Promise<RaceResult> {
  const networkOption = options?.network ?? "default";
  const readNetwork = typeof networkOption === "function" ? networkOption : undefined;
  const network = typeof networkOption === "function" ? networkOption() : networkOption;
  const ordered = options?.preferences?.order(network, candidates) ?? candidates;
  const inspect = options?.inspect ?? inspectCandidate;
  const now = options?.now ?? (() => performance.now());
  const setTimer = options?.setTimer ?? setTimeout;
  const clearTimer = options?.clearTimer ?? clearTimeout;
  const parent = options?.signal;

  return new Promise(resolve => {
    const ac = new AbortController();
    const pending = new Map<RouteCandidate, number>();
    const results = new Map<RouteCandidate, TriedCandidate>();
    let next = 0;
    let best: (TriedCandidate & { readonly rttMs: number }) | undefined;
    let compareUntil = Infinity;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let settled = false;

    const finish = () => {
      if (settled) return;
      settled = true;
      if (timer !== undefined) clearTimer(timer);
      parent?.removeEventListener("abort", finish);
      ac.abort();
      const tried = candidates.map(candidate => results.get(candidate) ?? { candidate, outcome: "unreachable" as const });
      if (parent?.aborted || (readNetwork && readNetwork() !== network)) {
        resolve({ tried });
        return;
      }
      options?.preferences?.record(network, tried);
      if (best) options?.preferences?.prefer(network, best.candidate);
      resolve({ ...(best ? { winner: best.candidate } : {}), ...(best?.identity ? { identity: best.identity } : {}), tried });
    };

    const compare = (rttMs: number) => {
      if (timer !== undefined) clearTimer(timer);
      // A pending probe cannot improve on the winner once its own elapsed time reaches the best RTT.
      const deadline = Math.min(compareUntil, Math.max(...pending.values()) + rttMs);
      const remaining = deadline - now();
      if (remaining <= 0) finish();
      else timer = setTimer(finish, Math.ceil(remaining));
    };

    const startNext = () => {
      if (timer !== undefined) clearTimer(timer);
      const candidate = ordered[next++]!;
      const started = now();
      pending.set(candidate, started);
      timer = next < ordered.length ? setTimer(startNext, ROUTE_STAGGER_MS) : undefined;
      void measureCandidate(candidate, inspect, ac.signal, now, started).then(result => {
        if (settled) return;
        pending.delete(candidate);
        results.set(candidate, result);
        if (result.rttMs !== undefined) {
          if (!best) compareUntil = now() + ROUTE_STAGGER_MS;
          if (!best || result.rttMs < best.rttMs) best = { ...result, rttMs: result.rttMs };
        }
        if (best) compare(best.rttMs);
        else if (next < ordered.length && ordered[next - 1] === candidate) startNext();
        else if (pending.size === 0) finish();
      });
    };

    if (parent?.aborted || ordered.length === 0) finish();
    else {
      parent?.addEventListener("abort", finish, { once: true });
      startNext();
    }
  });
}

/** Pair only through a verified candidate before handing off credentials. */
export function probePairing(candidates: readonly RouteCandidate[], options?: RaceOptions): Promise<RaceResult> {
  return raceCandidates(candidates, options);
}

/** Single configured addresses dial directly. Keep the primary as the retry path if no probe answers. */
export async function pickRoute(
  candidates: readonly RouteCandidate[],
  options?: RaceOptions,
): Promise<RouteCandidate | undefined> {
  if (options?.signal?.aborted) return undefined;
  if (candidates.length <= 1) return candidates[0];
  const result = await raceCandidates(candidates, options);
  return options?.signal?.aborted ? undefined : result.winner ?? candidates[0];
}

const CONNECTIVITY_ERRORS = new Set([
  "ERR_CONNECTION_REFUSED",
  "ERR_CONNECTION_RESET",
  "ERR_CONNECTION_TIMED_OUT",
  "ERR_CONNECTION_CLOSED",
  "ERR_CONNECTION_FAILED",
  "ERR_NAME_NOT_RESOLVED",
  "ERR_ADDRESS_UNREACHABLE",
  "ERR_NETWORK_CHANGED",
  "ERR_INTERNET_DISCONNECTED",
  "ERR_TIMED_OUT",
  "ERR_SOCKET_NOT_CONNECTED",
  "ERR_TUNNEL_CONNECTION_FAILED",
]);

/** Whether a Chromium `webRequest.onErrorOccurred` / `did-fail-load` error code indicates connectivity loss. */
export function isConnectivityFailureError(errorCode: string): boolean {
  const match = errorCode.match(/\bERR_[A-Z0-9_]+\b/);
  return match !== null && CONNECTIVITY_ERRORS.has(match[0]);
}

export interface HubRouteControllerOptions extends ProbeClock {
  readonly route: SavedHubRoute;
  readonly active: HubAddress;
  readonly pins?: Readonly<Record<string, string>>;
  readonly allowLoopbackHTTP?: boolean;
  readonly inspect?: CandidateInspector;
  readonly recheckMs?: number;
  readonly failoverCooldownMs?: number;
  readonly canRecheck?: () => boolean;
  readonly onReroute: (target: RouteCandidate, signal: AbortSignal, reason: "latency" | "failure") => Promise<boolean>;
  readonly preferences?: HubRoutePreferences;
  readonly network?: () => string;
}

function materiallyFaster(alternative: number, active: number): boolean {
  const gain = active - alternative;
  return gain >= 50 && gain >= active * 0.25;
}

/** Rechecks a live route for sustained improvement. A reported connection failure has its own cooldown. */
export class HubRouteController {
  private current: HubAddress;
  private readonly candidates: readonly RouteCandidate[];
  private readonly inspect: CandidateInspector;
  private readonly preferences: HubRoutePreferences;
  private readonly recheckMs: number;
  private readonly failoverCooldownMs: number;
  private readonly canRecheck: () => boolean;
  private readonly onReroute: HubRouteControllerOptions["onReroute"];
  private readonly setTimer: NonNullable<ProbeClock["setTimer"]>;
  private readonly clearTimer: NonNullable<ProbeClock["clearTimer"]>;
  private readonly now: () => number;
  private readonly readNetwork: () => string;

  private network: string;
  private networkRecheckPending = false;
  private previousChallenge: { candidate: RouteCandidate; activeFailed: boolean } | undefined;
  private recheckTimer: ReturnType<typeof setTimeout> | undefined;
  private inFlight: AbortController | undefined;
  private activeFailurePending = false;
  private lastFailoverAt = -Infinity;
  private stopped = false;

  constructor(options: HubRouteControllerOptions) {
    this.current = options.active;
    this.candidates = routeCandidates(options.route, options.pins, {
      allowLoopbackHTTP: options.allowLoopbackHTTP ?? false,
    });
    this.inspect = options.inspect ?? inspectCandidate;
    this.preferences = options.preferences ?? new HubRoutePreferences();
    this.recheckMs = options.recheckMs ?? CENTER_RECHECK_MS;
    this.failoverCooldownMs = options.failoverCooldownMs ?? FAILOVER_COOLDOWN_MS;
    this.canRecheck = options.canRecheck ?? (() => true);
    this.onReroute = options.onReroute;
    this.setTimer = options.setTimer ?? setTimeout;
    this.clearTimer = options.clearTimer ?? clearTimeout;
    this.now = options.now ?? (() => performance.now());
    this.readNetwork = options.network ?? (() => "default");
    this.network = this.readNetwork();
  }

  get active(): HubAddress { return this.current; }

  start(): void {
    this.syncTimer();
  }

  stop(): void {
    this.stopped = true;
    this.cancelTimer();
    this.inFlight?.abort();
  }

  setActive(next: HubAddress): void {
    if (this.current.url.href === next.url.href) return;
    this.current = next;
    this.previousChallenge = undefined;
    this.inFlight?.abort();
    this.syncTimer();
  }

  private cancelTimer(): void {
    if (this.recheckTimer !== undefined) {
      this.clearTimer(this.recheckTimer);
      this.recheckTimer = undefined;
    }
  }

  private syncTimer(): void {
    this.cancelTimer();
    if (this.stopped || this.candidates.length <= 1) return;
    this.recheckTimer = this.setTimer(() => {
      this.recheckTimer = undefined;
      void this.recheckPreferred().finally(() => {
        if (this.recheckTimer === undefined) this.syncTimer();
      });
    }, this.recheckMs);
  }

  private updateNetwork(): void {
    const network = this.readNetwork();
    if (network === this.network) return;
    this.network = network;
    this.networkRecheckPending = true;
    this.previousChallenge = undefined;
    this.inFlight?.abort();
  }

  /** Start a new comparison when the active network changes. Keep old hints for returning to that network. */
  async refreshNetwork(): Promise<RouteCandidate | undefined> {
    if (this.stopped || this.candidates.length <= 1) return undefined;
    this.updateNetwork();
    if (!this.networkRecheckPending || this.inFlight || !this.canRecheck()) return undefined;
    this.syncTimer();
    return this.recheckPreferred();
  }

  /** Compare fresh health samples concurrently, including the active route, on the same network. */
  async recheckPreferred(): Promise<RouteCandidate | undefined> {
    if (this.stopped || this.candidates.length <= 1) return undefined;
    this.updateNetwork();
    if (!this.canRecheck()) {
      this.previousChallenge = undefined;
      return undefined;
    }
    if (this.inFlight) return undefined;
    this.networkRecheckPending = false;
    const network = this.network;
    const ac = new AbortController();
    this.inFlight = ac;
    try {
      const ordered = this.preferences.order(network, this.candidates);
      const tried = await Promise.all(ordered.map(candidate => measureCandidate(candidate, this.inspect, ac.signal, this.now)));
      this.updateNetwork();
      if (ac.signal.aborted || !this.canRecheck()) {
        this.previousChallenge = undefined;
        return undefined;
      }
      if (this.activeFailurePending) return undefined;
      const active = tried.find(sample => sample.candidate.hub.url.href === this.current.url.href);
      if (!active) return undefined;
      this.preferences.record(network, tried);
      const currentRtt = active.rttMs;
      const currentAverage = this.preferences.smoothedRtt(network, active.candidate);
      let challenger: RouteCandidate | undefined;
      let fastest = Infinity;
      for (const { candidate, rttMs } of tried) {
        if (candidate === active.candidate || rttMs === undefined) continue;
        const average = this.preferences.smoothedRtt(network, candidate);
        if (currentRtt !== undefined && !(materiallyFaster(rttMs, currentRtt) && materiallyFaster(average, currentAverage))) {
          continue;
        }
        if (average < fastest) {
          challenger = candidate;
          fastest = average;
        }
      }
      const activeFailed = currentRtt === undefined;
      const previous = this.previousChallenge;
      this.previousChallenge = challenger ? { candidate: challenger, activeFailed } : undefined;
      if (!challenger || previous?.candidate !== challenger || previous.activeFailed !== activeFailed) return undefined;
      this.previousChallenge = undefined;
      return await this.switchTo(challenger, ac, activeFailed ? "failure" : "latency");
    } finally {
      this.finishProbes();
    }
  }

  /** Verify the active route before failing over after a Chromium connectivity error. */
  async handleActiveFailure(): Promise<RouteCandidate | undefined> {
    if (this.stopped || this.candidates.length <= 1) return undefined;
    this.updateNetwork();
    const current = this.candidates.find(c => c.hub.url.href === this.current.url.href);
    const now = this.now();
    if (!current || now - this.lastFailoverAt < this.failoverCooldownMs) return undefined;
    if (this.inFlight) {
      this.activeFailurePending = true;
      return undefined;
    }
    this.lastFailoverAt = now;
    this.previousChallenge = undefined;

    const network = this.network;
    const ac = new AbortController();
    this.inFlight = ac;
    try {
      const currentProbe = measureCandidate(current, this.inspect, ac.signal, this.now);
      const alternatives = this.preferences.order(network, this.candidates.filter(c => c !== current));
      const race = raceCandidates(alternatives, {
        inspect: this.inspect, signal: ac.signal, now: this.now, setTimer: this.setTimer, clearTimer: this.clearTimer,
      });
      const active = await currentProbe;
      this.updateNetwork();
      if (ac.signal.aborted) return undefined;
      if (active.rttMs !== undefined) {
        this.preferences.record(network, [active]);
        return undefined;
      }
      const result = await race;
      this.updateNetwork();
      if (ac.signal.aborted || !result.winner) return undefined;
      this.preferences.record(network, result.tried);
      return await this.switchTo(result.winner, ac, "failure");
    } finally {
      ac.abort();
      this.finishProbes();
    }
  }

  private finishProbes(): void {
    this.inFlight = undefined;
    if (!this.activeFailurePending) return;
    this.activeFailurePending = false;
    void this.handleActiveFailure();
  }

  private async switchTo(
    target: RouteCandidate, ac: AbortController, reason: "latency" | "failure",
  ): Promise<RouteCandidate | undefined> {
    if (!await this.onReroute(target, ac.signal, reason) || ac.signal.aborted) return undefined;
    this.current = target.hub;
    this.updateNetwork();
    if (!ac.signal.aborted) this.preferences.prefer(this.network, target);
    this.syncTimer();
    return target;
  }
}
