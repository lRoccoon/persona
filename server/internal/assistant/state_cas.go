package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"
)

const maxSettingCASAttempts = 16

var errRelayCASConflict = errors.New("conversation relay update kept conflicting")

func marshalCanonicalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func settingJSONEqual(a, b any) bool {
	return bytes.Equal(marshalCanonicalJSON(a), marshalCanonicalJSON(b))
}

func cloneViaJSON[T any](v T) T {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return v
	}
	return out
}

func cloneRelayState(in relayState) relayState {
	out := cloneViaJSON(in)
	normalizeRelayStateMaps(&out)
	return out
}

func normalizeRelayStateMaps(rs *relayState) {
	if rs.Queue == nil {
		rs.Queue = map[string][]relayMsg{}
	}
	if rs.Hops == nil {
		rs.Hops = map[string]relayHop{}
	}
	if rs.Spawned == nil {
		rs.Spawned = map[string]spawnedConv{}
	}
	if rs.LegacyBackground == nil {
		rs.LegacyBackground = map[string]bool{}
	}
	if rs.SupervisePending == nil {
		rs.SupervisePending = map[string]superviseSignal{}
	}
}

func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := maps.Clone(fresh)
	if out == nil {
		out = map[string]V{}
	}
	for k := range base {
		if _, ok := target[k]; !ok {
			delete(out, k)
		}
	}
	for k, tv := range target {
		bv, existed := base[k]
		if !existed || !settingJSONEqual(bv, tv) {
			out[k] = cloneViaJSON(tv)
		}
	}
	return out
}

// mergeRelayQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh.
func mergeRelayQueueSlice(conv string, base, target, fresh []relayMsg) []relayMsg {
	if settingJSONEqual(base, fresh) {
		return cloneViaJSON(target)
	}
	keyOf := func(m relayMsg) string {
		if id := relayMsgID(conv, m); id != "" {
			return id
		}
		return string(marshalCanonicalJSON(m))
	}
	baseIdx := make(map[string]relayMsg, len(base))
	for _, m := range base {
		baseIdx[keyOf(m)] = m
	}
	targetIdx := make(map[string]relayMsg, len(target))
	for _, m := range target {
		targetIdx[keyOf(m)] = m
	}
	out := make([]relayMsg, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fm := range fresh {
		k := keyOf(fm)
		bm, hadBase := baseIdx[k]
		tm, hasTarget := targetIdx[k]
		if hadBase && !hasTarget && sameRelayHeadContent(bm, fm) {
			continue // remove only the content generation our mutation selected
		}
		seen[k] = true
		if hadBase && hasTarget && !settingJSONEqual(bm, tm) {
			out = append(out, tm)
		} else {
			out = append(out, fm)
		}
	}
	for _, tm := range target {
		k := keyOf(tm)
		if _, hadBase := baseIdx[k]; !hadBase && !seen[k] {
			out = append(out, tm)
			seen[k] = true
		}
	}
	return out
}

func mergeRelayQueueMapDelta(base, target, fresh map[string][]relayMsg) map[string][]relayMsg {
	out := make(map[string][]relayMsg, len(fresh))
	for k, v := range fresh {
		out[k] = cloneViaJSON(v)
	}
	for k, bq := range base {
		tq, ok := target[k]
		if !ok {
			if fq, exists := out[k]; exists {
				merged := mergeRelayQueueSlice(k, bq, nil, fq)
				if len(merged) == 0 {
					delete(out, k)
				} else {
					out[k] = merged
				}
			}
			continue
		}
		if !settingJSONEqual(bq, tq) {
			merged := mergeRelayQueueSlice(k, bq, tq, out[k])
			if len(merged) == 0 {
				delete(out, k)
			} else {
				out[k] = merged
			}
		}
	}
	for k, tq := range target {
		if _, existed := base[k]; !existed {
			merged := mergeRelayQueueSlice(k, nil, tq, out[k])
			if len(merged) == 0 {
				delete(out, k)
			} else {
				out[k] = merged
			}
		}
	}
	return out
}

func mergeFanoutDelta(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := make(map[string]map[string]time.Time, len(fresh))
	for k, v := range fresh {
		out[k] = maps.Clone(v)
	}
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range target {
		keys[k] = true
	}
	for k := range keys {
		merged := mergeMapDelta(base[k], target[k], out[k])
		if len(merged) == 0 {
			delete(out, k)
		} else {
			out[k] = merged
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeRelayStateDelta replays only the per-key mutations from (base -> target) onto fresh.
func mergeRelayStateDelta(base, target, fresh relayState) relayState {
	normalizeRelayStateMaps(&fresh)
	out := relayState{
		DeploymentFailures: mergeMapDelta(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:          mergeMapDelta(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:              mergeRelayQueueMapDelta(base.Queue, target.Queue, fresh.Queue),
		Hops:               mergeMapDelta(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:   mergeMapDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:   mergeMapDelta(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:            mergeMapDelta(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:              mergeMapDelta(base.Spoke, target.Spoke, fresh.Spoke),
		Later:              mergeRelayQueueMapDelta(base.Later, target.Later, fresh.Later),
		LaterSends:         mergeMapDelta(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:             mergeMapDelta(base.Handed, target.Handed, fresh.Handed),
		Fanout:             mergeFanoutDelta(base.Fanout, target.Fanout, fresh.Fanout),
		SetupNotified:      mergeMapDelta(base.SetupNotified, target.SetupNotified, fresh.SetupNotified),
	}
	normalizeRelayStateMaps(&out)
	return out
}

// commitRelayLocked persists candidate to assistant.relay using row-revision CAS when the store supports it,
// re-reading and replaying the per-key delta on revision conflict rather than overwriting concurrent updates.
// Caller must hold s.relays.mu and ensure s.relays.loaded is true.
func (s *Service) commitRelayLocked(ctx context.Context, candidate relayState) (relayState, error) {
	b := &s.relays
	st := s.store()
	if st == nil {
		b.st = candidate
		return candidate, nil
	}
	ls := s.relayLaterStore()
	savedLater, savedLaterSends := candidate.Later, candidate.LaterSends
	if ls != nil {
		candidate.Later, candidate.LaterSends = nil, nil
	}
	finish := func(cur relayState) relayState {
		b.persisted = cloneRelayState(cur)
		if ls != nil {
			cur.Later, cur.LaterSends = savedLater, savedLaterSends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(settingRevisionCAS)
	if !ok {
		if err := st.PutSetting(ctx, relayKey, candidate); err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		return finish(candidate), nil
	}
	base := b.persisted
	if ls != nil {
		base.Later, base.LaterSends = nil, nil
	}
	target := cloneRelayState(candidate)
	cur, rev := target, b.rev
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, relayKey, rev, cur)
		if err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		if saved {
			b.rev = newRev
			return finish(cur), nil
		}
		var fresh relayState
		freshRev, _, err := cas.SettingWithRevision(ctx, relayKey, &fresh)
		if err != nil {
			return relayState{}, err
		}
		if ls != nil {
			if len(fresh.Later) > 0 || len(fresh.LaterSends) > 0 {
				if savedLater, savedLaterSends, err = importLegacyRelayLater(ctx, s, ls, fresh.Later, fresh.LaterSends, savedLater, savedLaterSends); err != nil {
					return relayState{}, err
				}
			}
			fresh.Later, fresh.LaterSends = nil, nil
		}
		cur = mergeRelayStateDelta(base, target, fresh)
		if ls != nil {
			cur.Later, cur.LaterSends = nil, nil
		}
		rev = freshRev
	}
	return relayState{}, errRelayCASConflict
}
