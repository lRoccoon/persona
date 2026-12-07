import assert from 'node:assert/strict';
import test from 'node:test';
import { HubRoutePreferences } from '../entry/src/main/ets/core/HubRoutePreferences.ts';

const primary = 'https://primary.invalid/';
const alternate = 'https://alternate.invalid/';
const member = 'https://member.invalid/';
const candidates = [
  { url: primary, isVia: false, addressIndex: 0, pin: '' },
  { url: alternate, isVia: false, addressIndex: 1, pin: '' },
  { url: member, isVia: true, addressIndex: 0, pin: '' },
];
const routes = (preferences, transport, eligible = candidates) =>
  preferences.order(transport, eligible).map((candidate) => candidate.url);
const samples = (...entries) => new Map(entries);

test('only the eligible, proven route gets the head start for its own transport', () => {
  const preferences = new HubRoutePreferences();
  preferences.observe('wifi', samples([primary, 140], [alternate, 90], ['https://MEMBER.invalid:443', 110]));
  preferences.prefer('wifi', member);
  preferences.observe('cellular', samples([primary, 45], [alternate, 80], [member, 60]));
  preferences.prefer('cellular', primary);
  preferences.observe('ethernet', samples([alternate, 10]));
  preferences.prefer('ethernet', alternate);

  assert.deepEqual(routes(preferences, 'wifi'), [member, alternate, primary]);
  assert.deepEqual(routes(preferences, 'wifi', candidates.slice(0, 2)), [alternate, primary]);
  assert.deepEqual(routes(preferences, 'cellular'), [primary, member, alternate]);
  assert.deepEqual(routes(preferences, 'ethernet'), [alternate, primary, member]);
  assert.deepEqual(routes(preferences, 'other'), [primary, alternate, member]);
  preferences.prefer('other', member);
  assert.deepEqual(routes(preferences, 'other'), [primary, alternate, member]);
});

test('uses EWMA for observed routes and retains input order for equal and unknown RTTs', () => {
  const preferences = new HubRoutePreferences();
  preferences.observe('wifi', samples([primary, 20], [alternate, 160]));
  preferences.observe('wifi', samples([primary, 100], [alternate, 30]));
  assert.deepEqual(routes(preferences, 'wifi', [candidates[1], candidates[0], candidates[2]]),
    [primary, alternate, member]);

  preferences.observe('wifi', samples([member, 60]));
  const reordered = [candidates[2], candidates[1], candidates[0]];
  assert.deepEqual(routes(preferences, 'wifi', reordered), [member, primary, alternate]);
  assert.deepEqual(reordered.map((candidate) => candidate.url), [member, alternate, primary]);
  assert.deepEqual(routes(preferences, 'wifi', [candidates[1]]), [alternate]);
});

test('expires proven routes and older samples independently for each transport', () => {
  let now = 0;
  const preferences = new HubRoutePreferences(() => now);
  preferences.observe('wifi', samples([alternate, 10]));
  preferences.prefer('wifi', alternate);
  now = 1000;
  preferences.observe('cellular', samples([member, 9]));
  preferences.prefer('cellular', member);
  now = 30 * 60 * 1000 - 1;
  assert.deepEqual(routes(preferences, 'wifi'), [alternate, primary, member]);
  now++;
  assert.deepEqual(routes(preferences, 'wifi'), [primary, alternate, member]);
  assert.deepEqual(routes(preferences, 'cellular'), [member, primary, alternate]);
});

test('bounds each history and retains recently updated measurements', () => {
  const preferences = new HubRoutePreferences();
  preferences.observe('wifi', samples([member, 1], [alternate, 10]));
  preferences.prefer('wifi', member);
  preferences.observe('wifi', samples([alternate, 12]));
  for (let index = 0; index < 31; index++) {
    preferences.observe('wifi', samples([`https://entry-${index}.invalid/`, 40]));
  }
  assert.deepEqual(routes(preferences, 'wifi'), [alternate, primary, member]);
});

test('a failed handoff clears preference and blocks recheck until its bearer cooldown expires', () => {
  let now = 0;
  const preferences = new HubRoutePreferences(() => now);
  const round = samples([primary, 200], [alternate, 100], [member, 160]);
  preferences.observe('wifi', round);
  preferences.prefer('wifi', member);
  assert.deepEqual(routes(preferences, 'wifi'), [member, alternate, primary]);
  preferences.defer('wifi', member);
  assert.deepEqual(routes(preferences, 'wifi'), [alternate, member, primary]);

  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  preferences.defer('wifi', alternate);
  assert.equal(preferences.isDeferred('wifi', alternate), true);
  assert.equal(preferences.isDeferred('cellular', alternate), false);
  now = 15 * 60 * 1000 - 1;
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  now++;
  assert.equal(preferences.isDeferred('wifi', alternate), false);
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  assert.equal(preferences.recheck('wifi', primary, round), alternate);
});

test('a verified handoff clears its cooldown and only the most recent cooldowns are retained', () => {
  const preferences = new HubRoutePreferences();
  preferences.observe('wifi', samples([alternate, 100]));
  preferences.defer('wifi', alternate);
  preferences.prefer('wifi', alternate);
  assert.equal(preferences.isDeferred('wifi', alternate), false);
  assert.deepEqual(routes(preferences, 'wifi'), [alternate, primary, member]);

  preferences.defer('wifi', alternate);
  for (let index = 0; index < 32; index++) {
    preferences.defer('wifi', `https://entry-${index}.invalid/`);
  }
  assert.equal(preferences.isDeferred('wifi', alternate), false);
  assert.equal(preferences.isDeferred('wifi', 'https://entry-0.invalid/'), true);
});

test('switches at the inclusive 50 ms and 25 percent boundary after two rounds', () => {
  const preferences = new HubRoutePreferences();
  const round = samples([primary, 200], [member, 150]);
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  assert.equal(preferences.recheck('wifi', primary, round), member);
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
});

test('requires both the absolute and relative instantaneous thresholds', () => {
  const preferences = new HubRoutePreferences();
  for (const round of [samples([primary, 180], [alternate, 131]), samples([primary, 280], [alternate, 220])]) {
    assert.equal(preferences.recheck('wifi', primary, round), undefined);
    assert.equal(preferences.recheck('wifi', primary, round), undefined);
  }
});

test('requires smoothed improvement for both rounds even when every latest sample is fast', () => {
  const preferences = new HubRoutePreferences();
  preferences.observe('wifi', samples([primary, 120], [alternate, 160]));
  const round = samples([primary, 200], [alternate, 100]);
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  assert.equal(preferences.recheck('wifi', primary, round), undefined);
  assert.equal(preferences.recheck('wifi', primary, round), alternate);
});

test('the fastest qualifying challenger must verify in both rounds', () => {
  const preferences = new HubRoutePreferences();
  const first = samples([primary, 240], [alternate, 100]);
  const memberFaster = samples([primary, 240], [alternate, 120], [member, 70]);
  const noChallenger = samples([primary, 240], [member, Number.NaN], [alternate, -1]);
  assert.equal(preferences.recheck('wifi', primary, first), undefined);
  assert.equal(preferences.recheck('wifi', primary, memberFaster), undefined);
  assert.equal(preferences.recheck('wifi', primary, noChallenger), undefined);
  assert.equal(preferences.recheck('wifi', primary, memberFaster), undefined);
  assert.equal(preferences.recheck('wifi', primary, memberFaster), member);
});

test('a latency win and an active failure cannot be combined into a switch', () => {
  const preferences = new HubRoutePreferences();
  const faster = samples([primary, 250], [alternate, 90]);
  const activeFailed = samples([alternate, 90]);
  assert.equal(preferences.recheck('wifi', primary, faster), undefined);
  assert.equal(preferences.recheck('wifi', primary, activeFailed), undefined);
  assert.equal(preferences.recheck('wifi', primary, faster), undefined);
  assert.equal(preferences.recheck('wifi', primary, activeFailed), undefined);
  assert.equal(preferences.recheck('wifi', primary, activeFailed), alternate);
});

test('transport changes, active route changes and a lifecycle reset each start a new streak', () => {
  const preferences = new HubRoutePreferences();
  const activeFailed = samples([alternate, 90]);
  assert.equal(preferences.recheck('wifi', primary, activeFailed), undefined);
  assert.equal(preferences.recheck('cellular', primary, activeFailed), undefined);
  assert.equal(preferences.recheck('cellular', member, activeFailed), undefined);
  preferences.resetRecheck();
  assert.equal(preferences.recheck('cellular', member, activeFailed), undefined);
  assert.equal(preferences.recheck('cellular', member, activeFailed), alternate);
});
