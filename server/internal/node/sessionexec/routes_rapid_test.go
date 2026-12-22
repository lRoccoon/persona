package sessionexec

import (
	"errors"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// Property checks for Routes epoch fences:
//   - a session's accepted epoch sequence is monotonic: lower sequences are
//     rejected with stale_route/delivered:none and never move the fence;
//   - equal-sequence re-checks with the same route are idempotent while a
//     closed/empty route or a conflicting route at the same epoch is refused;
//   - sessions are independent fences;
//   - switching the active prefix retires the previous prefix, so its epochs
//     are refused afterwards.

func rapidRouteRef(t *rapid.T, name string) proto.SessionRouteRef {
	if !rapid.Bool().Draw(t, name+"Valid") {
		return proto.SessionRouteRef{}
	}
	kind := rapid.SampledFrom([]proto.SessionRouteKind{
		proto.SessionRouteTerminal, proto.SessionRouteRuntime, proto.SessionRouteAppServer,
	}).Draw(t, name+"Kind")
	id := rapid.SampledFrom([]proto.SessionRouteID{"pane-a", "pane-b", "proc-1"}).Draw(t, name+"ID")
	return proto.SessionRouteRef{Kind: kind, ID: id}
}

func epoch(prefix string, seq uint64) proto.SessionRouteEpoch {
	return proto.SessionRouteEpoch(prefix + ":" + strconv.FormatUint(seq, 10))
}

func assertStaleNone(t *rapid.T, err error, context string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("%s: error %v is not an rpc.Error", context, err)
	}
	if re.Code != proto.CodeStaleRoute {
		t.Fatalf("%s: code=%q want %q (err=%v)", context, re.Code, proto.CodeStaleRoute, err)
	}
	if DeliveredOf(re) != DeliveredNone {
		t.Fatalf("%s: delivered=%q want %q", context, DeliveredOf(re), DeliveredNone)
	}
}

// TestRapidRoutesEpochMonotonicFence drives Advance/check/Admit with random
// epochs against an independent per-session reference that mirrors the exact
// fencing and seeding semantics of Routes.
func TestRapidRoutesEpochMonotonicFence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var routes Routes
		const activePrefix = "p"
		routes.NotePrefix(activePrefix)
		otherPrefix := "q"

		type mark struct {
			prefix string
			seq    uint64
			route  proto.SessionRouteRef
			closed bool
		}
		model := map[string]mark{}
		retired := map[string]bool{}

		// modelCheck mirrors Routes.check for the single active prefix. It
		// returns whether the real call must fail and updates the reference
		// fence exactly as check does on success.
		modelCheck := func(sid, prefix string, seq uint64, route proto.SessionRouteRef) bool {
			if prefix != activePrefix {
				return true // inactive prefix
			}
			if retired[prefix] {
				return true
			}
			cur, exists := model[sid]
			if exists && cur.prefix == prefix {
				if seq < cur.seq {
					return true
				}
				if seq == cur.seq {
					return cur.closed || (cur.route.Valid() && route.Valid() && cur.route != route)
				}
			} else if exists {
				retired[cur.prefix] = true
			}
			// check's own seed write leaves closed at its zero value even for
			// an invalid route; only Advance records closed from route validity.
			model[sid] = mark{prefix: prefix, seq: seq, route: route}
			return false
		}

		for i := 0; i < rapid.IntRange(1, 150).Draw(t, "steps"); i++ {
			sid := rapid.SampledFrom([]string{"s1", "s2"}).Draw(t, "session")
			prefix := rapid.SampledFrom([]string{activePrefix, otherPrefix}).Draw(t, "prefix")
			seq := rapid.Uint64Range(1, 12).Draw(t, "seq")
			ep := epoch(prefix, seq)
			route := rapidRouteRef(t, "route")

			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // Advance
				routes.Advance(sid, route, ep)
				if prefix != activePrefix || retired[prefix] {
					continue
				}
				cur, exists := model[sid]
				if exists && cur.prefix == prefix && seq <= cur.seq {
					continue
				}
				if exists && cur.prefix != prefix {
					retired[cur.prefix] = true
				}
				model[sid] = mark{prefix: prefix, seq: seq, route: route, closed: !route.Valid()}
			case 1: // check
				err := routes.check(sid, route, ep)
				wantStale := modelCheck(sid, prefix, seq, route)
				if wantStale {
					if err == nil {
						t.Fatalf("check(%s,%s,%v) accepted; model says stale (cur=%+v)", sid, ep, route, model[sid])
					}
					assertStaleNone(t, err, "check")
				} else if err != nil {
					t.Fatalf("check(%s,%s,%v) rejected: %v; model says accepted (cur=%+v)", sid, ep, route, err, model[sid])
				}
			default: // Admit goes through the same Check path and seeds too.
				a, err := routes.Admit(sid, route, ep)
				wantStale := modelCheck(sid, prefix, seq, route)
				if wantStale {
					if err == nil {
						t.Fatalf("Admit(%s,%s) accepted; model says stale", sid, ep)
					}
					assertStaleNone(t, err, "Admit")
					continue
				}
				if err != nil {
					t.Fatalf("Admit(%s,%s) rejected: %v", sid, ep, err)
				}
				if a.session != sid {
					t.Fatalf("Admission session=%q want %q", a.session, sid)
				}
			}
		}
	})
}

// TestRapidRoutesPrefixSwitchRetiresOldEpochs verifies that after
// NotePrefix moves the active prefix, the old prefix is retired and every
// old-prefix epoch is refused with stale_route, while the new prefix works.
func TestRapidRoutesPrefixSwitchRetiresOldEpochs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var routes Routes
		const sid = "s"
		oldPrefix := rapid.SampledFrom([]string{"mgr-a", "mgr-b"}).Draw(t, "oldPrefix")
		newPrefix := rapid.SampledFrom([]string{"mgr-c", "mgr-d"}).Draw(t, "newPrefix")
		routes.NotePrefix(oldPrefix)
		routes.Advance(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(oldPrefix, 1))

		// Old prefix epochs were accepted while active.
		if err := routes.check(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(oldPrefix, 2)); err != nil {
			t.Fatalf("old-prefix check before switch: %v", err)
		}

		routes.NotePrefix(newPrefix)
		for i := 0; i < rapid.IntRange(1, 10).Draw(t, "oldEpochs"); i++ {
			seq := rapid.Uint64Range(1, 20).Draw(t, "oldSeq")
			err := routes.check(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(oldPrefix, seq))
			if err == nil {
				t.Fatalf("retired prefix epoch %s:%d accepted", oldPrefix, seq)
			}
			assertStaleNone(t, err, "retired prefix")
		}

		// The new active prefix accepts a fresh fence and continues forward.
		if err := routes.check(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(newPrefix, 1)); err != nil {
			t.Fatalf("new-prefix epoch rejected after switch: %v", err)
		}
		if err := routes.check(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(newPrefix, 2)); err != nil {
			t.Fatalf("new-prefix forward epoch rejected: %v", err)
		}
		// Even the highest old seq cannot move or replace the new fence.
		if err := routes.check(sid, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "p"}, epoch(oldPrefix, 999)); err == nil {
			t.Fatal("old prefix high seq accepted after retirement")
		}
	})
}

// TestRapidRoutesSessionsAreIndependent proves a stale fence in one session
// never rejects another session's epoch and vice versa.
func TestRapidRoutesSessionsAreIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var routes Routes
		routes.NotePrefix("p")
		route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}
		routes.Advance("a", route, "p:10")
		routes.Advance("b", route, "p:3")

		if err := routes.check("a", route, "p:9"); err == nil {
			t.Fatal("session a accepted seq 9 below its fence 10")
		}
		if err := routes.check("b", route, "p:2"); err == nil {
			t.Fatal("session b accepted seq 2 below its fence 3")
		}
		if err := routes.check("a", route, "p:11"); err != nil {
			t.Fatalf("session a forward rejected: %v", err)
		}
		if err := routes.check("b", route, "p:4"); err != nil {
			t.Fatalf("session b forward rejected: %v", err)
		}
		if err := routes.check("c", route, "p:1"); err != nil {
			t.Fatalf("fresh session c rejected: %v", err)
		}
	})
}

// TestRapidRoutesMalformedEpochsAlwaysStale checks unparseable epochs fail
// closed with stale_route and delivered:none.
func TestRapidRoutesMalformedEpochsAlwaysStale(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var routes Routes
		routes.NotePrefix("p")
		route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}
		bad := rapid.SampledFrom([]string{"", ":1", "p:", "p:0", "p:abc", "no-colon", "p:-3", "p:1:2"}).Draw(t, "badEpoch")
		err := routes.check("s", route, proto.SessionRouteEpoch(bad))
		if err == nil {
			t.Fatalf("malformed epoch %q accepted", bad)
		}
		assertStaleNone(t, err, "malformed epoch "+bad)
	})
}
