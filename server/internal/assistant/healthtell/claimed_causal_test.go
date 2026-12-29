package healthtell

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
)

type causalHealthSource struct {
	status healthhost.ProviderStatus
	body   string
}

func (s *causalHealthSource) ModuleProviderStatus(context.Context) (healthhost.ProviderStatus, error) {
	return s.status, nil
}
func (s *causalHealthSource) ServeInternalHTTP(w http.ResponseWriter, _ *http.Request, _, _ string, _ http.Header) error {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(s.body))
	return nil
}

type causalClaimHost struct {
	*reportClaimHost
	viewStore views.ViewStore
	shown     []assistantwire.StrengthCard
}

func (h *causalClaimHost) ClaimViewStore() views.ViewStore { return h.viewStore }
func (h *causalClaimHost) ClaimCardShown(_ context.Context, card assistantwire.StrengthCard) {
	h.shown = append(h.shown, card)
}

func TestClaimedDraftCardFirstBroadcastAndReplayCarryStoredCausalAnchor(t *testing.T) {
	database := openCardDB(t)
	c, fh, _ := newFake(t)
	fh.SetStore(database)
	const session = "conv-claimed-causal"
	body := `{"ok":true,"result":"drafted","draft":{"draft_id":"draft-causal-1","card_id":"card-causal-1","version":1,"conversation_id":"` + session + `","view":{"title":"Strength","sections":[]}}}`
	source := &causalHealthSource{status: claimedHealthStatus(), body: body}
	host := &causalClaimHost{
		reportClaimHost: &reportClaimHost{fakeHost: fh, transport: source},
		viewStore:       database,
	}
	c.SetClaimHost(host)
	ctx := feedwindow.WithTurnAnchor(context.Background(), session, "u1", "u2")
	call := healthhost.ToolCall{Name: healthhost.StrengthTool, Machine: "mac", Session: session, Args: json.RawMessage(`{"action":"draft"}`)}

	if _, err := c.InvokeTool(ctx, call); err != nil {
		t.Fatalf("first InvokeTool: %v", err)
	}
	if len(host.shown) != 1 {
		t.Fatalf("first shown cards = %+v, want 1", host.shown)
	}
	first := host.shown[0]
	if first.ID != "card-causal-1" || first.FeedID == "" || first.CausalSeq <= 0 || first.CausalEpoch <= 0 {
		t.Fatalf("first shown card = %+v, want DB-allocated causal anchor", first)
	}
	stored, err := database.FeedItem(ctx, first.FeedID)
	if err != nil || stored == nil {
		t.Fatalf("stored fee row %q: %+v err=%v", first.FeedID, stored, err)
	}
	if stored.CausalSeq != first.CausalSeq || stored.CausalEpoch != first.CausalEpoch {
		t.Fatalf("first card causal %d/%d != stored %d/%d", first.CausalSeq, first.CausalEpoch, stored.CausalSeq, stored.CausalEpoch)
	}
	if stored.TurnID != "u1" || stored.AfterItemID != "u2" || first.TurnID != "u1" || first.AfterItemID != "u2" {
		t.Fatalf("card anchor %q/%q, stored %q/%q, want the turn that drafted it", first.TurnID, first.AfterItemID, stored.TurnID, stored.AfterItemID)
	}
	if stored.ID != first.FeedID {
		t.Fatalf("stored feed id = %q, want %q", stored.ID, first.FeedID)
	}

	// A replay in a later turn shows the stored card where it was, not under the turn that asked again.
	if _, err := c.InvokeTool(feedwindow.WithTurnAnchor(context.Background(), session, "u9", "u9"), call); err != nil {
		t.Fatalf("replay InvokeTool: %v", err)
	}
	if len(host.shown) != 2 || host.shown[1].ID != first.ID || host.shown[1].FeedID != first.FeedID ||
		host.shown[1].TurnID != first.TurnID || host.shown[1].AfterItemID != first.AfterItemID ||
		host.shown[1].CausalSeq != first.CausalSeq || host.shown[1].CausalEpoch != first.CausalEpoch {
		t.Fatalf("replay shown = %+v, want same stored causal anchor as %+v", host.shown, first)
	}
	if n := feedCount(t, database, session, first.ID); n != 1 {
		t.Fatalf("replay created %d feed rows, want 1", n)
	}
}
