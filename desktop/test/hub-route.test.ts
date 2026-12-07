import assert from "node:assert/strict";
import { createHash, createSign, generateKeyPairSync } from "node:crypto";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer as createHTTPServer } from "node:http";
import { createServer as createHTTPSServer } from "node:https";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { parseConnectInput, usesViaPairing, withInitialToken } from "../src/connect-input.js";
import {
  CENTER_RECHECK_MS,
  FAILOVER_COOLDOWN_MS,
  HubRouteController,
  HubRoutePreferences,
  ROUTE_STAGGER_MS,
  buildSavedHubRoute,
  classifyHealthResponse,
  inspectCandidate,
  isConnectivityFailureError,
  pairingCandidates,
  parseSavedHubRoute,
  pickRoute,
  probePairing,
  raceCandidates,
  routeCandidates,
} from "../src/hub-route.js";
import type { CandidateInspector, HubRouteControllerOptions, ProbeOutcome, RouteCandidate } from "../src/hub-route.js";
import { JSONStore } from "../src/store.js";
import { parseHubAddress } from "../src/urls.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");

function derLength(len: number): Buffer {
  if (len < 0x80) return Buffer.from([len]);
  const bytes: number[] = [];
  let n = len;
  while (n > 0) {
    bytes.unshift(n & 0xff);
    n >>= 8;
  }
  return Buffer.from([0x80 | bytes.length, ...bytes]);
}
const derTag = (tag: number, content: Buffer): Buffer => Buffer.concat([Buffer.from([tag]), derLength(content.length), content]);
const derSequence = (...items: Buffer[]): Buffer => derTag(0x30, Buffer.concat(items));
const derBitString = (content: Buffer): Buffer => derTag(0x03, Buffer.concat([Buffer.from([0x00]), content]));
const derOID = (oidBytes: number[]): Buffer => derTag(0x06, Buffer.from(oidBytes));

function makeSelfSignedCert(): { key: string; cert: string; pin: string } {
  const { publicKey, privateKey } = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
  const spki = publicKey.export({ type: "spki", format: "der" });
  const pin = createHash("sha256").update(spki).digest("base64url");
  const sigAlg = derSequence(derOID([0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02]));
  const cn = derSequence(derTag(0x31, derSequence(derOID([0x55, 0x04, 0x03]), derTag(0x0c, Buffer.from("127.0.0.1", "utf8")))));
  const validity = derSequence(
    derTag(0x17, Buffer.from("250101000000Z", "ascii")),
    derTag(0x17, Buffer.from("350101000000Z", "ascii")),
  );
  const tbs = derSequence(derTag(0xa0, derTag(0x02, Buffer.from([0x02]))), derTag(0x02, Buffer.from([0x01])), sigAlg, cn, validity, cn, spki);
  const signature = createSign("SHA256").update(tbs).sign(privateKey);
  const certDer = derSequence(tbs, sigAlg, derBitString(signature));
  const b64 = certDer.toString("base64").match(/.{1,64}/g)!.join("\n");
  return {
    key: privateKey.export({ type: "pkcs8", format: "pem" }).toString(),
    cert: `-----BEGIN CERTIFICATE-----\n${b64}\n-----END CERTIFICATE-----\n`,
    pin,
  };
}

class FakeClock {
  nowMs = 1_000_000;
  private nextId = 1;
  private readonly timers = new Map<number, { due: number; fn: () => void }>();

  readonly setTimer = (fn: () => void, ms: number): ReturnType<typeof setTimeout> => {
    const id = this.nextId++;
    this.timers.set(id, { due: this.nowMs + ms, fn });
    return id as unknown as ReturnType<typeof setTimeout>;
  };

  readonly clearTimer = (handle: ReturnType<typeof setTimeout>): void => {
    this.timers.delete(handle as unknown as number);
  };

  readonly now = (): number => this.nowMs;
  readonly options = { now: this.now, setTimer: this.setTimer, clearTimer: this.clearTimer };

  get pendingCount(): number { return this.timers.size; }

  async advance(ms: number): Promise<void> {
    const until = this.nowMs + ms;
    await new Promise(resolve => setImmediate(resolve));
    while (true) {
      let next: { id: number; due: number; fn: () => void } | undefined;
      for (const [id, entry] of this.timers) {
        if (entry.due <= until && (!next || entry.due < next.due)) {
          next = { id, ...entry };
        }
      }
      if (!next) break;
      this.nowMs = next.due;
      this.timers.delete(next.id);
      next.fn();
      await new Promise(resolve => setImmediate(resolve));
    }
    this.nowMs = until;
  }
}

const directRoute = {
  primary: "https://primary.example/",
  alt: ["https://secondary.example/", "https://third.example/"],
};
const [primary, secondary, third] = routeCandidates(directRoute) as readonly [RouteCandidate, RouteCandidate, RouteCandidate];

/** Delay the probe on the same clock that measures RTT and schedules overlap. */
function timedProbes(clock: FakeClock, samples: () => readonly (number | ProbeOutcome | undefined)[]) {
  const started: Array<{ address: number; at: number }> = [];
  const aborted: number[] = [];
  const inspect: CandidateInspector = (candidate, signal) => {
    const address = candidate.address;
    started.push({ address, at: clock.now() });
    const sample = samples()[address];
    if (typeof sample === "string") return Promise.resolve({ outcome: sample });
    return new Promise(resolve => {
      const timer = sample === undefined ? undefined : clock.setTimer(() => {
        signal.removeEventListener("abort", abort);
        resolve({ outcome: "answers" });
      }, sample);
      const abort = () => {
        if (timer !== undefined) clock.clearTimer(timer);
        aborted.push(address);
        resolve({ outcome: "unreachable" });
      };
      signal.addEventListener("abort", abort, { once: true });
    });
  };
  return { started, aborted, inspect };
}

function rttController(
  clock: FakeClock,
  samples: () => readonly (number | ProbeOutcome | undefined)[],
  options?: Pick<HubRouteControllerOptions, "canRecheck" | "network" | "inspect">,
) {
  const probes = timedProbes(clock, samples);
  const reroutes: string[] = [];
  const controller = new HubRouteController({
    route: directRoute,
    active: primary.hub,
    inspect: probes.inspect,
    ...clock.options,
    ...options,
    onReroute: async target => {
      reroutes.push(target.hub.url.href);
      return true;
    },
  });
  const recheck = async () => {
    const checking = controller.recheckPreferred();
    await clock.advance(1_000);
    return checking;
  };
  return { controller, reroutes, recheck, started: probes.started };
}

test("classifyHealthResponse accepts matching hub_id or member center.hub_id and rejects unrelated hubs", () => {
  const direct = classifyHealthResponse(200, JSON.stringify({ ok: true, hub_id: "hub-center", hub_name: "Center" }), "hub-center", true);
  assert.equal(direct.outcome, "answers");
  assert.deepEqual(direct.identity, { hubId: "hub-center", hubName: "Center" });

  const memberAllowed = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-member", hub_name: "Member", center: { hub_id: "hub-center" } }),
    "hub-center",
    true,
  );
  assert.equal(memberAllowed.outcome, "answers");
  assert.deepEqual(memberAllowed.identity, { hubId: "hub-member", hubName: "Member", centerHubId: "hub-center" });

  const memberDisallowed = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-member", center: { hub_id: "hub-center" } }),
    "hub-center",
    false,
  );
  assert.equal(memberDisallowed.outcome, "not_your_hub");

  const wrongHub = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-other", center: { hub_id: "hub-wrong-center" } }),
    "hub-center",
    true,
  );
  assert.equal(wrongHub.outcome, "not_your_hub");

  const notOk = classifyHealthResponse(200, JSON.stringify({ ok: false, hub_id: "hub-center" }), "hub-center", true);
  assert.equal(notOk.outcome, "unreachable");

  const missingIds = classifyHealthResponse(200, JSON.stringify({ ok: true }), "hub-center", true);
  assert.equal(missingIds.outcome, "unreachable");

  const non200 = classifyHealthResponse(503, JSON.stringify({ code: "center_unreachable", center: { hub_id: "hub-center" } }), "hub-center", true);
  assert.equal(non200.outcome, "unreachable");

  const badJSON = classifyHealthResponse(200, "not-json", "hub-center", true);
  assert.equal(badJSON.outcome, "unreachable");
});

test("probePairing advances through failed candidates and retains the verified member identity", async () => {
  const link = parseConnectInput(
    "persona://pair?url=https%3A%2F%2Fcenter.example.com&token=jp_1&hub=hub-center&alt=https%3A%2F%2Falt.example.com&via=https%3A%2F%2Fmember.example.com",
  );
  assert.equal(usesViaPairing(link), true);
  if (!usesViaPairing(link)) throw new Error("expected via pairing");
  const candidates = pairingCandidates(link);
  assert.deepEqual(
    candidates.map(c => ({ url: c.hub.url.href, center: c.center, address: c.address, allowCenter: c.allowCenter })),
    [
      { url: "https://center.example.com/", center: true, address: 0, allowCenter: true },
      { url: "https://alt.example.com/", center: true, address: 1, allowCenter: true },
      { url: "https://member.example.com/", center: false, address: 0, allowCenter: true },
    ],
  );

  const clock = new FakeClock();
  const started: number[] = [];
  const memberFast = probePairing(candidates, {
    ...clock.options,
    inspect: async candidate => {
      started.push(clock.now());
      return candidate.center
        ? { outcome: "unreachable" }
        : { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } };
    },
  });
  await clock.advance(0);
  const result = await memberFast;
  assert.deepEqual(started, [clock.now(), clock.now(), clock.now()]);
  assert.equal(result.winner?.hub.url.href, "https://member.example.com/");
  assert.deepEqual(result.identity, { hubId: "hub-member", centerHubId: "hub-center" });

  const rejected = await probePairing(candidates, {
    inspect: async () => ({ outcome: "not_your_hub", identity: { hubId: "hub-intruder" } }),
  });
  assert.equal(rejected.winner, undefined);
  assert.equal(rejected.tried.every(t => t.outcome === "not_your_hub"), true);
});

test("alt-only pairing checks the named hub's own identity before handing off the token", async () => {
  const parsed = parseConnectInput(
    "persona://pair?url=https://hub.example&alt=http://home.example:18660&hub=hub-home&token=jp_example",
  );
  assert.equal(parsed.kind, "hub");
  const candidates = pairingCandidates(parsed);
  const inspectHealth = (body: object): CandidateInspector => async candidate => candidate.address === 0
    ? { outcome: "unreachable" }
    : classifyHealthResponse(200, JSON.stringify(body), candidate.hubId, candidate.allowCenter);
  const paired = await probePairing(candidates, { inspect: inspectHealth({ ok: true, hub_id: "hub-home" }) });
  assert.ok(paired.winner);
  assert.equal(withInitialToken(paired.winner.hub, parsed.initialURL), "http://home.example:18660/#token=jp_example");

  const otherHub = await probePairing(candidates, {
    inspect: inspectHealth({ ok: true, hub_id: "hub-other", center: { hub_id: "hub-home" } }),
  });
  assert.equal(otherHub.winner, undefined);
  assert.equal(otherHub.tried[1]?.outcome, "not_your_hub");
  const unnamed = await probePairing(candidates, { inspect: inspectHealth({ ok: true }) });
  assert.equal(unnamed.winner, undefined);
});

test("the first verified route returns within its head start without a second probe", async () => {
  const clock = new FakeClock();
  const { inspect, started } = timedProbes(clock, () => [40, 10, 0]);
  const start = clock.now();
  const race = raceCandidates([primary, secondary, third], { ...clock.options, inspect });
  await clock.advance(40);
  const result = await race;
  assert.equal(result.winner, primary);
  assert.equal(result.tried[0]?.rttMs, 40);
  assert.deepEqual(started, [{ address: 0, at: start }]);
  assert.equal(clock.pendingCount, 0);
});

test("automatic dialing starts the overlap at 200 ms and compares RTT rather than arrival time", async () => {
  const clock = new FakeClock();
  const { inspect, started } = timedProbes(clock, () => [250, 70, 0]);
  const start = clock.now();
  const race = raceCandidates([primary, secondary, third], { ...clock.options, inspect });
  assert.equal(ROUTE_STAGGER_MS, 200);
  await clock.advance(199);
  assert.deepEqual(started, [{ address: 0, at: start }]);
  await clock.advance(1);
  assert.deepEqual(started, [{ address: 0, at: start }, { address: 1, at: start + 200 }]);
  await clock.advance(70);
  const result = await race;
  assert.equal(result.winner, secondary);
  assert.deepEqual(result.tried.map(probe => probe.rttMs), [250, 70, undefined]);
  assert.equal(started.length, 2);
  assert.equal(clock.pendingCount, 0);
});

test("a quick secondary does not wait for an older probe that can no longer beat it", async () => {
  const clock = new FakeClock();
  const { inspect, aborted } = timedProbes(clock, () => [undefined, 10]);
  const race = raceCandidates([primary, secondary], { ...clock.options, inspect });
  await clock.advance(210);
  assert.equal((await race).winner, secondary);
  assert.deepEqual(aborted, [0]);
  assert.equal(clock.pendingCount, 0);
});

test("an overlapping probe that might beat the winner is cancelled when the comparison window expires", async () => {
  const clock = new FakeClock();
  const { inspect, aborted } = timedProbes(clock, () => [300, undefined]);
  const race = raceCandidates([primary, secondary], { ...clock.options, inspect });
  await clock.advance(499);
  assert.deepEqual(aborted, []);
  await clock.advance(1);
  assert.equal((await race).winner, primary);
  assert.deepEqual(aborted, [1]);
  assert.equal(clock.pendingCount, 0);
});

test("cancelling startup during comparison discards even an already verified result", async () => {
  const clock = new FakeClock();
  const { inspect, aborted } = timedProbes(clock, () => [250, undefined]);
  const abort = new AbortController();
  const picking = pickRoute([primary, secondary], { ...clock.options, inspect, signal: abort.signal });
  await clock.advance(250);
  abort.abort();
  assert.equal(await picking, undefined);
  assert.deepEqual(aborted, [1]);
  assert.equal(clock.pendingCount, 0);
});

test("reconnect prefers the last verified route for its own network and verifies it again", async () => {
  const clock = new FakeClock();
  const preferences = new HubRoutePreferences();
  let samples: readonly (number | ProbeOutcome)[] = ["unreachable", 35];
  const { inspect, started } = timedProbes(clock, () => samples);
  const pick = async (network: string) => {
    started.length = 0;
    const picking = pickRoute([primary, secondary], { ...clock.options, inspect, preferences, network });
    await clock.advance(100);
    return picking;
  };

  assert.equal(await pick("network-a"), secondary);
  assert.deepEqual(started.map(probe => probe.address), [0, 1]);
  samples = [15, 35];
  assert.equal(await pick("network-b"), primary);
  assert.deepEqual(started.map(probe => probe.address), [0]);
  assert.equal(await pick("network-a"), secondary);
  assert.deepEqual(started.map(probe => probe.address), [1]);

  started.length = 0;
  const explicit = await pickRoute([primary], { ...clock.options, inspect, preferences, network: "network-a" });
  assert.equal(explicit, primary);
  assert.equal(started.length, 0);
  assert.equal(clock.pendingCount, 0);

  samples = ["not_your_hub", "tls_error"];
  assert.equal(await pick("network-a"), primary);
  assert.deepEqual(started.map(probe => probe.address), [1, 0]);
});

test("alt-only pairing without a hub id saves addresses and pins for startup and live failover", async t => {
  const dir = await mkdtemp(join(tmpdir(), "persona-alt-route-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = new JSONStore(join(dir, "desktop-state.json"));

  const primary = "https://hub.example/persona/";
  const lan = "http://home.example:18660/";
  const tls = "https://home.example:18662/";
  const fp = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
  const parsed = parseConnectInput(
    `persona://pair?url=${primary}&alt=${lan}&alt=${tls}&tls=18662&fp=${fp}&token=jp_example`,
  );
  assert.equal(parsed.kind, "hub");
  assert.equal(parsed.hubId, undefined);
  assert.equal(parsed.via, undefined);
  const candidates = pairingCandidates(parsed);
  const reachable = new Set([lan]);
  const inspect: CandidateInspector = async c => reachable.has(c.hub.url.href)
    ? classifyHealthResponse(200, '{"ok":true}', c.hubId, c.allowCenter)
    : { outcome: "unreachable" };

  const paired = await probePairing(candidates, { inspect });
  assert.equal(paired.winner?.hub.url.href, lan);
  assert.deepEqual(candidates[2]?.pin, { origin: new URL(tls).origin, fp });
  const savedRoute = buildSavedHubRoute({ primary: parsed.hub, alt: parsed.alt ?? [] });
  await store.update({ hub: primary, hubRoute: savedRoute, pins: parsed.altPins });

  const saved = await store.read<{ hub: string; hubRoute: unknown; pins: Record<string, string> }>();
  assert.ok(saved);
  const restored = parseSavedHubRoute(saved.hubRoute, { expectedPrimary: parseHubAddress(saved.hub) });
  assert.deepEqual(restored, { primary, alt: [lan, tls] });
  assert.ok(restored);
  const restoredCandidates = routeCandidates(restored, saved.pins);
  assert.deepEqual(restoredCandidates[2]?.pin, candidates[2]?.pin);
  const startup = await pickRoute(restoredCandidates, { inspect });
  assert.equal(startup?.hub.url.href, lan);
  assert.ok(startup);

  const controller = new HubRouteController({ route: restored, active: startup.hub, pins: saved.pins, inspect, onReroute: async () => true });
  t.after(() => controller.stop());
  reachable.add(tls);
  reachable.delete(lan);
  await controller.handleActiveFailure();
  assert.equal(controller.active.url.href, tls);
});

test("an alt address does not enable via members without a hub id", () => {
  const parsed = parseConnectInput(
    "persona://pair?url=https://hub.example&alt=http://home.example:18660&via=https://member.example&token=jp_example",
  );
  assert.equal(parsed.kind, "hub");
  assert.deepEqual(pairingCandidates(parsed).map(c => c.hub.url.href), ["https://hub.example/", "http://home.example:18660/"]);
});

test("inspectCandidate probes real local HTTP member and pinned HTTPS center without sending tokens", async t => {
  const seenRequests: Array<{ path: string; auth: string | undefined }> = [];
  const memberServer = createHTTPServer((req, res) => {
    seenRequests.push({ path: req.url ?? "", auth: req.headers.authorization });
    if (req.url === "/persona/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-member", hub_name: "Cloud Member", center: { hub_id: "hub-center" } }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  const wrongServer = createHTTPServer((req, res) => {
    if (req.url === "/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-other" }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  const redirectServer = createHTTPServer((_req, res) => {
    res.writeHead(302, { location: "https://example.com/api/v1/health" });
    res.end();
  });
  const hugeServer = createHTTPServer((_req, res) => {
    res.writeHead(200, { "content-type": "application/json" });
    res.end(`{"ok":true,"hub_id":"hub-center","pad":"${"x".repeat(70_000)}"}`);
  });

  const centerCert = makeSelfSignedCert();
  const wrongCert = makeSelfSignedCert();
  const pinnedCenterServer = createHTTPSServer({ key: centerCert.key, cert: centerCert.cert }, (req, res) => {
    if (req.url === "/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-center", hub_name: "Home Center" }));
      return;
    }
    res.writeHead(404);
    res.end();
  });

  await Promise.all([
    new Promise<void>(resolve => memberServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => wrongServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => redirectServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => hugeServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => pinnedCenterServer.listen(0, "127.0.0.1", resolve)),
  ]);
  t.after(() => {
    memberServer.close();
    wrongServer.close();
    redirectServer.close();
    hugeServer.close();
    pinnedCenterServer.close();
  });

  const memberPort = (memberServer.address() as AddressInfo).port;
  const wrongPort = (wrongServer.address() as AddressInfo).port;
  const redirectPort = (redirectServer.address() as AddressInfo).port;
  const hugePort = (hugeServer.address() as AddressInfo).port;
  const centerPort = (pinnedCenterServer.address() as AddressInfo).port;

  // Member-only pairing over loopback HTTP when center is closed/unreachable.
  const pairLink = parseConnectInput(
    `persona://pair?url=http%3A%2F%2F127.0.0.1%3A1&token=jp_secret_tok&hub=hub-center&via=http%3A%2F%2F127.0.0.1%3A${wrongPort}&via=http%3A%2F%2F127.0.0.1%3A${memberPort}%2Fpersona`,
    { allowLoopbackHTTP: true },
  );
  assert.equal(usesViaPairing(pairLink), true);
  if (!usesViaPairing(pairLink)) throw new Error("expected via pairing");
  const probed = await probePairing(pairingCandidates(pairLink));
  assert.equal(probed.winner?.hub.url.href, `http://127.0.0.1:${memberPort}/persona/`);
  assert.equal(probed.identity?.hubId, "hub-member");
  assert.equal(probed.identity?.centerHubId, "hub-center");
  assert.deepEqual(seenRequests, [{ path: "/persona/api/v1/health", auth: undefined }]);
  assert.equal(withInitialToken(probed.winner!.hub, pairLink.initialURL), `http://127.0.0.1:${memberPort}/persona/#token=jp_secret_tok`);

  // Redirect on health is not followed, and oversized health responses (> 64 KB) are rejected.
  const redirResult = await inspectCandidate({
    hub: parseHubAddress(`http://127.0.0.1:${redirectPort}/`),
    center: false,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(redirResult.outcome, "unreachable");

  const hugeResult = await inspectCandidate({
    hub: parseHubAddress(`http://127.0.0.1:${hugePort}/`),
    center: true,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(hugeResult.outcome, "unreachable");

  // Direct TLS center with matching SPKI pin passes; mismatched pin fails closed; unpinned self-signed member fails closed.
  const pinnedCandidate: RouteCandidate = {
    hub: parseHubAddress(`https://127.0.0.1:${centerPort}/`),
    center: true,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
    pin: { origin: `https://127.0.0.1:${centerPort}`, fp: centerCert.pin },
  };
  const pinMatch = await inspectCandidate(pinnedCandidate);
  assert.equal(pinMatch.outcome, "answers");
  assert.equal(pinMatch.identity?.hubId, "hub-center");

  const pinMismatch = await inspectCandidate({
    ...pinnedCandidate,
    pin: { origin: `https://127.0.0.1:${centerPort}`, fp: wrongCert.pin },
  });
  assert.equal(pinMismatch.outcome, "tls_error");

  const unpinnedSelfSigned = await inspectCandidate({
    hub: parseHubAddress(`https://127.0.0.1:${centerPort}/`),
    center: false,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(unpinnedSelfSigned.outcome, "tls_error");
});

test("SavedHubRoute persists through JSONStore and pickRoute routes cold starts through member or center", async t => {
  const dir = await mkdtemp(join(tmpdir(), "persona-route-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = new JSONStore(join(dir, "desktop-state.json"));

  const center = parseHubAddress("https://center.internal:18662/");
  const member = parseHubAddress("https://member.example.com/");
  const savedRoute = buildSavedHubRoute({ primary: center, hubId: "hub-center", via: [member] });
  assert.ok(savedRoute);
  await store.update({ hub: center.url.href, hubRoute: savedRoute });

  const raw = await store.read<{ hub?: string; hubRoute?: unknown }>();
  const restored = parseSavedHubRoute(raw?.hubRoute, { expectedPrimary: center });
  assert.deepEqual(restored, {
    primary: "https://center.internal:18662/",
    hubId: "hub-center",
    via: ["https://member.example.com/"],
  });

  // Stale route does not attach to an overridden or manually changed hub.
  assert.equal(parseSavedHubRoute(raw?.hubRoute, { expectedPrimary: parseHubAddress("https://other.example.com/") }), undefined);

  // A pairing with no alternate address saves no hubRoute.
  assert.equal(buildSavedHubRoute({ primary: center, hubId: "hub-center" }), undefined);

  const candidates = routeCandidates(restored!);
  assert.equal(candidates.length, 2);
  assert.equal(candidates[0]!.allowCenter, false);
  assert.equal(candidates[1]!.allowCenter, true);

  // Cold start when center is unreachable -> falls back to member.
  const viaMember = await pickRoute(candidates, {
    inspect: async c => (c.hub.url.href === member.url.href ? { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } } : { outcome: "unreachable" }),
  });
  assert.equal(viaMember?.hub.url.href, member.url.href);

  // A fast first endpoint needs no overlapping probes.
  const viaCenter = await pickRoute(candidates, {
    inspect: async () => ({ outcome: "answers", identity: { hubId: "hub-center" } }),
  });
  assert.equal(viaCenter?.hub.url.href, center.url.href);

  // Cold start when nothing responds -> falls back to primary.
  const noneUp = await pickRoute(candidates, {
    inspect: async () => ({ outcome: "unreachable" }),
  });
  assert.equal(noneUp?.hub.url.href, center.url.href);

  // Single candidate skips probing completely.
  let probeCalls = 0;
  const single = await pickRoute([candidates[0]!], {
    inspect: async () => { probeCalls++; return { outcome: "unreachable" }; },
  });
  assert.equal(single?.hub.url.href, center.url.href);
  assert.equal(probeCalls, 0);
});

test("the five-minute controller checks all routes from the primary and requires two threshold wins", async () => {
  const clock = new FakeClock();
  const { controller, reroutes, started } = rttController(clock, () => [200, 150, "unreachable"]);

  controller.start();
  assert.equal(CENTER_RECHECK_MS, 5 * 60 * 1_000);
  await clock.advance(CENTER_RECHECK_MS - 1);
  assert.equal(started.length, 0);
  await clock.advance(201);
  assert.deepEqual(started.map(probe => probe.address), [0, 1, 2]);
  assert.equal(controller.active, primary.hub);
  assert.deepEqual(reroutes, []);

  await clock.advance(CENTER_RECHECK_MS + 200);
  assert.deepEqual(reroutes, [secondary.hub.url.href]);
  assert.equal(controller.active.url.href, secondary.hub.url.href);
  assert.equal(clock.pendingCount, 1);
  controller.stop();
  assert.equal(clock.pendingCount, 0);
});

test("a large gain in only milliseconds or only percentage never qualifies", async t => {
  for (const [active, challenger] of [[400, 340], [120, 80]] as const) {
    await t.test(`${active} ms against ${challenger} ms`, async () => {
      const { controller, reroutes, recheck } = rttController(new FakeClock(), () => [active, challenger, "unreachable"]);
      await recheck();
      await recheck();
      assert.deepEqual(reroutes, []);
      controller.stop();
    });
  }
});

test("a fast instant sample must also beat the moving average twice", async () => {
  const clock = new FakeClock();
  let challenger = 400;
  const { controller, reroutes, recheck } = rttController(clock, () => [200, challenger, "unreachable"]);

  await recheck();
  challenger = 80;
  // EWMA progresses 400 -> 240 -> 160 -> 120 -> 100. Only the final two qualify.
  await recheck();
  await recheck();
  await recheck();
  assert.deepEqual(reroutes, []);
  await recheck();
  assert.deepEqual(reroutes, [secondary.hub.url.href]);
  controller.stop();
});

test("a qualifying average cannot make up for a slow instant sample", async () => {
  const clock = new FakeClock();
  let challenger = 20;
  const { controller, reroutes, recheck } = rttController(clock, () => [200, challenger, "unreachable"]);

  await recheck();
  challenger = 160;
  await recheck();
  challenger = 20;
  await recheck();
  assert.deepEqual(reroutes, []);
  await recheck();
  assert.deepEqual(reroutes, [secondary.hub.url.href]);
  controller.stop();
});

test("a failed active route needs the same verified replacement in two consecutive failure checks", async () => {
  const clock = new FakeClock();
  let samples: readonly (number | ProbeOutcome)[] = ["unreachable", 25, "not_your_hub"];
  const { controller, reroutes, recheck } = rttController(clock, () => samples);

  await recheck(); // Secondary verified while primary was down.
  samples = ["unreachable", "tls_error", 25];
  await recheck(); // Only third verified.
  samples = [200, "tls_error", 25];
  await recheck(); // A speed win cannot continue a failure streak.
  samples = ["unreachable", "tls_error", 25];
  await recheck();
  assert.deepEqual(reroutes, []);
  await recheck();
  assert.deepEqual(reroutes, [third.hub.url.href]);
  controller.stop();
});

test("blocked rechecks reset the streak and do not probe or interrupt the active route", async () => {
  const clock = new FakeClock();
  let canRecheck = true;
  const { controller, reroutes, recheck, started } = rttController(
    clock,
    () => ["unreachable", 20, "unreachable"],
    { canRecheck: () => canRecheck },
  );
  await recheck();
  canRecheck = false;
  const totalProbes = started.length;
  await recheck();
  assert.equal(started.length, totalProbes);
  canRecheck = true;
  await recheck();
  assert.deepEqual(reroutes, []);
  await recheck();
  assert.deepEqual(reroutes, [secondary.hub.url.href]);
  controller.stop();
});

test("network changes reset the comparison streak and discard an old result even if its probe ignores abort", async () => {
  const clock = new FakeClock();
  let network = "network-a";
  let pause = false;
  let finishOldProbe!: () => void;
  const oldProbe = new Promise<{ outcome: "answers" }>(resolve => {
    finishOldProbe = () => resolve({ outcome: "answers" });
  });
  const samples = timedProbes(clock, () => [200, 20, "unreachable"]);
  const { controller, reroutes, recheck } = rttController(clock, () => [], {
    network: () => network,
    inspect: (candidate, signal) => {
      if (pause && network === "network-a" && candidate.address === 1) return oldProbe;
      return samples.inspect(candidate, signal);
    },
  });

  await recheck();
  pause = true;
  const obsolete = controller.recheckPreferred();
  await clock.advance(200);
  network = "network-b";
  const interrupted = controller.refreshNetwork();
  finishOldProbe();
  assert.equal(await obsolete, undefined);
  await clock.advance(200);
  await interrupted;

  const refresh = controller.refreshNetwork();
  await clock.advance(200);
  await refresh;
  assert.deepEqual(reroutes, []);

  const totalProbes = samples.started.length;
  await controller.refreshNetwork();
  assert.equal(samples.started.length, totalProbes);
  await recheck();
  assert.deepEqual(reroutes, [secondary.hub.url.href]);
  controller.stop();
});

test("a connection failure during a periodic probe triggers prompt failover and keeps the cooldown", async () => {
  const clock = new FakeClock();
  let samples: readonly (number | ProbeOutcome)[] = [180, 25, "unreachable"];
  const { controller, reroutes, started } = rttController(clock, () => samples);

  const periodic = controller.recheckPreferred();
  await clock.advance(5);
  assert.deepEqual(started.map(probe => probe.address), [0, 1, 2]);

  samples = ["unreachable", 25, "unreachable"];
  const failure = controller.handleActiveFailure();
  await clock.advance(200);
  assert.equal(await periodic, undefined);
  await failure;
  assert.deepEqual(reroutes, [secondary.hub.url.href]);

  samples = [20, "unreachable", "unreachable"];
  const beforeCooldown = started.length;
  assert.equal(await controller.handleActiveFailure(), undefined);
  assert.equal(started.length, beforeCooldown);

  await clock.advance(FAILOVER_COOLDOWN_MS);
  const nextFailure = controller.handleActiveFailure();
  await clock.advance(20);
  await nextFailure;
  assert.deepEqual(reroutes, [secondary.hub.url.href, primary.hub.url.href]);
  controller.stop();
});

test("a confirmed handoff stays active even if its network changes before the callback returns", async () => {
  const clock = new FakeClock();
  const preferences = new HubRoutePreferences();
  const { inspect } = timedProbes(clock, () => [200, 20, "unreachable"]);
  let network = "network-a";
  preferences.record("network-b", [{ candidate: third, outcome: "answers", rttMs: 15 }]);
  preferences.prefer("network-b", third);
  const controller = new HubRouteController({
    route: directRoute,
    active: primary.hub,
    inspect,
    preferences,
    network: () => network,
    onReroute: async () => {
      network = "network-b";
      return true;
    },
    ...clock.options,
  });

  const first = controller.recheckPreferred();
  await clock.advance(200);
  assert.equal(await first, undefined);
  const second = controller.recheckPreferred();
  await clock.advance(200);
  assert.equal((await second)?.hub.url.href, secondary.hub.url.href);
  assert.equal(controller.active.url.href, secondary.hub.url.href);
  assert.equal(preferences.order("network-b", [primary, secondary, third])[0], third);
  assert.equal(preferences.smoothedRtt("network-b", secondary), Infinity);
  controller.stop();
});

test("HubRouteController keeps a healthy active member instead of flip-flopping and fails over when it drops", async () => {
  const clock = new FakeClock();
  const center = parseHubAddress("https://center.internal:18662/");
  const member1 = parseHubAddress("https://member1.example.com/");
  const member2 = parseHubAddress("https://member2.example.com/");
  const route = buildSavedHubRoute({ primary: center, hubId: "hub-center", via: [member1, member2] })!;

  let member1Online = true;
  const reroutes: string[] = [];
  const controller = new HubRouteController({
    route,
    active: member1,
    inspect: async c => {
      if (c.hub.url.href === member2.url.href) {
        return { outcome: "answers", identity: { hubId: "hub-member-2", centerHubId: "hub-center" } };
      }
      if (c.hub.url.href === member1.url.href) {
        await new Promise(resolve => setTimeout(resolve, 10));
        return member1Online
          ? { outcome: "answers", identity: { hubId: "hub-member-1", centerHubId: "hub-center" } }
          : { outcome: "unreachable" };
      }
      return { outcome: "unreachable" };
    },
    onReroute: async target => {
      reroutes.push(target.hub.url.href);
      return true;
    },
    ...clock.options,
  });

  // Even when member2 answers slightly faster, healthy active member1 stays put.
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, []);
  assert.equal(controller.active.url.href, member1.url.href);

  // A second outage event during cooldown cannot launch a new failover.
  member1Online = false;
  await clock.advance(FAILOVER_COOLDOWN_MS - 1);
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, []);

  await clock.advance(1);
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, [member2.url.href]);
  assert.equal(controller.active.url.href, member2.url.href);
  controller.stop();
});

test("isConnectivityFailureError distinguishes network outages from aborts", () => {
  assert.equal(isConnectivityFailureError("ERR_CONNECTION_REFUSED"), true);
  assert.equal(isConnectivityFailureError("ERR_CONNECTION_TIMED_OUT"), true);
  assert.equal(isConnectivityFailureError("ERR_NAME_NOT_RESOLVED"), true);
  assert.equal(isConnectivityFailureError("ERR_ADDRESS_UNREACHABLE"), true);
  assert.equal(isConnectivityFailureError("ERR_NETWORK_CHANGED"), true);
  assert.equal(isConnectivityFailureError("ERR_ABORTED"), false);
  assert.equal(isConnectivityFailureError("ERR_CERT_AUTHORITY_INVALID"), false);
});

test("main.ts probes every multi-address pairing before loading and wires saved route recovery", async () => {
  const main = await source("main.ts");
  assert.match(main, /const candidates = pairingCandidates\([^;]+\);\s+if \(candidates.length > 1\) \{/, "connect must probe when any alternate address is eligible");
  assert.match(main, /probePairing\(candidates,/);
  assert.match(main, /hubRoute/, "main.ts must persist and restore saved route candidates");
  assert.match(main, /HubRouteController/, "main.ts must drive member fallback and center recovery");
  assert.match(main, /!live\.busy\(\)/, "center recovery must not interrupt a live call or meeting recording");
});
