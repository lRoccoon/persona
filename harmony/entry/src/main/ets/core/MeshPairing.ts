/**
 * Pure TypeScript Mesh Member (`via`) pairing, health verification, and candidate validation (#22828).
 * Aligned with `docs/server/mesh.md`, `docs/protocol/multi-hub.md`, Apple `Hubs.swift`, and Desktop `hub-route.ts`.
 * Zero ArkUI/ArkTS kit dependencies so Node host tests can import directly.
 */

import { canonicalPersonaLink } from './WireCompatibility.ts';

export const MAX_ALT_CANDIDATES: number = 8;
export const MAX_VIA_CANDIDATES: number = 8;
export const CENTER_RECHECK_MS: number = 5 * 60 * 1000;
export const HEALTH_PROBE_TIMEOUT_MS: number = 3000;
export const PAIRING_ALLOWED_KEYS: readonly string[] = ['url', 'token', 'hub', 'fp', 'tls', 'alt', 'via'];

export interface ParsedPairingLink {
  readonly baseUrl: string;
  readonly code: string;
  readonly hubId: string;
  readonly pin: string;
  readonly alt: string[];
  readonly via: string[];
  readonly usesViaPairing: boolean;
}

export interface ParsedHealthIdentity {
  readonly ok: boolean;
  readonly hub_id: string;
  readonly hub_name: string;
  readonly center_hub_id: string;
  readonly center_name: string;
}

export interface HealthVerificationResult {
  readonly accepted: boolean;
  readonly reason: 'ok' | 'hub_unavailable' | 'hub_identity_mismatch';
  readonly hubId: string;
  readonly hubName: string;
  readonly matchedViaCenter: boolean;
}

export interface MeshRouteCandidate {
  readonly url: string;
  readonly isVia: boolean;
  readonly addressIndex: number;
  /** Primary SPKI pin; MUST stay empty for `via` member candidates (system CA trust only). */
  readonly pin: string;
}

export interface RankedProbeAttempt<T> {
  readonly candidate: MeshRouteCandidate;
  readonly ok: boolean;
  readonly value?: T;
  readonly error?: Error;
}

export interface RankReachableResult<T> {
  readonly winner?: MeshRouteCandidate;
  readonly value?: T;
  readonly attempts: RankedProbeAttempt<T>[];
}

interface ParsedUrlComponents {
  readonly scheme: string;
  readonly host: string;
  readonly port: number;
  readonly defaultPort: number;
  readonly path: string;
}

function isValidIpv4Host(host: string): boolean {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!m) return false;
  for (let i = 1; i <= 4; i++) {
    const octet = Number(m[i]);
    if (!Number.isInteger(octet) || octet < 0 || octet > 255) return false;
  }
  return true;
}

function isValidHostname(host: string): boolean {
  if (!host || host.length > 253 || host.includes('..')) return false;
  if (/^\d+\.\d+\.\d+\.\d+$/.test(host)) {
    return isValidIpv4Host(host);
  }
  return /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$/.test(host);
}

function isValidBracketedIpv6(host: string): boolean {
  if (!host.startsWith('[') || !host.endsWith(']')) return false;
  const inner = host.slice(1, -1);
  if (!inner || !inner.includes(':') || !/^[0-9a-f:.]+$/.test(inner)) return false;
  const doubleColon = inner.indexOf('::');
  if (doubleColon !== -1 && inner.indexOf('::', doubleColon + 2) !== -1) return false;
  return true;
}

function parseCandidateUrlParts(raw: string, requireHttps: boolean): ParsedUrlComponents | null {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 2048 || /[\s\r\n\\\u0000-\u001f\u007f]/.test(trimmed)) {
    return null;
  }
  const m = /^(https?):\/\/([^/?#]+)(\/[^?#]*)?$/i.exec(trimmed);
  if (!m) return null;
  const scheme = m[1].toLowerCase();
  if (requireHttps && scheme !== 'https') return null;
  const authority = m[2];
  const rawPath = m[3] || '';
  if (authority.includes('@')) return null;

  let host = '';
  let portText = '';
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) return null;
    host = authority.slice(0, closeIdx + 1).toLowerCase();
    const rest = authority.slice(closeIdx + 1);
    if (rest.length > 0) {
      if (!rest.startsWith(':')) return null;
      portText = rest.slice(1);
    }
    if (!isValidBracketedIpv6(host)) return null;
  } else {
    const firstColon = authority.indexOf(':');
    const lastColon = authority.lastIndexOf(':');
    if (firstColon !== lastColon) return null;
    host = (firstColon >= 0 ? authority.slice(0, firstColon) : authority).toLowerCase();
    portText = firstColon >= 0 ? authority.slice(firstColon + 1) : '';
    if (!isValidHostname(host)) return null;
  }

  const defaultPort = scheme === 'https' ? 443 : 80;
  let port = defaultPort;
  if (portText.length > 0) {
    if (!/^\d{1,5}$/.test(portText)) return null;
    port = Number(portText);
    if (!Number.isInteger(port) || port < 1 || port > 65535) return null;
  }

  if (rawPath.length > 0) {
    for (const part of rawPath.split('/')) {
      let decoded = '';
      try {
        decoded = decodeURIComponent(part);
      } catch (_) {
        return null;
      }
      if (decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) {
        return null;
      }
    }
  }

  const strippedPath = rawPath.replace(/\/+$/, '');
  const normalizedPath = strippedPath === '' || strippedPath === '/' ? '' : strippedPath;
  return {
    scheme,
    host,
    port,
    defaultPort,
    path: normalizedPath
  };
}

function formatNormalizedBaseUrl(parts: ParsedUrlComponents): string {
  const portSuffix = parts.port !== parts.defaultPort ? ':' + String(parts.port) : '';
  return parts.scheme + '://' + parts.host + portSuffix + parts.path + '/';
}

/** Canonical comparison key for candidate deduplication (scheme+host+non-default port+path). */
export function canonicalUrlKey(rawUrl: string): string {
  const parts = parseCandidateUrlParts(rawUrl, false);
  if (!parts) return (rawUrl || '').trim().replace(/\/+$/, '').toLowerCase();
  return formatNormalizedBaseUrl(parts).toLowerCase();
}

/**
 * Validate and normalize an HTTPS-only candidate URL (`via` or HTTPS `alt`).
 * Rejects `http://`, credentials, queries, fragments, traversal, and invalid hosts with `invalid_pairing` (no token leak).
 */
export function normalizeViaHttpsUrl(raw: string): string {
  const parts = parseCandidateUrlParts(raw, true);
  if (!parts) throw new Error('invalid_pairing');
  return formatNormalizedBaseUrl(parts);
}

/**
 * Whether `host` is a non-loopback, non-link-local direct LAN host suitable for `http://` fallback (`#24110`):
 * `.local` / `.lan` / `.home.arpa` / `.internal`, RFC1918 IPv4, or RFC4193 IPv6 ULA (`fc00::/7`).
 */
export function isLanHttpAltHostname(rawHost: string): boolean {
  let host = (rawHost || '').trim().toLowerCase().replace(/\.+$/, '');
  if (!host) return false;
  if (host.startsWith('[') && host.endsWith(']')) {
    host = host.slice(1, -1);
    const zoneIdx = host.indexOf('%');
    if (zoneIdx >= 0) host = host.slice(0, zoneIdx);
    if (host === '::1' || host === '::' || host.startsWith('fe80:')) return false;
    if (/^f[cd][0-9a-f]{0,2}(?::|$)/.test(host)) return true;
    if (host.startsWith('::ffff:')) {
      const mapped = host.slice(7);
      if (/^\d+\.\d+\.\d+\.\d+$/.test(mapped)) host = mapped;
      else return false;
    } else {
      return false;
    }
  }
  if (host === 'localhost' || host.endsWith('.localhost')) return false;
  if (host.endsWith('.local') || host.endsWith('.lan') || host.endsWith('.home.arpa') || host.endsWith('.internal')) {
    return !host.startsWith('.');
  }
  const ipv4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!ipv4) return false;
  const a = Number(ipv4[1]);
  const b = Number(ipv4[2]);
  const c = Number(ipv4[3]);
  const d = Number(ipv4[4]);
  if (a > 255 || b > 255 || c > 255 || d > 255) return false;
  if (a === 127 || a === 0 || (a === 169 && b === 254)) return false;
  if (a === 10) return true;
  if (a === 192 && b === 168) return true;
  if (a === 172 && b >= 16 && b <= 31) return true;
  return false;
}

/** Whether a candidate URL targets an eligible direct LAN address for plaintext HTTP pairing/fallback. */
export function isLanAltUrl(rawUrl: string): boolean {
  const parts = parseCandidateUrlParts(rawUrl, false);
  return !!parts && parts.scheme === 'http' && isLanHttpAltHostname(parts.host);
}

/** Whether a candidate address is permitted as a saved Hub alternate (`https://` or direct LAN `http://`). */
export function isAllowedAltAddress(rawUrl: string): boolean {
  const parts = parseCandidateUrlParts(rawUrl, false);
  if (!parts) return false;
  return parts.scheme === 'https' || isLanHttpAltHostname(parts.host);
}

/** Normalize an `alt` candidate: allows any valid `https://` URL OR a direct LAN `http://` URL; rejects public `http://`. */
export function normalizeAltCandidateUrl(raw: string): string {
  const parts = parseCandidateUrlParts(raw, false);
  if (!parts) throw new Error('invalid_pairing');
  if (parts.scheme === 'https') return formatNormalizedBaseUrl(parts);
  if (parts.scheme === 'http' && isLanHttpAltHostname(parts.host)) {
    return formatNormalizedBaseUrl(parts);
  }
  throw new Error('invalid_pairing');
}

/**
 * Parse, validate (`https://` or LAN `http://`), deduplicate, bound (`MAX_ALT_CANDIDATES`), and order `alt` candidates
 * `https://` entries ahead of LAN HTTP by default. Explicit manual order can be preserved.
 */
export function parseAltCandidates(
  rawAlt: readonly string[],
  excludeUrls: readonly string[] = [],
  preserveOrder: boolean = false
): string[] {
  if (rawAlt.length > MAX_ALT_CANDIDATES) {
    throw new Error('invalid_pairing');
  }
  const seen = new Set<string>();
  for (const excluded of excludeUrls) {
    if (typeof excluded === 'string' && excluded.trim()) {
      seen.add(canonicalUrlKey(excluded));
    }
  }
  const httpsAlts: string[] = [];
  const lanHttpAlts: string[] = [];
  for (const item of rawAlt) {
    const normalized = normalizeAltCandidateUrl(item);
    const key = canonicalUrlKey(normalized);
    if (seen.has(key)) continue;
    seen.add(key);
    if (preserveOrder || normalized.startsWith('https://')) httpsAlts.push(normalized);
    else lanHttpAlts.push(normalized);
  }
  return httpsAlts.concat(lanHttpAlts);
}

/** Parse and validate `alt` array from a `POST /api/v1/auth/pair-codes` JSON payload. */
export function parsePairCodeAltPayload(
  payload: Record<string, Object> | null | undefined,
  excludeUrls: readonly string[] = []
): string[] {
  if (!payload || typeof payload !== 'object') return [];
  const rawAlt = payload['alt'];
  if (rawAlt === undefined || rawAlt === null) return [];
  if (!Array.isArray(rawAlt)) {
    throw new Error('invalid_pairing');
  }
  const strings: string[] = [];
  for (const entry of rawAlt as Object[]) {
    if (typeof entry !== 'string') {
      throw new Error('invalid_pairing');
    }
    strings.push(entry);
  }
  return parseAltCandidates(strings, excludeUrls);
}

/** Normalize a primary pairing URL (allows `http://` when legacy/pre-`tls` upgrade). */
export function normalizePairingBaseUrl(raw: string): string {
  const parts = parseCandidateUrlParts(raw, false);
  if (!parts) throw new Error('invalid_pairing');
  return formatNormalizedBaseUrl(parts);
}

/**
 * Parse, validate (HTTPS-only), deduplicate, and bound repeatable `via` candidate URLs.
 * Deduplicates before checking `MAX_VIA_CANDIDATES` (8) so repeated or active `via` entries never overflow;
 * rejects invalid entries or >8 unique entries with `Error('invalid_pairing')` without leaking secrets.
 */
export function parseViaCandidates(
  rawVia: readonly string[],
  excludeUrls: readonly string[] = []
): string[] {
  const seen = new Set<string>();
  for (const excluded of excludeUrls) {
    if (typeof excluded === 'string' && excluded.trim()) {
      seen.add(canonicalUrlKey(excluded));
    }
  }
  const result: string[] = [];
  for (const raw of rawVia) {
    const normalized = normalizeViaHttpsUrl(raw);
    const key = canonicalUrlKey(normalized);
    if (seen.has(key)) continue;
    if (result.length >= MAX_VIA_CANDIDATES) {
      throw new Error('invalid_pairing');
    }
    seen.add(key);
    result.push(normalized);
  }
  return result;
}

/**
 * Parse and validate `via` array from a `POST /api/v1/auth/pair-codes` JSON payload.
 * Absent `via` returns `[]` cleanly; invalid entries throw `Error('invalid_pairing')`.
 */
export function parsePairCodeViaPayload(
  payload: Record<string, Object> | null | undefined,
  excludeUrls: readonly string[] = []
): string[] {
  if (!payload || typeof payload !== 'object') return [];
  const rawVia = payload['via'];
  if (rawVia === undefined || rawVia === null) return [];
  if (!Array.isArray(rawVia)) {
    throw new Error('invalid_pairing');
  }
  const strings: string[] = [];
  for (const entry of rawVia as Object[]) {
    if (typeof entry !== 'string') {
      throw new Error('invalid_pairing');
    }
    strings.push(entry);
  }
  return parseViaCandidates(strings, excludeUrls);
}

function decodeQueryComponent(raw: string): string {
  try {
    return decodeURIComponent(raw.replace(/\+/g, ' '));
  } catch (_) {
    throw new Error('invalid_pairing');
  }
}

function upgradeBaseUrlWithTlsPort(baseUrl: string, tlsText: string): string {
  if (!tlsText) return baseUrl;
  if (!/^\d{1,5}$/.test(tlsText)) throw new Error('invalid_pairing');
  const tlsPort = Number(tlsText);
  if (!Number.isInteger(tlsPort) || tlsPort < 1 || tlsPort > 65535) {
    throw new Error('invalid_pairing');
  }
  const parts = parseCandidateUrlParts(baseUrl, false);
  if (!parts) throw new Error('invalid_pairing');
  const upgraded: ParsedUrlComponents = {
    scheme: 'https',
    host: parts.host,
    port: tlsPort,
    defaultPort: 443,
    path: parts.path
  };
  return formatNormalizedBaseUrl(upgraded);
}

/**
 * Pure TypeScript parser for `persona://pair?...` pairing links (and the pre-rename scheme, which
 * WireCompatibility's canonicalPersonaLink maps to it).
 * Supports repeatable `via=` alongside `url, token, hub, fp, tls, alt`; links with zero `via`
 * behave identically to prior releases.
 */
export function parsePairingLink(input: string): ParsedPairingLink {
  if (!input || typeof input !== 'string' || input.length > 16384) {
    throw new Error('invalid_pairing');
  }
  const trimmed = canonicalPersonaLink(input.trim());
  const uriMatch = /^persona:\/\/([^/?#]+)(\/[^?#]*)?(?:\?([^#]*))?(#.*)?$/.exec(trimmed);
  if (!uriMatch) throw new Error('invalid_pairing');
  const authority = uriMatch[1];
  const path = uriMatch[2] || '';
  const query = uriMatch[3] || '';
  const fragment = uriMatch[4] || '';
  if (authority.includes('@') || authority.toLowerCase() !== 'pair') {
    throw new Error('invalid_pairing');
  }
  if (path !== '' && path !== '/') {
    throw new Error('invalid_pairing');
  }
  if (fragment !== '') {
    throw new Error('invalid_pairing');
  }

  const byKey = new Map<string, string[]>();
  if (query.length > 0) {
    for (const pair of query.split('&')) {
      if (!pair) continue;
      const eq = pair.indexOf('=');
      const key = eq >= 0 ? decodeQueryComponent(pair.slice(0, eq)) : decodeQueryComponent(pair);
      const value = eq >= 0 ? decodeQueryComponent(pair.slice(eq + 1)) : '';
      if (!PAIRING_ALLOWED_KEYS.includes(key)) {
        throw new Error('invalid_pairing');
      }
      const existing = byKey.get(key);
      if (existing) existing.push(value);
      else byKey.set(key, [value]);
    }
  }

  const single = (name: string, required: boolean = false): string => {
    const vals = byKey.get(name) || [];
    if (vals.length > 1 || (required && vals.length !== 1)) {
      throw new Error('invalid_pairing');
    }
    return vals.length === 1 ? vals[0] : '';
  };

  let baseUrl = single('url', true);
  const rawCode = single('token', true);
  const code = rawCode.trim();
  if (!code || code.length > 8192 || /[\r\n\u0000]/.test(code)) {
    throw new Error('invalid_pairing');
  }
  const hubId = single('hub');
  if (hubId && hubId.length > 128) {
    throw new Error('invalid_pairing');
  }
  const pin = single('fp');
  const tlsText = single('tls');

  baseUrl = normalizePairingBaseUrl(upgradeBaseUrlWithTlsPort(baseUrl, tlsText));

  const rawAlt = byKey.get('alt') || [];
  const alt = parseAltCandidates(rawAlt, [baseUrl]);

  const rawVia = byKey.get('via') || [];
  const via = parseViaCandidates(rawVia, [baseUrl].concat(alt));

  return {
    baseUrl,
    code,
    hubId,
    pin,
    alt,
    via,
    usesViaPairing: !!hubId && via.length > 0
  };
}

function cleanString(value: Object | undefined | null): string {
  return typeof value === 'string' ? value.trim() : '';
}

/**
 * Parse `/api/v1/health` JSON response (string or object) including optional `center.hub_id`.
 */
export function parseHealthPayload(
  raw: string | Record<string, Object> | ParsedHealthIdentity | null | undefined
): ParsedHealthIdentity | null {
  if (!raw) return null;
  let obj: Record<string, Object> | null = null;
  if (typeof raw === 'string') {
    try {
      const parsed = JSON.parse(raw) as Object;
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        obj = parsed as Record<string, Object>;
      }
    } catch (_) {
      return null;
    }
  } else if (typeof raw === 'object' && !Array.isArray(raw)) {
    obj = raw as Object as Record<string, Object>;
  }
  if (!obj) return null;

  const ok = obj['ok'] === true;
  const hubId = cleanString(obj['hub_id']);
  const hubName = cleanString(obj['hub_name']);
  let centerHubId = cleanString(obj['center_hub_id']);
  let centerName = cleanString(obj['center_name']);
  const centerRaw = obj['center'];
  if (centerRaw && typeof centerRaw === 'object' && !Array.isArray(centerRaw)) {
    const centerObj = centerRaw as Record<string, Object>;
    if (!centerHubId) centerHubId = cleanString(centerObj['hub_id']);
    if (!centerName) centerName = cleanString(centerObj['name']);
  }

  return {
    ok,
    hub_id: hubId,
    hub_name: hubName,
    center_hub_id: centerHubId,
    center_name: centerName
  };
}

/**
 * Verify `/api/v1/health` identity for either a primary/alt candidate or a `via` member candidate.
 * - Primary (`isViaCandidate === false`): accepts only when `health.ok && health.hub_id === expectedHubId`
 *   (or non-empty `health.hub_id` when `expectedHubId === ''` for legacy manual pairing).
 * - Member (`isViaCandidate === true`): accepts only when `expectedHubId` is non-empty and
 *   `health.ok && (health.center_hub_id === expectedHubId || health.hub_id === expectedHubId)`.
 */
export function verifyMemberOrPrimaryHealth(
  health: ParsedHealthIdentity | Record<string, Object> | string | null | undefined,
  expectedHubId: string,
  isViaCandidate: boolean = false
): HealthVerificationResult {
  const parsed = parseHealthPayload(health);
  if (!parsed || !parsed.ok) {
    return {
      accepted: false,
      reason: 'hub_unavailable',
      hubId: parsed ? parsed.hub_id : '',
      hubName: parsed ? parsed.hub_name : '',
      matchedViaCenter: false
    };
  }

  const want = (expectedHubId || '').trim();
  if (isViaCandidate) {
    if (!want) {
      return {
        accepted: false,
        reason: 'hub_identity_mismatch',
        hubId: parsed.hub_id,
        hubName: parsed.hub_name,
        matchedViaCenter: false
      };
    }
    const matchesDirect = parsed.hub_id === want;
    const matchesCenter = parsed.center_hub_id === want;
    if (!matchesDirect && !matchesCenter) {
      return {
        accepted: false,
        reason: 'hub_identity_mismatch',
        hubId: parsed.hub_id,
        hubName: parsed.hub_name,
        matchedViaCenter: false
      };
    }
    return {
      accepted: true,
      reason: 'ok',
      hubId: want,
      hubName: (!matchesDirect && parsed.center_name ? parsed.center_name : parsed.hub_name) || 'Persona hub',
      matchedViaCenter: !matchesDirect && matchesCenter
    };
  }

  if (!parsed.hub_id || (want && parsed.hub_id !== want)) {
    return {
      accepted: false,
      reason: 'hub_identity_mismatch',
      hubId: parsed.hub_id,
      hubName: parsed.hub_name,
      matchedViaCenter: false
    };
  }
  return {
    accepted: true,
    reason: 'ok',
    hubId: parsed.hub_id,
    hubName: parsed.hub_name || 'Persona hub',
    matchedViaCenter: false
  };
}

/** Primary `fp` TLS pin applies ONLY to HTTPS primary/alt endpoints, NEVER to `via` members or plaintext LAN `http://`. */
export function candidateTlsPin(primaryPin: string, isViaCandidate: boolean, candidateUrl: string = ''): string {
  if (isViaCandidate) return '';
  if (candidateUrl && candidateUrl.trim().toLowerCase().startsWith('http://')) return '';
  return primaryPin || '';
}

/** Whether a candidate URL targets a private/LAN/loopback/link-local host rather than a public address. */
export function isPrivateOrLanHost(rawUrl: string): boolean {
  const parts = parseCandidateUrlParts(rawUrl, false);
  if (!parts) return false;
  let host = parts.host.toLowerCase();
  if (host.startsWith('[') && host.endsWith(']')) {
    host = host.slice(1, -1);
    const zoneIdx = host.indexOf('%');
    if (zoneIdx >= 0) host = host.slice(0, zoneIdx);
    if (host === '::1') return true;
    if (host.startsWith('fe80:') || host.startsWith('fc') || host.startsWith('fd')) return true;
    if (host.startsWith('::ffff:')) {
      const mapped = host.slice(7);
      if (/^\d+\.\d+\.\d+\.\d+$/.test(mapped)) host = mapped;
      else return false;
    } else {
      return false;
    }
  }
  if (host === 'localhost' || host.endsWith('.localhost') || host.endsWith('.local') ||
    host.endsWith('.lan') || host.endsWith('.home.arpa') || host.endsWith('.internal')) {
    return true;
  }
  const ipv4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!ipv4) return false;
  const a = Number(ipv4[1]);
  const b = Number(ipv4[2]);
  if (a === 10 || a === 127 || a === 0) return true;
  if (a === 192 && b === 168) return true;
  if (a === 172 && b >= 16 && b <= 31) return true;
  if (a === 169 && b === 254) return true;
  if (a === 100 && b >= 64 && b <= 127) return true;
  return false;
}

export interface HelloHubIdentity {
  readonly valid: boolean;
  readonly hubId: string;
  readonly hubName: string;
}

/** Validate an authenticated WebSocket `hello` payload against `expectedHubId` and capture `hub_name`. */
export function resolveHelloHubIdentity(
  payload: string | Record<string, Object> | null | undefined,
  expectedHubId: string
): HelloHubIdentity {
  let obj: Record<string, Object> | null = null;
  if (typeof payload === 'string') {
    try {
      const parsed = JSON.parse(payload) as Object;
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        obj = parsed as Record<string, Object>;
      }
    } catch (_) {
      return { valid: false, hubId: '', hubName: '' };
    }
  } else if (payload && typeof payload === 'object' && !Array.isArray(payload)) {
    obj = payload;
  }
  if (!obj || obj['type'] !== 'hello') {
    return { valid: false, hubId: '', hubName: '' };
  }
  const gotHubId = cleanString(obj['hub_id']);
  const gotHubName = cleanString(obj['hub_name']);
  const want = (expectedHubId || '').trim();
  if (!gotHubId || (want && gotHubId !== want)) {
    return { valid: false, hubId: gotHubId, hubName: gotHubName };
  }
  return { valid: true, hubId: gotHubId, hubName: gotHubName };
}

/** List the primary URL and alternates, followed by `via` members with an empty pin. */
export function buildMeshRouteCandidates(
  primaryUrl: string,
  altUrls: readonly string[],
  viaUrls: readonly string[],
  primaryPin: string,
  preserveAltOrder: boolean = false
): MeshRouteCandidate[] {
  const candidates: MeshRouteCandidate[] = [];
  const seen = new Set<string>();

  if (primaryUrl && primaryUrl.trim()) {
    const normalizedPrimary = normalizePairingBaseUrl(primaryUrl);
    seen.add(canonicalUrlKey(normalizedPrimary));
    candidates.push({
      url: normalizedPrimary,
      isVia: false,
      addressIndex: 0,
      pin: candidateTlsPin(primaryPin, false, normalizedPrimary)
    });
  }

  const orderedAlts = parseAltCandidates(
    altUrls.filter((raw: string) => typeof raw === 'string' && raw.trim().length > 0),
    Array.from(seen), preserveAltOrder
  );
  let altIndex = 1;
  for (const normalizedAlt of orderedAlts) {
    if (altIndex > MAX_ALT_CANDIDATES) break;
    const key = canonicalUrlKey(normalizedAlt);
    if (seen.has(key)) continue;
    seen.add(key);
    candidates.push({
      url: normalizedAlt,
      isVia: false,
      addressIndex: altIndex++,
      pin: candidateTlsPin(primaryPin, false, normalizedAlt)
    });
  }

  let viaIndex = 0;
  for (const rawVia of viaUrls) {
    if (viaIndex >= MAX_VIA_CANDIDATES || !rawVia || !rawVia.trim()) continue;
    const normalizedVia = normalizeViaHttpsUrl(rawVia);
    const key = canonicalUrlKey(normalizedVia);
    if (seen.has(key)) continue;
    seen.add(key);
    candidates.push({
      url: normalizedVia,
      isVia: true,
      addressIndex: viaIndex++,
      pin: candidateTlsPin(primaryPin, true)
    });
  }

  return candidates;
}
