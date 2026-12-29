package turnresume

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ledgerOnly embeds the Ledger interface (nil) and overrides only the token
// edge DispatchValid calls, so it satisfies the interface without a full DB.
type ledgerOnly struct {
	Ledger
	check func(context.Context, string, string, string, string) (bool, error)
}

func (l *ledgerOnly) TurnResumeDispatchCurrent(ctx context.Context, _ db.TurnResumeFence, _ string) (bool, error) {
	return l.check(ctx, "", "", "", "")
}

func TestDispatchValidGuardsSegmentEpochAndToken(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{SegmentID: "seg-2", Epoch: 7}, token: "tok"}
	if DispatchValid(context.Background(), nil, d, "seg-2", 7) {
		t.Fatal("nil store must be invalid")
	}
	l := &ledgerOnly{check: func(context.Context, string, string, string, string) (bool, error) { return true, nil }}
	if !DispatchValid(context.Background(), l, d, "seg-2", 7) {
		t.Fatal("matching segment/epoch with valid token must pass")
	}
	if DispatchValid(context.Background(), l, d, "seg-9", 7) {
		t.Fatal("wrong segment must fail")
	}
	if DispatchValid(context.Background(), l, d, "seg-2", 8) {
		t.Fatal("wrong epoch must fail")
	}
	if DispatchValid(context.Background(), l, nil, "seg-2", 7) {
		t.Fatal("nil dispatch must fail")
	}
}

func TestConfigFingerprintEmptyConversation(t *testing.T) {
	// A conversation with no active segment has no route to fingerprint; the
	// helper must return nil deterministically rather than panic.
	c := &db.LogicalConversation{}
	if fp := turnConfigFingerprint(c); fp != nil {
		t.Fatalf("expected nil fingerprint without an active segment, got %d bytes", len(fp))
	}
}

func TestDispatchAccessors(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{ClientMsgID: "m1"}, token: "t"}
	if d.Fence().ClientMsgID != "m1" || d.Token() != "t" {
		t.Fatal("accessors did not return fence/token")
	}
	ctx := WithDispatch(context.Background(), d)
	if DispatchFrom(ctx) != d {
		t.Fatal("dispatch not carried by context")
	}
	if DispatchFrom(context.Background()) != nil {
		t.Fatal("missing dispatch must be nil")
	}
}

func TestResumeStallManualWaitsForLiveProcess(t *testing.T) {
	// A live or unclassifiable continuation must never be declared dead by the
	// 30s clock: the real incident marked a 16-minute model request manual at 30s.
	for _, state := range []string{
		proto.ExecutionRunning, proto.ExecutionStarting, proto.ExecutionUnknown, "",
	} {
		if resumeStallManual(state, 10*time.Minute) {
			t.Fatalf("state %q with a live/unknown process must not stall-manual", state)
		}
	}
	// A gone process still gets the grace window, then is handed to manual recovery.
	if resumeStallManual(proto.ExecutionStopped, 10*time.Second) {
		t.Fatal("stopped process inside the grace window must wait")
	}
	if !resumeStallManual(proto.ExecutionStopped, turnResumeStallAfterGone+time.Second) {
		t.Fatal("stopped process past the grace window must be manual")
	}
	if !resumeStallManual(proto.ExecutionOffline, turnResumeStallAfterGone+time.Second) {
		t.Fatal("offline process past the grace window must be manual")
	}
}

// A session-ending event is only a liveness signal. The transcript still has to
// prove a final answer before the durable turn can become done.
func TestSettleLedgerDoesNotSettleToolOnlyTurn(t *testing.T) {
	h := newResumeHarness()
	h.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1"})
	if row := h.row(); row.State == db.TurnDone || h.sends() != 0 {
		t.Fatalf("turn-end hint without answer: state=%s sends=%d", row.State, h.sends())
	}
	New(h.host).Sweep(t.Context(), time.Now())
	New(h.host).Sweep(t.Context(), time.Now())

	row := h.row()
	if row.State != db.TurnResuming {
		t.Fatalf("tool-only turn state = %q, want %q", row.State, db.TurnResuming)
	}
	if got := h.sends(); got != 1 {
		t.Fatalf("tool-only turn continuation sends = %d, want one", got)
	}
}

func TestFailedOwnerTurnDoesNotRecoverOnRestart(t *testing.T) {
	for _, tc := range []struct {
		name, words, kind string
	}{
		{"usage limit", "You've hit your session limit", proto.TurnErrorUsageLimit},
		{"API error", "API Error: upstream unavailable", proto.TurnErrorTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			now := time.Now()
			h.fs.rows[rapidOwnerID].CreatedAt = now.Add(-time.Minute)
			h.fs.rows[rapidOwnerID].UpdatedAt = now.Add(-time.Minute)
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, TurnError: tc.words, TurnErrorKind: tc.kind}
			h.fh.items = append(h.fh.items, proto.Item{ID: "failed#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: tc.words})

			h.comp.SettleLedger(t.Context(), "m1", h.fh.historyRow)
			if row := h.row(); row.State != db.TurnNeedsManual {
				t.Errorf("live manager did not settle the failure: state=%s", row.State)
			}
			New(h.host).Sweep(t.Context(), now)

			if row := h.row(); row.State != db.TurnNeedsManual || h.sends() != 0 || len(h.fh.restartNotices) != 0 {
				t.Fatalf("failed owner turn: state=%s sends=%d restart notices=%d", row.State, h.sends(), len(h.fh.restartNotices))
			}
		})
	}
}

// A message that joined the turn is recorded behind the error that ended it. It failed with the turn: a restart sends
// nothing for it, also when an older hub left it open (#41397).
func TestJoinedMessageOfAFailedTurnDoesNotRecoverOnRestart(t *testing.T) {
	for _, tc := range []struct {
		name, words, kind string
		live, queued      bool
		row               proto.Session
		state             string
		sends             int
	}{
		{name: "passing error, seen live", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", live: true, queued: true, state: db.TurnNeedsManual},
		{name: "used up quota, seen live", words: "You've hit your session limit", kind: proto.TurnErrorUsageLimit, live: true, queued: true, state: db.TurnNeedsManual},
		{name: "left open by an older hub", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", queued: true, state: db.TurnNeedsManual},
		{name: "a node that says the error only as the last words", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", queued: true,
			row: proto.Session{LastText: "API Error: stream error: stream ID 7; INTERNAL_ERROR; received from peer"}, state: db.TurnNeedsManual},
		{name: "a node that cuts a long error in the last words", words: "stream error: stream ID 7; INTERNAL_ERROR;\nreceived from peer " + strings.Repeat("while the model wrote ", 20), queued: true,
			row: proto.Session{LastText: "API Error: stream error: stream ID 7; INTERNAL_ERROR; received from peer " + strings.Repeat("while the model wrote ", 5) + "while…"}, state: db.TurnNeedsManual},
		{name: "a node that says only what kind of error it was", words: "You've hit your session limit", queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorUsageLimit}, state: db.TurnNeedsManual},
		{name: "only the kind of error, seen live", words: "You've hit your session limit", live: true, queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorUsageLimit}, state: db.TurnNeedsManual},
		{name: "only that it was a passing error, seen live", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", live: true, queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorTransient}, state: db.TurnResuming, sends: 1},
		{name: "a node that says only that it was a passing error", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorTransient}, state: db.TurnResuming, sends: 1},
		{name: "stopped, with the error's own words", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorStopped, TurnError: "stream error: stream ID 7; INTERNAL_ERROR; received from peer"}, state: db.TurnResuming, sends: 1},
		{name: "the turn was stopped after those last words", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorStopped, LastText: "API Error: stream error: stream ID 7; INTERNAL_ERROR; received from peer"}, state: db.TurnResuming, sends: 1},
		{name: "the runtime reports that it died with the restart", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", live: true, queued: true,
			row: proto.Session{TurnErrorKind: proto.TurnErrorStopped, TurnError: "the runtime exited (SIGTERM)"}, state: db.TurnResuming, sends: 1},
		{name: "the restart stopped it", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", live: true, queued: true,
			row: proto.Session{Capabilities: &proto.SessionCapabilities{StopCause: proto.StopRestart}}, state: db.TurnResuming, sends: 1},
		{name: "a turn of its own after the error", words: "stream error: stream ID 7; INTERNAL_ERROR; received from peer", state: db.TurnResuming, sends: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			now := time.Now()
			h.fs.rows[rapidOwnerID].CreatedAt = now.Add(-2 * time.Minute)
			h.fs.rows[rapidOwnerID].UpdatedAt = now.Add(-2 * time.Minute)
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Status: proto.StatusIdle, TurnError: tc.words, TurnErrorKind: tc.kind, Capabilities: tc.row.Capabilities}
			if tc.row.TurnError != "" || tc.row.LastText != "" || tc.row.TurnErrorKind != "" {
				h.fh.historyRow.TurnError, h.fh.historyRow.TurnErrorKind, h.fh.historyRow.LastText = tc.row.TurnError, tc.row.TurnErrorKind, tc.row.LastText
			}
			h.fh.items = []proto.Item{
				{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the build", ClientMsgID: "earlier", TS: now.Add(-10 * time.Minute)},
				{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "API Error: " + tc.words, IsError: true, TS: now.Add(-time.Minute)},
				{ID: "u1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: rapidOwnerID, Queued: tc.queued, TS: now.Add(-2 * time.Minute)},
			}
			if tc.live {
				h.comp.SettleLedger(t.Context(), "m1", h.fh.historyRow)
				if row := h.row(); (row.State == db.TurnNeedsManual) != (tc.state == db.TurnNeedsManual) {
					t.Errorf("the turn's end left the message %s", row.State)
				}
			}
			if !tc.live && tc.queued { // the hub does not list the conversation yet: nothing is decided
				open := h.row().State
				h.fh.historyOK = false
				New(h.host).Sweep(t.Context(), now)
				if row := h.row(); row.State != open || h.sends() != 0 {
					t.Fatalf("without the conversation's row: state=%s sends=%d", row.State, h.sends())
				}
				h.fh.historyOK = true
			}
			for range 2 {
				New(h.host).Sweep(t.Context(), now)
			}
			if row := h.row(); row.State != tc.state || h.sends() != tc.sends || len(h.fh.restartNotices) != 0 {
				t.Fatalf("state=%s sends=%d restart notices=%d", row.State, h.sends(), len(h.fh.restartNotices))
			}
		})
	}
}

// A joined message behind an error waits for its conversation to be listed, but not for good.
func TestJoinedMessageOfAnUnlistedConversationIsLetGo(t *testing.T) {
	for _, tc := range []struct {
		age   time.Duration
		state string
	}{{turnResumeNoticeAge - time.Hour, db.TurnPending}, {turnResumeNoticeAge + time.Hour, db.TurnNeedsManual}} {
		h := newResumeHarness()
		now := time.Now()
		sent := now.Add(-tc.age)
		h.fs.rows[rapidOwnerID].CreatedAt, h.fs.rows[rapidOwnerID].UpdatedAt = sent, sent
		h.fh.items = []proto.Item{
			{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the build", ClientMsgID: "earlier", TS: sent.Add(-time.Minute)},
			{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "API Error: 503 upstream", IsError: true, TS: sent},
			{ID: "u1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: rapidOwnerID, Queued: true, TS: sent},
		}
		New(h.host).Sweep(t.Context(), now)
		if row := h.row(); row.State != tc.state || h.sends() != 0 || len(h.fh.restartNotices) != 0 {
			t.Errorf("%s old: state=%s sends=%d restart notices=%d", tc.age, row.State, h.sends(), len(h.fh.restartNotices))
		}
	}
}

func TestRestartFailureEndStillAllowsRecovery(t *testing.T) {
	for _, mode := range []string{"manager cancelled", "restart stop cause", "runtime process killed", "failure belongs to another turn"} {
		t.Run(mode, func(t *testing.T) {
			h := newResumeHarness()
			now := time.Now()
			h.fs.rows[rapidOwnerID].CreatedAt = now.Add(-time.Minute)
			h.fs.rows[rapidOwnerID].UpdatedAt = now.Add(-time.Minute)
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{
				SessionID: "s1", Status: proto.StatusInterrupted, TurnError: "upstream unavailable", TurnErrorKind: proto.TurnErrorTransient,
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "manager cancelled":
				cancel()
			case "restart stop cause":
				h.fh.historyRow.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopRestart}
			case "runtime process killed":
				h.fh.historyRow.TurnError = "agy acp exited (SIGTERM)"
				h.fh.historyRow.TurnErrorKind = proto.TurnErrorStopped
			}
			failure := proto.Item{ID: "failed#0", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: "API Error: " + h.fh.historyRow.TurnError}
			if mode == "failure belongs to another turn" {
				failure.Seq = 9
				h.fh.items = append([]proto.Item{failure}, h.fh.items...)
			} else {
				h.fh.items = append(h.fh.items, failure)
			}

			h.comp.SettleLedger(ctx, "m1", h.fh.historyRow)
			if row := h.row(); row.State != db.TurnPending {
				t.Fatalf("shutdown or unrelated end settled the owner turn: state=%s", row.State)
			}
			for range 2 {
				New(h.host).Sweep(t.Context(), now)
			}
			if row := h.row(); row.State != db.TurnResuming || h.sends() != 1 || len(h.fh.restartNotices) != 0 {
				t.Fatalf("interrupted owner turn: state=%s sends=%d restart notices=%d", row.State, h.sends(), len(h.fh.restartNotices))
			}
		})
	}
}

func TestSettleLedgerAcceptsVerifiedFinalAnswer(t *testing.T) {
	h := newResumeHarness()
	h.fh.items = append(h.fh.items, proto.Item{ID: "a2#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "final answer"})
	h.comp.SettleLedger(context.Background(), "m1", proto.Session{SessionID: "s1"})

	if row := h.row(); row.State != db.TurnDone {
		t.Fatalf("answered turn state = %q, want %q", row.State, db.TurnDone)
	}
	if got := h.sends(); got != 0 {
		t.Fatalf("answered turn continuation sends = %d, want zero", got)
	}
}

func TestSettleLedgerUnansweredContinuationLeavesOneRestartNotice(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(context.Background(), h.row())
	if h.row().State != db.TurnResuming {
		t.Fatalf("initial continuation state = %q, want %q", h.row().State, db.TurnResuming)
	}
	h.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1"})
	if row := h.row(); row.State != db.TurnResuming || len(h.fh.restartNotices) != 0 {
		t.Fatal("a delayed original end settled a continuation before delivery")
	}
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "resume#0", Seq: 13, Role: "user", Kind: proto.KindText, ClientMsgID: h.fh.sentParams[0]["client_msg_id"].(string), Text: h.fh.sentParams[0]["text"].(string)},
		proto.Item{ID: "empty#0", Seq: 14, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested."},
		proto.Item{ID: "end#0", Seq: 15, Kind: "turn_duration"},
	)
	New(h.host, WithFinishRestart(h.fh.FinishRestart)).SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1"})

	if row := h.row(); row.State != db.TurnNeedsManual {
		t.Fatalf("failed continuation state = %q, want %q", row.State, db.TurnNeedsManual)
	}
	if got := len(h.fh.restartNotices); got != 1 {
		t.Fatalf("restart notices = %d, want one", got)
	}
	h.comp.SettleLedger(context.Background(), "m1", proto.Session{SessionID: "s1"})
	if got := len(h.fh.restartNotices); got != 1 {
		t.Fatalf("repeated failed settlement notices = %d, want one", got)
	}
}

func TestSettleLedgerDoesNotMisreportLateFinalAnswer(t *testing.T) {
	h := newResumeHarness()
	h.comp.RecoverOne(context.Background(), h.row())
	continuationID, _ := h.fh.sentParams[0]["client_msg_id"].(string)
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "resume#0", Seq: 13, Role: "user", Kind: proto.KindText,
			ClientMsgID: continuationID, Text: prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "en"})},
		proto.Item{ID: "answer#0", Seq: 14, Role: "assistant", Kind: proto.KindText, Text: "late final answer"},
	)
	h.comp.SettleLedger(context.Background(), "m1", proto.Session{SessionID: "s1"})

	if row := h.row(); row.State != db.TurnDone {
		t.Fatalf("late answered continuation state = %q, want %q", row.State, db.TurnDone)
	}
	if got := len(h.fh.restartNotices); got != 0 {
		t.Fatalf("late answered continuation notices = %d, want zero", got)
	}
}

func TestSettleLedgerCancelsStoppedOrSupersededTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*resumeHarness)
	}{
		{name: "new owner input", edit: func(h *resumeHarness) {
			h.fs.ownerGen++
			h.fs.latest = "owner-msg-2"
		}},
		{name: "user stop", edit: func(h *resumeHarness) {
			h.fs.stopGen++
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			tc.edit(h)
			h.comp.SettleLedger(context.Background(), "m1", proto.Session{SessionID: "s1"})
			if row := h.row(); row.State != db.TurnCancelled {
				t.Fatalf("cancelled turn state = %q, want %q", row.State, db.TurnCancelled)
			}
			if h.sends() != 0 || len(h.fh.restartNotices) != 0 {
				t.Fatalf("cancelled turn sends=%d notices=%d, want zero", h.sends(), len(h.fh.restartNotices))
			}
		})
	}
}

func TestRecoverOneManualPathRecordsPersistentRestartNotice(t *testing.T) {
	h := newResumeHarness()
	h.fh.items = []proto.Item{{ID: "other#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "different input"}}
	h.comp.RecoverOne(context.Background(), h.row())
	h.pass(turnResumeInputGrace + time.Second)
	h.comp.RecoverOne(context.Background(), h.row())

	if row := h.row(); row.State != db.TurnNeedsManual {
		t.Fatalf("manual recovery state = %q, want %q", row.State, db.TurnNeedsManual)
	}
	if got := len(h.fh.restartNotices); got != 1 {
		t.Fatalf("manual recovery notices = %d, want one", got)
	}
	h.comp.RecoverOne(context.Background(), h.row())
	if got := len(h.fh.restartNotices); got != 1 {
		t.Fatalf("repeated manual recovery notices = %d, want one", got)
	}
}

func TestRecoverOneUnknownWriteNeedsManual(t *testing.T) {
	h := newResumeHarness()
	h.fh.items = append(h.fh.items, proto.Item{ID: "write#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "write", ToolName: "Bash"})
	h.comp.RecoverOne(t.Context(), h.row())
	if row := h.row(); row.State != db.TurnNeedsManual || row.AutoResumeCount != 0 || h.sends() != 0 || len(h.fh.restartNotices) != 1 {
		t.Fatalf("unknown write: state=%s attempt=%d sends=%d notices=%d", row.State, row.AutoResumeCount, h.sends(), len(h.fh.restartNotices))
	}
}

func TestSecondRestartAfterUncertainContinuationLeavesOneNotice(t *testing.T) {
	h := newResumeHarness()
	h.fh.sendErr = errors.New("delivery result unknown")
	h.comp.RecoverOne(t.Context(), h.row())
	if row := h.row(); row.State != db.TurnResuming || row.AutoResumeCount != 1 || h.sends() != 1 {
		t.Fatalf("first restart: state=%s budget=%d sends=%d", row.State, row.AutoResumeCount, h.sends())
	}
	expired := time.Now().Add(-time.Minute)
	h.fs.rows[rapidOwnerID].ClaimExpiresAt = &expired
	h.fs.rows[rapidOwnerID].CreatedAt = time.Now().Add(-3 * time.Hour)
	for range 2 {
		New(h.host, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), time.Now())
	}
	if row := h.row(); row.State != db.TurnNeedsManual || row.AutoResumeCount != 1 || h.sends() != 1 || len(h.fh.restartNotices) != 1 {
		t.Fatalf("second restart: state=%s budget=%d sends=%d notices=%d", row.State, row.AutoResumeCount, h.sends(), len(h.fh.restartNotices))
	}
}

type fakeTurnStore struct {
	platform.Store
	conv         *db.LogicalConversation
	ownerGen     int64
	stopGen      int64
	latest       string
	rows         map[string]*db.TurnExecution
	systemCalls  int
	ownerCalls   int
	claimCalls   int
	finishStates map[string]string
	blocked      []string // rows whose conversation cannot be read
}

func newFakeTurnStore(conv *db.LogicalConversation) *fakeTurnStore {
	return &fakeTurnStore{
		conv:         conv,
		rows:         map[string]*db.TurnExecution{},
		finishStates: map[string]string{},
	}
}

func (s *fakeTurnStore) LogicalConversation(_ context.Context, _, session string) (*db.LogicalConversation, error) {
	if slices.Contains(s.blocked, session) {
		return nil, errors.New("conversation unavailable")
	}
	return s.conv, nil
}
func (s *fakeTurnStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	if s.conv == nil {
		return nil, nil
	}
	return []db.LogicalConversation{*s.conv}, nil
}
func (s *fakeTurnStore) TurnExecutionExists(_ context.Context, _, _, id string) (bool, error) {
	_, ok := s.rows[id]
	return ok, nil
}
func (s *fakeTurnStore) RecordOwnerTurnInput(_ context.Context, machine, session, id string, epoch int64, hash, fp []byte) error {
	s.ownerCalls++
	s.ownerGen++
	s.latest = id
	seg, _ := s.conv.Active()
	s.rows[id] = &db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: id, Epoch: epoch,
		SegmentID: seg.ID, SegmentMachine: seg.MachineID, SegmentSession: seg.SessionID,
		OwnerGeneration: s.ownerGen, StopGeneration: s.stopGen, OwnerTextHash: hash,
		ConfigFingerprint: fp, State: db.TurnPending, CreatedAt: time.Now(),
	}
	return nil
}
func (s *fakeTurnStore) RecordSystemTurnInput(_ context.Context, machine, session, id string, epoch int64, hash, fp []byte) error {
	s.systemCalls++
	for k, r := range s.rows {
		if !transcript.IsSystemTurnID(k) && (r.State == db.TurnPending || r.State == db.TurnRunning || r.State == db.TurnRecoverable || r.State == db.TurnResuming) {
			return nil
		}
	}
	s.ownerGen++
	s.latest = id
	seg, _ := s.conv.Active()
	s.rows[id] = &db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: id, Epoch: epoch,
		SegmentID: seg.ID, SegmentMachine: seg.MachineID, SegmentSession: seg.SessionID,
		OwnerGeneration: s.ownerGen, StopGeneration: s.stopGen, OwnerTextHash: hash,
		ConfigFingerprint: fp, State: db.TurnPending, CreatedAt: time.Now(),
	}
	return nil
}
func (s *fakeTurnStore) RecordTurnStop(_ context.Context, _, _ string) error {
	s.stopGen++
	return nil
}
func (s *fakeTurnStore) RecoverableTurns(_ context.Context, _, _ string, _ int) ([]db.TurnExecution, error) {
	var out []db.TurnExecution
	for _, r := range s.rows {
		switch r.State {
		case db.TurnPending, db.TurnRunning, db.TurnRecoverable, db.TurnResuming:
			out = append(out, *r)
		}
	}
	return out, nil
}
func (s *fakeTurnStore) InterruptedTurns(ctx context.Context, started time.Time, after db.TurnExecution, limit int) ([]db.TurnExecution, error) {
	rows, err := s.RecoverableTurns(ctx, "", "", limit)
	key := func(a, b db.TurnExecution) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.ClientMsgID, b.ClientMsgID))
	}
	rows = slices.DeleteFunc(rows, func(t db.TurnExecution) bool {
		return !t.CreatedAt.Before(started) || after.ClientMsgID != "" && key(t, after) <= 0
	})
	slices.SortFunc(rows, key)
	return rows[:min(limit, len(rows))], err
}
func (s *fakeTurnStore) HoldTurn(_ context.Context, t db.TurnExecution, reason string) (bool, error) {
	r := s.rows[t.ClientMsgID]
	if r.Reason == reason {
		return false, nil
	}
	r.Reason, r.UpdatedAt = reason, time.Now()
	return true, nil
}
func (s *fakeTurnStore) ConversationTurnControls(_ context.Context, _, _ string) (int64, int64, string, error) {
	return s.ownerGen, s.stopGen, s.latest, nil
}
func (s *fakeTurnStore) MarkTurnCheckpoint(_ context.Context, t db.TurnExecution, seq int64, ref, state, reason string) (bool, error) {
	r := s.rows[t.ClientMsgID]
	if r == nil {
		return false, nil
	}
	r.CheckpointSeq, r.CheckpointRef, r.State, r.Reason = seq, ref, state, reason
	return true, nil
}
func (s *fakeTurnStore) ClaimTurnResume(_ context.Context, f db.TurnResumeFence, token string, _ time.Duration) (*db.TurnResumeClaim, error) {
	s.claimCalls++
	r := s.rows[f.ClientMsgID]
	if r == nil || r.ResumeSpent() {
		return &db.TurnResumeClaim{Reason: db.TurnClaimBudget, Permanent: true}, nil
	}
	claimRow(r, token)
	return &db.TurnResumeClaim{Turn: r}, nil
}

// claimRow is what the ledger's claim leaves in the row.
func claimRow(r *db.TurnExecution, token string) {
	if r.Reason == db.TurnResumeRefused || r.Reason == db.TurnResumeLastTry {
		r.Reason = db.TurnResumeLastTry
	} else {
		r.Reason = ""
	}
	r.Attempt++
	r.State, r.AutoResumeCount, r.ClaimToken = db.TurnResuming, 1, token
}
func (s *fakeTurnStore) ReopenRefusedTurn(_ context.Context, t db.TurnExecution) (bool, error) {
	r := s.rows[t.ClientMsgID]
	if r.State != db.TurnResuming || r.ClaimToken != t.ClaimToken || r.Reason == db.TurnResumeLastTry {
		return false, nil
	}
	r.State, r.Reason, r.ClaimToken, r.UpdatedAt = db.TurnRecoverable, db.TurnResumeRefused, "", time.Now()
	return true, nil
}
func (s *fakeTurnStore) TurnResumeDispatchCurrent(_ context.Context, f db.TurnResumeFence, token string) (bool, error) {
	r := s.rows[f.ClientMsgID]
	return r != nil && r.ClaimToken == token && s.latest == f.ClientMsgID && s.ownerGen == f.OwnerGeneration && s.stopGen == f.StopGeneration, nil
}
func (s *fakeTurnStore) TurnResumeCheckByToken(_ context.Context, _, _, id, token string) (bool, error) {
	r := s.rows[id]
	return r != nil && r.ClaimToken == token, nil
}
func (s *fakeTurnStore) FinishTurnExecution(_ context.Context, _, _, id, token, state, reason string) (bool, error) {
	r := s.rows[id]
	if r == nil || r.ClaimToken != token || r.State == db.TurnDone || r.State == db.TurnCancelled || r.State == db.TurnNeedsManual {
		return false, nil
	}
	r.State, r.Reason = state, reason
	s.finishStates[id] = state
	return true, nil
}
func (s *fakeTurnStore) Setting(_ context.Context, _ string, _ any) (bool, error) { return false, nil }

type fakeTurnHost struct {
	platform.Base
	store          *fakeTurnStore
	execution      proto.AssistantExecution
	items          []proto.Item
	fullItems      map[string]proto.Item
	historyRow     proto.Session
	historyOK      bool
	adopted        bool
	sentMethods    []string
	sentParams     []map[string]any
	sendErr        error
	appCalls       int
	appMethods     []string
	appParams      []map[string]any
	restartNotices []db.TurnExecution
}

func (h *fakeTurnHost) Store() platform.Store               { return h.store }
func (h *fakeTurnHost) Lang(context.Context) i18n.Lang      { return i18n.Lang("en") }
func (h *fakeTurnHost) Logf(string, ...any)                 {}
func (h *fakeTurnHost) SameMachine(a, b string) bool        { return a == b }
func (h *fakeTurnHost) IsAssistantRow(r proto.Session) bool { return r.Assistant }
func (h *fakeTurnHost) LogicalChanged()                     {}
func (h *fakeTurnHost) MainRoute(context.Context) (string, string) {
	return "", ""
}
func (h *fakeTurnHost) DefaultLauncher(context.Context) string               { return "agy" }
func (h *fakeTurnHost) LauncherAgent(context.Context, string, string) string { return "agy" }
func (h *fakeTurnHost) HistorySession(_ context.Context, _, _ string) (proto.Session, bool) {
	return h.historyRow, h.historyOK
}
func (h *fakeTurnHost) PhysicalLogicalConversation(_ context.Context, _, _ string) (*db.LogicalConversation, error) {
	return h.store.conv, nil
}
func (h *fakeTurnHost) AdoptOrdinary(_ context.Context, machine, id string, row proto.Session) (*db.LogicalConversation, error) {
	h.adopted = true
	engine := proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	h.store.conv = &db.LogicalConversation{
		MachineID: machine, SessionID: id, Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: machine, SessionID: id, State: "active", Engine: engine, Launcher: row.Launcher,
		}},
	}
	return h.store.conv, nil
}
func (h *fakeTurnHost) ReadOnlyPhysical(_ context.Context, _, method string, params any) (json.RawMessage, error) {
	switch method {
	case "assistant.execution":
		return json.Marshal(h.execution)
	case assistantwire.DeviceSessionItems:
		return json.Marshal(turnResumePage{Items: h.items})
	case "session.item":
		p, _ := params.(map[string]any)
		id, _ := p["id"].(string)
		if full, ok := h.fullItems[id]; ok {
			return json.Marshal(full)
		}
		return json.Marshal(proto.Item{})
	default:
		return nil, nil
	}
}
func (h *fakeTurnHost) Call(_ context.Context, _, method string, params, _ any) error {
	h.sentMethods = append(h.sentMethods, method)
	if m, ok := params.(map[string]any); ok {
		h.sentParams = append(h.sentParams, m)
	}
	return h.sendErr
}
func (h *fakeTurnHost) AppCall(_ context.Context, _, method string, params, _ any) error {
	h.appCalls++
	h.appMethods = append(h.appMethods, method)
	if p, ok := params.(map[string]any); ok {
		h.appParams = append(h.appParams, p)
	}
	return nil
}
func (h *fakeTurnHost) FinishRestart(ctx context.Context, t db.TurnExecution, reason, _ string) (bool, error) {
	changed, err := h.store.FinishTurnExecution(ctx, t.Machine, t.Session, t.ClientMsgID, t.ClaimToken, db.TurnNeedsManual, reason)
	if changed {
		h.restartNotices = append(h.restartNotices, t)
	}
	return changed, err
}

// legacyTurnResumeSessionEngineAgent is the rule engine.go carried before it
// moved to proto; it is the differential oracle for the owner adoption gate.
func legacyTurnResumeSessionEngineAgent(row proto.Session) string {
	if row.Agent == "" && row.SourceKind != proto.SourceRuntime {
		return "claude"
	}
	return row.Agent
}

// TestSessionEngineAgentOwnerGateDifferential pins the exact expression
// owner.go uses before adopting a history row, plus the segment the fake
// AdoptOrdinary writes next to it: the shared proto rule must keep admitting
// old rows and explicit engines while refusing a Runtime-empty row.
func TestSessionEngineAgentOwnerGateDifferential(t *testing.T) {
	external := proto.ExternalLauncherName("adapter", "target")
	cases := []struct {
		name       string
		row        proto.Session
		wantEngine string
		wantID     string
		adoptable  bool
	}{
		{
			name:       "old non-runtime empty agent defaults to claude",
			row:        proto.Session{Assistant: true},
			wantEngine: "claude",
			wantID:     "claude",
			adoptable:  true,
		},
		{
			name:       "runtime empty agent is refused even with an instance",
			row:        proto.Session{Assistant: true, SourceKind: proto.SourceRuntime, SourceInstanceID: "engine-one"},
			wantEngine: "",
			wantID:     "",
			adoptable:  false,
		},
		{
			name:       "runtime agent keeps its runtime identity",
			row:        proto.Session{Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "antigravity", Launcher: "agy"},
			wantEngine: "agy",
			wantID:     "agy|runtime:antigravity",
			adoptable:  true,
		},
		{
			name:       "explicit codex agent and launcher",
			row:        proto.Session{Assistant: true, Agent: "codex", Launcher: "codex"},
			wantEngine: "codex",
			wantID:     "codex",
			adoptable:  true,
		},
		{
			name:       "explicit external launcher folds into the identity suffix",
			row:        proto.Session{Assistant: true, Agent: "claude", Launcher: external},
			wantEngine: "claude",
			wantID:     "claude|external:" + external,
			adoptable:  true,
		},
		{
			name:       "native launcher is preserved but not folded into identity",
			row:        proto.Session{Assistant: true, Agent: "claude", Launcher: "gw"},
			wantEngine: "claude",
			wantID:     "claude",
			adoptable:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := proto.SessionEngineAgent(tc.row)
			if engine != tc.wantEngine {
				t.Fatalf("SessionEngineAgent = %q, want %q", engine, tc.wantEngine)
			}
			if engine != legacyTurnResumeSessionEngineAgent(tc.row) {
				t.Fatalf("proto rule %q diverges from legacy turnresume rule %q for %+v",
					engine, legacyTurnResumeSessionEngineAgent(tc.row), tc.row)
			}
			// Mirrors owner.go's adoption gate and the fake AdoptOrdinary segment.
			id := proto.AssistantExecutionIdentity(engine, tc.row.SourceKind, tc.row.SourceInstanceID, tc.row.Launcher)
			if id != tc.wantID {
				t.Fatalf("execution identity = %q, want %q", id, tc.wantID)
			}
			if (id != "") != tc.adoptable {
				t.Fatalf("adoptable = %v, want %v (identity %q)", id != "", tc.adoptable, id)
			}
			host := &fakeTurnHost{store: newFakeTurnStore(nil)}
			if _, err := host.AdoptOrdinary(context.Background(), "m1", "s1", tc.row); err != nil {
				t.Fatalf("AdoptOrdinary: %v", err)
			}
			segments := host.store.conv.Segments
			if len(segments) != 1 {
				t.Fatalf("segments = %d, want 1", len(segments))
			}
			if segments[0].Engine != id {
				t.Fatalf("segment engine = %q, want identity %q", segments[0].Engine, id)
			}
			if segments[0].Launcher != tc.row.Launcher {
				t.Fatalf("segment launcher = %q, want row launcher %q", segments[0].Launcher, tc.row.Launcher)
			}
		})
	}
}

func TestRecoverOneSupportsAgyAndCodexEngines(t *testing.T) {
	engines := []struct {
		name      string
		row       proto.Session
		execution proto.AssistantExecution
	}{
		{
			name: "agy runtime",
			row: proto.Session{
				Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime,
				SourceInstanceID: "antigravity", Launcher: "agy",
			},
			execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy"},
		},
		{
			name: "codex native",
			row: proto.Session{
				Assistant: true, Agent: "codex", Launcher: "codex",
			},
			execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", Harness: "codex"},
		},
	}
	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeTurnStore(nil)
			host := &fakeTurnHost{
				store:      store,
				execution:  tc.execution,
				historyRow: tc.row,
				historyOK:  true,
				items: []proto.Item{
					{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: "larkx:om_1"},
					{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
					{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
				},
			}
			comp := New(host)
			comp.RecordOwner(context.Background(), "m1", "s1", "larkx:om_1", "check logs", map[string]any{"launcher": tc.row.Launcher})
			if !host.adopted || store.ownerCalls != 1 {
				t.Fatalf("expected adoption and record for %s: adopted=%v ownerCalls=%d", tc.name, host.adopted, store.ownerCalls)
			}
			comp.RecoverOne(context.Background(), *store.rows["larkx:om_1"])
			if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce {
				t.Fatalf("expected one DeviceSessionSendOnce continuation, got %v", host.sentMethods)
			}
			gotID, _ := host.sentParams[0]["client_msg_id"].(string)
			if !transcript.IsAutoResumeContinuationID(gotID) {
				t.Fatalf("continuation client_msg_id = %q, want turn-resume: prefix", gotID)
			}
		})
	}
}

// The continuation the recovery really sends is told apart by who started the turn it carries on.
func TestResumedForOwner(t *testing.T) {
	for _, owner := range []bool{true, false} {
		store := newFakeTurnStore(nil)
		host := &fakeTurnHost{store: store, historyOK: true, historyRow: proto.Session{Assistant: true, Agent: "codex", Launcher: "codex"},
			execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", Harness: "codex"},
			items: []proto.Item{
				{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: "m-1"},
				{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
				{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
			}}
		comp, ctx, params := New(host), context.Background(), map[string]any{"launcher": "codex"}
		if owner {
			comp.RecordOwner(ctx, "m1", "s1", "m-1", "check logs", params)
		} else {
			comp.RecordSystem(ctx, "m1", "s1", "m-1", "check logs", params)
		}
		for _, row := range store.rows {
			comp.RecoverOne(ctx, *row)
		}
		if len(host.sentParams) != 1 {
			t.Fatalf("owner=%v: %d continuations sent, want one", owner, len(host.sentParams))
		}
		id, _ := host.sentParams[0]["client_msg_id"].(string)
		if got := comp.ResumedForOwner(ctx, "s1", id); got != owner {
			t.Errorf("owner=%v: the resumed turn counts as the owner's: %v", owner, got)
		}
		for _, other := range []string{"turn-resume:", "turn-resume:unknown", "m-1", ""} {
			if comp.ResumedForOwner(ctx, "s1", other) {
				t.Errorf("%q counts as a resumed owner turn", other)
			}
		}
	}
}

func TestRecoverOneAbsorbedOwnerInput(t *testing.T) {
	const text = "check the build log"
	for _, tc := range []struct {
		engine   string
		ownerID  string
		echoedID string
	}{
		{engine: "claude", ownerID: "owner-1", echoedID: "owner-1"},
		{engine: "agy", ownerID: "larkx:om_1"},
	} {
		t.Run(tc.engine, func(t *testing.T) {
			conv := &db.LogicalConversation{
				MachineID: "m1", SessionID: "logical", Epoch: 2,
				Segments: []logwire.Segment{{
					ID: "seg-2", MachineID: "m1", SessionID: "physical", State: "active", Engine: tc.engine, Launcher: tc.engine,
				}},
			}
			store := newFakeTurnStore(conv)
			host := &fakeTurnHost{
				store:     store,
				execution: proto.AssistantExecution{State: proto.ExecutionStopped},
				items: []proto.Item{
					{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: tc.echoedID, Queued: true},
					{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
				},
			}
			ctx := context.Background()
			comp := New(host)
			comp.RecordOwner(ctx, conv.MachineID, conv.SessionID, tc.ownerID, text, nil)
			row := store.rows[tc.ownerID]
			if row == nil {
				t.Fatal("owner input was not recorded")
			}
			comp.RecoverOne(ctx, *row)
			comp.RecoverOne(ctx, *row)
			if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce || store.claimCalls != 1 {
				t.Fatalf("want one claimed continuation, got sends=%v claims=%d state=%q reason=%q", host.sentMethods, store.claimCalls, row.State, row.Reason)
			}
			if row.CheckpointSeq != 11 || row.AutoResumeCount != 1 || host.sentParams[0]["session_id"] != conv.SessionID {
				t.Fatalf("unexpected checkpoint, budget, or target: seq=%d count=%d target=%v", row.CheckpointSeq, row.AutoResumeCount, host.sentParams[0]["session_id"])
			}
		})
	}
}

func TestSweepResumesAgyChannelFirstTurnAfterRuntimeReconnect(t *testing.T) {
	const prompt = "check the build log"
	store := newFakeTurnStore(nil)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{Source: "runtime", Harness: "agy"},
		historyRow: proto.Session{Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime,
			SourceInstanceID: "antigravity", Launcher: "agy"},
		historyOK: true,
		items: []proto.Item{
			{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: prompt},
			{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
			{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
		},
	}
	comp := New(host)
	clientID := channel.ClientMsgID("larkx", "om_1")
	comp.RecordChannelFirstTurn(t.Context(), "m1", "agy-1", clientID, prompt)
	row := store.rows[clientID]
	if row == nil || !host.adopted || store.ownerCalls != 1 {
		t.Fatalf("channel start was not adopted and recorded once: adopted=%v records=%d", host.adopted, store.ownerCalls)
	}
	started := time.Now()
	row.CreatedAt = started.Add(-time.Minute)
	row.UpdatedAt = started.Add(-turnResumeMinAge - time.Second)
	for _, state := range []string{proto.ExecutionRunning, proto.ExecutionStarting, proto.ExecutionUnknown, proto.ExecutionOffline} {
		host.execution.State = state
		host.execution.RuntimeConnected = state != proto.ExecutionOffline
		comp.Sweep(t.Context(), started)
		if store.claimCalls != 0 || len(host.sentMethods) != 0 || row.AutoResumeCount != 0 || row.State != db.TurnPending {
			t.Fatalf("execution %q must wait: claims=%d sends=%v state=%s budget=%d", state, store.claimCalls, host.sentMethods, row.State, row.AutoResumeCount)
		}
	}
	host.execution.RuntimeConnected = true
	comp.Sweep(t.Context(), started)
	comp.Sweep(t.Context(), started)
	if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce || store.claimCalls != 1 {
		t.Fatalf("connected runtime with an offline session must resume once: claims=%d sends=%v", store.claimCalls, host.sentMethods)
	}
	id, _ := host.sentParams[0]["client_msg_id"].(string)
	if !transcript.IsAutoResumeContinuationID(id) || host.sentParams[0]["session_id"] != "agy-1" || row.CheckpointSeq != 12 || row.AutoResumeCount != 1 {
		t.Fatalf("wrong continuation: params=%v checkpoint=%d budget=%d", host.sentParams[0], row.CheckpointSeq, row.AutoResumeCount)
	}
}

func TestRecordManagerCallSystemTurnsAndExclusions(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "agy-main", Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: "m1", SessionID: "agy-main", State: "active", Engine: "agy|runtime:antigravity", Launcher: "agy",
		}},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy"},
	}
	comp := New(host)

	// Exclusions must never enter the ledger.
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "/compact keep summary",
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "keep warm", "cache_keepalive": true,
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceSessionSendOnce, map[string]any{
		"session_id": "agy-main", "text": "continue", "client_msg_id": transcript.AutoResumeClientIDPrefix + "tok",
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "not accepted",
	}, nil, false)
	if store.systemCalls != 0 {
		t.Fatalf("excluded sends must not record system turns: systemCalls=%d", store.systemCalls)
	}

	// A background supervision round IS recorded: its relay head is retired on
	// acceptance, so a kill mid-generation has no queue replay. Recover it while
	// it is the latest turn, before a newer send advances the fence.
	roundText := prompts.RelayMessageText("📋 督办：检查任务\n这是 Persona 的督办消息\n"+prompts.SuperviseRoundMarker,
		&proto.MessageSource{Kind: proto.SourceSupervision}, "sup-round-1")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": roundText, "once_id": "sup-round-1", "supervise_round": true,
	}, nil, true)
	roundKey := transcript.SystemTurnClientIDPrefix + "sup-round-1"
	if store.rows[roundKey] == nil {
		t.Fatalf("expected supervise_round %q in ledger", roundKey)
	}
	host.items = []proto.Item{
		{ID: "uR#0", Seq: 18, Role: "user", Kind: proto.KindText, Text: roundText},
		{ID: "aR#0", Seq: 19, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-r", ToolName: "mcp__persona__supervision_finish"},
	}
	comp.RecoverOne(context.Background(), *store.rows[roundKey])
	if len(host.sentMethods) != 0 || store.rows[roundKey].State != db.TurnNeedsManual {
		t.Fatalf("dangling supervision write: sends=%v state=%s", host.sentMethods, store.rows[roundKey].State)
	}

	// Supervision relay IS recorded and recovered once; truncated long prompt hydrates cleanly.
	relayText := prompts.RelayMessageText("📋 督办：检查任务\n这是 Persona 的督办消息", &proto.MessageSource{Kind: proto.SourceSupervision}, "sup-relay-1")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": relayText, "once_id": "sup-relay-1",
	}, nil, true)
	key := transcript.SystemTurnClientIDPrefix + "sup-relay-1"
	if store.rows[key] == nil {
		t.Fatalf("expected system turn %q in ledger", key)
	}
	host.items = []proto.Item{
		{ID: "u1#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: relayText},
	}
	comp.RecoverOne(context.Background(), *store.rows[key])
	if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce {
		t.Fatalf("expected one continuation for interrupted supervision turn, got %v", host.sentMethods)
	}

	// A round that already finished with a silent supervision_finish settles done
	// and is never continued.
	silentRound := prompts.RelayMessageText("📋 督办：静默收尾\n这是 Persona 的督办消息\n"+prompts.SuperviseRoundMarker,
		&proto.MessageSource{Kind: proto.SourceSupervision}, "sup-round-2")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": silentRound, "once_id": "sup-round-2", "supervise_round": true,
	}, nil, true)
	silentKey := transcript.SystemTurnClientIDPrefix + "sup-round-2"
	host.items = []proto.Item{
		{ID: "uS#0", Seq: 40, Role: "user", Kind: proto.KindText, Text: silentRound},
		{ID: "aS#0", Seq: 41, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-s", ToolName: "mcp__persona__supervision_finish"},
		{ID: "rS#0", Seq: 42, Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin-s", Text: `{"visibility":"silent"}`},
	}
	comp.RecoverOne(context.Background(), *store.rows[silentKey])
	if store.rows[silentKey].State != db.TurnDone {
		t.Fatalf("silent finished supervision round state=%q, want done", store.rows[silentKey].State)
	}
	if len(host.sentMethods) != 1 {
		t.Fatalf("silent supervision round must not be continued, sends=%d", len(host.sentMethods))
	}

	// Long clipped scheduled prompt without client_msg_id hydrates via session.item and matches hash.
	longPrompt := "⏰ 定时任务：请检查线上告警并汇总"
	longHash := sha256.Sum256([]byte(longPrompt))
	store.rows[key].State = db.TurnDone
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": longPrompt, "once_id": "sched-long-1",
	}, nil, true)
	schedKey := transcript.SystemTurnClientIDPrefix + "sched-long-1"
	if string(store.rows[schedKey].OwnerTextHash) != string(longHash[:]) {
		t.Fatalf("unexpected hash stored for scheduled turn")
	}
	host.items = []proto.Item{
		{ID: "u-long#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: "⏰ 定时任务...", FullSize: len(longPrompt)},
	}
	host.fullItems = map[string]proto.Item{
		"u-long#0": {ID: "u-long#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: longPrompt},
	}
	comp.RecoverOne(context.Background(), *store.rows[schedKey])
	if len(host.sentMethods) != 2 {
		t.Fatalf("expected hydrated scheduled turn continuation, got %d sends", len(host.sentMethods))
	}
}

func TestTurnResumeDoesNotContinueSafeguardsRefusal(t *testing.T) {
	runParsed := func(t *testing.T, lines ...string) (sent int, state string) {
		t.Helper()
		conv := &db.LogicalConversation{
			MachineID: "m1",
			SessionID: "claude-main",
			Epoch:     1,
			Segments: []logwire.Segment{{
				ID: "seg-1", MachineID: "m1", SessionID: "claude-main",
				State: "active", Engine: "claude", Launcher: "claude",
			}},
		}
		store := newFakeTurnStore(conv)
		host := &fakeTurnHost{
			store:     store,
			execution: proto.AssistantExecution{State: proto.ExecutionStopped},
		}
		comp := New(host, WithFinishRestart(host.FinishRestart))
		const ownerText = "please continue"
		comp.RecordOwner(context.Background(), "m1", "claude-main", "msg-1", ownerText, nil)
		items := []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-1", Text: ownerText}}
		var meta transcript.Meta
		for i, line := range lines {
			items = append(items, transcript.ParseLine(i+2, []byte(line), &meta)...)
		}
		host.items = items
		comp.RecoverOne(context.Background(), *store.rows["msg-1"])
		for _, m := range host.sentMethods {
			if m == assistantwire.DeviceSessionSendOnce {
				sent++
			}
		}
		return sent, store.rows["msg-1"].State
	}

	const (
		fallbackRow        = `{"type":"system","subtype":"model_refusal_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","fallbackModel":"fallback-model","scope":"session","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request"}`
		fallbackConcrete   = `{"type":"system","subtype":"model_refusal_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","fallbackModel":"claude-sonnet-4-6","scope":"session","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request"}`
		noFallbackRow      = `{"type":"system","subtype":"model_refusal_no_fallback","uuid":"r1","parentUuid":"u1","timestamp":"2026-01-01T12:00:01Z","isSidechain":false,"trigger":"refusal","originalModel":"primary-model","apiRefusalCategory":"synthetic-policy","apiRefusalExplanation":"Upstream refused the request"}`
		thinking           = `{"type":"assistant","uuid":"a-th","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"message":{"id":"m-th","model":"fallback-model","role":"assistant","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"working through the request","signature":"x"}]}}`
		toolUse            = `{"type":"assistant","uuid":"a-t1","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"message":{"id":"m-t1","model":"fallback-model","role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sample"}}]}}`
		toolOK             = `{"type":"user","uuid":"tr-t1","timestamp":"2026-01-01T12:00:03Z","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":false}]}}`
		narrationWithQuote = `{"type":"assistant","uuid":"a-nq","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"message":{"id":"m-nq","model":"fallback-model","role":"assistant","stop_reason":"tool_use","content":[{"type":"text","text":"Checking why the doc mentions: This request has been flagged for possible cybersecurity risk. Safeguards sometimes flag harmless images."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sample"}}]}}`
		claudeRefusal      = `{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"isApiErrorMessage":true,"message":{"id":"m1","model":"<synthetic>","role":"assistant","stop_reason":"refusal","content":[{"type":"text","text":"API Error: Opus 5.5's safeguards flagged this message"}]}}`
		geminiRefusal      = `{"type":"assistant","uuid":"a1g","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"invalid_request","apiErrorStatus":400,"isApiErrorMessage":true,"message":{"id":"m1g","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 400 Request blocked due to prohibited content guidelines. Please modify your input and retry."}]}}`
		claudePolicy       = `{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"isApiErrorMessage":true,"message":{"id":"m2","model":"<synthetic>","role":"assistant","stop_reason":"refusal","content":[{"type":"text","text":"API Error: unable to respond to this request, which appears to violate our Usage Policy."}]}}`
		claudeBusy         = `{"type":"assistant","uuid":"a-503","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"server_error","apiErrorStatus":503,"isApiErrorMessage":true,"message":{"id":"m-503","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 503 Service Unavailable"}]}}`
		claudeBusyNamed    = `{"type":"assistant","uuid":"a-503m","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"server_error","apiErrorStatus":503,"isApiErrorMessage":true,"message":{"id":"m-503m","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 503 Service Unavailable for fallback-model"}]}}`
		claude429Named     = `{"type":"assistant","uuid":"a-429m","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"rate_limit","apiErrorStatus":429,"isApiErrorMessage":true,"message":{"id":"m-429m","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 429 too many requests for fallback-model"}]}}`
		fallback404Record  = `{"type":"assistant","uuid":"a-404r","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"model_not_found","apiErrorStatus":404,"isApiErrorMessage":true,"message":{"id":"m-404r","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 404 fallback-model is not available"}]}}`
		fallback404Words   = `{"type":"assistant","uuid":"a-404w","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"isApiErrorMessage":true,"message":{"id":"m-404w","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 404 model not found: fallback-model"}]}}`
		fallback404Named   = `{"type":"assistant","uuid":"a-404n","timestamp":"2026-01-01T12:00:04Z","isSidechain":false,"error":"model_not_found","apiErrorStatus":404,"isApiErrorMessage":true,"message":{"id":"m-404n","model":"<synthetic>","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 404 claude-sonnet-4-6 is not available"}]}}`
		codexMeta          = `{"timestamp":"2026-01-01T12:00:00Z","type":"session_meta","payload":{"id":"01a19300-7e92-7073-9bb8-d2ad3126f328","cwd":"/work"}}`
		codexRefusal       = `{"timestamp":"2026-01-01T12:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t","error":{"message":"The model's safeguards flagged this message","codex_error_info":"other"}}}`
		codexCyberPolicy   = `{"timestamp":"2026-01-01T12:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t","error":{"message":"This request has been flagged for possible cybersecurity risk.","codex_error_info":"cyber_policy"}}}`
		codexBioPolicy     = `{"timestamp":"2026-01-01T12:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t","error":{"message":"This content was flagged for possible biological risk.","codex_error_info":"bio_policy"}}}`
		codexInvalidPrompt = `{"timestamp":"2026-01-01T12:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t","error":{"message":"Invalid prompt: we've limited access to this content for safety reasons.","codex_error_info":"bad_request"}}}`
	)
	toolErr := func(text string) string {
		return `{"type":"user","uuid":"tr-e1","timestamp":"2026-01-01T12:00:03Z","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + text + `","is_error":true}]}}`
	}

	// Refused turns (parsed via real transcript.ParseLine) must not be resumed.
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"claude no-fallback row and refusal reply", []string{noFallbackRow, claudeRefusal}},
		{"claude text-only safeguards refusal", []string{claudeRefusal}},
		{"gemini prohibited content guidelines refusal", []string{geminiRefusal}},
		{"claude tool work followed by refusal", []string{toolUse, toolOK, noFallbackRow, claudeRefusal}},
		{"claude no-fallback row and policy wording", []string{noFallbackRow, claudePolicy}},
		{"claude fallback row then fallback 404 record", []string{fallbackRow, fallback404Record}},
		{"claude fallback row then fallback 404 words", []string{fallbackRow, fallback404Words}},
		{"claude fallback row, thinking, then fallback 404", []string{fallbackRow, thinking, fallback404Record}},
		{"claude fallback row then concrete fallback 404", []string{fallbackConcrete, fallback404Named}},
		{"codex safeguards refusal", []string{codexMeta, codexRefusal}},
		{"codex cyber_policy refusal", []string{codexMeta, codexCyberPolicy}},
		{"codex bio_policy refusal", []string{codexMeta, codexBioPolicy}},
		{"codex invalid_prompt safety refusal", []string{codexMeta, codexInvalidPrompt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, state := runParsed(t, tc.lines...)
			if sent != 0 || state != db.TurnNeedsManual {
				t.Fatalf("refused turn resumed or wrong state: sent=%d state=%q, want 0/%q", sent, state, db.TurnNeedsManual)
			}
		})
	}

	// Non-refusal interrupted turns (fallback model thinking/running tools/transient 503/429, or ordinary narration /
	// failed tool quoting refusal wording) must still resume.
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"fallback model already called tools before crash", []string{fallbackRow, toolUse, toolOK}},
		{"fallback model is thinking before crash", []string{fallbackRow, thinking}},
		{"fallback model hit 503 before crash", []string{fallbackRow, claudeBusy}},
		{"fallback model hit 503 naming fallback model", []string{fallbackRow, claudeBusyNamed}},
		{"fallback model hit 429 naming fallback model", []string{fallbackRow, claude429Named}},
		{"ordinary narration quoting refusal wording before completed tool call", []string{narrationWithQuote, toolOK}},
		{"failed tool quoting content_filter", []string{toolUse, toolErr("FAIL: want content_filter, got nil")}},
		{"failed tool quoting safeguards flagged", []string{toolUse, toolErr("grep: safeguards flagged: No such file")}},
		{"failed tool quoting safety refusal", []string{toolUse, toolErr("exit 1: provider safety refusal case failed")}},
		{"failed tool quoting codex cyber_policy wording", []string{toolUse, toolErr("fixture: This request has been flagged for possible cybersecurity risk.")}},
		{"failed tool quoting codex bio_policy wording", []string{toolUse, toolErr("fixture: This content was flagged for possible biological risk.")}},
		{"failed tool quoting codex invalid_prompt wording", []string{toolUse, toolErr("fixture: Invalid prompt: we've limited access to this content for safety reasons.")}},
		{"failed tool quoting claude safeguards sometimes flag wording", []string{toolUse, toolErr("fixture: Safeguards sometimes flag harmless images.")}},
		{"failed tool quoting gemini prohibited content guidelines wording", []string{toolUse, toolErr("fixture: Request blocked due to prohibited content guidelines.")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, state := runParsed(t, tc.lines...)
			if sent != 1 {
				t.Fatalf("interrupted turn was not resumed: sent=%d state=%q, want sent=1", sent, state)
			}
		})
	}

	// Ordinary non-error assistant prose quoting refusal wording must never be classified as a safety refusal.
	for _, quote := range []string{
		"The doc notes: This request has been flagged for possible cybersecurity risk.",
		"The doc notes: This content was flagged for possible biological risk.",
		"Example message: Invalid prompt: we've limited access to this content for safety reasons.",
		"Claude says: Safeguards sometimes flag harmless images.",
		"Gemini says: Request blocked due to prohibited content guidelines. Please modify your input and retry.",
		"Explanation: The model's safeguards flagged this message.",
	} {
		t.Run("ordinary assistant text quoting refusal/"+quote[:24], func(t *testing.T) {
			line := `{"type":"assistant","uuid":"a-ord","timestamp":"2026-01-01T12:00:02Z","isSidechain":false,"message":{"id":"m-ord","model":"claude-sonnet-4-6","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"` + quote + `"}]}}`
			var meta transcript.Meta
			items := append([]proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "msg-1", Text: "explain"}}, transcript.ParseLine(2, []byte(line), &meta)...)
			if turnEndedInSafetyRefusal(items, 1, 2) {
				t.Fatalf("ordinary assistant text %q was misclassified as a safety refusal", quote)
			}
		})
	}
}

func TestRestartInterruptedNoticeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		row, end proto.StopCause
		state    string
		sends    int
	}{
		{"restart", proto.StopRestart, proto.StopRestart, db.TurnResuming, 1},
		{"end before history", proto.StopUnknown, proto.StopRestart, db.TurnResuming, 1},
		{"history only", proto.StopRestart, proto.StopUnknown, db.TurnResuming, 1},
		{"stop generation", proto.StopRestart, proto.StopRestart, db.TurnCancelled, 0},
		{"user stop", proto.StopUser, proto.StopRestart, db.TurnCancelled, 0},
		{"user end", proto.StopRestart, proto.StopUser, db.TurnCancelled, 0},
		{"exit", proto.StopRestart, proto.StopExit, db.TurnCancelled, 0},
		{"unknown", proto.StopUnknown, proto.StopUnknown, db.TurnCancelled, 0},
		{"earlier stop", proto.StopRestart, proto.StopRestart, db.TurnCancelled, 0},
		{"new input", proto.StopRestart, proto.StopRestart, db.TurnCancelled, 0},
		{"answered", proto.StopRestart, proto.StopRestart, db.TurnDone, 0},
		{"unsafe tool", proto.StopRestart, proto.StopRestart, db.TurnNeedsManual, 0},
		{"command ended behind the notice", proto.StopRestart, proto.StopRestart, db.TurnResuming, 1},
		{"command killed behind the notice", proto.StopRestart, proto.StopRestart, db.TurnResuming, 1},
		{"command killed behind an answer", proto.StopRestart, proto.StopRestart, db.TurnDone, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.fh.historyOK = true
			h.fh.historyRow = proto.Session{SessionID: "s1", Agent: "codex", Capabilities: &proto.SessionCapabilities{StopCause: tc.row}}
			h.fh.execution.Harness = "codex"
			notice := proto.Item{ID: "abort", Seq: 14, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice}
			switch tc.name {
			case "stop generation":
				h.fs.stopGen++
			case "earlier stop":
				old := notice
				old.ID, old.Seq = "old", 13
				h.fh.items = append(h.fh.items, old)
			case "answered", "command killed behind an answer":
				h.fh.items = append(h.fh.items, proto.Item{ID: "answer", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "All done."})
			case "unsafe tool":
				h.fh.items = append(h.fh.items, proto.Item{ID: "write", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Write", ToolUseID: "w"})
			}
			notice.TS = time.Now().Add(-time.Minute)
			h.fh.items = append(h.fh.items, notice)
			if strings.HasPrefix(tc.name, "command ") {
				code, ran := 0, int64(9000)
				if strings.Contains(tc.name, "killed") {
					code = -1
				}
				h.fh.items = append(h.fh.items,
					proto.Item{ID: "c#0", Seq: 15, TS: notice.TS, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c"},
					proto.Item{ID: "c#1", Seq: 15, TS: notice.TS, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c", Outcome: &proto.ToolOutcome{ExitCode: &code, DurationMS: &ran}})
			}
			if tc.name == "new input" {
				h.fh.items = append(h.fh.items, proto.Item{ID: "new", Seq: 15, Role: "user", Kind: proto.KindText, ClientMsgID: "other", Text: "New question"})
			}
			end := h.fh.historyRow
			end.Capabilities = &proto.SessionCapabilities{StopCause: tc.end}
			h.comp.SettleLedger(t.Context(), "m1", end)
			if h.sends() != 0 || tc.sends == 1 && h.row().State != db.TurnPending {
				t.Fatalf("end: state=%s sends=%d", h.row().State, h.sends())
			}
			if tc.name == "end before history" {
				h.fh.historyRow.Capabilities = end.Capabilities
			}
			for range 2 {
				h.comp.Sweep(t.Context(), time.Now())
			}
			if h.row().State != tc.state || h.sends() != tc.sends {
				t.Fatalf("state=%s sends=%d reason=%s", h.row().State, h.sends(), h.row().Reason)
			}
		})
	}
}

func TestSweepNativeRestartBeforeHistoryRefresh(t *testing.T) {
	for _, tc := range []struct {
		name          string
		listed, probe proto.StopCause
		state         string
		sends         int
	}{
		{"abort before list", proto.StopUnknown, proto.StopRestart, db.TurnResuming, 1},
		{"maintenance tail", proto.StopUnknown, proto.StopRestart, db.TurnResuming, 1},
		{"hard stop without abort", proto.StopRestart, proto.StopRestart, db.TurnResuming, 1},
		{"late user stop", proto.StopRestart, proto.StopUser, db.TurnCancelled, 0},
		{"late exit", proto.StopRestart, proto.StopExit, db.TurnCancelled, 0},
		{"user stop in list", proto.StopUser, proto.StopRestart, db.TurnCancelled, 0},
		{"ordinary interruption", proto.StopUnknown, proto.StopUnknown, db.TurnCancelled, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.fh.execution.StopCause = tc.probe
			h.fh.historyOK = tc.listed != proto.StopUnknown
			h.fh.historyRow = proto.Session{SessionID: "s1", Capabilities: &proto.SessionCapabilities{StopCause: tc.listed}}
			if tc.name != "hard stop without abort" {
				h.fh.items = append(h.fh.items, proto.Item{ID: "abort", Seq: 13, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			}
			if tc.name == "maintenance tail" {
				h.fh.items = append(h.fh.items, proto.Item{ID: "meta", Seq: 14, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice})
			}
			for range 2 {
				h.comp.Sweep(t.Context(), time.Now())
			}
			if row := h.row(); row.State != tc.state || h.sends() != tc.sends || tc.name == "maintenance tail" && row.CheckpointSeq != 13 {
				t.Fatalf("state=%s reason=%s checkpoint=%d sends=%d", row.State, row.Reason, row.CheckpointSeq, h.sends())
			}
		})
	}
}

func TestLateCodexTaskCompleteSettlesOnlyVerifiedAnswer(t *testing.T) {
	h := newResumeHarness()
	row := proto.Session{SessionID: "s1", Assistant: true, Status: proto.StatusDone}
	before := h.row().State
	h.comp.CheckAnswer(t.Context(), "m1", row)
	if h.row().State != before || h.sends() != 0 {
		t.Fatal("tool output settled or resumed a turn")
	}
	var meta transcript.Meta
	for i, line := range []string{
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"answer","phase":"final_answer","content":[{"type":"text","text":"All checks passed."}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn","duration_ms":42}}`,
	} {
		h.fh.items = append(h.fh.items, transcript.ParseLine(13+i, []byte(line), &meta)...)
	}
	if meta.CodexClosedTurnID != "turn" {
		t.Fatal("missing completion boundary")
	}
	h.comp.CheckAnswer(t.Context(), "m1", row)
	if h.row().State != db.TurnDone || h.sends() != 0 {
		t.Fatalf("state=%s sends=%d", h.row().State, h.sends())
	}
}

// movedTurnStore distinguishes a projected root from its active physical segment.
type movedTurnStore struct {
	*rapidFenceLedger
	physicalReads, scans int
}

func (s *movedTurnStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if machine == s.conv.MachineID && session == s.conv.SessionID {
		return s.conv, nil
	}
	return nil, nil
}

func (s *movedTurnStore) LogicalConversationForPhysicalSession(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	s.physicalReads++
	active, _ := s.conv.Active()
	if machine == active.MachineID && session == active.SessionID {
		return s.conv, nil
	}
	return nil, nil
}

func (s *movedTurnStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	s.scans++
	return s.fakeTurnStore.LogicalConversations(ctx)
}

type movedTurnHost struct {
	*rapidFenceHost
	store                    *movedTurnStore
	readMachine, readSession string
}

func (h *movedTurnHost) Store() platform.Store { return h.store }

func (h *movedTurnHost) ReadOnlyPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	if method == assistantwire.DeviceSessionItems {
		h.readMachine = machine
		h.readSession, _ = params.(map[string]any)["session_id"].(string)
	}
	return h.fakeTurnHost.ReadOnlyPhysical(ctx, machine, method, params)
}

func TestCheckAnswerAcrossSegments(t *testing.T) {
	for _, tc := range []struct {
		name, machine, session string
		physicalReads          int
	}{
		{"logical root", "m1", "s1", 0},
		{"physical segment", "m2", "s2", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newResumeHarness()
			h.conv.Segments[0].State = "closed"
			h.conv.Epoch++
			active := logwire.Segment{ID: "seg-2", MachineID: "m2", SessionID: "s2", State: "active", Engine: "codex", Launcher: "codex"}
			h.conv.Segments = append(h.conv.Segments, active)
			row := h.fs.rows[rapidOwnerID]
			row.Epoch, row.SegmentID, row.SegmentMachine, row.SegmentSession = h.conv.Epoch, active.ID, active.MachineID, active.SessionID
			h.fh.items = append(h.fh.items, proto.Item{ID: "answer", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Finished"})
			st := &movedTurnStore{rapidFenceLedger: h.led}
			host := &movedTurnHost{rapidFenceHost: h.host, store: st}
			New(host).CheckAnswer(t.Context(), tc.machine, proto.Session{SessionID: tc.session, Assistant: true, Status: proto.StatusDone})
			if row.State != db.TurnDone || h.sends() != 0 || st.claimCalls != 0 || st.scans != 0 || st.physicalReads != tc.physicalReads {
				t.Fatalf("state=%s sends=%d claims=%d scans=%d physical=%d", row.State, h.sends(), st.claimCalls, st.scans, st.physicalReads)
			}
			if host.readMachine != active.MachineID || host.readSession != active.SessionID {
				t.Fatalf("read transcript on %s/%s", host.readMachine, host.readSession)
			}
		})
	}
}

func TestReviewTurnRecovery(t *testing.T) {
	const accepted = `{"verdict":"accepted"}`
	const closed = "Created At: 2026-01-01T00:00:00Z\nCompleted At: 2026-01-01T00:00:01Z\nOutput:\nTask todo_example is accepted and closed. Tell the user the result in a line or two if they are waiting for it, and hand out or schedule anything that follows."
	for _, tc := range []struct {
		name, input, receipt string
		resume               bool
	}{
		{"accepted", accepted, closed, true},
		{"internal receipt", accepted, `{"background":true}`, true},
		{"cancelled", `{"verdict":"cancelled"}`, "Cancelled", true},
		{"owner action", accepted, `{"owner_action":true}`, false},
		{"confirmed delivery", accepted, "Task todo_example is accepted and closed. Its result is in the originating conversation.", false},
		{"conclusion card", accepted, "Task todo_example is accepted and closed. Its conclusion card (the verdict, why in a sentence, the link) went to the user in Lark", false},
		{"user verification", `{"verdict":"accepted","user_check":true}`, "Awaiting verification", false},
		{"decision", `{"verdict":"needs_user"}`, "Decision card sent.", false},
		{"rework", `{"verdict":"rework"}`, "Sent back", true},
		{"rework by another model", `{"verdict":"rework"}`, "Rework round 2 of 10 is started on the next model candidate. When the agent stops again you get a message to review it again.", true},
		{"rework escalated", `{"verdict":"rework"}`, "Rework round 2 of 3 is handed to the owner (waits for the user).", false},
		{"parked", `{"verdict":"parked"}`, "Parked", true},
		{"postponement decision", `{"verdict":"parked"}`, "The owner was asked whether to postpone it", false},
		{"final answer", accepted, closed, false},
		{"earlier question", accepted, closed, false},
	} {
		for _, settle := range []bool{false, true} {
			name := tc.name + "/startup"
			if settle {
				name = tc.name + "/end then startup"
			}
			t.Run(name, func(t *testing.T) {
				h := newResumeHarness()
				if tc.name == "earlier question" {
					h.fh.items[1].ToolName = "mcp__persona__ask_user"
				}
				h.fh.items = append(h.fh.items,
					proto.Item{ID: "review", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(tc.input)},
					proto.Item{ID: "receipt", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: tc.receipt},
				)
				if tc.name == "final answer" {
					h.fh.items = append(h.fh.items, proto.Item{ID: "answer", Seq: 15, Role: "assistant", Kind: proto.KindText, Text: "All done."})
				}
				if settle {
					h.comp.SettleLedger(t.Context(), "m1", proto.Session{SessionID: "s1"})
				}
				for range 2 {
					New(h.host).Sweep(t.Context(), time.Now())
				}
				if tc.resume {
					if h.row().State != db.TurnResuming || h.fs.claimCalls != 1 || !slices.Equal(h.fh.sentMethods, []string{assistantwire.DeviceSessionSendOnce}) {
						t.Fatalf("want one continuation, got state=%s claims=%d sends=%v", h.row().State, h.fs.claimCalls, h.fh.sentMethods)
					}
				} else if h.row().State != db.TurnDone || h.sends() != 0 || h.fs.claimCalls != 0 {
					t.Fatalf("want settled without dispatch, got state=%s sends=%v", h.row().State, h.fh.sentMethods)
				}
			})
		}
	}
}

func TestInterruptedPlanResumesOnceWithActiveMode(t *testing.T) {
	active := logwire.Segment{ID: "segment", MachineID: "m1", SessionID: "s1", State: "active",
		Engine: "pi|runtime:pi-review", Launcher: "pi-review", PermissionMode: proto.ModePlan}
	store := newFakeTurnStore(&db.LogicalConversation{MachineID: "m1", SessionID: "s1", Epoch: 1, Segments: []logwire.Segment{active}})
	host := &fakeTurnHost{store: store, items: rapidEligibleItems(rapidOwnerID),
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "pi"}}
	New(host).RecordOwner(t.Context(), "m1", "s1", rapidOwnerID, "check logs", nil)
	for range 2 {
		New(host).Sweep(t.Context(), time.Now())
	}
	if store.claimCalls != 1 || !slices.Equal(host.sentMethods, []string{assistantwire.DeviceSessionSendOnce}) {
		t.Fatalf("claims=%d sends=%v", store.claimCalls, host.sentMethods)
	}
	params := host.sentParams[0]
	id, _ := params["client_msg_id"].(string)
	if params["permission_mode"] != proto.ModePlan || params["launcher"] != active.Launcher || params["session_id"] != active.SessionID ||
		!transcript.IsAutoResumeContinuationID(id) {
		t.Fatalf("continuation lost the active plan: %v", params)
	}
}

func TestInterruptedSupervisionReviewResumesOnce(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "agy-main", Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: "m1", SessionID: "agy-main", State: "active", Engine: "agy|runtime:antigravity", Launcher: "agy",
		}},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy"},
	}
	text := prompts.RelayMessageText("Review the work.\n"+prompts.SuperviseRoundMarker, &proto.MessageSource{Kind: proto.SourceSupervision}, "review-round")
	New(host).RecordManagerCall(t.Context(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": text, "once_id": "review-round", "supervise_round": true,
	}, nil, true)
	host.items = []proto.Item{
		{ID: "owner", Seq: 10, Role: "user", Kind: proto.KindText, Text: text},
		{ID: "call", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "review", ToolName: "persona_tool_call", ToolInput: json.RawMessage(`{"name":"task_review","arguments":{"verdict":"accepted"}}`)},
		{ID: "result", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "review", Text: "Task todo_example is accepted and closed. Tell the user the result in a line or two if they are waiting for it."},
	}
	for range 2 {
		New(host).Sweep(t.Context(), time.Now())
	}
	if store.claimCalls != 1 || !slices.Equal(host.sentMethods, []string{assistantwire.DeviceSessionSendOnce}) {
		t.Fatalf("claims=%d sends=%v", store.claimCalls, host.sentMethods)
	}
}
