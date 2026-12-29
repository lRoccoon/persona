package ledger

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func failedItem(id string) *item {
	return &item{ID: id, Source: "chat", Kind: "dm", Title: "Example", Context: "Text", Last: "1", Tier: record.TierAction, UpdatedAt: time.Now(),
		Connector: &assistantwire.InboxConnector{Thread: id}, Handling: &assistantwire.InboxHandling{State: record.HandlingFailed},
		Agent: &record.InboxAgent{Of: "1", State: record.AgentFailed, Attempts: 3}}
}

// Many failed items are queued again; one that moved, is hidden, kept back or not failed is not, and says why.
func TestRetryMany(t *testing.T) {
	on := NewRetryRules(nil, nil, nil, true)
	for name, tc := range map[string]struct {
		id     string
		rules  RetryRules
		move   func(*item)
		block  bool
		save   error
		reason string // "" queued, "failed", "unchanged", or why it is skipped
	}{
		"failed":       {id: "a", rules: on},
		"new message":  {id: "a", rules: on, move: func(it *item) { it.Last, it.Context = "2", "More" }, reason: "changed"},
		"filed":        {id: "a", rules: on, move: func(it *item) { it.Done(time.Now(), "user") }, reason: "unchanged"},
		"started":      {id: "a", rules: on, move: func(it *item) { it.Agent.State = record.AgentRunning }, reason: "unchanged"},
		"hidden":       {id: "hidden", rules: on, reason: "missing"},
		"kept private": {id: "a", rules: on, block: true, reason: "missing"},
		"switched off": {id: "a", rules: NewRetryRules(nil, nil, nil, false), reason: "disabled"},
		"not stored":   {id: "a", rules: on, save: errDown, reason: "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			it := failedItem(tc.id)
			it.VisibilityExcluded = tc.id == "hidden"
			b, _, st := loaded(t, it)
			targets, _, _ := inboxreconcile.PrepareTaskFiling("", []assistantwire.TaskInboxArchive{{ID: assistantwire.ExternalInboxItemID(tc.id)}})
			batch := b.RetryCandidates(targets, nil, 10, tc.rules)
			if len(batch) != 1 {
				t.Fatalf("%d candidates", len(batch))
			}
			if tc.block {
				batch[0].Block()
			}
			if tc.move != nil {
				b.change(func() { tc.move(it); b.Touched(it.ID) })
			}
			st.put = func(context.Context, string, []byte) error { return tc.save }
			got := b.RetryMany(t.Context(), batch, false, time.Now(), time.Now(), tc.rules)
			reason := ""
			switch {
			case slices.Contains(got.Failed(), tc.id):
				reason = "failed"
			case slices.Contains(got.Unchanged(), tc.id):
				reason = "unchanged"
			case len(got.Skipped()) == 1:
				reason = got.Skipped()[0][1]
			}
			if reason != tc.reason || (len(got.Changed()) == 1) != (tc.reason == "") {
				t.Fatalf("became %q, changed %d; want %q", reason, len(got.Changed()), tc.reason)
			}
			if queued := it.Agent != nil && it.Agent.State == record.AgentQueued; queued != (tc.reason == "") {
				t.Fatalf("queued %v: %+v", queued, it.Agent)
			}
		})
	}
}
