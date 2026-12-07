import test from 'node:test';
import assert from 'node:assert/strict';
import { raceHubRoutes, measureHubRoutes } from '../entry/src/main/ets/core/HubRouteSelection.ts';
import { buildMeshRouteCandidates } from '../entry/src/main/ets/core/MeshPairing.ts';

const routes = buildMeshRouteCandidates(
  'https://primary.example.com',
  ['https://alternate.example.com', 'https://backup.example.com'],
  ['https://member.example.com'],
  'test-pin'
);
const [primary, alternate, backup, member] = routes;
const admit = () => true;

class VirtualClock {
  time = 0;
  sequence = 0;
  timers = new Map();

  now() { return this.time; }

  setTimer(callback, delayMs) {
    const id = ++this.sequence;
    this.timers.set(id, { callback, at: this.time + delayMs });
    return id;
  }

  clearTimer(id) { this.timers.delete(id); }

  async advanceTo(target) {
    // Flush the async probe and measurement continuations before running the next timer.
    const flush = () => new Promise(resolve => setImmediate(resolve));
    await flush();
    while (true) {
      const next = [...this.timers].sort((a, b) => a[1].at - b[1].at)[0];
      if (!next || next[1].at > target) break;
      const [id, { at, callback }] = next;
      this.time = at;
      this.timers.delete(id);
      callback();
      await flush();
    }
    this.time = target;
  }
}

function scriptedProbes(clock, plans) {
  const starts = [];
  const cancellations = [];
  function probe(candidate, registerCancel) {
    starts.push([candidate, clock.now()]);
    const plan = plans.get(candidate);
    assert.ok(plan, 'unexpected probe');
    return new Promise((resolve, reject) => {
      const timer = clock.setTimer(() => {
        if (plan.error) reject(plan.error);
        else resolve(candidate.url);
      }, plan.delay);
      registerCancel(() => {
        clock.clearTimer(timer);
        cancellations.push(candidate);
        reject(new Error('probe_cancelled'));
      });
    });
  }
  return { starts, cancellations, probe };
}

test('a fast first route finishes before the stagger without probing alternatives', async () => {
  const clock = new VirtualClock();
  const { starts, probe } = scriptedProbes(clock, new Map([[primary, { delay: 25 }]]));
  const result = raceHubRoutes(routes, probe, admit, clock);
  await clock.advanceTo(25);
  assert.equal((await result).winner, primary);
  assert.deepEqual(starts, [[primary, 0]]);
  assert.equal(clock.timers.size, 0);
});

test('a race with one candidate installs no stagger timer', async () => {
  const clock = new VirtualClock();
  const result = raceHubRoutes([primary], async () => primary.url, admit, clock);
  assert.equal(clock.timers.size, 0);
  assert.equal((await result).winner, primary);
});

test('a later overlapping response with lower measured RTT wins across ingress kinds', async () => {
  const clock = new VirtualClock();
  const { starts, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 240 }],
    [member, { delay: 70 }]
  ]));
  const result = raceHubRoutes([primary, member, alternate], probe, admit, clock);
  await clock.advanceTo(199);
  assert.deepEqual(starts, [[primary, 0]]);
  await clock.advanceTo(270);
  const selection = await result;
  assert.deepEqual(starts, [[primary, 0], [member, 200]]);
  assert.equal(selection.winner, member);
  assert.equal(selection.value, member.url);
  assert.deepEqual(selection.attempts.map(sample => sample.rttMs), [240, 70]);
  assert.equal(clock.timers.size, 0);
});

test('an immediate failure advances the next probe and stays available to error selection', async () => {
  const clock = new VirtualClock();
  const mismatch = new Error('hub_identity_mismatch');
  const unavailable = new Error('hub_unavailable');
  const { starts, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 20, error: mismatch }],
    [alternate, { delay: 90, error: unavailable }]
  ]));
  const result = raceHubRoutes([primary, alternate], probe, admit, clock);
  await clock.advanceTo(110);
  const selection = await result;
  assert.deepEqual(starts, [[primary, 0], [alternate, 20]]);
  assert.equal(selection.winner, undefined);
  assert.deepEqual(selection.attempts.map(sample => sample.error), [mismatch, unavailable]);
});

test('the latest failed start advances without waiting for older slow responses', async () => {
  const clock = new VirtualClock();
  const { starts, cancellations, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 1000 }],
    [alternate, { delay: 15, error: new Error('tls_pin_mismatch') }],
    [backup, { delay: 25 }]
  ]));
  const result = raceHubRoutes(routes, probe, admit, clock);
  await clock.advanceTo(240);
  const selection = await result;
  assert.deepEqual(starts, [[primary, 0], [alternate, 200], [backup, 215]]);
  assert.deepEqual(cancellations, [primary]);
  assert.equal(selection.winner, backup);
  assert.equal(clock.timers.size, 0);
});

test('overlapping comparison is cut off 200 ms after the first verified response', async () => {
  const clock = new VirtualClock();
  const { starts, cancellations, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 450 }],
    [alternate, { delay: 420 }],
    [backup, { delay: 255 }]
  ]));
  const result = raceHubRoutes(routes, probe, admit, clock);
  await clock.advanceTo(649);
  assert.deepEqual(cancellations, []);
  await clock.advanceTo(650);
  const selection = await result;
  assert.deepEqual(starts, [[primary, 0], [alternate, 200], [backup, 400]]);
  assert.deepEqual(cancellations, [backup]);
  assert.equal(selection.winner, alternate);
  assert.deepEqual(selection.attempts.map(sample => sample.rttMs), [450, 420]);
  assert.equal(clock.timers.size, 0);
});

test('comparison ends early once no pending probe can beat the winning RTT', async () => {
  const clock = new VirtualClock();
  const { starts, cancellations, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 215 }],
    [alternate, { delay: 250 }]
  ]));
  const result = raceHubRoutes(routes, probe, admit, clock);
  await clock.advanceTo(414);
  assert.deepEqual(cancellations, []);
  await clock.advanceTo(415);
  assert.equal((await result).winner, primary);
  assert.deepEqual(starts, [[primary, 0], [alternate, 200]]);
  assert.deepEqual(cancellations, [alternate]);
});

test('periodic recheck measures every route concurrently and reports verified results and failures', async () => {
  const clock = new VirtualClock();
  const mismatch = new Error('hub_identity_mismatch');
  const { starts, probe } = scriptedProbes(clock, new Map([
    [primary, { delay: 70 }],
    [alternate, { delay: 20, error: mismatch }],
    [member, { delay: 30 }]
  ]));
  const result = measureHubRoutes([primary, alternate, member], probe, admit, clock);
  assert.deepEqual(starts, [[primary, 0], [alternate, 0], [member, 0]]);
  await clock.advanceTo(70);
  const measurements = await result;
  assert.deepEqual(measurements.map(sample => [sample.candidate, sample.ok, sample.rttMs]), [
    [primary, true, 70],
    [alternate, false, 20],
    [member, true, 30]
  ]);
  assert.equal(measurements[1].error, mismatch);
  assert.equal(clock.timers.size, 0);
});

test('both dial and recheck cancel pending work when their owner becomes stale', async () => {
  for (const select of [raceHubRoutes, measureHubRoutes]) {
    const clock = new VirtualClock();
    const { starts, cancellations, probe } = scriptedProbes(clock, new Map([
      [primary, { delay: 100 }],
      [alternate, { delay: 1000 }]
    ]));
    let current = true;
    const denied = assert.rejects(select([primary, alternate], probe, () => current, clock), /request_updated/);
    current = false;
    await clock.advanceTo(100);
    await denied;
    assert.deepEqual(starts, select === raceHubRoutes ? [[primary, 0]] : [[primary, 0], [alternate, 0]]);
    assert.deepEqual(cancellations, select === raceHubRoutes ? [] : [alternate]);
    assert.equal(clock.timers.size, 0);
  }
});

test('a stale owner starts no network calls', async () => {
  const clock = new VirtualClock();
  const { starts, probe } = scriptedProbes(clock, new Map());
  await assert.rejects(raceHubRoutes(routes, probe, () => false, clock), /request_updated/);
  await assert.rejects(measureHubRoutes(routes, probe, () => false, clock), /request_updated/);
  assert.deepEqual(starts, []);
  assert.equal(clock.timers.size, 0);
});
