//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Path 1: Private ("Just me") non-six-class IxPermission must stay app-only (0 phone pushes,
// 0 agent_permission in card ledger, never routed to a supervisor) across supervising
// conversations, unsupervised open-todo sessions, and supervised open-todo sessions.
// Six-class private permissions (e.g. OutwardWrite) still push under their six-class source.
func TestPrivatePermissionStaysAppOnlyAcrossAllSessions(t *testing.T) {
	t.Run("supervising_conversation_private_permission_no_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
		now := time.Now().UTC()

		ix := proto.Interaction{
			ID: "ix_priv_main", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private main permission shown on apps", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private main permission should not be delegating: %+v", shown)
		}
		if hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+ix.ID) {
			t.Fatal("private main permission leaked to background supervisor")
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private main permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private main permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("unsupervised_open_todo_private_permission_no_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		ctx := context.Background()
		unsupervisedTodo, err := e.s.createTodo(ctx, "Unsupervised work", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, unsupervisedTodo.ID, "mac", "unsup-worker", "Worker", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_unsup_todo", MachineID: "mac", SessionID: "unsup-worker",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private unsupervised-todo permission shown", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private unsupervised-todo permission should not be delegating: %+v", shown)
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private unsupervised-todo permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private unsupervised-todo permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("supervised_open_todo_private_permission_never_routes_or_pushes", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_supervised", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "cat secret_notes.txt",
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		if _, _, _, ok := e.s.askLadder(context.Background(), ix); ok {
			t.Fatal("askLadder routed a private permission to a supervisor")
		}
		done := e.raise(ix)
		waitFor(t, "private supervised permission shown", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.ID == ix.ID
		})
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("private supervised permission was marked delegating: %+v", shown)
		}
		if len(e.f.noticesTo("lead1")) != 0 || len(e.f.noticesTo("conv1")) != 0 {
			t.Fatalf("private supervised permission notified supervisor: lead1=%d conv1=%d", len(e.f.noticesTo("lead1")), len(e.f.noticesTo("conv1")))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("private supervised permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private supervised permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("private_six_class_outward_permission_still_pushes_classified", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_priv_outward", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
			Private:   true,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "private outward permission pushed", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "private outward recorded as outbound_write", func() bool {
			return cardsToday(t, e.s)[cardOutboundWrite].N == 1
		})
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private outward permission recorded category-0 bugs: %+v", tally.Bugs)
		}
		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// Path 2: Already-escalated permissions preserve persisted escalation metadata (why_owner/level)
// across re-announcements and pending reminders; escalateCardWake in-app fallbacks stay app-only
// on re-announcement; and unpushed in-app cards never receive a pending reminder push.
func TestEscalatedPermissionPreservesMetadataAndInAppFallbackNeverPushes(t *testing.T) {
	t.Run("explicit_task_escalation_reannounce_after_restart_keeps_why_owner", func(t *testing.T) {
		st := newFleetMem()
		e := newRouteEnv(t, st, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_esc_reannounce", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git push --force",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		waitFor(t, "card routed to lead1", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.Delegating
		})

		if _, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"todo_id":   e.todo.ID,
			"reason":    "Rewrites shared history",
			"recommend": "Confirm before force-pushing",
			"why_owner": whyIrreversible,
		}); err != nil {
			t.Fatalf("ask_escalate: %v", err)
		}
		waitFor(t, "initial escalation push", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "initial escalation recorded as ask_escalated_irreversible", func() bool {
			return cardsToday(t, e.s)[cardAskEscalatedIrreversible].N == 1
		})

		// Simulate manager restart before owner answers: fresh Service reading persisted escalated_asks.v1.
		restarted := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
		withSettings(t, e.f, restarted)
		setSettings(t, restarted, func(v *Settings) { v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"} })

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := restarted.waitInteraction(context.Background(), ix2)
			done2 <- r
		}()
		waitFor(t, "re-announced escalated card pushed", func() bool { return e.pushesOf(ix.ID) == 2 })
		waitFor(t, "re-announced escalation recorded as ask_escalated_irreversible", func() bool {
			return cardsToday(t, restarted)[cardAskEscalatedIrreversible].N == 2
		})
		e.settle()
		if tally := todayLedgerTally(t, restarted); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
			t.Fatalf("re-announced escalated card produced category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := restarted.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("standalone_escalation_reannounce_keeps_why_owner_and_resolves_cleanly", func(t *testing.T) {
		st := newFleetMem()
		e := newRouteEnv(t, st, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_standalone_esc_reannounce", MachineID: "mac", SessionID: "standalone-agent",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "gh release create v1.0",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)

		if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"interaction_id": ix.ID,
			"reason":         "Publishes a public release tag",
			"recommend":      "Confirm release notes",
			"why_owner":      whyVisible,
		}); err != nil {
			t.Fatalf("standalone ask_escalate: %v", err)
		}
		waitFor(t, "standalone escalation push", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "standalone escalation recorded as outward", func() bool {
			return cardsToday(t, e.s)[cardAskEscalatedOutward].N == 1
		})

		// Simulate manager restart before answer: fresh Service reading persisted escalated_asks.v1.
		restarted := New(Options{Hub: e.f, Store: func() Store { return st }, Logf: testLogf(t)})
		withSettings(t, e.f, restarted)
		setSettings(t, restarted, func(v *Settings) { v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"} })

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := make(chan proto.Resolution, 1)
		go func() {
			r, _ := restarted.waitInteraction(context.Background(), ix2)
			done2 <- r
		}()
		waitFor(t, "re-announced standalone escalation pushed", func() bool { return e.pushesOf(ix.ID) == 2 })
		waitFor(t, "re-announced standalone escalation recorded as outward", func() bool {
			return cardsToday(t, restarted)[cardAskEscalatedOutward].N == 2
		})
		e.settle()
		if tally := todayLedgerTally(t, restarted); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
			t.Fatalf("re-announced standalone escalated card produced category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		res := proto.Resolution{Allow: &allow}
		if err := restarted.resolve(ix.ID, res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
		restarted.escalatedResolved(context.Background(), ix2, res, "resolved")
		if restarted.wasEscalated(context.Background(), ix2) {
			t.Fatal("standalone escalation entry was not cleaned up on resolve")
		}
		if err := e.s.resolve(ix.ID, res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("escalateCardWake_in_app_fallback_reannounce_never_pushes", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_wake_inapp", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := e.s.waitInteraction(ctx, ix)
			done <- r
		}()
		e.waitPendingID(ix.ID)
		waitFor(t, "card routed to lead1", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.Delegating
		})

		if !cardbooktest.Move(&e.s.fleet.cards, ix.ID, "lead1", "server") { // single rung so escalateCardWake falls back to in-app controls
			t.Fatal("the card did not wait with lead1")
		}
		heldAt, _ := cardbooktest.RungHeld(t, &e.s.fleet.cards, ix.ID)

		wake := cardWake{
			To: "lead1",
			Msg: relayMsg{
				Card:       ix.ID,
				CardRouted: true,
				At:         heldAt,
			},
		}
		if !e.s.escalateCardWake(context.Background(), "server", wake) {
			t.Fatal("escalateCardWake returned false")
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("escalateCardWake pushed %d times, want 0", e.pushesOf(ix.ID))
		}

		// Re-announce the same card (e.g., runtime resync): must stay app-only, 0 pushes.
		e.s.fleet.cards.TakeID(ix.ID)
		cancel()
		answerOf(t, done)

		ix2 := ix
		ix2.CreatedAt = now.Add(time.Second)
		done2 := e.raise(ix2)
		waitFor(t, "re-announced wake-fallback card shown", func() bool {
			got, ok := e.shown(ix.ID)
			return ok && got.CreatedAt.Equal(ix2.CreatedAt)
		})
		e.settle()
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("re-announced in-app wake fallback pushed %d times, want 0", e.pushesOf(ix.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("in-app wake fallback recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done2)
	})

	t.Run("explicit_escalation_reminder_keeps_why_owner_and_unpushed_card_never_reminds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			now := time.Now().UTC()

			// 1. An unpushed in-app-only card must never fire a pending reminder push.
			inApp := proto.Interaction{
				ID: "ix_inapp_no_remind", MachineID: "mac", SessionID: "s1",
				Kind: proto.IxPermission, ToolName: "Bash", Summary: "ls",
				CreatedAt: now, ExpiresAt: now.Add(2 * time.Hour),
			}
			pendCard(ft.s, cardbooktest.Card{Ix: inApp, Told: true})
			ft.s.armPendingReminder(inApp)
			elapse(pendingReminderDelay + time.Second)
			if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 0 {
				t.Fatalf("unpushed in-app card fired %d reminder pushes, want 0", len(got))
			}

			// 2. An explicitly escalated card's reminder push keeps its escalation why_owner.
			escIx := proto.Interaction{
				ID: "ix_esc_remind", MachineID: "mac", SessionID: "s1",
				Kind: proto.IxPermission, ToolName: "Bash", Summary: "git push --force",
				CreatedAt: now, ExpiresAt: now.Add(2 * time.Hour),
			}
			pendCard(ft.s, cardbooktest.Card{
				Ix:    escIx,
				Route: cardbooktest.HeldBy("todo_1", "server", []string{"server"}, []string{"lead1"}, now),
			})
			ft.s.ringAsks("todo_1", []string{escIx.ID}, &proto.Delegate{Reason: "Rewrites shared history"}, escalation{
				level:    assistantwire.LevelP0,
				whyOwner: whyIrreversible,
			})
			synctest.Wait()
			if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 1 {
				t.Fatalf("initial escalated pushes = %d, want 1", len(got))
			}
			ft.s.armPendingReminder(escIx)
			elapse(pendingReminderDelay + time.Second)
			if got := ft.pushesOf(assistantwire.NotifyInput, 2, 0); len(got) != 2 {
				t.Fatalf("escalated card reminder pushes = %d, want 2 (initial + 1 reminder)", len(got))
			}
			synctest.Wait()
			tally := todayLedgerTally(t, ft.s)
			if tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
				t.Fatalf("escalated reminder recorded category-0 bugs: %+v", tally.Bugs)
			}
			if tally.BySource[cardCatIrreversible][cardAskEscalatedIrreversible] != 2 {
				t.Fatalf("escalated reminder tally = %+v, want ask_escalated_irreversible=2", tally)
			}
		})
	})
}

// Path 3: IxPermission with Elicitation != nil (without Secret/Fields) stamps DecisionInPerson
// at nodeInteraction and syncCodexInteractions ingress, counting as owner_in_person (category 6).
func TestPermissionWithElicitationClassifiedAsInPerson(t *testing.T) {
	elicit := &proto.Elicitation{Message: "Complete device sign-in"}
	if got := permissionClass(proto.Interaction{
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
	}); got != proto.DecisionInPerson {
		t.Fatalf("permissionClass(Elicitation) = %q, want %q", got, proto.DecisionInPerson)
	}

	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	nodeIx := proto.Interaction{
		ID: "ix_node_elicit_perm", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	done := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.nodeInteraction(context.Background(), nodeIx)
		done <- r
	}()
	waitFor(t, "node elicitation permission pushed", func() bool { return e.pushesOf(nodeIx.ID) == 1 })
	waitFor(t, "node elicitation permission recorded as owner_in_person", func() bool {
		return cardsToday(t, e.s)[cardOwnerInPerson].N == 1
	})

	codexIx := proto.Interaction{
		ID: "cx_elicit_perm", SessionID: "standalone-codex",
		Kind: proto.IxPermission, ToolName: "mcp_auth", Elicitation: elicit,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	params, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{codexIx}})
	e.s.syncCodexInteractions("mac", params)
	waitFor(t, "codex elicitation permission pushed", func() bool { return e.pushesOf(codexIx.ID) == 1 })
	waitFor(t, "codex elicitation permission recorded as owner_in_person", func() bool {
		return cardsToday(t, e.s)[cardOwnerInPerson].N == 2
	})
	e.settle()

	if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
		t.Fatalf("elicitation permission recorded category-0 bugs: %+v", tally.Bugs)
	}

	allow := false
	if err := e.s.resolve(nodeIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// Path 4: Anti-spoofing in syncCodexInteractions (manager-owned fields stripped) and
// orcaOwnerItemCard (only IxQuestion, never IxPermission).
func TestCodexAndOrcaPermissionAntiSpoofing(t *testing.T) {
	t.Run("codex_strips_owner_proposal_and_manager_owned_fields", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		spoofed := proto.Interaction{
			ID: "cx_spoof_owner_prop", SessionID: "standalone-codex",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			OwnerProposal:        true,
			ApprovalBatchID:      "batch_spoof",
			ApprovalItemID:       "item_spoof",
			NoExpiry:             true,
			OwnerApprovalPhrases: []string{"approve"},
			Delegating:           true,
			PushLevel:            assistantwire.LevelP0,
			NoHandBack:           true,
			CreatedAt:            now, ExpiresAt: now.Add(time.Hour),
		}
		params, _ := json.Marshal(map[string]any{"interactions": []proto.Interaction{spoofed}})
		e.s.syncCodexInteractions("mac", params)

		e.noticeWith("conv1", "interaction_id="+spoofed.ID)
		e.settle()

		shown := e.lastShown(spoofed.ID)
		if shown.OwnerProposal || shown.ApprovalBatchID != "" || shown.ApprovalItemID != "" ||
			shown.NoExpiry || len(shown.OwnerApprovalPhrases) != 0 || shown.PushLevel != "" || shown.NoHandBack {
			t.Fatalf("syncCodexInteractions left spoofed manager-owned fields intact: %+v", shown)
		}
		if !shown.Delegating {
			t.Fatalf("spoofed codex permission bypassed supervisor routing: %+v", shown)
		}
		if n := e.pushesOf(spoofed.ID); n != 0 {
			t.Fatalf("spoofed codex permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("spoofed codex permission recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("orcaOwnerItemCard_only_matches_questions_not_permissions", func(t *testing.T) {
		if !orcaOwnerItemCard(proto.Interaction{ID: "orcaitem_q1", Kind: proto.IxQuestion}) {
			t.Fatal("orcaOwnerItemCard must still match IxQuestion with orcaitem_ prefix")
		}
		if orcaOwnerItemCard(proto.Interaction{ID: "orcaitem_p1", Kind: proto.IxPermission}) {
			t.Fatal("orcaOwnerItemCard matched IxPermission")
		}

		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "orcaitem_spoof_perm", MachineID: "mac", SessionID: "standalone-agent",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)
		e.settle()

		if !e.lastShown(ix.ID).Delegating {
			t.Fatalf("orcaitem_ permission bypassed supervisor routing: %+v", e.lastShown(ix.ID))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("orcaitem_ permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("orcaitem_ permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// Path 5: Stale, already-claimed, already-told, or cancelled IxPermission cards must not fall
// through routeAsk or tell into an owner phone push.
func TestStaleClaimedOrToldPermissionDoesNotPush(t *testing.T) {
	t.Run("routeAsk_returns_true_and_announce_does_not_push_claimed_or_gone_card", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()

		// Claimed supervised permission.
		claimed := askPermission("ix_race_claimed", "worker-1")
		claimed.CreatedAt = now
		pendCard(e.s, cardbooktest.Card{Ix: claimed, Claimed: true})
		if !e.s.routeAsk(claimed) {
			t.Fatal("routeAsk returned false for an already-claimed card")
		}
		e.s.announce(claimed)

		// Gone (cancelled) supervised permission.
		gone := askPermission("ix_race_gone", "worker-1")
		gone.CreatedAt = now
		if !e.s.routeAsk(gone) {
			t.Fatal("routeAsk returned false for a cancelled/missing supervised card")
		}
		e.s.announce(gone)

		e.settle()
		if e.pushesOf(claimed.ID) != 0 || e.pushesOf(gone.ID) != 0 {
			t.Fatalf("stale supervised permissions pushed: claimed=%d gone=%d", e.pushesOf(claimed.ID), e.pushesOf(gone.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("stale supervised permissions recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("tell_ignores_registered_claimed_told_or_superseded_card", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()

		cases := []struct {
			name string
			ix   proto.Interaction
			live cardbooktest.Card
		}{
			{
				name: "claimed",
				ix:   proto.Interaction{ID: "ix_tell_claimed", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: cardbooktest.Card{Ix: proto.Interaction{ID: "ix_tell_claimed", CreatedAt: now}, Claimed: true},
			},
			{
				name: "already_told",
				ix:   proto.Interaction{ID: "ix_tell_told", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: cardbooktest.Card{Ix: proto.Interaction{ID: "ix_tell_told", CreatedAt: now}, Told: true},
			},
			{
				name: "superseded_created_at",
				ix:   proto.Interaction{ID: "ix_tell_old", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
				live: cardbooktest.Card{Ix: proto.Interaction{ID: "ix_tell_old", CreatedAt: now.Add(time.Second)}},
			},
		}
		for _, tc := range cases {
			pendCard(e.s, tc.live)
			e.s.tell(tc.ix)
		}
		e.settle()
		for _, tc := range cases {
			if n := e.pushesOf(tc.ix.ID); n != 0 {
				t.Fatalf("tell(%s) pushed %d times, want 0", tc.name, n)
			}
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("tell on stale cards recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}

// Path 6: askTick empty-ladder fallback and quietNoticeRefused must never push internal or
// supervisor-routed IxPermission cards to the owner as agent_permission.
func TestAskTickEmptyLadderAndQuietNoticeRefusedDoNotPushInternalPermission(t *testing.T) {
	t.Run("askTick_empty_ladder_internal_permission_reroutes_without_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_empty_ladder", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		pendCard(e.s, cardbooktest.Card{
			Ix:    ix,
			Route: cardbooktest.HeldBy(e.todo.ID, "server", nil, nil, now),
		})

		e.s.askTick(now.Add(time.Minute))
		e.noticeWith("lead1", "interaction_id="+ix.ID)
		e.settle()

		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("askTick empty-ladder internal permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("askTick empty-ladder recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("quietNoticeRefused_skips_routed_and_reroutes_internal_permissions", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		on := true
		setSettings(t, e.s, func(v *Settings) { v.MainTasksQuiet = &on })
		now := time.Now().UTC()

		// 1. Already supervisor-routed card referenced by msg.Card: must not push.
		routedIx := proto.Interaction{
			ID: "ix_quiet_routed", MachineID: "mac", SessionID: "worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git diff",
			Delegating: true,
			CreatedAt:  now, ExpiresAt: now.Add(time.Hour),
		}
		pendCard(e.s, cardbooktest.Card{
			Ix:    routedIx,
			Route: cardbooktest.HeldBy(e.todo.ID, "server", []string{"server"}, []string{"conv1"}, now),
		})
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs", Card: routedIx.ID})

		// 2. Unrouted internal permission found via newestTaskCard (empty msg.Card): must hand to reviewer, not push.
		internalIx := proto.Interaction{
			ID: "ix_quiet_internal", MachineID: "mac", SessionID: "worker-2",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go vet ./...",
			CreatedAt: now.Add(time.Second), ExpiresAt: now.Add(time.Hour),
		}
		pendCard(e.s, cardbooktest.Card{Ix: internalIx})
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs"})
		e.noticeWith("conv1", "interaction_id="+internalIx.ID)

		// A newer internal question nobody reviewed waits in the app: it never rings, and does not hide the card below.
		unreviewed := proto.Interaction{ID: "ix_quiet_unreviewed", MachineID: "mac", SessionID: "worker-2", Kind: proto.IxQuestion, ToolName: "ask_user",
			ToolInput: json.RawMessage(`{"decision_scope":"internal"}`), CreatedAt: now.Add(3 * time.Second), ExpiresAt: now.Add(time.Hour)}
		pendCard(e.s, cardbooktest.Card{Ix: unreviewed})
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs", Card: unreviewed.ID})

		// 3. Genuine six-class outward permission on quiet task still pushes classified when notice refused.
		outwardIx := proto.Interaction{
			ID: "ix_quiet_outward", MachineID: "mac", SessionID: "worker-2",
			Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
			CreatedAt: now.Add(2 * time.Second), ExpiresAt: now.Add(time.Hour),
		}
		pendCard(e.s, cardbooktest.Card{Ix: outwardIx})
		e.s.quietNoticeRefused(context.Background(), relayMsg{From: e.todo.ID, State: "needs"}) // an older manager's notice: no card named
		waitFor(t, "quiet refused outward permission pushed", func() bool { return e.pushesOf(outwardIx.ID) == 1 })
		waitFor(t, "quiet refused outward recorded as outbound_write", func() bool {
			return cardsToday(t, e.s)[cardOutboundWrite].N == 1
		})
		e.settle()

		if e.pushesOf(routedIx.ID, unreviewed.ID) != 0 || e.pushesOf(internalIx.ID) != 0 {
			t.Fatalf("quietNoticeRefused pushed internal/routed permissions: routed=%d internal=%d",
				e.pushesOf(routedIx.ID), e.pushesOf(internalIx.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("quietNoticeRefused recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}

// Path 7: nonOwnerCardTarget resolves an assistant conversation (supervisorAboveTask / Main)
// instead of a raw leaderRef for agentSupervised workers, and handNonOwnerCard closes
// self-targeted cards unanswered rather than falling through to an owner push.
func TestAgentSupervisedWorkerPermissionTargetAndSelfTargetNoOwnerPush(t *testing.T) {
	t.Run("agent_supervised_worker_resolves_assistant_supervisor_not_leader_ref", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		ctx := context.Background()

		leaderTodo, err := e.s.createTodo(ctx, "Leader task", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.superviseTodo(ctx, leaderTodo.ID, "conv1", nil, 0); err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgentWithSource(ctx, leaderTodo.ID, "mac", "task-leader-1", "Leader", "/code/app", "claude", "", sourceLeader, ""); err != nil {
			t.Fatal(err)
		}
		workerTodo, err := e.s.createTodo(ctx, "Worker task", "", leaderRef("mac", "task-leader-1"), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.s.superviseTodo(ctx, workerTodo.ID, leaderRef("mac", "task-leader-1"), nil, 0); err != nil {
			t.Fatal(err)
		}
		if err := e.s.linkTodoAgent(ctx, workerTodo.ID, "mac", "sub-worker-1", "Worker", "/code/app", "claude"); err != nil {
			t.Fatal(err)
		}

		target, standalone := e.s.nonOwnerCardTarget(ctx, "mac", "sub-worker-1")
		if standalone {
			t.Fatal("agent-supervised worker reported standalone=true")
		}
		if target != "conv1" {
			t.Fatalf("nonOwnerCardTarget(agent-supervised worker) = %q, want conv1 (never raw leaderRef)", target)
		}

		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_agent_sup_worker_perm", MachineID: "mac", SessionID: "sub-worker-1",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := e.raise(ix)
		e.noticeWith("conv1", "interaction_id="+ix.ID)
		e.settle()

		if !e.lastShown(ix.ID).Delegating {
			t.Fatalf("agent-supervised worker permission was not routed: %+v", e.lastShown(ix.ID))
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("agent-supervised worker permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("agent-supervised worker permission recorded category-0 bugs: %+v", tally.Bugs)
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("self_target_reviewer_closes_unanswered_without_owner_push", func(t *testing.T) {
		e := newRouteEnv(t, nil, false)
		// Configure Main without a BackgroundSupervisor and with no machine available to start one.
		e.settle()
		e.f.mu.Lock()
		e.f.hello.Assistant.MachineID = ""
		e.f.mu.Unlock()
		setSettings(t, e.s, func(v *Settings) {
			v.Main = "conv1"
			v.BackgroundSupervisor = ""
			v.MachineID = ""
		})
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_self_target_perm", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "Read", Summary: "/tmp/file.txt",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := e.s.waitInteraction(context.Background(), ix)
			done <- r
		}()
		res := answerOf(t, done)
		e.settle()

		if !res.Dismiss || res.Reason != "internal_reviewer_unavailable" {
			t.Fatalf("self-targeted permission without reviewer resolved as %+v, want Dismiss(internal_reviewer_unavailable)", res)
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("self-targeted permission pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("self-targeted permission recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}

// Path 8 (#18719 / #20947): An ordinary non-six-class tool permission raised in an owner-started
// turn on a supervising conversation stays immediately answerable by the owner in the app
// (!Delegating, not routed to a reviewer) with 0 phone pushes and 0 category-0 ledger bugs,
// while six-class permissions keep their classified phone push.
func TestInteractiveOwnerStartedSupervisorPermissionStaysInAppNoPush(t *testing.T) {
	for _, source := range []string{"conv1", "lead1", "bg1"} {
		t.Run(source+"_ordinary_in_app_no_push", func(t *testing.T) {
			e := selfSupervisionEnv(t, ownerInput())
			ix := selfPermission("ix_owner_sup_inapp_"+source, source)
			done := e.raise(ix)
			waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
			e.settle()

			if e.lastShown(ix.ID).Delegating {
				t.Fatal("owner-started supervisor permission should not be delegating")
			}
			if n := e.pushesOf(ix.ID); n != 0 {
				t.Fatalf("owner-started supervisor ordinary permission pushed %d times, want 0", n)
			}
			if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
				t.Fatalf("owner-started supervisor ordinary permission recorded category-0 bugs: %+v", tally.Bugs)
			}
			allow := true
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, done); !got.UserAllowed() {
				t.Fatalf("owner answer = %+v, want UserAllowed", got)
			}
		})
	}

	t.Run("six_class_outward_still_pushes_classified", func(t *testing.T) {
		e := selfSupervisionEnv(t, ownerInput())
		ix := selfPermission("ix_owner_sup_outward", "conv1")
		ix.ToolName = "mail_send"
		ix.OutwardWrite = true
		done := e.raise(ix)
		waitFor(t, "six-class outward permission pushed", func() bool { return e.pushesOf(ix.ID) == 1 })
		waitFor(t, "six-class outward recorded as outbound_write", func() bool {
			return cardsToday(t, e.s)[cardOutboundWrite].N == 1
		})
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("six-class outward permission recorded category-0 bugs: %+v", tally.Bugs)
		}
		allow := false
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// Path 9 (#17771 / #20947): An ordinary non-six-class tool permission in an interactive Assistant
// side conversation stays immediately answerable in the app (!Delegating, interaction_answer
// refused for other conversations) with 0 phone pushes and 0 category-0 ledger bugs.
func TestInteractiveSideChatPermissionStaysInAppNoPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	side := proto.Session{SessionID: "side-conv-inapp", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusWorking}
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		side,
	}
	e.f.known["side-conv-inapp"] = true
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)

	ix := askPermission("ix_side_inapp", "side-conv-inapp")
	ix.MachineID = "server"
	ix.ToolInput = json.RawMessage(`{"command":"ls -la"}`)
	done := e.raise(ix)
	waitFor(t, "side-chat card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
	e.settle()

	if e.lastShown(ix.ID).Delegating {
		t.Fatal("interactive side-chat permission should not be delegating")
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("interactive side-chat ordinary permission pushed %d times, want 0", n)
	}
	if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
		t.Fatalf("interactive side-chat permission recorded category-0 bugs: %+v", tally.Bugs)
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
		"machine": "server", "session_id": "side-conv-inapp", "interaction_id": ix.ID, "allow": true,
	}); err == nil {
		t.Fatal("conv1 answered interactive side-chat permission")
	}

	allow := true
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, done); !got.UserAllowed() {
		t.Fatalf("owner answer = %+v, want UserAllowed", got)
	}
}

// Owner-started interactive turns in supervising conversations (such as Persona main chat) keep
// non-six-class device_control approval cards immediately answerable in-app (Delegating=false,
// 0 phone pushes, supervisor interaction_answer Allow refused), while unattended main-chat
// device_control calls continue routing to the background supervisor.
func TestInteractiveDeviceControlPermissionStaysInAppNoPush(t *testing.T) {
	t.Run("owner_started_main_turn_computer_run_not_delegated", func(t *testing.T) {
		e := selfSupervisionEnv(t, ownerInput())
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_dc_owner_main", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "computer_run", SessionTitle: "Persona", Cwd: assistantHome,
			Summary:   `Allow operating "com.microsoft.edgemac" on "Mac"?`,
			ToolInput: json.RawMessage(`{"machine":"mac","script":"const app = await cua.getApp(\"com.microsoft.edgemac\"); await app.getAXState();"}`),
			CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
		}
		done := e.raise(ix)
		waitFor(t, "device_control card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
		e.settle()

		if shown := e.lastShown(ix.ID); shown.Delegating {
			t.Fatalf("interactive owner-started device_control card should not be delegating: %+v", shown)
		}
		if hasRelayFrom(e.s, "bg1", cardDeviceControl, "interaction_id="+ix.ID) {
			t.Fatal("interactive owner-started device_control card was relayed to bg1")
		}
		if n := e.pushesOf(ix.ID); n != 0 {
			t.Fatalf("interactive owner-started device_control card pushed %d times, want 0", n)
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardDeviceControl] != 0 {
			t.Fatalf("interactive owner-started device_control card recorded category-0 bugs: %+v", tally.Bugs)
		}
		if _, err := runJSON(t, e.s, "bg1", "interaction_answer", map[string]any{
			"machine": "server", "session_id": "conv1", "interaction_id": ix.ID, "allow": true, "reason": "try bg allow",
		}); err == nil {
			t.Fatal("bg1 was allowed to approve an owner-started interactive device_control card")
		}

		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		if got := answerOf(t, done); !got.UserAllowed() {
			t.Fatalf("owner answer = %+v, want UserAllowed", got)
		}
	})

	t.Run("unattended_main_turn_computer_run_still_routes_to_bg", func(t *testing.T) {
		e := selfSupervisionEnv(t, supervisionInput())
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_dc_bg_main", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxPermission, ToolName: "computer_run", SessionTitle: "Persona", Cwd: assistantHome,
			Summary:   `Allow operating "Calculator" on "Mac"?`,
			ToolInput: json.RawMessage(`{"machine":"mac","steps":[{"click":{"app":"Calculator","name":"7"}}]}`),
			CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
		}
		done := e.raise(ix)
		waitFor(t, "unattended main device_control relayed to bg1", func() bool {
			// The relay can be delivered and retired from the queue before the first look; the route's
			// delivered flag stays set, so accept it as evidence too (#27846).
			return hasRelayFrom(e.s, "bg1", cardDeviceControl, "interaction_id="+ix.ID) ||
				relayRouteDelivered(e.s, ix.ID, "bg1")
		})
		if shown := e.lastShown(ix.ID); !shown.Delegating {
			t.Fatalf("unattended main device_control card should be delegating while bg1 holds it: %+v", shown)
		}
		if _, err := runJSON(t, e.s, "bg1", "interaction_answer", map[string]any{
			"machine": "server", "session_id": "conv1", "interaction_id": ix.ID, "allow": true, "reason": "approved",
		}); err != nil {
			t.Fatalf("bg1 could not approve unattended main device_control card: %v", err)
		}
		if got := answerOf(t, done); got.Allow == nil || !*got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("bg1 answer = %+v, want assistant allow", got)
		}
	})
}

// Path 10 (#12645 / #20947): A non-six-class write permission in a non-main interactive Assistant
// conversation with direct channel ask (larkModule().AskWanted) still posts the direct channel card
// and stays immediately answerable in the app, with 0 phone pushes and 0 category-0 ledger bugs.
func TestFeishuDirectNonSixClassPermissionPostsDirectCardWithoutPhonePush(t *testing.T) {
	needsLarkLayer(t)
	ft := newMirrorFleetTest(t)
	ft.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, AllCards: false}}, nil
	})
	ft.f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return map[string]any{"message_id": "om_direct_inapp"}, nil
	})

	ix := mirrorTestCard("ix_direct_non_six_class")
	ix.OutwardWrite = false
	ix.DecisionClass = ""
	ix.ToolName = "Write"
	ix.ToolInput = json.RawMessage(`{"file_path":"/tmp/local.txt","content":"ok"}`)
	ix.WriteOperation = false
	ctx := context.Background()
	if ft.s.inputCardSource(ix, false) != cardAgentPermission {
		t.Fatalf("fixture source = %q, want %q", ft.s.inputCardSource(ix, false), cardAgentPermission)
	}
	if !ft.s.nonMainAssistantPermission(ctx, ix) || !ft.s.feishuCardWanted(ctx, ix) {
		t.Fatal("fixture is not an eligible direct write approval")
	}

	ready := make(chan error, 1)
	returned := make(chan error, 1)
	go func() {
		_, err := ft.s.waitInteractionReadyResult(ctx, ix, nil, ready)
		returned <- err
	}()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ft.s.resolve(ix.ID, proto.Resolution{Dismiss: true})
		<-returned
	})

	waitFor(t, "direct channel card posted", func() bool {
		return len(ft.f.appParams(AppFeishu, FeishuPost)) == 1
	})
	settleService(t, ft.s)

	if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 0 {
		t.Fatalf("direct non-six-class write approval pushed phone %d times, want 0", len(got))
	}
	if tally := todayLedgerTally(t, ft.s); tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
		t.Fatalf("direct non-six-class write approval recorded category-0 bugs: %+v", tally.Bugs)
	}
}

// Path 11 (#20354 / #20947): With Settings.AgentCardsToOwner enabled, ordinary Agent cards pushed
// directly to the owner (on initial announcement and on releaseOwnerAgentCards) record under their
// dedicated subscribed source (category 7, cardCatSubscribed) with 0 category-0 ledger bugs, while
// genuine six-class cards retain their six-class sources and cardAgentPermission stays cardCatNone.
func TestAgentCardsToOwnerRecordsSubscribedSourceAndKeepsSixClasses(t *testing.T) {
	if got := cardCategoryOf(cardAgentPermission); got != cardCatNone {
		t.Fatalf("cardCategoryOf(cardAgentPermission) = %d, want %d (unchanged)", got, cardCatNone)
	}

	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	// 1. Hold an ordinary permission under lead1 while switch is off, then release it by turning switch on.
	heldPerm := proto.Interaction{
		ID: "ix_owner_optin_released", MachineID: "mac", SessionID: "worker-1",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "go test ./...",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	heldDone := e.raise(heldPerm)
	waitFor(t, "held permission routed to lead1", func() bool {
		got, ok := e.shown(heldPerm.ID)
		return ok && got.Delegating
	})

	cardsToOwner(t, e.s, true)
	e.s.settingsChanged(context.Background())
	waitFor(t, "released permission pushed to owner", func() bool { return e.pushesOf(heldPerm.ID) == 1 })

	// 2. Announce new ordinary permission, question, and plan from ordinary Agents with switch on.
	newPerm := proto.Interaction{
		ID: "ix_owner_optin_perm", MachineID: "mac", SessionID: "worker-2",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	newPermDone := e.raise(newPerm)
	waitFor(t, "new opt-in permission pushed", func() bool { return e.pushesOf(newPerm.ID) == 1 })

	newQ := askQuestion("ix_owner_optin_q", "worker-1")
	newQDone := e.raise(newQ)
	waitFor(t, "new opt-in question pushed", func() bool { return e.pushesOf(newQ.ID) == 1 })

	// 3. Genuine six-class card (delete via nodeInteraction) keeps its six-class source (owner_irreversible, kind 5).
	sixClass := proto.Interaction{
		ID: "ix_owner_optin_delete", MachineID: "mac", SessionID: "worker-2",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete archived data permanently",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	sixDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.nodeInteraction(context.Background(), sixClass)
		sixDone <- r
	}()
	waitFor(t, "six-class permission pushed", func() bool { return e.pushesOf(sixClass.ID) == 1 })

	waitFor(t, "opt-in subscribed source recorded 3 times", func() bool {
		return cardsToday(t, e.s)[cardAgentCardsToOwner].N == 3
	})
	waitFor(t, "six-class irreversible source recorded", func() bool {
		return cardsToday(t, e.s)[cardOwnerIrreversible].N == 1
	})
	e.settle()

	tally := todayLedgerTally(t, e.s)
	if tally.ByKind[cardCatNone] != 0 || len(tally.Bugs) != 0 {
		t.Fatalf("AgentCardsToOwner produced category-0 bugs: %+v", tally.Bugs)
	}
	if tally.ByKind[cardCatSubscribed] != 3 || tally.BySource[cardCatSubscribed][cardAgentCardsToOwner] != 3 {
		t.Fatalf("AgentCardsToOwner subscribed tally = %+v, want 3 agent_cards_to_owner in category 7", tally)
	}
	if tally.ByKind[cardCatIrreversible] != 1 || tally.BySource[cardCatIrreversible][cardOwnerIrreversible] != 1 {
		t.Fatalf("six-class irreversible tally = %+v, want 1 owner_irreversible in category 5", tally)
	}

	allow := true
	for _, pair := range []struct {
		id string
		ch <-chan proto.Resolution
	}{
		{heldPerm.ID, heldDone}, {newPerm.ID, newPermDone}, {newQ.ID, newQDone}, {sixClass.ID, sixDone},
	} {
		if err := e.s.resolve(pair.id, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, pair.ch)
	}
}
