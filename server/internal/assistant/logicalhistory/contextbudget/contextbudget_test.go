package contextbudget_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// nodeWaits is how long a computer waits for assistant.context (internal/node assistant_context.go).
const nodeWaits = 8 * time.Second

func request(session string) json.RawMessage {
	return json.RawMessage(`{"session_id":"` + session + `","prepare_recovery":true}`)
}

func snapshotAt(now time.Time, section string) string {
	return prompts.RenderSnapshotDirect(prompts.Snapshot{Now: now, Zone: now.Location().String()}, "English") + "\n" + section
}

// ready answers with a full context at once.
func ready(section string) contextbudget.ReadFunc {
	return func(ctx context.Context) (any, bool, error) {
		contextbudget.Authorized(ctx)
		instructions := "keep the decisions"
		return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), section), Revision: 7, Recovery: "recovered", RecoveryID: "r1",
			CompactInstructions: &instructions, Receipts: []assistantwire.ViewErrorReceipt{{ItemID: "i"}}}, true, nil
	}
}

// stuck answers only once release is closed, whatever its context says: a wait on a lock.
func stuck(release <-chan struct{}, then contextbudget.ReadFunc) contextbudget.ReadFunc {
	return func(ctx context.Context) (any, bool, error) {
		contextbudget.Authorized(ctx)
		<-release
		return then(ctx)
	}
}

func ask(t *testing.T, b *contextbudget.Book, machine, session string, read contextbudget.ReadFunc) (assistantwire.ContextResult, time.Duration) {
	t.Helper()
	start := time.Now()
	out, handled, err := b.Answer(t.Context(), machine, request(session), t.Logf, read)
	res, ok := out.(assistantwire.ContextResult)
	if !handled || err != nil || !ok {
		t.Fatalf("answer = %T, %v, %v", out, handled, err)
	}
	return res, time.Since(start)
}

// A read stuck on a lock costs a message its budget once. The conversation's last context stands in with its time
// brought up to now, the messages after it do not wait at all, and the read that was stuck is there for the next one.
func TestStuckReadGoesWithTheLastContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		if res, took := ask(t, &b, "mac", "s1", ready("- Tasks: first")); took != 0 || res.Revision != 7 || res.Recovery == "" {
			t.Fatalf("a ready context was held or changed: %s, %+v", took, res)
		}
		<-time.After(2 * time.Minute)
		release := make(chan struct{})
		defer func() { synctest.Wait() }()
		for i, most := range []time.Duration{nodeWaits / 3, 0, 0} {
			res, took := ask(t, &b, "mac", "s1", stuck(release, ready("- Tasks: second")))
			if took > most {
				t.Fatalf("message %d waited %s, want at most %s", i, took, most)
			}
			if want := snapshotAt(time.Now().UTC(), "- Tasks: first"); res.Text != want {
				t.Fatalf("message %d went with\n%s\nwant\n%s", i, res.Text, want)
			}
			if res.Revision != 0 || res.Recovery != "" || res.RecoveryID != "" || res.Receipts != nil || res.CompactInstructions != nil {
				t.Fatalf("a stand-in claims to be a new read: %+v", res)
			}
		}
		close(release)
		synctest.Wait()
		again := make(chan struct{})
		defer close(again)
		if res, _ := ask(t, &b, "mac", "s1", stuck(again, ready(""))); !strings.Contains(res.Text, "- Tasks: second") {
			t.Fatalf("the late read was thrown away:\n%s", res.Text)
		}
	})
}

// Nothing stands in across computers or conversations, before the caller is authorized, after a refusal, or once old:
// the message then goes without context, still well inside the computer's own wait.
func TestStandInNeedsTheSameAuthorizedCaller(t *testing.T) {
	seen := func(t *testing.T, b *contextbudget.Book) { ask(t, b, "mac", "s1", ready("- Tasks: private")) }
	for name, tc := range map[string]struct {
		machine, session string
		before           func(*testing.T, *contextbudget.Book)
		unchecked        bool
	}{
		"another computer":     {machine: "linux", session: "s1", before: seen},
		"another conversation": {machine: "mac", session: "s2", before: seen},
		"first message":        {machine: "mac", session: "s1", before: func(*testing.T, *contextbudget.Book) {}},
		"not authorized yet":   {machine: "mac", session: "s1", before: seen, unchecked: true},
		"refused since": {machine: "mac", session: "s1", before: func(t *testing.T, b *contextbudget.Book) {
			seen(t, b)
			refused := errors.New("retired")
			if _, _, err := b.Answer(t.Context(), "mac", request("s1"), t.Logf, func(context.Context) (any, bool, error) { return nil, true, refused }); !errors.Is(err, refused) {
				t.Fatalf("refusal = %v", err)
			}
		}},
		"a guest since": {machine: "mac", session: "s1", before: func(t *testing.T, b *contextbudget.Book) {
			seen(t, b)
			if _, _, err := b.Answer(t.Context(), "mac", request("s1"), t.Logf, func(context.Context) (any, bool, error) { return map[string]any{}, true, nil }); err != nil {
				t.Fatal(err)
			}
		}},
		"old": {machine: "mac", session: "s1", before: func(t *testing.T, b *contextbudget.Book) { seen(t, b); <-time.After(6 * time.Minute) }},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var b contextbudget.Book
				tc.before(t, &b)
				release := make(chan struct{})
				read := stuck(release, ready(""))
				if tc.unchecked {
					read = func(ctx context.Context) (any, bool, error) { <-release; return ready("")(ctx) }
				}
				res, took := ask(t, &b, tc.machine, tc.session, read)
				if res.Text != "" || took > nodeWaits/2 {
					t.Fatalf("after %s: %q, want no context within %s", took, res.Text, nodeWaits/2)
				}
				if tc.machine != "mac" || tc.session != "s1" { // and the one stuck here holds no other conversation up
					if res, took := ask(t, &b, "mac", "s1", ready("- Tasks: private")); took != 0 || res.Text == "" {
						t.Fatalf("another conversation waited %s", took)
					}
				}
				close(release)
				synctest.Wait()
			})
		})
	}
}

// The read's own context ends too, so what does look at it (a wait for a database connection) lets go.
func TestLateReadIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		start := time.Now()
		var ended time.Duration
		ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
			<-ctx.Done()
			ended = time.Since(start)
			return nil, true, ctx.Err()
		})
		<-time.After(time.Minute)
		synctest.Wait()
		if ended == 0 || ended > 15*time.Second {
			t.Fatalf("the late read ended after %s", ended)
		}
	})
}

// An ack and a compaction hook's recovery are not a message's context: they run on the caller's own deadline.
func TestAckAndRecoveryPassThrough(t *testing.T) {
	var b contextbudget.Book
	for _, params := range []string{`{"session_id":"s1","ack":[{"item_id":"i"}]}`, `{"session_id":"s1","recovery_only":true,"recovery_id":"r"}`, `not json`} {
		ctx, cancel := context.WithCancel(t.Context())
		_, _, err := b.Answer(ctx, "mac", json.RawMessage(params), t.Logf, func(got context.Context) (any, bool, error) {
			cancel()
			return nil, true, got.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s ran on another context: %v", params, err)
		}
	}
}

func TestPanicIsTheRequestsError(t *testing.T) {
	var b contextbudget.Book
	_, handled, err := b.Answer(t.Context(), "mac", request("s1"), t.Logf, func(context.Context) (any, bool, error) { panic("synthetic") })
	if !handled || err == nil || !strings.Contains(err.Error(), "synthetic") {
		t.Fatalf("panic = %v, %v", handled, err)
	}
}

// What a late read put together never reached the model, so the turn's own recall must not leave it out, whether the
// turn was begun before the message left or after.
func TestLateReadDeliversNothingToRecall(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprint(before), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var b contextbudget.Book
				release := make(chan struct{})
				var last *memrecall.TurnDedup
				sent := memrecall.NewTurnDedup()
				begin := func(ctx context.Context) {
					contextbudget.BeginTurn(ctx, sent, func(d *memrecall.TurnDedup) { last = d })
				}
				ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
					if before {
						begin(ctx)
					}
					<-release
					if !before {
						begin(ctx)
					}
					return ready("")(ctx)
				})
				close(release)
				synctest.Wait()
				if last != nil {
					t.Fatal("recall was told an undelivered context was delivered")
				}
				ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) { begin(ctx); return ready("")(ctx) })
				if last != sent {
					t.Fatal("recall was not told what a delivered context carries")
				}
			})
		})
	}
}

// Every template's time line is brought up to now; a new form of it must be added to the package's pattern.
func TestStandInTimeInEveryTemplate(t *testing.T) {
	zone, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	for name, render := range map[string]func(time.Time) string{
		"snapshot": func(now time.Time) string {
			return prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: zone.String()})
		},
		"direct en": func(now time.Time) string { return directIn(now, "English") },
		"direct ja": func(now time.Time) string { return directIn(now, "日本語") },
		"direct zh": func(now time.Time) string { return directIn(now, "简体中文") },
		"space en":  func(now time.Time) string { return spaceIn(now, "English") },
		"space ja":  func(now time.Time) string { return spaceIn(now, "日本語") },
		"space zh":  func(now time.Time) string { return spaceIn(now, "简体中文") },
		"no time":   func(time.Time) string { return "- Task: example" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var b contextbudget.Book
				ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
					return assistantwire.ContextResult{Text: render(time.Now().In(zone))}, true, nil
				})
				<-time.After(4 * time.Minute)
				release := make(chan struct{})
				res, _ := ask(t, &b, "mac", "s1", stuck(release, ready("")))
				if want := render(time.Now().In(zone)); res.Text != want {
					t.Errorf("stand-in\n%s\nwant\n%s", res.Text, want)
				}
				close(release)
				synctest.Wait()
			})
		})
	}
}

func directIn(now time.Time, language string) string {
	return prompts.RenderSnapshotDirect(prompts.Snapshot{Now: now, Zone: now.Location().String()}, language)
}

func spaceIn(now time.Time, language string) string {
	return prompts.RenderSpaceContext(prompts.SpaceContext{Now: now, Zone: now.Location().String(), Title: "Example", Language: language})
}

func TestMainFactsNeverStandIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		res, _ := ask(t, &b, "one", "main", func(ctx context.Context) (any, bool, error) {
			contextbudget.TurnOnly(ctx, "temporary fact")
			return ready("local rule\ntemporary fact")(ctx)
		})
		if !strings.Contains(res.Text, "temporary fact") {
			t.Fatal("first turn lost fact")
		}
		release := make(chan struct{})
		res, _ = ask(t, &b, "one", "main", stuck(release, ready("later")))
		close(release)
		synctest.Wait()
		if !strings.Contains(res.Text, "local rule") || strings.Contains(res.Text, "temporary fact") {
			t.Fatal("fallback mixed turns")
		}
	})
}

func standingBlock(rules ...string) string {
	entries := make([]prompts.MemoryEntry, 0, len(rules))
	for i, r := range rules {
		entries = append(entries, prompts.MemoryEntry{Text: fmt.Sprintf("[rule-%02d] %s", i+1, r)})
	}
	return prompts.RenderStandingMemory(prompts.StandingMemory{Language: "English", Entries: entries})
}

func TestSlowRecallIsNotReplacedByTheLastAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		for _, answer := range []string{"first", "second"} {
			res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.Authorized(ctx)
				<-time.After(memoryapp.MainReadTimeout + 800*time.Millisecond)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), answer)}, true, nil
			})
			if !strings.Contains(res.Text, answer) {
				t.Fatalf("%s read was replaced:\n%s", answer, res.Text)
			}
		}
	})
}

func TestStandInPreservesBackgroundAndRefreshesStandingAcrossCompaction(t *testing.T) {
	// Case 1: Post-compaction first full snapshot read takes 4.3s (> waitAlone=4s and > waitStandIn=3.3s):
	// Book.last is NOT cleared on compaction, so stand-in returns the full background (rules/tasks)
	// together with all 16 standing rules rather than dropping to empty.
	t.Run("post-compaction 4.3s read keeps full background and all 16 standing rules", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var b contextbudget.Book
			sixteen := make([]string, 16)
			for i := range sixteen {
				sixteen[i] = fmt.Sprintf("standing requirement #%02d", i+1)
			}
			standing16 := standingBlock(sixteen...)
			liveStanding := func(ctx context.Context) string {
				return memrecall.ReportStanding(ctx, standing16, false)
			}

			// Pre-compaction turn succeeds with full background + 16 standing rules.
			baseBG := "- Tasks: active sprint tasks\n- Rules: team working rules"
			res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveStanding)
				sec := liveStanding(ctx)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), baseBG+"\n"+sec)}, true, nil
			})
			if !strings.Contains(res.Text, "active sprint tasks") || !strings.Contains(res.Text, "standing requirement #16") {
				t.Fatalf("pre-compaction read missing background or standing:\n%s", res.Text)
			}

			// Compaction hook runs (recovery_only) without clearing Book.last.
			hookParams := json.RawMessage(`{"session_id":"s1","recovery_id":"compact-43s","recovery_only":true}`)
			if _, handled, err := b.Answer(t.Context(), "mac", hookParams, t.Logf, func(context.Context) (any, bool, error) {
				return assistantwire.ContextResult{Recovery: "summary", RecoveryID: "compact-43s"}, true, nil
			}); !handled || err != nil {
				t.Fatalf("recovery_only = %v, %v", handled, err)
			}

			// Post-compaction first full snapshot takes 4.3s (> 3.3s waitStandIn and > 4s waitAlone).
			postParams := json.RawMessage(`{"session_id":"s1","recovery_id":"compact-43s","prepare_recovery":true}`)
			slowDone := make(chan struct{})
			out, handled, err := b.Answer(t.Context(), "mac", postParams, t.Logf, func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveStanding)
				<-time.After(4300 * time.Millisecond)
				close(slowDone)
				sec := liveStanding(ctx)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), baseBG+"\n"+sec)}, true, nil
			})
			res, ok := out.(assistantwire.ContextResult)
			if !handled || err != nil || !ok {
				t.Fatalf("post-compaction answer = %T, %v, %v", out, handled, err)
			}
			if !strings.Contains(res.Text, "active sprint tasks") || !strings.Contains(res.Text, "team working rules") {
				t.Fatalf("post-compaction 4.3s stand-in lost background:\n%s", res.Text)
			}
			for i := range sixteen {
				want := fmt.Sprintf("standing requirement #%02d", i+1)
				if !strings.Contains(res.Text, want) {
					t.Fatalf("post-compaction 4.3s stand-in missing %q:\n%s", want, res.Text)
				}
			}
			<-slowDone
			synctest.Wait()
		})
	})

	// Case 2: Previous snapshot in Book.last originally had NO standing section, and the
	// shared standing cache outlived its 5m TTL. When live resolution is unconfirmed empty,
	// fail-closed stand-in must not append the cached standing section and must keep the
	// base snapshot unchanged.
	t.Run("stand-in does not append stale standing when live resolution is unconfirmed empty", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var b contextbudget.Book
			standingGood := standingBlock("keep evidence attached", "prefer concise summaries")

			// Turn 1 establishes the independent last-good standing section.
			ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStanding(rctx, standingGood, false)
				})
				sec := memrecall.ReportStanding(ctx, standingGood, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: initial\n"+sec)}, true, nil
			})

			// Advance past standInFor (5m) so only Turn 2's base snapshot can stand in.
			<-time.After(6 * time.Minute)

			// Turn 2 succeeds with a base snapshot that has NO standing section (unconfirmed empty, e.g. extension outage).
			ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.Authorized(ctx)
				_ = memrecall.ReportStanding(ctx, "", false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: post-outage-base")}, true, nil
			})

			// Turn 3 times out while live standing is still unconfirmed empty (outage):
			// fail-closed stand-in must keep the base snapshot without appending cached standing.
			release := make(chan struct{})
			res, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStanding(rctx, "", false)
				})
				<-release
				return ready("")(ctx)
			})
			if !strings.Contains(res.Text, "- Tasks: post-outage-base") {
				t.Fatalf("stand-in missing base snapshot:\n%s", res.Text)
			}
			if strings.Contains(res.Text, "keep evidence attached") || strings.Contains(res.Text, "prefer concise summaries") {
				t.Fatalf("stand-in appended stale cached standing section:\n%s", res.Text)
			}
			close(release)
			synctest.Wait()
		})
	})

	// Case 3: Entries disabled, deleted, marked wrong, or disallowed by privacy/scope during stand-in
	// are filtered out in real time before emitting the cached snapshot; confirmed empty clears independent cache.
	t.Run("stand-in live-filters revoked disabled marked-wrong and privacy-changed entries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var b contextbudget.Book
			initialStanding := standingBlock(
				"keep active rule",
				"rule later deleted",
				"rule later disabled",
				"rule later marked wrong",
				"rule later restricted privacy",
			)
			filteredStanding := standingBlock("keep active rule")
			currentStanding := initialStanding
			confirmedEmpty := false
			liveResolver := func(ctx context.Context) string {
				return memrecall.ReportStanding(ctx, currentStanding, confirmedEmpty)
			}

			// Turn 1 caches snapshot with all 5 standing entries.
			ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveResolver)
				sec := liveResolver(ctx)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: ongoing\n"+sec)}, true, nil
			})

			// Before Turn 2 stand-in, 4 entries are deleted/disabled/marked-wrong/privacy-restricted.
			currentStanding = filteredStanding
			release1 := make(chan struct{})
			res1, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveResolver)
				<-release1
				return ready("")(ctx)
			})
			if !strings.Contains(res1.Text, "- Tasks: ongoing") || !strings.Contains(res1.Text, "keep active rule") {
				t.Fatalf("filtered stand-in lost background or active rule:\n%s", res1.Text)
			}
			for _, dropped := range []string{"rule later deleted", "rule later disabled", "rule later marked wrong", "rule later restricted privacy"} {
				if strings.Contains(res1.Text, dropped) {
					t.Fatalf("stand-in leaked %q:\n%s", dropped, res1.Text)
				}
			}
			close(release1)
			synctest.Wait()

			// Now the last remaining standing rule is genuinely removed (confirmed empty, zero error):
			// stand-in must strip the standing section completely and clear the independent standing cache.
			currentStanding = ""
			confirmedEmpty = true
			ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveResolver)
				sec := memrecall.ReportStanding(ctx, initialStanding, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: before-clear\n"+sec)}, true, nil
			})
			release2 := make(chan struct{})
			res2, _ := ask(t, &b, "mac", "s1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, liveResolver)
				<-release2
				return ready("")(ctx)
			})
			if !strings.Contains(res2.Text, "- Tasks: before-clear") {
				t.Fatalf("confirmed-empty stand-in lost base background:\n%s", res2.Text)
			}
			if strings.Contains(res2.Text, "keep active rule") || strings.Contains(res2.Text, "rule later deleted") {
				t.Fatalf("confirmed-empty stand-in failed to strip old standing rules:\n%s", res2.Text)
			}
			close(release2)
			synctest.Wait()
		})
	})

	// Case 4: An older conversation whose cached snapshot still holds 2 pre-hotfix rules must not
	// receive stale shared-cache rules when live resolution is unconfirmed empty; the old standing
	// section is stripped while the rest of the snapshot stays.
	t.Run("old 2-rule conversation strips stale standing on unconfirmed empty instead of using shared cache", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var b contextbudget.Book
			const scopeLeader = "role=leader|scene=owner_leader|space=work|domain=work|projects=alpha|topics=?|lang=English|check=1"

			old2 := standingBlock("legacy pre-hotfix rule #01", "legacy pre-hotfix rule #02")
			sixteen := make([]string, 16)
			for i := range sixteen {
				sixteen[i] = fmt.Sprintf("upgraded scope rule #%02d", i+1)
			}
			new16 := standingBlock(sixteen...)

			// Step 1: Old conversation (leader-old) cached a pre-hotfix snapshot with only 2 standing rules.
			ask(t, &b, "mac", "leader-old", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, old2, scopeLeader, false)
				})
				sec := memrecall.ReportStandingScoped(ctx, old2, scopeLeader, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: leader-old-bg\n"+sec)}, true, nil
			})

			// Step 2: Sibling conversation in the exact same (role, scene, visibility scope) succeeds with 16 rules.
			ask(t, &b, "mac", "leader-sibling", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, new16, scopeLeader, false)
				})
				sec := memrecall.ReportStandingScoped(ctx, new16, scopeLeader, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: sibling-bg\n"+sec)}, true, nil
			})

			// Step 3: Compaction hook runs on leader-old.
			hookParams := json.RawMessage(`{"session_id":"leader-old","recovery_id":"compact-upgrade","recovery_only":true}`)
			if _, handled, err := b.Answer(t.Context(), "mac", hookParams, t.Logf, func(context.Context) (any, bool, error) {
				return assistantwire.ContextResult{Recovery: "summary", RecoveryID: "compact-upgrade"}, true, nil
			}); !handled || err != nil {
				t.Fatalf("recovery_only = %v, %v", handled, err)
			}

			// Step 4a: First post-compaction full snapshot on leader-old times out while live read is unconfirmed empty.
			// Fail-closed stand-in must keep leader-old's background and strip both the old 2 rules and the shared 16.
			postParams := json.RawMessage(`{"session_id":"leader-old","recovery_id":"compact-upgrade","prepare_recovery":true}`)
			releaseA := make(chan struct{})
			outA, handled, err := b.Answer(t.Context(), "mac", postParams, t.Logf, func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, "", scopeLeader, false)
				})
				<-releaseA
				return ready("")(ctx)
			})
			resA, ok := outA.(assistantwire.ContextResult)
			if !handled || err != nil || !ok {
				t.Fatalf("post-compaction timeout A = %T, %v, %v", outA, handled, err)
			}
			if !strings.Contains(resA.Text, "- Tasks: leader-old-bg") {
				t.Fatalf("stand-in lost leader-old background:\n%s", resA.Text)
			}
			if strings.Contains(resA.Text, "legacy pre-hotfix rule") {
				t.Fatalf("stand-in kept old standing rules:\n%s", resA.Text)
			}
			for i := range sixteen {
				want := fmt.Sprintf("upgraded scope rule #%02d", i+1)
				if strings.Contains(resA.Text, want) {
					t.Fatalf("stand-in resurrected shared cache rule %q:\n%s", want, resA.Text)
				}
			}
			close(releaseA)
			synctest.Wait()

			// Step 4b: Deleted rule must never be resurrected from the same-scope shared cache:
			// (1) Conversation A gets L; (2) rule e is added and Conversation B stores L+e in the shared slot;
			// (3) user deletes e so live read returns L again; (4) Conversation A times out and stands in with
			// live-resolved L — stand-in must emit L (never resurrecting e) and refresh the shared slot to L.
			listL := standingBlock("keep rule #01", "keep rule #02")
			listLPlusE := standingBlock("keep rule #01", "keep rule #02", "deleted rule e")
			ask(t, &b, "mac", "leader-a", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, listL, scopeLeader, false)
				})
				sec := memrecall.ReportStandingScoped(ctx, listL, scopeLeader, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: leader-a-bg\n"+sec)}, true, nil
			})
			ask(t, &b, "mac", "leader-b", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, listLPlusE, scopeLeader, false)
				})
				sec := memrecall.ReportStandingScoped(ctx, listLPlusE, scopeLeader, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: leader-b-bg\n"+sec)}, true, nil
			})
			releaseB := make(chan struct{})
			resB, _ := ask(t, &b, "mac", "leader-a", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, listL, scopeLeader, false)
				})
				<-releaseB
				return ready("")(ctx)
			})
			if strings.Contains(resB.Text, "deleted rule e") {
				t.Fatalf("stand-in resurrected deleted rule e from shared cache:\n%s", resB.Text)
			}
			if !strings.Contains(resB.Text, "keep rule #01") || !strings.Contains(resB.Text, "keep rule #02") {
				t.Fatalf("stand-in lost active rules in L:\n%s", resB.Text)
			}
			close(releaseB)
			synctest.Wait()
		})
	})

	// Case 5: Hard visibility isolation: an ordinary space or Feishu topic under the same timeout
	// MUST NEVER receive the main/supervisor scope's standing list.
	t.Run("ordinary space and topic never borrow main scope standing list under timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var b contextbudget.Book
			const (
				scopeMain  = "role=main|scene=owner_main|space=|domain=|projects=|topics=?|lang=English|check=1"
				scopeSpace = "role=|scene=owner_space|space=work|domain=work|projects=|topics=?|lang=English|check=1"
				scopeTopic = "role=|scene=owner_ordinary|space=|domain=|projects=|topics=?|lang=English|check=1"
			)
			mainStanding := standingBlock("owner private main rule #01", "owner private main rule #02")

			// Main chat populates the main visibility scope's independent standing cache.
			ask(t, &b, "mac", "main-chat", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, mainStanding, scopeMain, false)
				})
				sec := memrecall.ReportStandingScoped(ctx, mainStanding, scopeMain, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: main-bg\n"+sec)}, true, nil
			})

			// Ordinary space chat establishes its own base snapshot (no standing entries yet).
			ask(t, &b, "mac", "space-work-1", func(ctx context.Context) (any, bool, error) {
				contextbudget.Authorized(ctx)
				_ = memrecall.ReportStandingScoped(ctx, "", scopeSpace, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: ordinary-space-bg")}, true, nil
			})

			// Ordinary topic chat establishes its own base snapshot (no standing entries yet).
			ask(t, &b, "mac", "feishu-topic-1", func(ctx context.Context) (any, bool, error) {
				contextbudget.Authorized(ctx)
				_ = memrecall.ReportStandingScoped(ctx, "", scopeTopic, false)
				return assistantwire.ContextResult{Text: snapshotAt(time.Now().UTC(), "- Tasks: feishu-topic-bg")}, true, nil
			})

			// Ordinary space times out while extension is unavailable (unconfirmed empty):
			// MUST keep ordinary-space-bg and MUST NEVER receive mainStanding.
			releaseSpace := make(chan struct{})
			resSpace, _ := ask(t, &b, "mac", "space-work-1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, "", scopeSpace, false)
				})
				<-releaseSpace
				return ready("")(ctx)
			})
			if !strings.Contains(resSpace.Text, "- Tasks: ordinary-space-bg") {
				t.Fatalf("ordinary space stand-in lost its own background:\n%s", resSpace.Text)
			}
			if strings.Contains(resSpace.Text, "owner private main rule") {
				t.Fatalf("VISIBILITY LEAK: ordinary space received main scope standing rules:\n%s", resSpace.Text)
			}
			close(releaseSpace)
			synctest.Wait()

			// Feishu topic times out under the same outage: MUST NEVER receive mainStanding either.
			releaseTopic := make(chan struct{})
			resTopic, _ := ask(t, &b, "mac", "feishu-topic-1", func(ctx context.Context) (any, bool, error) {
				contextbudget.AuthorizedWithStanding(ctx, func(rctx context.Context) string {
					return memrecall.ReportStandingScoped(rctx, "", scopeTopic, false)
				})
				<-releaseTopic
				return ready("")(ctx)
			})
			if !strings.Contains(resTopic.Text, "- Tasks: feishu-topic-bg") {
				t.Fatalf("topic stand-in lost its own background:\n%s", resTopic.Text)
			}
			if strings.Contains(resTopic.Text, "owner private main rule") {
				t.Fatalf("VISIBILITY LEAK: topic received main scope standing rules:\n%s", resTopic.Text)
			}
			close(releaseTopic)
			synctest.Wait()
		})
	})
}
