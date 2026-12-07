package ownerwords_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// A node's report of its Agents' lines (#25219): every line is taken, the owner's typed ones are kept in the
// queue as terminal lines once each (a batch sent again adds nothing), what looks like a secret is masked, and the
// rest (an Agent's, the system's, the send route's, an unverified one) is left out.
func TestNodeLinesKeepTheOwnersTypedLines(t *testing.T) {
	st := &ownerwordstest.Store{}
	var asked []proto.SenderQuery
	senders := &callingHost{Host: ownerwordstest.Host{Database: st, Log: t.Logf}, call: func(device, method string, params, out any) error {
		if device != "hub" || method != proto.MethodSessionsSenders {
			t.Fatalf("asked %s %s", device, method)
		}
		asked = append(asked, params.(proto.SendersRequest).Lines...)
		res := out.(*proto.SendersResult)
		res.Stats.Complete = true
		res.Senders = []proto.SenderMatch{{Key: "i7", Session: "main", Tool: "mcp__persona__agent_send"}}
		return nil
	}}
	w := ownerwords.New(senders)
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	line := func(item, text string, f func(*assistantwire.OwnerLine)) assistantwire.OwnerLine {
		l := assistantwire.OwnerLine{SessionID: "agent-1", Item: assistantwire.TranscriptItemID(item), At: at, Text: text,
			TypedTurn: true, Search: assistantwire.OwnerLineSearchComplete, Tab: "web", Cwd: "/work/web", Title: "login fix"}
		if f != nil {
			f(&l)
		}
		return l
	}
	req, _ := json.Marshal(assistantwire.OwnerLinesRequest{Lines: []assistantwire.OwnerLine{
		line("i1", "Rename the export button", nil),
		line("i2", "Use token=abcd1234efgh5678 for it", nil),
		line("i3", "Report back to the lead", func(l *assistantwire.OwnerLine) {
			l.Marks = []assistantwire.OwnerLineMark{assistantwire.OwnerLineMarkPeer}
		}),
		line("i4", "Task done", func(l *assistantwire.OwnerLine) { l.TypedTurn = false }),
		line("i5", "Sent from the app", func(l *assistantwire.OwnerLine) { l.ClientMsgID = "c-1" }),
		line("i6", "Not searched", func(l *assistantwire.OwnerLine) { l.Search = assistantwire.OwnerLineSearchIncomplete }),
		// the main chat typed it into this Agent with agent_send, from the assistant's computer (found there)
		line("i7", "The hub is deployed, please check the terminal line now", nil),
	}})
	for range 2 {
		out, err := w.NodeLines(context.Background(), "mac-1", "hub", req)
		if err != nil || out.Taken != 7 {
			t.Fatalf("taken %d, %v; want all 7", out.Taken, err)
		}
	}
	rows := st.Rows()
	if len(rows) != 2 {
		t.Fatalf("the queue holds %d lines, want the owner's 2 typed ones: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Channel != db.UtteranceChannelTerminal || r.Source != db.UtteranceSourceOwnerTyped || r.MachineID != "mac-1" ||
		r.SessionID != "agent-1" || r.ItemID != "i1" || r.TabTitle != "web" || r.Directory != "/work/web" ||
		r.ConversationTitle != "login fix" || !r.At.Equal(at) || evidence(t, r)["rule"] != "node_report" {
		t.Fatalf("a typed line: %+v (%s)", r, r.Evidence)
	}
	if rows[1].ItemID != "i2" || rows[1].Text == "Use token=abcd1234efgh5678 for it" {
		t.Fatalf("a line with a secret was kept as %q", rows[1].Text)
	}
	if len(asked) != 6 { // the three typed lines, asked about on the assistant's computer, twice
		t.Fatalf("asked the assistant's computer about %d lines, want 6", len(asked))
	}
	if _, err := w.NodeLines(context.Background(), "mac-1", "hub", json.RawMessage(`{"lines":"no"}`)); err == nil {
		t.Fatal("a request that cannot be read was taken")
	}
	var none ownerwords.Words
	if _, err := none.NodeLines(context.Background(), "mac-1", "hub", req); err == nil {
		t.Fatal("a manager with no queue took the lines (the node would let them go)")
	}
	// The assistant's computer could not be searched: the batch fails, so the node keeps it and sends it again.
	failing := &callingHost{Host: ownerwordstest.Host{Database: &ownerwordstest.Store{}, Log: t.Logf}, call: func(string, string, any, any) error {
		return errors.New("offline")
	}}
	if _, err := ownerwords.New(failing).NodeLines(context.Background(), "mac-1", "hub", req); err == nil {
		t.Fatal("lines were taken with no search for their sender on the assistant's computer")
	}
	// Lines that arrived on the assistant's own computer: its node looked already, nothing more to ask.
	own, ownSt := queue(t)
	if out, err := own.NodeLines(context.Background(), "hub", "hub", req); err != nil || out.Taken != 7 || len(ownSt.Rows()) != 3 {
		t.Fatalf("on the assistant's computer: %+v %v, %d kept", out, err, len(ownSt.Rows()))
	}
}

// callingHost is a test host that can call a computer's node.
type callingHost struct {
	ownerwordstest.Host
	call func(device, method string, params, out any) error
}

func (h *callingHost) Call(_ context.Context, device, method string, params, out any) error {
	return h.call(device, method, params, out)
}

type announced map[string]bool

func (a announced) NodeAnnounced(id, capability string) bool { return a[id+" "+capability] }

// The manager asks a node for its Agents' lines in a partial node.configure only when that node announced it can send
// them and there is a queue to keep them in.
func TestNodeConfigureCallAsksOnlyANodeThatCan(t *testing.T) {
	w, _ := queue(t)
	nodes := announced{"mac-1 " + nodeproto.OwnerLines: true}
	call, ok := w.NodeConfigureCall("mac-1", nodes)
	if !ok || call.MachineID != "mac-1" || call.Method != "node.configure" ||
		string(call.Params) != `{"manager_features":["`+assistantwire.ManagerFeatureOwnerLines+`"]}` {
		t.Fatalf("the call: %+v %s", call, call.Params)
	}
	if _, ok := w.NodeConfigureCall("mac-2", nodes); ok {
		t.Fatal("a node that did not announce owner_lines was asked")
	}
	if _, ok := w.NodeConfigureCall("mac-1", struct{}{}); ok {
		t.Fatal("asked with no record of what the node can do")
	}
	var none ownerwords.Words
	if _, ok := none.NodeConfigureCall("mac-1", nodes); ok {
		t.Fatal("a manager with no queue asked for the lines")
	}
}
