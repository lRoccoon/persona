import type { PairingSshRoute } from '../models/PairingSsh';
import type { TransportProxy } from './HubTransport';
import { HubAccess } from '../core/HubAccess';
import {
  HEALTH_PROBE_TIMEOUT_MS,
  PAIRING_ALLOWED_KEYS,
  buildMeshRouteCandidates,
  candidateTlsPin,
  canonicalUrlKey,
  isAllowedAltAddress,
  isPrivateOrLanHost,
  parseAltCandidates,
  parseViaCandidates,
  resolveHelloHubIdentity,
  verifyMemberOrPrimaryHealth
} from '../core/MeshPairing';
import type { MeshRouteCandidate, RankReachableResult, RankedProbeAttempt } from '../core/MeshPairing';
import { measureHubRoutes, raceHubRoutes } from '../core/HubRouteSelection';
import type { RouteClock, RouteMeasurement, RouteProbe, RouteSelection } from '../core/HubRouteSelection';
import { isPairingScheme } from '../core/WireCompatibility';
import { url } from '@kit.ArkTS';
import { systemDateTime } from '@kit.BasicServicesKit';
import { EndpointConfig, HubTransport, hubCredentialOrigin, normalizeBaseUrl } from './HubTransport';

const routeClock: RouteClock = {
  now: (): number => systemDateTime.getUptime(systemDateTime.TimeType.STARTUP),
  setTimer: (callback: () => void, delayMs: number): number => setTimeout(callback, delayMs),
  clearTimer: (timer: number): void => clearTimeout(timer)
};

export class PairingTarget {
  readonly baseUrl: string;
  readonly hubId: string;
  readonly name: string;
  readonly pin: string;
  readonly isVia: boolean;
  constructor(baseUrl: string, hubId: string, name: string, pin: string, isVia: boolean = false) {
    this.baseUrl = baseUrl; this.hubId = hubId; this.name = name; this.pin = pin; this.isVia = isVia;
  }
}

export interface ReachableRoute {
  readonly url: string;
  readonly isVia: boolean;
  readonly pin: string;
}

function only(params: url.URLParams, name: string, required: boolean = false): string {
  const values = params.getAll(name);
  if (values.length > 1 || (required && values.length !== 1)) throw new Error('invalid_pairing');
  return values.length === 1 ? values[0] : '';
}

function safeString(data: Record<string, Object>, key: string): string {
  const value = data[key];
  return typeof value === 'string' ? value as string : '';
}

export class Pairing {
  private readonly baseUrl: string;
  private selectedUrl: string;
  private selectedIsVia: boolean = false;
  private selectedPin: string;
  private readonly addresses: string[];
  private readonly viaUrls: string[];
  private readonly pairingCode: string;
  private readonly expectedHubId: string;
  private pin: string;
  private route: PairingSshRoute | undefined;
  private proxy: TransportProxy | undefined;
  private inspectedKey: string = '';
  private access: HubAccess | undefined;
  private used: boolean = false;
  private redeeming: boolean = false;

  private constructor(baseUrl: string, code: string, hubId: string, pin: string, alternates: string[] = [], via: string[] = []) {
    this.baseUrl = normalizeBaseUrl(baseUrl);
    this.selectedUrl = this.baseUrl;
    this.addresses = Pairing.addresses(this.baseUrl, alternates);
    this.viaUrls = parseViaCandidates(via, this.addresses);
    this.pairingCode = Pairing.validateCode(code);
    this.expectedHubId = hubId;
    this.pin = pin;
    this.selectedPin = pin;
  }

  get initialAddress(): string { return this.baseUrl; }
  get usesViaPairing(): boolean { return !!this.expectedHubId && this.viaUrls.length > 0; }
  get viaAddresses(): string[] { return this.viaUrls.slice(); }

  private static validateCode(code: string): string {
    const value = code.trim();
    if (!value || value.length > 8192 || /[\r\n\u0000]/.test(value)) throw new Error('invalid_pairing');
    return value;
  }

  static manual(baseUrl: string, code: string, pin: string = ''): Pairing {
    return new Pairing(baseUrl, code, '', pin);
  }

  static parse(input: string): Pairing {
    if (!input || input.length > 16384) throw new Error('invalid_pairing');
    let parsed: url.URL;
    try { parsed = url.URL.parseURL(input.trim()); } catch (_) { throw new Error('invalid_pairing'); }
    const scheme = parsed.protocol.toLowerCase();
    if (!isPairingScheme(scheme) || parsed.hostname.toLowerCase() !== 'pair' || (parsed.pathname !== '' && parsed.pathname !== '/'))
      throw new Error('invalid_pairing');
    if (parsed.username || parsed.password || parsed.hash) throw new Error('invalid_pairing');
    const params = parsed.params;
    let baseUrl = only(params, 'url', true);
    const code = only(params, 'token', true);
    const hubId = only(params, 'hub');
    const pin = only(params, 'fp');
    const tlsText = only(params, 'tls');
    // Hub pairing QR codes keep the legacy HTTP URL and carry the TLS listener port separately.
    if (tlsText) {
      const tlsPort = Number(tlsText);
      if (!Number.isInteger(tlsPort) || tlsPort < 1 || tlsPort > 65535) throw new Error('invalid_pairing');
      try {
        const endpoint = url.URL.parseURL(baseUrl);
        endpoint.protocol = 'https:';
        endpoint.port = String(tlsPort);
        baseUrl = endpoint.toString();
      } catch (_) { throw new Error('invalid_pairing'); }
    }
    params.forEach((_value: string, key: string) => { if (!PAIRING_ALLOWED_KEYS.includes(key)) throw new Error('invalid_pairing'); });
    if (hubId && hubId.length > 128) throw new Error('invalid_pairing');
    return new Pairing(baseUrl, code, hubId, pin, params.getAll('alt'), params.getAll('via'));
  }

  setSshRoute(route: PairingSshRoute, suppliedPin: string): void {
    if (this.used || this.redeeming || this.inspectedKey || this.route) throw new Error('pairing_target_changed');
    if (this.pin && suppliedPin && this.pin !== suppliedPin) throw new Error('invalid_pin');
    const pin = this.pin || suppliedPin;
    if (!/^[A-Za-z0-9_-]{43}$/.test(pin) || !this.baseUrl.startsWith('https://')) throw new Error('ssh_invalid_config');
    this.pin = pin;
    this.selectedPin = pin;
    this.route = route;
  }
  get sshRoute(): PairingSshRoute | undefined { return this.route; }
  setCloudflareAccess(clientID: string, clientSecret: string): void {
    if (this.used || this.redeeming || this.inspectedKey) throw new Error('pairing_target_changed');
    this.access = HubAccess.fromInput(hubCredentialOrigin(this.baseUrl), clientID, clientSecret);
  }

  private targetKey(target: PairingTarget): string {
    return JSON.stringify([target.baseUrl, target.hubId, target.name, target.pin, target.isVia]);
  }

  private static addresses(primary: string, alternates: string[]): string[] {
    const normalizedPrimary = normalizeBaseUrl(primary);
    const orderedAlts = parseAltCandidates(alternates, [normalizedPrimary]).map((addr: string) => normalizeBaseUrl(addr));
    const values = new Set<string>([normalizedPrimary]);
    for (const address of orderedAlts) {
      values.add(address);
    }
    return Array.from(values);
  }

  private static async verifyAddress(
    address: string,
    expectedHubId: string,
    pin: string,
    access?: HubAccess,
    proxy?: TransportProxy,
    deadline: number = 0,
    isVia: boolean = false,
    registerCancel?: (cancel: () => void) => void
  ): Promise<PairingTarget> {
    const effectivePin = candidateTlsPin(pin, isVia, address);
    const anonymous = new HubTransport(new EndpointConfig(address, expectedHubId, '', effectivePin, '', [], proxy, access));
    let timer = -1;
    try {
      const raw = deadline > 0 ? await Promise.race([anonymous.request('/api/v1/health'), new Promise<never>((_resolve, reject) => {
        const cancel = (): void => {
          if (timer !== -1) clearTimeout(timer);
          reject(new Error('hub_unavailable'));
          anonymous.close();
        };
        timer = setTimeout(cancel, deadline);
        registerCancel?.(cancel);
      })]) : await anonymous.request('/api/v1/health');
      const verdict = verifyMemberOrPrimaryHealth(raw, expectedHubId, isVia);
      if (!verdict.accepted) throw new Error(verdict.reason);
      return new PairingTarget(address, verdict.hubId, verdict.hubName, effectivePin, isVia);
    } finally { if (timer !== -1) clearTimeout(timer); anonymous.close(); }
  }

  private static selectProbeFailure<T>(result: RankReachableResult<T>, runtimeReconnect: boolean = false): Error {
    let accessFailure: Error | undefined;
    let mismatchFailure: Error | undefined;
    let lastFailure: Error | undefined;
    const allPrivate = result.attempts.length > 0 &&
      result.attempts.every((a: RankedProbeAttempt<T>) => isPrivateOrLanHost(a.candidate.url));
    for (const attempt of result.attempts) {
      if (attempt.ok || !attempt.error) continue;
      const msg = attempt.error.message;
      const isMismatch = msg === 'hub_identity_mismatch' || msg === 'hub_pin_mismatch' || msg === 'tls_pin_mismatch';
      if (runtimeReconnect && isMismatch && !allPrivate && isPrivateOrLanHost(attempt.candidate.url)) {
        // A stale LAN IP answered as an unrelated local Hub on another network; treat as unreachable while public/via routes exist.
        continue;
      }
      lastFailure = attempt.error;
      if (msg === 'cloudflare_access_required' || msg === 'cloudflare_access_rejected') {
        accessFailure = attempt.error;
      } else if (isMismatch) {
        mismatchFailure = attempt.error;
      }
    }
    return accessFailure || mismatchFailure || lastFailure || new Error('hub_unavailable');
  }

  static async reachable(primary: string, alternatives: string[], hubId: string, pin: string, admit: () => boolean = (): boolean => true, access?: HubAccess, requireCheck: boolean = false): Promise<string> {
    if (!admit()) throw new Error('request_updated');
    // Reconnection can transfer credentials only between advertised addresses of the same pinned Hub.
    if (requireCheck && (!hubId || !pin)) throw new Error('invalid_pin');
    if (!hubId || !pin || (!alternatives.length && !requireCheck)) return primary;
    let failure: Error = new Error('hub_unavailable');
    let accessFailure: Error | undefined;
    for (const address of Pairing.addresses(primary, alternatives)) {
      if (!admit()) throw new Error('request_updated');
      try { const target = await Pairing.verifyAddress(address, hubId, pin, access, undefined, requireCheck ? HEALTH_PROBE_TIMEOUT_MS : 0); if (!admit()) throw new Error('request_updated'); return target.baseUrl; }
      catch (error) {
        failure = error as Error;
        if (failure.message === 'cloudflare_access_required' || failure.message === 'cloudflare_access_rejected') accessFailure = failure;
      }
    }
    throw accessFailure || failure;
  }

  static async reachableRoute(
    primary: string,
    alternatives: string[],
    via: string[],
    hubId: string,
    pin: string,
    admit: () => boolean = (): boolean => true,
    access?: HubAccess,
    requireCheck: boolean = false,
    manual: boolean = false
  ): Promise<ReachableRoute> {
    if (!admit()) throw new Error('request_updated');
    const cleanHubId = (hubId || '').trim();
    const candidates = buildMeshRouteCandidates(primary, cleanHubId ? alternatives : [], cleanHubId ? via : [], pin, manual);
    if (candidates.length === 1 && !requireCheck) return candidates[0];
    const result = await Pairing.selectRoutes(candidates, cleanHubId, manual, admit, access);
    if (result.winner) return result.winner;
    throw new Error('hub_unavailable');
  }

  private static routeProbe(hubId: string, access?: HubAccess): RouteProbe<PairingTarget> {
    return (candidate: MeshRouteCandidate, registerCancel: (cancel: () => void) => void): Promise<PairingTarget> =>
      Pairing.verifyAddress(candidate.url, hubId, candidate.pin, access, undefined,
        HEALTH_PROBE_TIMEOUT_MS, candidate.isVia, registerCancel);
  }

  static async selectRoutes(candidates: readonly MeshRouteCandidate[], hubId: string, manual: boolean,
    admit: () => boolean, access?: HubAccess, runtimeReconnect: boolean = true): Promise<RouteSelection<PairingTarget>> {
    if (!manual) {
      const result = await raceHubRoutes(candidates, Pairing.routeProbe(hubId, access), admit, routeClock);
      if (!result.winner) throw Pairing.selectProbeFailure(result, runtimeReconnect);
      return result;
    }
    const attempts: RouteMeasurement<PairingTarget>[] = [];
    for (const candidate of candidates) {
      const samples = await measureHubRoutes([candidate], Pairing.routeProbe(hubId, access), admit, routeClock);
      const attempt = samples[0];
      if (attempt.ok) return { winner: candidate, value: attempt.value, attempts: attempts.concat(attempt) };
      attempts.push(attempt);
    }
    throw Pairing.selectProbeFailure<PairingTarget>({ attempts: attempts }, runtimeReconnect);
  }

  static measureRoutes(candidates: readonly MeshRouteCandidate[], hubId: string,
    admit: () => boolean, access?: HubAccess): Promise<RouteMeasurement<PairingTarget>[]> {
    return measureHubRoutes(candidates, Pairing.routeProbe(hubId, access), admit, routeClock);
  }

  private routeCurrent(): boolean {
    return !this.route || (this.proxy ? this.proxy.isCurrent() : this.route.directCurrent?.(this.selectedUrl, this.pin) === true);
  }

  async inspect(): Promise<PairingTarget> {
    if (this.used) throw new Error('pairing_already_used');
    let failure: Error = new Error('hub_unavailable');
    let accessFailure: Error | undefined;
    const access = this.access, route = this.route;
    // The native forward is restricted to its selected logical Hub. Never send this pairing to an alternate directly.
    if (!route && this.expectedHubId && (this.usesViaPairing || this.addresses.length > 1)) {
      const candidates = buildMeshRouteCandidates(this.baseUrl, this.addresses.slice(1), this.viaUrls, this.pin);
      const result = await Pairing.selectRoutes(candidates, this.expectedHubId, false, (): boolean => access === this.access, access, false);
      if (result.winner && result.value) {
        if (access !== this.access) throw new Error('pairing_target_changed');
        this.selectedUrl = result.winner.url;
        this.selectedIsVia = result.winner.isVia;
        this.selectedPin = result.winner.pin;
        this.proxy = undefined;
        this.inspectedKey = this.targetKey(result.value);
        return result.value;
      }
      throw Pairing.selectProbeFailure(result);
    }

    const addresses = route ? [this.baseUrl] : this.addresses;
    for (const address of addresses) {
      if (access !== this.access) throw new Error('pairing_target_changed');
      try {
        let target: PairingTarget | undefined, proxy: TransportProxy | undefined;
        if (route?.admitDirect) {
          try { target = await Pairing.verifyAddress(address,this.expectedHubId,this.pin,access,undefined,HEALTH_PROBE_TIMEOUT_MS); }
          catch (_) { /* The same pinned authority can also be reached through the configured SSH server. */ }
          if (target) route.admitDirect(address,this.pin);
        }
        if (!target) {
          proxy = route ? await route.open(address, this.pin) : undefined;
          target = await Pairing.verifyAddress(address, this.expectedHubId, this.pin, access, proxy);
        }
        if (route && ((proxy && !proxy.isCurrent()) || this.route !== route)) throw new Error('ssh_cancelled');
        this.proxy = proxy;
        if (access !== this.access) throw new Error('pairing_target_changed');
        this.selectedUrl = address;
        this.selectedIsVia = false;
        this.selectedPin = target.pin;
        this.inspectedKey = this.targetKey(target);
        return target;
      } catch (error) {
        failure = error as Error;
        if (failure.message === 'cloudflare_access_required' || failure.message === 'cloudflare_access_rejected') accessFailure = failure;
      }
    }
    route?.close(); throw accessFailure || failure;
  }

  private static verifyAuthenticatedHello(
    baseUrl: string,
    expectedHubId: string,
    deviceToken: string,
    pin: string,
    proxy?: TransportProxy,
    access?: HubAccess
  ): Promise<string> {
    const wsTransport = new HubTransport(new EndpointConfig(baseUrl, expectedHubId, deviceToken, pin, '', [], proxy, access));
    return new Promise<string>((resolve, reject) => {
      let settled = false;
      let timer: number = -1;
      const finish = (err?: Error, hubName: string = ''): void => {
        if (settled) return;
        settled = true;
        if (timer !== -1) {
          clearTimeout(timer);
          timer = -1;
        }
        try { wsTransport.close(); } catch (_) {}
        if (err) reject(err);
        else resolve(hubName);
      };
      timer = setTimeout((): void => {
        finish(new Error('hub_unavailable'));
      }, 10000);
      wsTransport.connect(
        (payload: string): void => {
          if (settled) return;
          try {
            const parsed = JSON.parse(payload) as Record<string, Object>;
            if (parsed['type'] !== 'hello') return;
            const identity = resolveHelloHubIdentity(parsed, expectedHubId);
            if (!identity.valid) {
              finish(new Error('hub_identity_mismatch'));
              return;
            }
            finish(undefined, identity.hubName);
          } catch (_) {
            finish(new Error('hub_identity_mismatch'));
          }
        },
        (state: string, cause?: Error): void => {
          if (settled) return;
          if (state === 'offline' || state === 'closed') {
            finish(cause || new Error('hub_identity_mismatch'));
          }
        }
      ).catch((error: Error) => {
        finish(error instanceof Error ? error : new Error('hub_identity_mismatch'));
      });
    });
  }

  async redeem(target: PairingTarget, deviceName: string = 'HarmonyOS device', admit: () => boolean = (): boolean => true): Promise<EndpointConfig> {
    if (this.used || this.redeeming || !admit() || !this.inspectedKey || this.targetKey(target) !== this.inspectedKey)
      throw new Error('pairing_target_not_confirmed');
    if (!this.routeCurrent()) throw new Error('ssh_cancelled');
    const baseUrl = normalizeBaseUrl(target.baseUrl);
    if (baseUrl !== this.selectedUrl || target.pin !== this.selectedPin || target.isVia !== this.selectedIsVia || (target.hubId !== this.expectedHubId && this.expectedHubId !== ''))
      throw new Error('pairing_target_changed');

    this.redeeming = true;
    try {
      // Recheck the exact endpoint and hub id after the user's confirmation, without sending the pairing token.
      const verified = await Pairing.verifyAddress(this.selectedUrl, target.hubId, this.selectedPin, this.access, this.proxy, 0, this.selectedIsVia);
      if (!admit()) throw new Error('request_updated');
      if (!this.routeCurrent()) throw new Error('ssh_cancelled');
      if (this.targetKey(verified) !== this.inspectedKey) throw new Error('hub_identity_changed');

      const name = deviceName.trim().slice(0, 128) || 'HarmonyOS device';
      const transport = new HubTransport(new EndpointConfig(target.baseUrl, target.hubId, this.pairingCode, target.pin, '', [], this.proxy, this.access));
      this.used = true;
      let deviceToken = '';
      let deviceId = '';
      try {
        const raw = await transport.request('/api/v1/auth/tokens', 'POST', JSON.stringify({ name: name, kind: 'phone' }));
        const result = JSON.parse(raw) as Record<string, Object>;
        deviceToken = safeString(result, 'token');
        deviceId = safeString(result, 'id');
        if (!deviceToken || !deviceId) throw new Error('pairing_response_invalid');
      } finally { transport.close(); }

      if (!admit() || !this.routeCurrent()) throw new Error('request_updated');

      if (!this.usesViaPairing) {
        return new EndpointConfig(
          target.baseUrl,
          target.hubId,
          deviceToken,
          this.pin,
          '',
          this.addresses.filter((address: string) => address !== target.baseUrl && isAllowedAltAddress(address)),
          undefined,
          this.access
        );
      }

      // Confirm the authenticated WebSocket hello.hub_id matches the primary hub before returning credentials to save.
      const helloHubName = await Pairing.verifyAuthenticatedHello(target.baseUrl, target.hubId, deviceToken, target.pin, this.proxy, this.access);
      if (!admit() || !this.routeCurrent()) throw new Error('request_updated');

      const savedBaseUrl = this.selectedIsVia ? this.baseUrl : target.baseUrl;
      const savedAlternates = this.addresses.filter((address: string) => address !== savedBaseUrl && isAllowedAltAddress(address));
      const rawSavedVias = this.viaUrls.slice();
      if (this.selectedIsVia && !rawSavedVias.some((u: string) => canonicalUrlKey(u) === canonicalUrlKey(target.baseUrl))) {
        rawSavedVias.push(target.baseUrl);
      }
      const savedVias = parseViaCandidates(rawSavedVias, [savedBaseUrl].concat(savedAlternates));
      return new EndpointConfig(
        savedBaseUrl,
        target.hubId,
        deviceToken,
        this.pin,
        '',
        savedAlternates,
        undefined,
        this.access,
        savedVias,
        target.baseUrl,
        this.selectedIsVia,
        helloHubName || target.name
      );
    } catch (error) { this.route?.close(); throw error as Error; }
    finally { this.redeeming = false; }
  }
}
