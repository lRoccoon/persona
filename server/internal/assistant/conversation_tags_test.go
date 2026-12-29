//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction/directiontest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// A GET, savedSettings or Records here would refresh the very state these tests check.
func groupCache(t *testing.T, s *Service) g.CacheSnapshot {
	t.Helper()
	records, loaded := s.tags.Cached()
	cached, at, gen := s.prefs.profile.Snapshot()
	var digest *int
	if cached != nil {
		digest = cached.Value().attentionDigest
	}
	return g.CacheSnapshot{Generation: gen, At: at, Profile: g.JSON(t, cached), Book: g.JSON(t, records), Digest: g.JSON(t, digest), Loaded: loaded}
}
func primeGroupCache(t *testing.T, s *Service) g.CacheSnapshot {
	t.Helper()
	_, profile := s.savedSettings(t.Context())
	_, tags := s.conversationTagsRecords()
	if !profile || !tags {
		t.Fatal("could not prime profile and tags")
	}
	return groupCache(t, s)
}
func groupManager(t *testing.T, st Store) *Service {
	t.Helper()
	n := g.Inventory("server", g.Main, g.Other)
	s := New(Options{Hub: g.ObservedHub{Hub: n}, Store: func() Store { return st }, ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf)})
	directionsOn(s, time.Now, directiontest.After(newFakeClock().After))
	return s
}

func groupCacheAdapter(t *testing.T, st Store) g.CacheManager {
	s := groupManager(t, st)
	return g.CacheManager{Handler: s, Observe: func() g.CacheSnapshot { return groupCache(t, s) }, Prime: func() g.CacheSnapshot { return primeGroupCache(t, s) },
		ExpireProfile: func() {
			s.savedSettings(t.Context())
			s.prefs.profile.Expire()
		},
		SetAlias: func(alias string) { s.devs = g.Inventory("server", g.Main, g.Other).Fleet("server", alias) },
	}
}
func TestConversationGroupsAtomicCache(t *testing.T) {
	g.CheckConversationGroupsAtomicCache(t, groupCacheAdapter)
}
func TestConversationGroupsAtomicRefusalCaches(t *testing.T) {
	g.CheckConversationGroupsAtomicRefusalCaches(t, groupCacheAdapter)
}
func TestConversationGroupsAtomicDeleteCleanupCache(t *testing.T) {
	g.CheckConversationGroupsAtomicDeleteCleanupCache(t, groupCacheAdapter)
}
func TestConversationGroupsPostgresRefusalCaches(t *testing.T) {
	g.CheckConversationGroupsPostgresRefusalCaches(t, groupCacheAdapter)
}
func TestProfileGroupWritersRefusalCaches(t *testing.T) {
	g.CheckProfileGroupWritersRefusalCaches(t, groupCacheAdapter, taskWorkspaceCompiled())
}

func TestProfileGroupWritersStandaloneDigest(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		st := new(g.CompositeStore)
		g.Seed(t, st, "server")
		var store Store = st
		if legacy {
			store = struct {
				Store
				settings.DigestStore
			}{st, st}
		}
		s := groupManager(t, store)
		ctx := t.Context()
		_, err := s.updateAttentionDigest(ctx, 60, false, new(30))
		mustDo(t, err)
		var profile Settings
		digest, err := st.SettingsWithAttentionDigest(ctx, settings.ProfileKey, &profile)
		if err != nil || digest != nil || profile.todosV2DigestWindowMinutes() != 60 {
			t.Fatal("older client must update only the legacy field before the first workspace save")
		}
		before := g.ReadRow(t, st, settings.ProfileKey)
		if got, err := (workspaceConfigPort{s}).SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
			t.Fatalf("workspace save: %v, %v", got, err)
		}
		_, err = s.updateAttentionDigest(ctx, 0, false, new(120))
		mustDo(t, err)
		digest, err = st.SettingsWithAttentionDigest(ctx, settings.ProfileKey, &profile)
		if err != nil || digest == nil || *digest != 0 || g.ReadRow(t, st, settings.ProfileKey) != before {
			t.Fatal("standalone save must not rewrite the profile")
		}
	}
}

// An obsolete read must not replace the newer group list or mark its last-good digest fresh.
func TestConversationGroupsAtomicInFlightDigestRead(t *testing.T) {
	for _, run := range g.HeldReads() {
		t.Run(run.Name, func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			g.Put(t, st, g.DigestRow, 60)
			s := groupManager(t, st)
			ctx, port := t.Context(), workspaceConfigPort{s}
			if got, err := port.AttentionPrefs(ctx); err != nil || got.DigestWindowMinutes != 60 {
				t.Fatalf("initial digest %v, err %v", got, err)
			}
			before := groupCache(t, s)
			s.prefs.profile.Expire()
			got, err := port.AttentionPrefs(run.Arm(t, st, s).Context(ctx))
			if after := groupCache(t, s); after.Generation != before.Generation+uint64(run.Rounds) {
				t.Fatalf("generation %d -> %d for %d commits", before.Generation, after.Generation, run.Rounds)
			}
			if !run.Recovered {
				if !errors.Is(err, errAssistantSettingsUnread) {
					t.Fatalf("stale reader returned %v, %v", got, err)
				}
				last, ok := s.settingsLastGood(ctx)
				if !ok || g.JSON(t, last.ConversationGroups) != run.Groups || last.todosV2DigestWindowMinutes() != 60 {
					t.Fatal("outage lost the last committed groups or last-good digest")
				}
				st.FailKey(g.DigestRow, nil)
				got, err = port.AttentionPrefs(ctx)
			}
			if err != nil || got.DigestWindowMinutes != run.Minutes {
				t.Fatalf("recovered digest %v, err %v; want %d", got, err, run.Minutes)
			}
		})
	}
}

func TestConversationGroupsAtomicMoveDigestCache(t *testing.T) {
	for _, order := range g.DigestOrders() {
		t.Run(string(order), func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			g.Put(t, st, g.DigestRow, 60)
			s, other := groupManager(t, st), groupManager(t, st)
			before := primeGroupCache(t, s)
			port := workspaceConfigPort{s}
			ctx := t.Context()
			p, check := order.Arm(t, st, func() {
				if groupCache(t, s).Digest != "60" {
					t.Fatal("capture must not refresh cached digest")
				}
			}, func(local bool) {
				target := other
				if local {
					target = s
				}
				if got, err := (workspaceConfigPort{target}).SaveAttentionPrefs(ctx, 120); err != nil || got.DigestWindowMinutes != 120 {
					t.Fatalf("interleaved digest save: %v, %v", got, err)
				}
			})
			p.OnSettings = func(ctx context.Context) {
				got, err := port.AttentionPrefs(ctx)
				if order == g.Unreadable {
					if !errors.Is(err, errAssistantSettingsUnread) {
						t.Fatalf("outage returned %v,%v", got, err)
					}
					st.FailSettings(nil)
				} else if err != nil || got.DigestWindowMinutes != 120 {
					t.Fatalf("first notification: %v, %v", got, err)
				}
			}
			p.Edit(t, s, "PUT", g.Move, g.Trip, 200, true)
			check()
			want := before.Generation + 1
			if order == g.SameService {
				want++
			}
			after := groupCache(t, s)
			if after.Digest != "120" || after.Generation != want {
				t.Fatal("move lost the latest digest or advanced the generation twice")
			}
		})
	}
}

func TestProfileGroupWritersDirectionAndRotation(t *testing.T) {
	for _, mode := range []string{"outside binding", "ordinary archive", "active direction archive", "idle rotation"} {
		t.Run(mode, func(t *testing.T) {
			st := new(g.CompositeStore)
			g.Seed(t, st, "server")
			s := groupManager(t, st)
			f := newFakeHub().withMachine()
			var writes, sides []string
			guarded := map[string]int64{} // the rows a write compares besides the profile
			var lose func(*g.Trace)
			var privateCheck func()
			switch mode {
			case "outside binding":
				old := db.OutsideDirection{MachineID: "server", SessionID: "old-agent"}
				g.Put(t, st, settings.DirectionsKey, map[string]*directionowner.Direction{"old": {Name: "Old", By: directionowner.ByUser}})
				g.Put(t, st, g.BindingsRow, map[string]db.OutsideDirection{"old": old})
				f.hello.KB = &KBSettings{}
				f.setSessions("server", proto.Session{MachineID: "server", SessionID: "agent"})
				s = newServiceOnOpts(t, f, st, Options{Hub: g.ObservedHub{Hub: f}, KB: &knowledge.Options{Dir: t.TempDir()}})
				t.Cleanup(s.knowledge.End)
				_, err := kbEng(t, s).Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"})
				mustDo(t, err)
				if d := s.directions().Of("old"); d == nil || d.Outside == nil {
					t.Fatal("could not prime the old direction")
				}
				sides = []string{settings.DirectionsKey, g.BindingsRow}
				writes = []string{settings.ProfileKey, settings.DirectionsKey, g.BindingsRow}
				lose = func(p *g.Trace) {
					p.Refusal(t, s, "POST", g.Root+"/directions", `{"name":"New","project":"release","machine_id":"server","session_id":"agent"}`)
				}
				privateCheck = func() {
					if all, _ := s.directions().All(t.Context()); len(all) != 1 || all["old"].Outside.SessionID != old.SessionID {
						t.Fatal("refused creation changed the in-memory directions")
					}
				}
			case "idle rotation":
				s = newServiceOnOpts(t, f, st, Options{Hub: g.ObservedHub{Hub: f}})
				now := time.Now().UTC().Truncate(time.Second)
				row := idleRotationFixture(t, s, f, now)
				row.SetStartedAt(now.Add(-8 * 24 * time.Hour))
				f.setSessions("server", row)
				g.Put(t, st, archive.Key, map[string]any{"older": map[string]any{"machine_id": "server"}})
				g.Put(t, st, mainHandoffKey, mainHandoff{From: "older", Summary: "Previous summary"})
				sides = []string{archive.Key, mainHandoffKey}
				writes = []string{settings.ProfileKey, archive.Key, mainHandoffKey}
				lose = func(p *g.Trace) {
					if old, err := s.mainConversation().RotateIfIdle(p.Context(t.Context()), now, &mainchat.RotationHistory{}); old != "" || !errors.Is(err, settings.ErrProfileConflict) {
						t.Fatalf("rotation returned %q,%v", old, err)
					}
				}
				privateCheck = func() {
					if s.archive().Has(row.SessionID) || leftMainHandoff(t, s).From != "older" {
						t.Fatal("refused rotation archived the active main or replaced its handoff")
					}
				}
			default:
				writes = []string{archive.Key}
				if mode == "active direction archive" {
					v := g.Read[Settings](t, st, settings.ProfileKey)
					v.Leaders = []string{g.Other}
					g.Put(t, st, settings.ProfileKey, v)
					writes = append(writes, settings.ProfileKey)
				}
				g.Put(t, st, archive.Key, map[string]any{"old": map[string]any{"machine_id": "server"}})
				g.Put(t, st, settings.DirectionsKey, map[string]*directionowner.Direction{g.Other: {MachineID: "server"}})
				g.Put(t, st, "assistant.supervision_roles", map[string]string{"6:server" + g.Other: "leader"})
				if !s.archive().Has("old") || s.directions().Of(g.Other) == nil {
					t.Fatal("could not prime archive and directions")
				}
				sides, guarded = []string{archive.Key, settings.DirectionsKey, "assistant.supervision_roles"}, map[string]int64{archive.Key: g.ReadRow(t, st, archive.Key).Rev, deletedConversationsKey: 0}
				lose = func(p *g.Trace) { p.Refusal(t, s, "POST", g.Root+"/conversations/"+g.Other+"/archive", "") }
				privateCheck = func() {
					if s.archive().Has(g.Other) || s.directions().Of(g.Other).RoleInEffect != "" {
						t.Fatal("refused archive changed direction or archive cache")
					}
				}
			}
			before := primeGroupCache(t, s)
			guarded[settings.ProfileKey] = g.ReadRow(t, st, settings.ProfileKey).Rev
			g.LosingWriter(t, st, groupManager(t, st), "server", guarded, writes, sides, lose)
			if _, archive := guarded[archive.Key]; archive { // a guarded write that lost expires the profile it read (#31313)
				before.Generation, before.At = before.Generation+1, time.Time{}
			}
			before.AssertUnchanged(t, groupCache(t, s))
			privateCheck()
		})
	}
}

func rowByID(list []proto.Session, id string) proto.Session {
	for _, c := range list {
		if c.SessionID == id {
			return c
		}
	}
	return proto.Session{}
}
