import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

import {
  CENTER_RECHECK_MS,
  MAX_VIA_CANDIDATES,
  buildMeshRouteCandidates,
  candidateTlsPin,
  canonicalUrlKey,
  isPrivateOrLanHost,
  normalizeViaHttpsUrl,
  parseHealthPayload,
  parsePairCodeViaPayload,
  parsePairingLink,
  parseViaCandidates,
  resolveHelloHubIdentity,
  verifyMemberOrPrimaryHealth
} from '../entry/src/main/ets/core/MeshPairing.ts';

import {
  buildHubAddressEntries,
  buildMeshViaAddressEntries,
  mergeHubAddressEntries,
  parsePairCodeResponse
} from '../entry/src/main/ets/core/PostPairingNetwork.ts';

const testDir = dirname(fileURLToPath(import.meta.url));
const resRoot = resolve(testDir, '../entry/src/main/resources');

// Shared programmable transport state for Pairing.ets + ClientModel.ets integration tests.
const mockNet = {
  httpCalls: [],
  wsConnects: [],
  healthResponses: new Map(),
  tokenHandler: null,
  wsHelloHandler: null,
  managersHandler: null
};

function resetMockNet() {
  mockNet.httpCalls = [];
  mockNet.wsConnects = [];
  mockNet.healthResponses = new Map();
  mockNet.tokenHandler = null;
  mockNet.wsHelloHandler = null;
  mockNet.managersHandler = null;
}

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') {
      return { url: 'w31b-stub:arkts', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'w31b-stub:empty:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/')) {
      if (specifier === './HubTransport' || specifier === '../platform/HubTransport') {
        return { url: 'w31b-stub:transport', shortCircuit: true };
      }
      if (specifier === '../design/Strings') return { url: 'w31b-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w31b-stub:haptics', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'w31b-stub:localstore', shortCircuit: true };
      if (specifier === '../platform/CredentialVault') return { url: 'w31b-stub:vault', shortCircuit: true };
      if (
        [
          '../platform/NativeNotifications', '../platform/NativeLiveView', '../platform/DictationPreference',
          '../platform/NativePreview', '../platform/NativeFormSync', '../platform/LocalAiBridge', '../platform/ConfidentialVault', '../platform/NativePushKit', './ToastCenter', './SshTunnel',
          './KnowledgeRecording', './DeviceLook', './ConversationTopicsStore', './ChatAttachments',
          './SessionWorkspace', './TranscriptModel', './MutationStore', './ReplyTranslationStore',
          '../core/ContinuationState', '../formability/PersonaFormAbility'
        ].includes(specifier)
      ) {
        return { url: 'w31b-stub:clientmock:' + specifier, shortCircuit: true };
      }
      if (specifier.startsWith('.')) {
        const base = new URL(specifier, context.parentURL);
        if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
        if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w31b-stub:empty:@kit.BasicServicesKit') {
      return { format: 'module', shortCircuit: true,
        source: 'export const systemDateTime = { TimeType: { STARTUP: 0 }, getUptime: () => Date.now() };' };
    }
    if (url === 'w31b-stub:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          class URLValue extends URL {
            static parseURL(value) { return new URLValue(value); }
            get params() { return this.searchParams; }
          }
          export const url = { URL: URLValue };
          export const util = {
            generateRandomUUID: () => 'w31b-uuid-' + Math.random().toString(36).slice(2, 10),
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() }
          };
        `
      };
    }
    if (url === 'w31b-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          import { MAX_VIA_CANDIDATES, canonicalUrlKey, normalizeViaHttpsUrl } from ${JSON.stringify(new URL('../entry/src/main/ets/core/MeshPairing.ts', import.meta.url).href)};
          export function normalizeBaseUrl(value) {
            const u = new URL(value);
            if (!['http:', 'https:'].includes(u.protocol) || u.username || u.password || u.hash || u.search) {
              throw new Error('invalid_endpoint');
            }
            return u.href.replace(/\\/+$/, '') + '/';
          }
          export function hubCredentialOrigin(value) {
            const u = new URL(value);
            return u.protocol + '//' + u.hostname + ':' + (u.port || (u.protocol === 'https:' ? '443' : '80'));
          }
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
          export class EndpointConfig {
            constructor(baseUrl, hubId, token, pin, managerId = '', alternateUrls = [], proxy, access, viaUrls = [], activeUrl = '', activeIsVia = false, hubName = '') {
              this.baseUrl = normalizeBaseUrl(baseUrl);
              this.hubId = hubId;
              this.token = token;
              this.pin = pin;
              this.managerId = managerId;
              this.alternateUrls = Array.from(new Set(alternateUrls.map(normalizeBaseUrl))).filter(v => v !== this.baseUrl);
              this.proxy = proxy;
              this.access = access;
              if (viaUrls.length > MAX_VIA_CANDIDATES) throw new Error('invalid_endpoint');
              const seen = new Set([canonicalUrlKey(this.baseUrl), ...this.alternateUrls.map(canonicalUrlKey)]);
              const cleanVia = [];
              for (const raw of viaUrls) {
                const norm = normalizeViaHttpsUrl(raw);
                const key = canonicalUrlKey(norm);
                if (seen.has(key)) continue;
                seen.add(key);
                cleanVia.push(norm);
              }
              this.viaUrls = cleanVia;
              this.activeUrl = activeUrl ? normalizeBaseUrl(activeUrl) : this.baseUrl;
              this.activeIsVia = activeIsVia;
              this.hubName = (hubName || '').trim();
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; this.closed = false; }
            async request(path, method = 'GET', body = '') {
              const s = globalThis.__w31bMockNet;
              s.httpCalls.push({
                baseUrl: this.config.baseUrl,
                pin: this.config.pin,
                token: this.config.token,
                hubId: this.config.hubId,
                path,
                method,
                body
              });
              if (path === '/api/v1/health') {
                const handler = s.healthResponses.get(this.config.baseUrl);
                if (!handler) throw new Error('hub_unavailable');
                const val = typeof handler === 'function' ? await handler(this.config) : handler;
                if (val instanceof Error) throw val;
                return typeof val === 'string' ? val : JSON.stringify(val);
              }
              if (path === '/api/v1/auth/tokens') {
                if (s.tokenHandler) return JSON.stringify(await s.tokenHandler(this.config, body));
                return JSON.stringify({ id: 'dev-1', token: 'device-token-1' });
              }
              if (path === '/api/v1/managers') {
                if (s.managersHandler) return JSON.stringify(await s.managersHandler(this.config));
                return JSON.stringify({ default: 'personal', managers: [{ id: 'personal', name: 'Personal' }] });
              }
              if (path === '/api/v1/sessions') return JSON.stringify({ sessions: [] });
              if (path === '/api/v1/machines') return JSON.stringify({ machines: [] });
              if (path === '/api/v1/assistant') return JSON.stringify({ conversations: [] });
              return '{}';
            }
            async connect(onMessage, onState) {
              this.onState = onState;
              const s = globalThis.__w31bMockNet;
              s.wsConnects.push({
                baseUrl: this.config.baseUrl,
                pin: this.config.pin,
                token: this.config.token,
                hubId: this.config.hubId,
                transport: this
              });
              onState?.('ready');
              queueMicrotask(async () => {
                if (this.closed) return;
                const hello = s.wsHelloHandler
                  ? await s.wsHelloHandler(this.config)
                  : { type: 'hello', hub_id: this.config.hubId, server_version: '1.0.0', features: [] };
                if (this.closed) return;
                if (hello instanceof Error) {
                  this.disconnect(hello);
                  return;
                }
                if (this.config.hubId && hello.hub_id !== this.config.hubId) {
                  this.disconnect(new Error('hub_identity_mismatch'));
                  return;
                }
                onMessage?.(JSON.stringify(hello));
              });
            }
            hello() { return true; }
            close() {
              if (this.closed) return;
              this.closed = true;
              this.onState?.('closed', new Error('client_closed'));
            }
            disconnect(cause = new Error('offline')) {
              if (this.closed) return;
              this.closed = true;
              this.onState?.('offline', cause);
            }
          }
        `
      };
    }
    if (url === 'w31b-stub:strings') {
      return { format: 'module', shortCircuit: true, source: `export const tr = k => k; export const Strings = { refresh() {} };` };
    }
    if (url === 'w31b-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: `export const Haptics = { tap() {}, selection() {}, success() {}, error() {}, tick() {} };` };
    }
    if (url === 'w31b-stub:localstore') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            constructor() { this.data = globalThis.__w31bDisk || new Map(); }
            async open() {}
            async close() {}
            allowHub() {}
            async put(k, v) { this.data.set(k, v); }
            async get(k) { return this.data.get(k) || ''; }
            async remove(k) { this.data.delete(k); }
            async purgeHub() {}
          }
        `
      };
    }
    if (url === 'w31b-stub:vault') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class CredentialVault {
            constructor() { this.store = globalThis.__w31bVault || new Map(); }
            async put(id, token, access) { this.store.set(id, { token, access }); }
            async get(id, onAccess) {
              const entry = this.store.get(id);
              if (!entry) { onAccess?.(undefined); return null; }
              onAccess?.(entry.access);
              return entry.token;
            }
            async remove(id) { this.store.delete(id); }
          }
        `
      };
    }
    if (url.startsWith('w31b-stub:clientmock:')) {
      const spec = url.slice('w31b-stub:clientmock:'.length);
      const sources = {
        '../platform/NativeNotifications': `export const nativeNotifications = { async initialize() {}, async clear() {}, receive() {}, features() { return ['elicitation']; } };`,
        '../platform/NativeLiveView': `export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };`,
        '../platform/DictationPreference': `export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };`,
        '../platform/NativePreview': `export function clearImagePreviews() {}`,
        '../platform/LocalAiBridge': `export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }`,
        '../platform/ConfidentialVault': `export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }`,
        '../platform/NativePushKit': `export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };`,
        '../platform/NativeFormSync': `export async function clearWidgetSnapshot() {} export function scheduleWidgetSnapshotSync() {}`,
        './ToastCenter': `export const toastCenter = { success() {}, error() {} };`,
        './SshTunnel': `export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }`,
        './KnowledgeRecording': `export class KnowledgeRecording { static async forgetProfile() {} }`,
        './DeviceLook': `export const deviceLook = { async forgetHub() {} };`,
        './ConversationTopicsStore': `export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };`,
        './ChatAttachments': `export class ChatAttachments { static allowHub() {} static async forgetHub() {} static suppressStoredSnapshot() {} static async commitStoredSnapshot() {} }`,
        './SessionWorkspace': `export class SessionWorkspace {}`,
        './TranscriptModel': `export class TranscriptModel { async open() {} close() {} }`,
        './MutationStore': `export class MutationRecord {} export class MutationStore { static shared() { return new MutationStore(); } static forgetHub() {} async load() {} blocked() { return []; } }`,
        './ReplyTranslationStore': `export const replyTranslationStore = { pauseAll() {}, resumeAll() {}, resetAll() {}, async loadLocalPrefs() {}, toggle() {}, retry() {}, async setDefaultReplyMode() {}, async fetchRemotePrefs() { return {}; }, async saveRemotePrefs() { return true; } }; export class ReplyTranslationOwner {}`,
        '../core/ContinuationState': `export function decodeContinuationState() { return undefined; }`,
        '../formability/PersonaFormAbility': `export {};`
      };
      return { format: 'module', shortCircuit: true, source: sources[spec] || 'export {};' };
    }
    if (url.startsWith('w31b-stub:empty:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const relationalStore = { SecurityLevel: { S2: 2, S3: 3 } };
          export const hilog = { info() {}, warn() {}, error() {} };
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 }) };
          export const common = {};
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const i18n = { getSystemLanguage() { return 'en-US'; }, System: { setAppPreferredLanguage() {} } };
          export default {};
        `
      };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.__w31bMockNet = mockNet;

const { Pairing } = await import('../entry/src/main/ets/platform/Pairing.ets');
const { EndpointConfig, HttpFailure } = await import('w31b-stub:transport');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);

const PRIMARY_PIN = 'A'.repeat(43);
const HUB_ID = 'hub-primary-1';
const PRIMARY_HTTP = 'http://primary.invalid:18660';
const PRIMARY_HTTPS = 'https://primary.invalid:18662/';
const ALT_HTTPS = 'https://alt.invalid:18662/';
const MEMBER1_HTTPS = 'https://member1.example.com:18662/';
const MEMBER2_HTTPS = 'https://member2.example.com:18662/';
const SECRET_TOKEN = 'jp_super_secret_pair_token_do_not_leak';

function makePairLink({ via = [], alt = [], hub = HUB_ID, fp = PRIMARY_PIN, tls = '18662', scheme = 'persona' } = {}) {
  const q = new URLSearchParams({ url: PRIMARY_HTTP, token: SECRET_TOKEN });
  if (hub) q.set('hub', hub);
  if (fp) q.set('fp', fp);
  if (tls) q.set('tls', tls);
  for (const a of alt) q.append('alt', a);
  for (const v of via) q.append('via', v);
  return `${scheme}://pair?${q.toString()}`;
}

async function createRouteModel(addresses = [], viaAddresses = []) {
  resetMockNet();
  globalThis.__w31bDisk = new Map();
  globalThis.__w31bVault = new Map([[HUB_ID, { token: 'fixture-device-token' }]]);
  const model = createClient();
  await model.initialize({});
  const profile = new HubProfile(HUB_ID, 'Test Hub', PRIMARY_HTTPS);
  profile.hubId = HUB_ID;
  profile.pin = PRIMARY_PIN;
  profile.manager = 'personal';
  profile.addresses = addresses;
  profile.viaAddresses = viaAddresses;
  model.profile = profile;
  model.profiles = [profile];
  return model;
}

function healthProbeUrls() {
  return mockNet.httpCalls.filter(call => call.path === '/api/v1/health').map(call => call.baseUrl);
}

function waitForHubHello(model) {
  return new Promise(resolve => {
    const unsubscribe = model.observeEvents((_payload, type) => {
      if (type !== 'hello') return;
      unsubscribe();
      resolve();
    });
  });
}

test('1. Link parsing accepts 0, 1, and many via routes, deduplicates, bounds at 8, and keeps legacy links unchanged', () => {
  // 0 via: legacy link behavior preserved identically
  const legacy = parsePairingLink(makePairLink());
  assert.equal(legacy.baseUrl, PRIMARY_HTTPS);
  assert.equal(legacy.hubId, HUB_ID);
  assert.equal(legacy.pin, PRIMARY_PIN);
  assert.deepEqual(legacy.alt, []);
  assert.deepEqual(legacy.via, []);
  assert.equal(legacy.usesViaPairing, false);

  const legacyRuntime = Pairing.parse(makePairLink());
  assert.equal(legacyRuntime.initialAddress, PRIMARY_HTTPS);
  assert.equal(legacyRuntime.usesViaPairing, false);
  assert.deepEqual(legacyRuntime.viaAddresses, []);

  // 1 via: regression against prior invalid_pairing rejection on `via` key
  const oneViaUri = makePairLink({ via: [MEMBER1_HTTPS] });
  const oneParsed = parsePairingLink(oneViaUri);
  assert.deepEqual(oneParsed.via, [MEMBER1_HTTPS]);
  assert.equal(oneParsed.usesViaPairing, true);
  const oneRuntime = Pairing.parse(oneViaUri);
  assert.equal(oneRuntime.usesViaPairing, true);
  assert.deepEqual(oneRuntime.viaAddresses, [MEMBER1_HTTPS]);

  // Many via + duplicates (including primary/alt duplicates & :443 normalization)
  const manyParsed = parsePairingLink(
    makePairLink({
      alt: [ALT_HTTPS],
      via: [
        'HTTPS://Member1.Example.COM:443',
        'https://member1.example.com/',
        PRIMARY_HTTPS,
        ALT_HTTPS,
        MEMBER2_HTTPS
      ]
    })
  );
  assert.deepEqual(manyParsed.via, ['https://member1.example.com/', MEMBER2_HTTPS]);

  // Max 8 via allowed; 9th rejected with invalid_pairing
  const eightVias = Array.from({ length: MAX_VIA_CANDIDATES }, (_, i) => `https://m${i}.example.com:18662/`);
  assert.equal(parsePairingLink(makePairLink({ via: eightVias })).via.length, 8);
  assert.throws(
    () => Pairing.parse(makePairLink({ via: [...eightVias, 'https://m8.example.com:18662/'] })),
    (err) => err.message === 'invalid_pairing'
  );

  // Unknown query parameters still fail with invalid_pairing
  assert.throws(
    () => Pairing.parse(makePairLink({ via: [MEMBER1_HTTPS] }) + '&unknown_param=1'),
    (err) => err.message === 'invalid_pairing'
  );
});

test('2. Non-HTTPS via, credentials, query, fragment, traversal, and invalid hosts reject with invalid_pairing without token leak', () => {
  const badViaValues = [
    'http://member.example.com:18662/',
    'http://127.0.0.1:18662/',
    'ws://member.example.com:18662/',
    'https://user:pass@member.example.com:18662/',
    'https://member.example.com:18662/?leak=1',
    'https://member.example.com:18662/#frag',
    'https://member.example.com:18662/../admin',
    'https://member.example.com:18662/%2e%2e/admin',
    'https://member..example.com/',
    'https://bad host.example.com/',
    'https://member.example.com:99999/',
    'https:///missing-host'
  ];

  for (const bad of badViaValues) {
    assert.throws(
      () => parsePairingLink(makePairLink({ via: [bad] })),
      (err) => err.message === 'invalid_pairing' && !err.message.includes(SECRET_TOKEN),
      `Expected invalid_pairing for ${bad}`
    );
    assert.throws(
      () => Pairing.parse(makePairLink({ via: [bad] })),
      (err) => err.message === 'invalid_pairing' && !err.message.includes(SECRET_TOKEN),
      `Expected Pairing.parse invalid_pairing for ${bad}`
    );
    assert.throws(
      () => parsePairCodeViaPayload({ via: [bad] }),
      (err) => err.message === 'invalid_pairing' && !err.message.includes(SECRET_TOKEN),
      `Expected pair-codes payload invalid_pairing for ${bad}`
    );
  }

  // Valid POST /api/v1/auth/pair-codes payload via parsing
  assert.deepEqual(parsePairCodeViaPayload({}), []);
  assert.deepEqual(
    parsePairCodeViaPayload({ via: ['https://m1.example.com:443/', 'https://m1.example.com/', MEMBER2_HTTPS] }),
    ['https://m1.example.com/', MEMBER2_HTTPS]
  );
  assert.throws(() => parsePairCodeViaPayload({ via: 'not-an-array' }), /invalid_pairing/);
});

test('3. Health verification distinguishes primary vs via member center.hub_id and never leaks primary fp pin to via', () => {
  const primaryHealth = { ok: true, hub_id: HUB_ID, hub_name: 'Studio Primary' };
  const memberHealth = { ok: true, hub_id: 'hub-member-1', hub_name: 'Cloud Relay', center: { hub_id: HUB_ID } };
  const wrongMemberHealth = { ok: true, hub_id: 'hub-member-2', hub_name: 'Stranger Relay', center: { hub_id: 'other-hub' } };
  const notOkHealth = { ok: false, hub_id: 'hub-member-1', center: { hub_id: HUB_ID } };

  // Primary candidate accepts only direct hub_id match
  assert.equal(verifyMemberOrPrimaryHealth(primaryHealth, HUB_ID, false).accepted, true);
  assert.equal(verifyMemberOrPrimaryHealth(memberHealth, HUB_ID, false).accepted, false);
  assert.equal(verifyMemberOrPrimaryHealth(memberHealth, HUB_ID, false).reason, 'hub_identity_mismatch');

  // Via member accepts center.hub_id == expectedHubId (or hub_id == expectedHubId)
  const viaOk = verifyMemberOrPrimaryHealth(memberHealth, HUB_ID, true);
  assert.equal(viaOk.accepted, true);
  assert.equal(viaOk.hubId, HUB_ID);
  assert.equal(viaOk.matchedViaCenter, true);
  assert.equal(verifyMemberOrPrimaryHealth(primaryHealth, HUB_ID, true).accepted, true);

  // Wrong hub or ok!=true rejected
  assert.equal(verifyMemberOrPrimaryHealth(wrongMemberHealth, HUB_ID, true).accepted, false);
  assert.equal(verifyMemberOrPrimaryHealth(wrongMemberHealth, HUB_ID, true).reason, 'hub_identity_mismatch');
  assert.equal(verifyMemberOrPrimaryHealth(notOkHealth, HUB_ID, true).accepted, false);
  assert.equal(verifyMemberOrPrimaryHealth(notOkHealth, HUB_ID, true).reason, 'hub_unavailable');
  assert.equal(verifyMemberOrPrimaryHealth(memberHealth, '', true).accepted, false);

  // Pin isolation: primary/alt keep pin, via ALWAYS gets empty pin (system CA only)
  assert.equal(candidateTlsPin(PRIMARY_PIN, false), PRIMARY_PIN);
  assert.equal(candidateTlsPin(PRIMARY_PIN, true), '');
  const candidates = buildMeshRouteCandidates(PRIMARY_HTTPS, [ALT_HTTPS], [MEMBER1_HTTPS, MEMBER2_HTTPS], PRIMARY_PIN);
  assert.equal(candidates.length, 4);
  assert.equal(candidates[0].isVia, false);
  assert.equal(candidates[0].pin, PRIMARY_PIN);
  assert.equal(candidates[1].isVia, false);
  assert.equal(candidates[1].pin, PRIMARY_PIN);
  assert.equal(candidates[2].isVia, true);
  assert.equal(candidates[2].pin, '');
  assert.equal(candidates[3].isVia, true);
  assert.equal(candidates[3].pin, '');
  assert.deepEqual(candidates.map(candidate => candidate.url), [PRIMARY_HTTPS, ALT_HTTPS, MEMBER1_HTTPS, MEMBER2_HTTPS]);
});

test('5. Wrong hub_id / center.hub_id and mismatched hello.hub_id abort cleanly without sending pairing token or saving credentials', async () => {
  resetMockNet();
  globalThis.__w31bDisk = new Map();
  globalThis.__w31bVault = new Map();

  // 5a. Wrong hub_id / center.hub_id during inspect -> rejects before any token exchange
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: 'wrong-primary', hub_name: 'Wrong' });
  mockNet.healthResponses.set(MEMBER1_HTTPS, { ok: true, hub_id: 'member-x', center: { hub_id: 'wrong-center' } });
  const badPair = Pairing.parse(makePairLink({ via: [MEMBER1_HTTPS] }));
  await assert.rejects(badPair.inspect(), /hub_identity_mismatch/);
  assert.equal(mockNet.httpCalls.filter(c => c.path === '/api/v1/auth/tokens').length, 0);
  assert.equal(mockNet.httpCalls.every(c => c.token === ''), true);

  // 5b. Member health matches center.hub_id, token exchanges, BUT WS hello returns wrong hub_id -> aborts WITHOUT saving creds/profile!
  resetMockNet();
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('offline'));
  mockNet.healthResponses.set(MEMBER1_HTTPS, (cfg) => {
    assert.equal(cfg.pin, '', 'via candidate must NEVER inherit primary fp pin');
    return { ok: true, hub_id: 'member-1', hub_name: 'Cloud Member', center: { hub_id: HUB_ID, name: 'Real Primary' } };
  });
  mockNet.wsHelloHandler = () => ({ type: 'hello', hub_id: 'imposter-hub', server_version: '1.0.0', features: [] });

  const model = createClient();
  model.local.data = globalThis.__w31bDisk;
  model.vault = {
    async put(id, token, access) { globalThis.__w31bVault.set(id, { token, access }); },
    async get(id, onAccess) { const e = globalThis.__w31bVault.get(id); onAccess?.(e?.access); return e?.token ?? null; },
    async remove(id) { globalThis.__w31bVault.delete(id); }
  };
  model.foreground = true;

  const pair = Pairing.parse(makePairLink({ via: [MEMBER1_HTTPS] }));
  const target = await pair.inspect();
  assert.equal(target.baseUrl, MEMBER1_HTTPS);
  assert.equal(target.pin, '');
  assert.equal(target.isVia, true);
  assert.equal(target.hubId, HUB_ID);

  await assert.rejects(model.pair(pair, target), /hub_identity_mismatch/);
  assert.equal(globalThis.__w31bVault.size, 0, 'Must NOT save credentials when hello.hub_id mismatches');
  assert.equal(globalThis.__w31bDisk.has('profiles'), false, 'Must NOT save profile when hello.hub_id mismatches');
});

test('6. Member-only pairing survives a cold restart and returns to a verified direct route after two active failures', async () => {
  resetMockNet();
  globalThis.__w31bDisk = new Map();
  globalThis.__w31bVault = new Map();

  // Primary is unreachable on private network; only MEMBER1_HTTPS is reachable
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(MEMBER1_HTTPS, (cfg) => {
    assert.equal(cfg.pin, '', 'via member MUST use system CA trust (pin === "")');
    return { ok: true, hub_id: 'member-1', hub_name: 'Cloud Member', center: { hub_id: HUB_ID, name: 'Studio Primary' } };
  });
  mockNet.tokenHandler = (cfg) => {
    assert.equal(cfg.baseUrl, MEMBER1_HTTPS);
    assert.equal(cfg.pin, '');
    assert.equal(cfg.token, SECRET_TOKEN);
    return { id: 'dev-harmony', token: 'issued-device-token' };
  };
  mockNet.wsHelloHandler = (cfg) => ({ type: 'hello', hub_id: HUB_ID, server_version: '1.2.0', features: [] });

  const makeModel = () => {
    const m = createClient();
    m.foreground = true;
    return m;
  };

  // Phase 1: Initial member-only pairing
  const firstBoot = makeModel();
  await firstBoot.initialize({});
  const pair = Pairing.parse(makePairLink({ via: [MEMBER1_HTTPS], alt: [ALT_HTTPS] }));
  const target = await pair.inspect();
  assert.equal(target.baseUrl, MEMBER1_HTTPS);
  assert.equal(target.isVia, true);
  assert.equal(target.pin, '');

  await firstBoot.pair(pair, target);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(firstBoot.connected, true);
  assert.equal(firstBoot.profile.baseUrl, PRIMARY_HTTPS, 'Primary URL must stay preserved on profile');
  assert.equal(firstBoot.profile.pin, PRIMARY_PIN, 'Primary pin must stay preserved on profile');
  assert.deepEqual(firstBoot.profile.addresses, [ALT_HTTPS]);
  assert.deepEqual(firstBoot.profile.viaAddresses, [MEMBER1_HTTPS]);
  assert.equal(firstBoot.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(firstBoot.isUsingViaRoute(), true);
  assert.ok(mockNet.wsConnects.some(c => c.baseUrl === MEMBER1_HTTPS && c.pin === '' && c.token === 'issued-device-token'));

  // Verify persisted profile JSON carries viaAddresses separately from pin & addresses
  const persisted = JSON.parse(globalThis.__w31bDisk.get('profiles'));
  assert.equal(persisted.profiles[0].baseUrl, PRIMARY_HTTPS);
  assert.equal(persisted.profiles[0].pin, PRIMARY_PIN);
  assert.deepEqual(persisted.profiles[0].addresses, [ALT_HTTPS]);
  assert.deepEqual(persisted.profiles[0].viaAddresses, [MEMBER1_HTTPS]);

  // Phase 2: Cold restart while primary is STILL unreachable -> connects seamlessly via saved member route
  stopClientTimers(firstBoot);
  firstBoot.repository?.close();
  mockNet.httpCalls = [];
  mockNet.wsConnects = [];
  mockNet.healthResponses.set(ALT_HTTPS, new Error('hub_unavailable'));

  const coldRestarted = makeModel();
  await coldRestarted.initialize({});
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(coldRestarted.connected, true);
  assert.equal(coldRestarted.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(coldRestarted.isUsingViaRoute(), true);
  assert.deepEqual(coldRestarted.profile.viaAddresses, [MEMBER1_HTTPS]);
  assert.equal(mockNet.wsConnects[0].baseUrl, MEMBER1_HTTPS);
  assert.equal(mockNet.wsConnects[0].pin, '', 'Cold-restart via connection must NOT inherit primary fp pin');

  // A reachable primary alone does not displace the active member.
  mockNet.wsConnects = [];
  mockNet.healthResponses.set(PRIMARY_HTTPS, (cfg) => {
    assert.equal(cfg.pin, PRIMARY_PIN, 'Primary recovery probe must restore primary fp pin');
    return { ok: true, hub_id: HUB_ID, hub_name: 'Studio Primary' };
  });

  assert.equal(await coldRestarted.recheckPreferredRoute(), false);
  assert.equal(coldRestarted.activeRouteUrl(), MEMBER1_HTTPS);

  mockNet.healthResponses.set(MEMBER1_HTTPS, new Error('hub_unavailable'));
  assert.equal(await coldRestarted.recheckPreferredRoute(), false);
  assert.equal(coldRestarted.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(mockNet.wsConnects.length, 0);
  const repository = coldRestarted.repository;
  const currentTransport = repository.transport;
  const selected = new ResourceRow();
  selected.kind = 'conversation';
  selected.id = 'fixture-conversation';
  coldRestarted.selected = selected;
  coldRestarted.draft = 'Fixture draft';
  coldRestarted.chatVisible = true;
  coldRestarted.transcriptKey = coldRestarted.target(selected);
  let transcriptReconnects = 0;
  const transcript = {
    anchored: true,
    clearLive() {},
    async onSocketReconnected() { transcriptReconnects++; }
  };
  coldRestarted.transcript = transcript;
  const challengerHelloStarted = Promise.withResolvers();
  const challengerHello = Promise.withResolvers();
  mockNet.wsHelloHandler = cfg => {
    assert.equal(cfg.baseUrl, PRIMARY_HTTPS);
    challengerHelloStarted.resolve();
    return challengerHello.promise;
  };
  const transition = coldRestarted.recheckPreferredRoute();
  await challengerHelloStarted.promise;
  assert.equal(currentTransport.closed, false);
  assert.equal(coldRestarted.activeRouteUrl(), MEMBER1_HTTPS);
  challengerHello.resolve({ type: 'hello', hub_id: HUB_ID });
  assert.equal(await transition, true);
  assert.equal(coldRestarted.connected, true);
  assert.equal(coldRestarted.activeRouteUrl(), PRIMARY_HTTPS);
  assert.equal(coldRestarted.isUsingViaRoute(), false);
  assert.equal(currentTransport.closed, true);
  assert.equal(mockNet.wsConnects.length, 1);
  assert.equal(mockNet.wsConnects[0].pin, PRIMARY_PIN);
  assert.equal(coldRestarted.repository, repository);
  assert.equal(coldRestarted.repository.transport, mockNet.wsConnects[0].transport);
  assert.equal(coldRestarted.selected, selected);
  assert.equal(coldRestarted.draft, 'Fixture draft');
  assert.equal(coldRestarted.transcript, transcript);
  assert.equal(transcriptReconnects, 1);
});

test('7. PostPairingNetwork badges Mesh Member (via), preserves active member state, and parses pair-code via arrays', () => {
  const directEntries = buildHubAddressEntries(PRIMARY_HTTPS, [ALT_HTTPS], PRIMARY_HTTPS, '');
  const viaEntries = buildMeshViaAddressEntries([MEMBER1_HTTPS, 'http://bad.invalid/', MEMBER1_HTTPS], MEMBER1_HTTPS);
  assert.equal(viaEntries.length, 1);
  assert.equal(viaEntries[0].routeKind, 'via');
  assert.equal(viaEntries[0].isVia, true);
  assert.equal(viaEntries[0].hasAccessToken, false);

  const mergedOnMember = mergeHubAddressEntries(directEntries, viaEntries, MEMBER1_HTTPS);
  assert.equal(mergedOnMember.length, 3);
  assert.equal(mergedOnMember[0].isPrimary, true);
  assert.equal(mergedOnMember[0].isInUse, false, 'When member is active, primary is NOT marked In Use');
  assert.equal(mergedOnMember[2].isVia, true);
  assert.equal(mergedOnMember[2].routeKind, 'via');
  assert.equal(mergedOnMember[2].isInUse, true, 'Active via member MUST be marked In Use');

  const pairResp = parsePairCodeResponse({
    token: 'jp_next',
    pair_url: 'persona://pair?url=https%3A%2F%2Fprimary.invalid%3A18662&token=jp_next&hub=h1&via=https%3A%2F%2Fmember1.example.com%3A18662',
    via: ['https://member1.example.com:18662/', 'http://insecure.invalid/', 'https://member1.example.com:18662/']
  });
  assert.deepEqual(pairResp.via, ['https://member1.example.com:18662']);
});

test('8. 4-locale mesh_via_pairing.json parity, zero collisions, and placeholder consistency', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const localeMaps = new Map();
  const placeholders = (str) => [...str.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort().join(',');

  for (const loc of locales) {
    const dir = resolve(resRoot, `${loc}/element`);
    const existing = new Set();
    for (const f of readdirSync(dir)) {
      if (!f.endsWith('.json') || f === 'mesh_via_pairing.json') continue;
      const parsed = JSON.parse(readFileSync(resolve(dir, f), 'utf8'));
      for (const s of (parsed.string || [])) existing.add(s.name);
    }
    const mine = JSON.parse(readFileSync(resolve(dir, 'mesh_via_pairing.json'), 'utf8')).string;
    const map = new Map();
    for (const s of mine) {
      assert.equal(existing.has(s.name), false, `Key collision in ${loc}: ${s.name}`);
      assert.equal(map.has(s.name), false, `Duplicate key in ${loc}: ${s.name}`);
      assert.ok(typeof s.value === 'string' && s.value.length > 0);
      map.set(s.name, s.value);
    }
    localeMaps.set(loc, map);
  }

  const baseMap = localeMaps.get('base');
  for (const requiredKey of ['mesh_via_badge_member', 'mesh_via_qr_included', 'mesh_via_route_note']) {
    assert.equal(baseMap.has(requiredKey), true, `Missing ${requiredKey} in base`);
  }
  for (const loc of locales) {
    const map = localeMaps.get(loc);
    assert.equal(map.size, baseMap.size, `Locale ${loc} key count mismatch`);
    for (const [k, v] of baseMap.entries()) {
      assert.equal(map.has(k), true, `Locale ${loc} missing ${k}`);
      assert.equal(placeholders(map.get(k)), placeholders(v), `Placeholder mismatch for ${k} in ${loc}`);
    }
  }
  assert.equal(CENTER_RECHECK_MS, 300000);
});

test('9. Pairing.inspect accepts a primary within its head start, testHubAddress probes via without pin, and legacy 0-via flow stays unchanged', async () => {
  resetMockNet();
  globalThis.__w31bDisk = new Map();
  globalThis.__w31bVault = new Map();

  // The primary verifies before a member probe is needed.
  mockNet.healthResponses.set(MEMBER1_HTTPS, (cfg) => {
    assert.equal(cfg.pin, '');
    return { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID } };
  });
  mockNet.healthResponses.set(PRIMARY_HTTPS, cfg => {
    assert.equal(cfg.pin, PRIMARY_PIN);
    return { ok: true, hub_id: HUB_ID, hub_name: 'Studio Primary' };
  });
  const preferPair = Pairing.parse(makePairLink({ via: [MEMBER1_HTTPS] }));
  const preferTarget = await preferPair.inspect();
  assert.equal(preferTarget.baseUrl, PRIMARY_HTTPS);
  assert.equal(preferTarget.isVia, false);
  assert.equal(preferTarget.pin, PRIMARY_PIN);
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS]);

  // 9b. ClientModel.testHubAddress on a via route probes with empty pin & center.hub_id
  resetMockNet();
  mockNet.healthResponses.set(MEMBER1_HTTPS, (cfg) => {
    assert.equal(cfg.pin, '', 'testHubAddress on via route must NOT apply primary pin');
    return { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID } };
  });
  const m = createClient();
  await m.initialize({});
  m.foreground = true;
  m.profile = new HubProfile(HUB_ID, 'Studio Primary', PRIMARY_HTTPS);
  m.profile.hubId = HUB_ID;
  m.profile.pin = PRIMARY_PIN;
  m.profile.viaAddresses = [MEMBER1_HTTPS];
  const probeRes = await m.testHubAddress(MEMBER1_HTTPS);
  assert.equal(probeRes.reachable, true);

  // 9c. Legacy 0-via link preserves exact EndpointConfig without viaUrls
  resetMockNet();
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID, hub_name: 'Legacy Primary' });
  const legacyPair = Pairing.parse(makePairLink({ alt: [ALT_HTTPS] }));
  const legacyTarget = await legacyPair.inspect();
  assert.equal(legacyTarget.isVia, false);
  assert.equal(legacyTarget.pin, PRIMARY_PIN);
  const legacyEndpoint = await legacyPair.redeem(legacyTarget);
  assert.equal(legacyEndpoint.baseUrl, PRIMARY_HTTPS);
  assert.deepEqual(legacyEndpoint.alternateUrls, [ALT_HTTPS]);
  assert.deepEqual(legacyEndpoint.viaUrls, []);
  assert.equal(legacyEndpoint.activeIsVia, false);

  // 9d. PostPairingNetworkSheet wires mesh_via_* i18n keys and helpers cleanly
  const sheetSrc = readFileSync(resolve(testDir, '../entry/src/main/ets/components/PostPairingNetworkSheet.ets'), 'utf8');
  assert.match(sheetSrc, /buildMeshViaAddressEntries/);
  assert.match(sheetSrc, /mergeHubAddressEntries/);
  assert.match(sheetSrc, /mesh_via_badge_member/);
  assert.match(sheetSrc, /mesh_via_qr_included/);
  assert.match(sheetSrc, /mesh_via_route_note/);
});

test('10. Regression #1: 8-via link pairing through one of the 8 members succeeds without invalid_pairing in redeem() and captures hello.hub_name (P1)', async () => {
  resetMockNet();
  globalThis.__w31bDisk = new Map();
  globalThis.__w31bVault = new Map();

  const eightVias = Array.from({ length: MAX_VIA_CANDIDATES }, (_, i) => `https://m${i}.example.com:18662/`);
  const winningMember = eightVias[7];
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(winningMember, (cfg) => {
    assert.equal(cfg.pin, '');
    return { ok: true, hub_id: 'member-8', hub_name: 'Cloud Relay 8', center: { hub_id: HUB_ID } };
  });
  mockNet.wsHelloHandler = () => ({
    type: 'hello',
    hub_id: HUB_ID,
    hub_name: 'Actual Primary Name',
    server_version: '1.3.0',
    features: []
  });

  const m = createClient();
  await m.initialize({});
  m.foreground = true;
  const pair = Pairing.parse(makePairLink({ via: eightVias }));
  const target = await pair.inspect();
  assert.equal(target.baseUrl, winningMember);
  assert.equal(target.isVia, true);

  await m.pair(pair, target);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(m.connected, true);
  assert.equal(m.profile.name, 'Actual Primary Name', 'P1: hello.hub_name must override member hub_name on via pairing');
  assert.equal(m.profile.viaAddresses.length, 8);
  assert.deepEqual(m.profile.viaAddresses, eightVias);
  assert.equal(resolveHelloHubIdentity({ type: 'hello', hub_id: HUB_ID, hub_name: 'Actual Primary Name' }, HUB_ID).hubName, 'Actual Primary Name');
});

test('11. Regression #2: recheckPreferredRoute refuses to interrupt in-flight writes (local send, navigationSaving, pending mutation, mid-probe send)', async () => {
  const model = await createRouteModel([], [MEMBER1_HTTPS]);
  mockNet.healthResponses.set(MEMBER1_HTTPS, { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID } });
  await model.selectProfile(model.profile, true);
  assert.equal(model.activeRouteUrl(), MEMBER1_HTTPS);
  const transport = model.repository.transport;
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID, hub_name: 'Studio Primary' });
  mockNet.healthResponses.set(MEMBER1_HTTPS, new Error('hub_unavailable'));
  mockNet.wsConnects = [];

  model.operationState = 'pending';
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.notEqual(model.centerRecheckTimer, -1, 'Reschedule recheck when skipped due to a local send');
  model.operationState = '';

  model.navigationSaving = true;
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.notEqual(model.centerRecheckTimer, -1);
  model.navigationSaving = false;

  model.unresolvedWrites = [{ id: 'mut-1', state: 'pending' }];
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.notEqual(model.centerRecheckTimer, -1);
  model.unresolvedWrites = [];

  assert.equal(await model.recheckPreferredRoute(), false, 'The first eligible check establishes a streak');
  mockNet.healthResponses.set(PRIMARY_HTTPS, () => {
    model.operationState = 'pending';
    return { ok: true, hub_id: HUB_ID, hub_name: 'Studio Primary' };
  });
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.equal(model.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(model.repository.transport, transport);
  assert.equal(transport.closed, false);
  assert.equal(mockNet.wsConnects.length, 0, 'A pending write prevents dialing the challenger');
  assert.notEqual(model.centerRecheckTimer, -1);
});

test('12. Regression #3 & P3: CA-trusted hubs without fp pin work in recheckPreferredRoute (with concurrent alt probe) and testHubAddress', async () => {
  const caAlt = 'https://ca-alt.invalid/';
  const model = await createRouteModel([caAlt], [MEMBER1_HTTPS]);
  model.profile.pin = '';
  mockNet.healthResponses.set(MEMBER1_HTTPS, { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID } });
  await model.selectProfile(model.profile, true);
  assert.equal(model.activeRouteUrl(), MEMBER1_HTTPS);
  mockNet.healthResponses.set(caAlt, (cfg) => {
    assert.equal(cfg.pin, '');
    return { ok: true, hub_id: HUB_ID, hub_name: 'CA Hub' };
  });
  mockNet.healthResponses.set(MEMBER1_HTTPS, new Error('hub_unavailable'));

  const testRes = await model.testHubAddress(caAlt);
  assert.equal(testRes.reachable, true);

  assert.equal(await model.recheckPreferredRoute(), false);
  assert.equal(await model.recheckPreferredRoute(), true);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), caAlt);
  assert.equal(model.isUsingViaRoute(), false);
  assert.equal(model.repository.transport.config.pin, '');
});

test('13. Regression P2 & P4: stale LAN IP mismatch does not freeze runtime reconnect, and HeadlessHubService falls back via member routes', async () => {
  resetMockNet();
  const rfc1918A = `https://${[192, 168, 1, 50].join('.')}:18662/`;
  const rfc1918B = `https://${[10, 0, 0, 5].join('.')}:18662/`;
  const rfc1918C = `https://${[172, 20, 1, 5].join('.')}:18662/`;
  const cgnat = `https://${[100, 100, 1, 5].join('.')}:18662/`;
  assert.equal(isPrivateOrLanHost(rfc1918A), true);
  assert.equal(isPrivateOrLanHost(rfc1918B), true);
  assert.equal(isPrivateOrLanHost(rfc1918C), true);
  assert.equal(isPrivateOrLanHost(cgnat), true);
  assert.equal(isPrivateOrLanHost('https://my-hub.local:18662/'), true);
  assert.equal(isPrivateOrLanHost(MEMBER1_HTTPS), false);

  // P2: On a foreign Wi-Fi, stale LAN IP answers as an unrelated Hub while public via is temporarily offline
  const lanPrimary = rfc1918A;
  mockNet.healthResponses.set(lanPrimary, { ok: true, hub_id: 'coffee-shop-hub', hub_name: 'Other' });
  mockNet.healthResponses.set(MEMBER1_HTTPS, new Error('hub_unavailable'));

  await assert.rejects(
    Pairing.reachableRoute(lanPrimary, [], [MEMBER1_HTTPS], HUB_ID, PRIMARY_PIN, () => true, undefined, true),
    (err) => err.message === 'hub_unavailable'
  );

  // ClientModel.connectionFailure on private LAN mismatch keeps reconnect alive when non-private routes exist
  const m = createClient();
  await m.initialize({});
  m.foreground = true;
  m.profile = new HubProfile(HUB_ID, 'Home', lanPrimary);
  m.profile.hubId = HUB_ID;
  m.profile.pin = PRIMARY_PIN;
  m.profile.viaAddresses = [MEMBER1_HTTPS];
  m.activeUrl = lanPrimary;
  m.connectionFailure(new Error('hub_identity_mismatch'));
  assert.equal(m.error, 'offline');
  assert.equal(m.reconnectPaused, false);
  assert.notEqual(m.reconnectTimer, -1);
  m.stopReconnect();

  // P4: HeadlessHubService.openConnection resolves reachable via route with pin === ''
  const headlessSrc = readFileSync(resolve(testDir, '../entry/src/main/ets/xiaoyi/HeadlessHubService.ets'), 'utf8');
  assert.match(headlessSrc, /Pairing\.reachableRoute/);
  assert.match(headlessSrc, /profile\.viaAddresses/);
});

test('overlapping direct and member probes choose the lower RTT and remember it only for that bearer', { timeout: 5000 }, async t => {
  const model = await createRouteModel([], [MEMBER1_HTTPS]);
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1000 });
  const directStarted = Promise.withResolvers();
  const memberStarted = Promise.withResolvers();
  const directResponse = Promise.withResolvers();
  const memberResponse = Promise.withResolvers();
  const directHealth = { ok: true, hub_id: HUB_ID };
  const memberHealth = { ok: true, hub_id: 'member-1', center: { hub_id: HUB_ID } };
  mockNet.healthResponses.set(PRIMARY_HTTPS, cfg => {
    assert.equal(cfg.pin, PRIMARY_PIN);
    directStarted.resolve();
    return directResponse.promise;
  });
  mockNet.healthResponses.set(MEMBER1_HTTPS, cfg => {
    assert.equal(cfg.pin, '');
    memberStarted.resolve();
    return memberResponse.promise;
  });

  const firstConnection = waitForHubHello(model);
  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'wifi');
  await directStarted.promise;
  t.mock.timers.tick(199);
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS]);
  t.mock.timers.tick(1);
  await memberStarted.promise;

  t.mock.timers.tick(20);
  directResponse.resolve(directHealth);
  await new Promise(setImmediate);
  t.mock.timers.tick(10);
  memberResponse.resolve(memberHealth);
  await firstConnection;
  assert.equal(model.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(model.connected, true);
  assert.equal(model.profile.baseUrl, PRIMARY_HTTPS);
  assert.ok(mockNet.httpCalls.filter(call => call.path === '/api/v1/health').every(call => call.token === ''));
  assert.ok(mockNet.wsConnects.every(connection => connection.baseUrl === MEMBER1_HTTPS && connection.pin === ''));

  mockNet.healthResponses.set(PRIMARY_HTTPS, directHealth);
  mockNet.healthResponses.set(MEMBER1_HTTPS, memberHealth);
  mockNet.httpCalls = [];
  model.repository.transport.disconnect();
  const cellularConnection = waitForHubHello(model);
  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'cellular');
  await cellularConnection;
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS]);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);

  mockNet.httpCalls = [];
  model.repository.transport.disconnect();
  const wifiConnection = waitForHubHello(model);
  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'wifi');
  await wifiConnection;
  assert.deepEqual(healthProbeUrls(), [MEMBER1_HTTPS]);
  assert.equal(model.activeRouteUrl(), MEMBER1_HTTPS);
  assert.equal(JSON.parse(globalThis.__w31bDisk.get('profiles')).profiles[0].baseUrl, PRIMARY_HTTPS);
});

test('edited address priority survives restart and skips proactive route rechecks', { timeout: 5000 }, async () => {
  const lanAlternate = 'http://routing-fixture.local:18660/';
  const model = await createRouteModel([ALT_HTTPS, lanAlternate], [MEMBER1_HTTPS]);
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  mockNet.healthResponses.set(lanAlternate, { ok: true, hub_id: HUB_ID });
  await model.selectProfile(model.profile, true);
  assert.equal(model.activeRouteUrl(), ALT_HTTPS);
  mockNet.httpCalls = [];

  const hello = waitForHubHello(model);
  assert.equal(await model.updateHubAddresses(HUB_ID, [lanAlternate, ALT_HTTPS]), true);
  await hello;
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS, lanAlternate]);
  assert.equal(model.profile.baseUrl, PRIMARY_HTTPS);
  assert.equal(model.activeRouteUrl(), lanAlternate);
  assert.equal(model.centerRecheckTimer, -1);
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS, lanAlternate]);

  stopClientTimers(model);
  model.repository.close();
  mockNet.httpCalls = [];
  const restarted = createClient();
  await restarted.initialize({});
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS, lanAlternate]);
  assert.equal(restarted.activeRouteUrl(), lanAlternate);
  assert.equal(restarted.centerRecheckTimer, -1);
});

test('a health winner rejected by the authenticated roster yields to the next pinned route', { timeout: 5000 }, async t => {
  const model = await createRouteModel([ALT_HTTPS]);
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1000 });
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID });
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  const rejected = Promise.withResolvers();
  mockNet.managersHandler = config => {
    assert.equal(config.pin, PRIMARY_PIN);
    if (config.baseUrl === PRIMARY_HTTPS) {
      rejected.resolve();
      throw new HttpFailure(401, 'unauthorized');
    }
    return { default: 'personal', managers: [{ id: 'personal', name: 'Personal' }] };
  };

  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'wifi');
  await rejected.promise;
  await new Promise(setImmediate);
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS]);
  assert.equal(model.connected, false);
  assert.equal(model.pairingRequired, false);
  assert.equal(mockNet.wsConnects.length, 0);

  const connected = waitForHubHello(model);
  t.mock.timers.tick(1000);
  await connected;
  assert.deepEqual(healthProbeUrls(), [PRIMARY_HTTPS, ALT_HTTPS]);
  assert.deepEqual(mockNet.httpCalls.filter(call => call.path === '/api/v1/managers').map(call => call.baseUrl),
    [PRIMARY_HTTPS, ALT_HTTPS]);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), ALT_HTTPS);
  assert.deepEqual(mockNet.wsConnects.map(connection => [connection.baseUrl, connection.pin]), [[ALT_HTTPS, PRIMARY_PIN]]);
});

test('a single direct route dials without health probes, routing timers, or speculative sockets', async () => {
  const model = await createRouteModel();
  await model.selectProfile(model.profile, true);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
  assert.deepEqual(healthProbeUrls(), []);
  assert.equal(model.centerRecheckTimer, -1);
  assert.equal(mockNet.wsConnects.length, 1);
  assert.equal(mockNet.wsConnects[0].pin, PRIMARY_PIN);
});

test('connected direct routes recheck at five-minute foreground intervals', async t => {
  const model = await createRouteModel([ALT_HTTPS]);
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1000 });
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID });
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  await model.selectProfile(model.profile, true);
  mockNet.httpCalls = [];

  t.mock.timers.tick(299999);
  await new Promise(setImmediate);
  assert.deepEqual(healthProbeUrls(), []);
  t.mock.timers.tick(1);
  await new Promise(setImmediate);
  assert.deepEqual(healthProbeUrls().sort(), [ALT_HTTPS, PRIMARY_HTTPS].sort());
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);

  await model.background(true);
  mockNet.httpCalls = [];
  t.mock.timers.tick(300000);
  await new Promise(setImmediate);
  assert.deepEqual(healthProbeUrls(), []);
});

test('a candidate with an invalid authenticated hello leaves the connected transport live', async () => {
  const model = await createRouteModel([ALT_HTTPS]);
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID });
  await model.selectProfile(model.profile, true);
  const transport = model.repository.transport;
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  mockNet.wsHelloHandler = () => ({ type: 'hello', hub_id: 'wrong-hub' });
  mockNet.wsConnects = [];

  assert.equal(await model.recheckPreferredRoute(), false);
  assert.equal(mockNet.wsConnects.length, 0);
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.deepEqual(mockNet.wsConnects.map(connection => connection.baseUrl), [ALT_HTTPS]);
  assert.equal(mockNet.wsConnects[0].transport.closed, true);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
  assert.equal(model.repository.transport, transport);
  assert.equal(transport.closed, false);
});

test('changing bearer during a recheck discards its samples and its earlier streak', { timeout: 5000 }, async () => {
  const model = await createRouteModel([ALT_HTTPS]);
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID });
  const wifiConnection = waitForHubHello(model);
  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'wifi');
  await wifiConnection;
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  assert.equal(await model.recheckPreferredRoute(), false);

  const altStarted = Promise.withResolvers();
  const altResponse = Promise.withResolvers();
  mockNet.healthResponses.set(ALT_HTTPS, () => {
    altStarted.resolve();
    return altResponse.promise;
  });
  const retiredCheck = model.recheckPreferredRoute();
  await altStarted.promise;
  model.handleNetworkResilienceEvent('bearer_change', true, false, false, 'cellular');
  altResponse.resolve({ ok: true, hub_id: HUB_ID });
  assert.equal(await retiredCheck, false);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
  assert.equal(await model.recheckPreferredRoute(), false);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
});

async function stageChallengerHello() {
  const model = await createRouteModel([ALT_HTTPS]);
  mockNet.healthResponses.set(PRIMARY_HTTPS, { ok: true, hub_id: HUB_ID });
  const wifiConnection = waitForHubHello(model);
  model.handleNetworkResilienceEvent('bearer_change', true, true, false, 'wifi');
  await wifiConnection;
  const current = model.repository.transport;
  mockNet.healthResponses.set(PRIMARY_HTTPS, new Error('hub_unavailable'));
  mockNet.healthResponses.set(ALT_HTTPS, { ok: true, hub_id: HUB_ID });
  assert.equal(await model.recheckPreferredRoute(), false);

  const helloStarted = Promise.withResolvers();
  const hello = Promise.withResolvers();
  mockNet.wsConnects = [];
  mockNet.wsHelloHandler = config => {
    assert.equal(config.baseUrl, ALT_HTTPS);
    helloStarted.resolve();
    return hello.promise;
  };
  const recheck = model.recheckPreferredRoute();
  await helloStarted.promise;
  assert.equal(mockNet.wsConnects.length, 1);
  assert.equal(model.repository.transport, current);
  assert.equal(current.closed, false);
  return { model, current, challenger: mockNet.wsConnects[0].transport, hello, recheck };
}

test('a bearer change closes a pending challenger and a late verified hello cannot replace the active socket', { timeout: 5000 }, async () => {
  const { model, current, challenger, hello, recheck } = await stageChallengerHello();
  model.handleNetworkResilienceEvent('bearer_change', true, false, false, 'cellular');
  assert.equal(await recheck, false);
  assert.equal(challenger.closed, true);

  hello.resolve({ type: 'hello', hub_id: HUB_ID });
  await new Promise(setImmediate);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
  assert.equal(model.repository.transport, current);
  assert.equal(current.closed, false);
});

test('a write started while awaiting the challenger hello preserves the active socket and the pending write', { timeout: 5000 }, async () => {
  const { model, current, challenger, hello, recheck } = await stageChallengerHello();
  model.operationState = 'pending';
  hello.resolve({ type: 'hello', hub_id: HUB_ID });

  assert.equal(await recheck, false);
  assert.equal(challenger.closed, true);
  assert.equal(model.connected, true);
  assert.equal(model.activeRouteUrl(), PRIMARY_HTTPS);
  assert.equal(model.repository.transport, current);
  assert.equal(current.closed, false);
  assert.equal(model.operationState, 'pending');
});
