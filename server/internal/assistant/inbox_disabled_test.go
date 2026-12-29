//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func disabledTwinItem(h *inboxHub, id, handling, agent, session string) *InboxItem {
	now := time.Now().UTC()
	retry := now.Add(time.Hour)
	it := &InboxItem{ID: id, Source: "example", Kind: KindDM, Tier: TierAction, Title: "Example request",
		Last: "1", TriagedAt: "1", Context: "Please review this request", UpdatedAt: now,
		Agent: &InboxAgent{State: agent, MachineID: "server", SessionID: session, Of: "1", StartedAt: &now,
			Wake: true, Back: HandlingWaiting, RetryAfter: &retry,
			Pending: []inboxNote{{Name: prompts.NoteNewMessages, Context: "Please review this request"}}}}
	if handling != "" {
		it.Handling = &InboxHandling{Owner: HandlingOwner, State: handling, MachineID: "server", SessionID: session, Since: &now}
	}
	h.Service.inbox.look().Items()[id] = it
	return it
}

func checkTwinReleased(t *testing.T, it *InboxItem, lang i18n.Lang) {
	t.Helper()
	want := i18n.T(lang, "assistant-inbox_agent.disabled")
	if want == "assistant-inbox_agent.disabled" || want == "" {
		t.Fatal("the disabled reason is missing from the catalog")
	}
	if !it.Open() || it.Section() != StatusAction || it.Handled() || it.Handling == nil ||
		it.Handling.State != HandlingFailed || it.Handling.Error != want || it.Suggestion != nil {
		t.Fatalf("item was not returned to Needs you: status=%s handling=%+v suggestion=%+v", it.Section(), it.Handling, it.Suggestion)
	}
	if a := it.Agent; a != nil && (a.State != AgentFailed || a.Error != want || len(a.Pending) != 0 || a.Wake || a.Back != "" || a.RetryAfter != nil) {
		t.Fatalf("disabled twin kept queued work: %+v", a)
	}
	if len(it.Chain) == 0 || it.Chain[len(it.Chain)-1].Kind != ChainFailed || it.Chain[len(it.Chain)-1].Detail != want {
		t.Fatalf("missing explanation in the handling chain: %+v", it.Chain)
	}
}

func checkNoTwinWork(t *testing.T, h *inboxHub) {
	t.Helper()
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if h.f.made != 0 || len(h.f.agentSent) != 0 {
		t.Fatalf("disabled twin dispatched work: starts=%d messages=%v", h.f.made, h.f.agentSent)
	}
}

func TestInboxTwinSwitchInvalidatesCacheAndReleasesWhilePassIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := agentHub(t)
		ctx := t.Context()
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		if !h.Service.inboxConfig(ctx).Agent.Enabled {
			t.Fatal("test did not cache an enabled switch")
		}
		it := disabledTwinItem(h, "working", HandlingLooking, AgentRunning, "running-session")
		// Persist the change without invalidating the service cache. The manager's notification does that.
		h.in.mu.Lock()
		h.in.cfg.Agent.Enabled = false
		h.in.mu.Unlock()
		h.Service.inbox.handing.Lock()
		defer h.Service.inbox.handing.Unlock()
		if _, err := h.Service.inboxTwinChangedCall(ctx, assistantwire.InboxTwinChanged{Enabled: false}); err != nil {
			t.Fatal(err)
		}
		checkTwinReleased(t, it, i18n.Default)
		if got := h.Service.inboxConfig(ctx); got.Agent.Enabled || !h.st.saved(it.ID) || !h.Service.inbox.handAgain.Load() {
			t.Fatalf("did not refresh, persist and schedule a handling pass: enabled=%v saved=%v scheduled=%v",
				got.Agent.Enabled, h.st.saved(it.ID), h.Service.inbox.handAgain.Load())
		}
		synctest.Wait()
		if !changedTo(h, it.ID) {
			t.Fatalf("the release of %s was not announced", it.ID)
		}
		// This row still holds an old start reservation. The final configuration read must refuse the start.
		pending := disabledTwinItem(h, "pending", HandlingLooking, AgentRunning, "")
		if _, _, err := h.Service.startInboxAgent(ctx, InboxAgentConfig{Enabled: true, Machine: "server"}, pending, "Inspect this request"); !errors.Is(err, errInboxStartAuthorization) {
			t.Fatalf("an old start crossed the switch: %v", err)
		}
		checkNoTwinWork(t, h)
	})
}

// The normal background entry point must settle existing work even with the switch off.
func TestInboxDisabledReleasesAgents(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := agentHub(t)
				h.f.hello.Locale = string(lang)
				h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
				var items []*InboxItem
				for _, tc := range []struct{ id, handling, agent, session string }{
					{"queued", HandlingLooking, AgentQueued, ""},
					{"running", HandlingLooking, AgentRunning, "running-session"},
					{"delegated", HandlingAgent, AgentRunning, "delegated-session"},
					{"starting", HandlingLooking, AgentRunning, ""},
					{"legacy-queued", "", AgentQueued, ""},
					{"legacy-running", "", AgentRunning, "legacy-session"},
				} {
					items = append(items, disabledTwinItem(h, tc.id, tc.handling, tc.agent, tc.session))
				}
				// A partial stored item still has to leave Working without an Agent record.
				orphan := disabledTwinItem(h, "orphan", HandlingLooking, AgentRunning, "")
				orphan.Agent = nil
				items = append(items, orphan)
				fresh := &InboxItem{ID: "fresh", Source: "example", Kind: KindDM, Tier: TierAction, Last: "1", TriagedAt: "1",
					Context: "A new request", UpdatedAt: time.Now()}
				h.Service.inbox.look().Items()[fresh.ID] = fresh

				h.Service.handInbox(context.Background())
				synctest.Wait()
				before := map[string]string{}
				for _, it := range items {
					checkTwinReleased(t, it, lang)
					if !h.st.saved(it.ID) || !changedTo(h, it.ID) {
						t.Fatalf("release of %s was not saved and announced", it.ID)
					}
					before[it.ID] = stateOf(h, it)
				}
				if fresh.Agent != nil || fresh.Handling != nil {
					t.Fatal("a new item was promoted with the twin disabled")
				}
				h.Service.handPass(context.Background())
				for _, it := range items {
					if got := stateOf(h, it); got != before[it.ID] {
						t.Fatalf("a repeated disabled pass changed %s again", it.ID)
					}
				}
				checkNoTwinWork(t, h)

				// The released state, including cleared pending notes, survives a manager restart.
				reloaded := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
				if err := reloaded.inboxReady(context.Background()); err != nil {
					t.Fatal(err)
				}
				for _, it := range items {
					got := reloaded.inbox.look().Items()[it.ID]
					if got == nil {
						t.Fatalf("%s was lost on reload", it.ID)
					}
					checkTwinReleased(t, got, lang)
				}
			})
		})
	}
}

// Re-enabling the twin resumes only work that its off transition interrupted. The marker and the single resume survive
// reload; repeated enabled passes and genuine failures do not produce another turn (#11219).
func TestInboxReenabledResumesOnlyDisabledInterruption(t *testing.T) {
	for _, tc := range []struct {
		name, handling, agent, session string
	}{
		{name: "queued", handling: HandlingLooking, agent: AgentQueued},
		{name: "running", handling: HandlingLooking, agent: AgentRunning, session: "existing-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := agentHub(t)
			it := disabledTwinItem(h, "interrupted", tc.handling, tc.agent, tc.session)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
			h.Service.handPass(context.Background())
			checkTwinReleased(t, it, i18n.Default)
			if it.Agent == nil || !it.Agent.InterruptedByDisable {
				t.Fatalf("the off transition did not mark its interruption: %+v", it.Agent)
			}
			before := inboxProcessingStarts(h) + len(h.f.sentToAgents())
			h.Service.handPass(context.Background())
			if got := inboxProcessingStarts(h) + len(h.f.sentToAgents()); got != before {
				t.Fatalf("disabled pass started work: %d -> %d", before, got)
			}

			reloaded := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
			if err := reloaded.inboxReady(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := reloaded.inbox.look().Items()[it.ID]
			if got == nil {
				t.Fatal("the interrupted item was lost on reload")
			}
			checkTwinReleased(t, got, i18n.Default)
			if got.Agent == nil || !got.Agent.InterruptedByDisable {
				t.Fatalf("the interruption marker was lost on reload: %+v", got.Agent)
			}
			if listed := got.Listed(); listed.Agent == nil || listed.Agent.InterruptedByDisable {
				t.Fatalf("the internal interruption marker escaped into the listed item: %+v", listed.Agent)
			}
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			reloaded.inbox.cfgMu.Lock()
			reloaded.inbox.cfgAt = time.Time{}
			reloaded.inbox.cfgMu.Unlock()
			reloaded.handPass(context.Background())
			got = reloaded.inbox.look().Items()[it.ID]
			if got.Handling == nil || got.Handling.State != HandlingLooking {
				t.Fatalf("re-enabled twin did not resume its interrupted item: %+v", got.Handling)
			}
			resumed := inboxProcessingStarts(h) + len(h.f.sentToAgents())
			if resumed != before+1 {
				t.Fatalf("re-enabled twin produced %d work items, want exactly one", resumed-before)
			}
			reloaded.handPass(context.Background())
			if got := inboxProcessingStarts(h) + len(h.f.sentToAgents()); got != resumed {
				t.Fatalf("a repeated enabled pass duplicated the resume: %d -> %d", resumed, got)
			}

			now := time.Now().UTC()
			genuine := &InboxItem{ID: "genuine-failure", Source: "example", Kind: KindDM, Tier: TierAction,
				Last: "1", TriagedAt: "1", Context: "Please review this request", UpdatedAt: now,
				Agent:    &InboxAgent{State: AgentRunning, MachineID: "server", SessionID: "failed-session", Of: "1", StartedAt: &now},
				Handling: &InboxHandling{Owner: HandlingOwner, State: HandlingLooking, MachineID: "server", SessionID: "failed-session", Since: &now}}
			reloaded.inbox.Hold()
			reloaded.inbox.look().Items()[genuine.ID] = genuine
			reloaded.inbox.FailHandlingLocked(genuine, "a genuine processing failure", now)
			reloaded.inbox.Release()
			reloaded.handPass(context.Background())
			if genuine.Handling == nil || genuine.Handling.State != HandlingFailed {
				t.Fatalf("a genuine failure was resumed: %+v", genuine.Handling)
			}
			if got := inboxProcessingStarts(h) + len(h.f.sentToAgents()); got != resumed {
				t.Fatalf("a genuine failure produced more work: %d -> %d", resumed, got)
			}
		})
	}
}

func TestInboxReenabledKeepsFailureAfterDisabledInterruption(t *testing.T) {
	h := agentHub(t)
	it := disabledTwinItem(h, "interrupted-then-failed", HandlingLooking, AgentRunning, "existing-session")
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	h.Service.handPass(context.Background())
	checkTwinReleased(t, it, i18n.Default)
	h.Service.inbox.Hold()
	h.Service.inbox.FailHandlingLocked(it, "a later genuine processing failure", time.Now())
	h.Service.inbox.Release()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	h.Service.handPass(context.Background())
	if it.Handling == nil || it.Handling.State != HandlingFailed || it.Handling.Error != "a later genuine processing failure" {
		t.Fatalf("a genuine failure after the off transition was resumed: %+v", it.Handling)
	}
	checkNoTwinWork(t, h)
}

func TestInboxReenabledDoesNotResumeClosedInterruption(t *testing.T) {
	h := agentHub(t)
	it := disabledTwinItem(h, "closed-interruption", HandlingLooking, AgentRunning, "existing-session")
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	h.Service.handPass(context.Background())
	checkTwinReleased(t, it, i18n.Default)
	h.Service.inbox.Hold()
	h.Service.inbox.CloseHandling(it, "user", time.Now())
	h.Service.inbox.Release()
	if !it.Open() || it.Handling == nil || it.Handling.State != HandlingDone {
		t.Fatalf("the close fixture did not leave a settled open item: %+v", it.Handling)
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	h.Service.handPass(context.Background())
	if !it.Open() || it.Handling == nil || it.Handling.State != HandlingDone {
		t.Fatalf("a settled item resumed after re-enable: %+v", it.Handling)
	}
	checkNoTwinWork(t, h)
}

func TestInboxReenabledInstructionConsumesInterruption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := agentHub(t)
		it := disabledTwinItem(h, "interrupted", HandlingLooking, AgentRunning, "existing-session")
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
		h.Service.handPass(context.Background())
		checkTwinReleased(t, it, i18n.Default)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		words := "Continue with the deadline first"
		if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 0, Action: suggestInstruct, Text: &words}, true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		sent := h.f.sentToAgents()
		if len(sent) != 1 || !strings.Contains(sent[0], words) {
			t.Fatalf("one explicit instruction produced %d processing deliveries: %q", len(sent), sent)
		}
		h.Service.handPass(context.Background())
		synctest.Wait()
		if got := len(h.f.sentToAgents()); got != 1 {
			t.Fatalf("the next enabled pass duplicated the explicit resume: %d deliveries", got)
		}
	})
}

func TestInboxDisabledPreservesSettledItems(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	waiting := disabledTwinItem(h, "waiting", HandlingWaiting, AgentSkipped, "waiting-session")
	done := disabledTwinItem(h, "done", HandlingDone, AgentSkipped, "done-session")
	now := time.Now().UTC()
	done.DoneAt, done.DoneBy = &now, "user"
	suggestion := disabledTwinItem(h, "suggestion", HandlingDone, AgentDrafted, "suggestion-session")
	suggestion.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Please send the details", At: now}
	suggestion.Agent.Draft = suggestion.Suggestion.Text
	failed := disabledTwinItem(h, "failed", HandlingFailed, AgentFailed, "failed-session")
	failed.Handling.Error, failed.Agent.Error = "a genuine processing failure", "a genuine processing failure"
	checkSettled := func() {
		if waiting.Handling.State != HandlingWaiting || waiting.Section() != StatusWorking || !waiting.Open() {
			t.Fatalf("an already confirmed action changed: %+v", waiting)
		}
		if done.Open() || done.Handling.State != HandlingDone || done.DoneBy != "user" {
			t.Fatalf("a filed item was reopened: %+v", done)
		}
		if suggestion.Suggestion == nil || suggestion.Suggestion.Text != "Please send the details" || suggestion.Agent.Draft != suggestion.Suggestion.Text ||
			suggestion.Handling.State != HandlingDone || suggestion.Section() != StatusAction {
			t.Fatalf("an existing suggestion was discarded: %+v", suggestion)
		}
		if failed.Handling.State != HandlingFailed || failed.Handling.Error != "a genuine processing failure" {
			t.Fatalf("a genuine failure was resumed: %+v", failed.Handling)
		}
		for _, it := range []*InboxItem{waiting, done, suggestion, failed} {
			if len(it.Agent.Pending) != 0 || it.Agent.Wake || it.Agent.Back != "" || it.Agent.RetryAfter != nil {
				t.Fatalf("settled item %s retained pending work: %+v", it.ID, it.Agent)
			}
		}
		checkNoTwinWork(t, h)
	}
	h.Service.handPass(context.Background())
	checkSettled()
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	h.Service.handPass(context.Background())
	checkSettled()
}

func TestInboxDisabledSuggestionActions(t *testing.T) {
	for _, session := range []string{"", "existing-session"} {
		for _, action := range []string{suggestReject, suggestInstruct, "handback"} {
			t.Run(session+"/"+action, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := agentHub(t)
					h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
					it := disabledTwinItem(h, "suggestion", HandlingDone, AgentDrafted, session)
					it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Please send the details", At: time.Now()}
					words := "Ask for the deadline first"
					in := suggestionReq{Version: 1, Action: action}
					kind := ChainRejected
					if action == suggestInstruct {
						in.Text, kind = &words, ChainInstructed
					}
					if action == "handback" {
						in.Action, it.Suggestion.Handback, kind = suggestConfirm, true, ChainConfirmed
					}
					out, err := h.Service.actOnSuggestion(context.Background(), it.ID, in, true)
					if err != nil {
						t.Fatal(err)
					}
					checkTwinReleased(t, &out, i18n.Default)
					if len(out.Chain) < 2 || out.Chain[len(out.Chain)-2].Kind != kind {
						t.Fatalf("the user's action was not recorded: %+v", out.Chain)
					}
					synctest.Wait()
					checkTwinReleased(t, it, i18n.Default)
					checkNoTwinWork(t, h)
					h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
					h.Service.handPass(context.Background())
					synctest.Wait()
					checkTwinReleased(t, it, i18n.Default)
					checkNoTwinWork(t, h)
				})
			})
		}
	}
}

func TestInboxDisabledDeliveryAndRollback(t *testing.T) {
	for _, path := range []string{"pass", "delivery"} {
		t.Run(path, func(t *testing.T) {
			h, st := newBulkFailHub(t)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
			it := disabledTwinItem(h, "item", HandlingLooking, AgentRunning, "existing-session")
			before := stateOf(h, it)
			run := func() {
				if path == "delivery" {
					h.Service.deliverNotes(context.Background(), it)
				} else {
					h.Service.handPass(context.Background())
				}
			}
			st.failAll = true
			run()
			if stateOf(h, it) != before || changedTo(h, it.ID) || st.hasRow(it.ID) {
				t.Fatal("a failed release was kept or announced")
			}
			checkNoTwinWork(t, h)
			st.failAll = false
			run()
			checkTwinReleased(t, it, i18n.Default)
			if !st.hasRow(it.ID) || !changedTo(h, it.ID) {
				t.Fatal("the next release did not persist and announce the item")
			}
			checkNoTwinWork(t, h)
		})
	}
}

func TestInboxDisabledSuggestionWriteFailure(t *testing.T) {
	h, st := newBulkFailHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	it := disabledTwinItem(h, "suggestion", HandlingDone, AgentDrafted, "existing-session")
	it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Please send the details", At: time.Now()}
	before := stateOf(h, it)
	st.failAll = true
	in := suggestionReq{Version: 1, Action: suggestReject}
	if _, err := h.Service.actOnSuggestion(context.Background(), it.ID, in, true); !errors.Is(err, errInboxNotPersisted) {
		t.Fatalf("failed release returned %v, want a persistence error", err)
	}
	if stateOf(h, it) != before || changedTo(h, it.ID) {
		t.Fatal("the rejected suggestion was lost despite its failed write")
	}
	st.failAll = false
	out, err := h.Service.actOnSuggestion(context.Background(), it.ID, in, true)
	if err != nil {
		t.Fatal(err)
	}
	checkTwinReleased(t, &out, i18n.Default)
	checkNoTwinWork(t, h)
}

func TestInboxDisabledLateAgentStart(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	it := disabledTwinItem(h, "item", HandlingLooking, AgentRunning, "parent-session")
	ctx := context.Background()
	h.Service.handPass(ctx)
	checkTwinReleased(t, it, i18n.Default)
	h.Service.inboxAgentStarted(ctx, "parent-session", "server", "child-session", "Inspect the request")
	if it.Handling.State != HandlingFailed || it.Section() != StatusAction || it.Handled() || it.Agent.State != AgentFailed {
		t.Fatalf("a late sub-session start resumed the disabled twin: %+v", it.Handling)
	}
	entry := it.Chain[len(it.Chain)-1]
	if entry.Kind != ChainAgent || entry.Link == nil || entry.Link.SessionID != "child-session" {
		t.Fatalf("the started sub-session lost its history link: %+v", entry)
	}
	checkNoTwinWork(t, h)
}

func TestInboxDisabledConfirmAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := agentHub(t)
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
		it := disabledTwinItem(h, "item", HandlingDone, AgentSkipped, "parent-session")
		it.Suggestion = &InboxSuggestion{Version: 1, Kind: SuggestAgent, Text: "Inspect the request", At: time.Now(),
			MachineID: "server", Cwd: "/code/example"}
		out, err := h.Service.actOnSuggestion(context.Background(), it.ID, suggestionReq{Version: 1, Action: suggestConfirm}, true)
		if err != nil {
			t.Fatal(err)
		}
		checkTwinReleased(t, &out, i18n.Default)
		synctest.Wait()
		h.f.mu.Lock()
		starts := len(h.f.starts)
		h.f.mu.Unlock()
		if starts != 1 {
			t.Fatalf("the explicitly confirmed Agent started %d times, want 1", starts)
		}
		checkNoTwinWork(t, h)
		linked := false
		for _, entry := range it.Chain {
			if entry.Kind == ChainAgent && entry.Link != nil && entry.Link.SessionID != "" {
				linked = true
			}
		}
		if !linked {
			t.Fatal("the confirmed Agent has no link in the item's history")
		}
		h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
		h.Service.handPass(context.Background())
		synctest.Wait()
		checkTwinReleased(t, it, i18n.Default)
		checkNoTwinWork(t, h)
		h.f.mu.Lock()
		starts = len(h.f.starts)
		h.f.mu.Unlock()
		if starts != 1 {
			t.Fatalf("re-enabling started another Agent: %d", starts)
		}
	})
}

func TestInboxDisabledNewMessagesRetriage(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	it := disabledTwinItem(h, "item", HandlingLooking, AgentRunning, "parent-session")
	h.Service.handPass(context.Background())
	checkTwinReleased(t, it, i18n.Default)
	model, client := newTriageModel(t, "ok", `{"tier":"fyi","summary":"No response needed","reason":"Informational update"}`)
	h.in.setModel(client)
	h.Service.inbox.Hold()
	it.Last, it.Context = "2", "The request has already been resolved"
	it.TitleBy, it.Summary = TitleByAssistant, "Waiting for an answer"
	h.Service.inbox.Release()
	h.Service.triageInbox(context.Background())
	// triageInbox takes this lock before returning and releases it after saving the result.
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock()
	h.Service.inbox.handing.Lock()
	h.Service.inbox.handing.Unlock()
	if len(model.asked()) != 1 || it.TriagedAt != "2" || it.Tier != TierFYI || it.Summary != "No response needed" {
		t.Fatalf("new messages did not retriage after release: calls=%d item=%+v", len(model.asked()), it)
	}
	checkNoTwinWork(t, h)
}

func TestInboxOrphanedSuggestionRetriagesNewMessages(t *testing.T) {
	model, client := newTriageModel(t, "ok", `{"tier":"fyi","summary":"The date is confirmed","reason":"Informational update"}`)
	h := agentHub(t)
	h.in.setModel(client)
	it := actionItem("lark:f1:12", time.Now())
	draft := &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "When is the review?", SourceOf: record.SuggestionReplyTarget(it)}
	it.Suggestion, it.SuggestSeq, it.Summary = draft, draft.Version, "Ask for the date"
	it.Last, it.Context = "13", "The review is set for Tuesday"
	h.Service.inbox.look().Items()[it.ID] = it

	h.Service.triageInbox(context.Background())
	waitTriage(h)
	calls := model.asked()
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if len(calls) != 1 || !strings.Contains(calls[0].User, it.Context) || it.TriagedAt != it.Last ||
		it.Tier != TierFYI || it.Summary != "The date is confirmed" || it.Reason != "Informational update" || !h.st.saved(it.ID) {
		t.Fatalf("new activity was not triaged: calls=%d item=%+v", len(calls), it)
	}
	if it.Suggestion != draft || !record.ReplySuggestionTargetChanged(it, draft) {
		t.Fatalf("triage changed the old draft or its reply binding: %+v", it.Suggestion)
	}
}
