package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const sideChat = "side-chat"

// turnHub is one computer with two of the owner's conversations. Reading either returns the turn under test.
type turnHub struct {
	tailHub
	turn []proto.Item
	told *toldCards
}

// toldCards are the feed cards the apps were told of as they were written.
type toldCards struct {
	mu    sync.Mutex
	cards []cardAnchor
}

func (h turnHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var ev assistantwire.FeedEvent
	if json.Unmarshal(b.Message, &ev) != nil || ev.Item.ID == "" || ev.Item.CausalSeq == 0 {
		return
	}
	h.told.mu.Lock()
	defer h.told.mu.Unlock()
	h.told.cards = append(h.told.cards, cardAnchor{ev.Conversation, ev.Item.Kind, string(ev.Item.TurnID), string(ev.Item.AfterItemID)})
}

func (h turnHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{"complete": true, "devices": []assistant.Device{
			{ID: machine, Name: "Box", Home: "/home/dev", Online: true, Reachable: true}}})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{
			{SessionID: chat, MachineID: machine, Assistant: true, Status: proto.StatusWorking},
			{SessionID: sideChat, MachineID: machine, Assistant: true, Status: proto.StatusWorking},
		}})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(call.Params, &in); err != nil {
			return nil, err
		}
		// The side conversation has ended, so the main one supervises what it starts and gets a card of its own.
		return json.Marshal(map[string]any{"ok": in.SessionID == chat, "session": proto.Session{
			SessionID: in.SessionID, MachineID: machine, Assistant: true, Status: proto.StatusWorking}})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": h.turn})
	case assistant.DeviceSessionStart:
		return json.Marshal(map[string]any{"session": proto.Session{
			SessionID: "worker-1", MachineID: machine, Cwd: "/code/app", Status: proto.StatusWorking}})
	case "fs.stat":
		return json.RawMessage(`{"stats":[{"path":"/code/app","kind":"dir"}]}`), nil
	}
	return h.tailHub.DeviceCall(ctx, call)
}

func (turnHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (turnHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

type cardAnchor struct{ conversation, kind, turn, after string }

func cardAnchors(t *testing.T) []cardAnchor {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), os.Getenv(dbtest.Env))
	must(t, err)
	defer func() { must(t, conn.Close(t.Context())) }()
	rows, err := conn.Query(t.Context(),
		`SELECT conversation, kind, COALESCE(turn_id,''), COALESCE(after_item_id,'') FROM assistant_feed ORDER BY causal_seq, conversation`)
	must(t, err)
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (cardAnchor, error) {
		var c cardAnchor
		return c, row.Scan(&c.conversation, &c.kind, &c.turn, &c.after)
	})
	must(t, err)
	return out
}

// The cards a turn writes to its own conversation name the message it answers. Clients place the cards after that
// exchange even when a card's time says otherwise.
func TestToolCardsNameTheTurnThatWroteThem(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Fix the login crash"}
	followUp := proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Do it on the box", Queued: true}
	patrol := proto.Item{ID: "p1#0", Seq: 1, Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Run the nightly check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly"})}
	running := proto.Item{ID: "t1#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "mcp__persona__task_plan"}
	plan := func(ownerStep string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"title": "Fix the login crash", "prompt": "Fix the crash and add a regression test", "machine": machine, "cwd": "/code/app",
			"role": "worker", "readonly": false, "owner_step": ownerStep, "why": "the repository is on this computer", "permission": "bypassPermissions",
			"goal": "The login page no longer crashes", "done_when": []string{"A test covers the crash"}, "expect_minutes": 30,
		}}})
		must(t, err)
		return raw
	}
	start := json.RawMessage(`{"machine":"` + machine + `","cwd":"/code/app","prompt":"Read the crash log"}`)
	const drawn = `{"title":"Crash rate","fallback":"Two crashes today","sections":[{"items":[{"type":"text","text":"Two crashes today"}]}]}`
	show := json.RawMessage(`{"view":` + drawn + `}`)
	page := json.RawMessage(`{"action":"create","title":"Crash rate","icon":"chart","why":"You asked to follow it","view":` + drawn + `}`)

	for _, tc := range []struct {
		name, tool, from string
		args             json.RawMessage
		turn             []proto.Item
		want             []cardAnchor
	}{
		{name: "a plan that waits for Start", tool: "task_plan", from: chat, args: plan("money"), turn: []proto.Item{owner, followUp, running},
			want: []cardAnchor{{chat, "plan", "u1#0", "u2#0"}}},
		{name: "a plan that starts at once", tool: "task_plan", from: chat, args: plan(""), turn: []proto.Item{owner, running},
			want: []cardAnchor{{chat, "task", "u1#0", "u1#0"}, {chat, "plan", "u1#0", "u1#0"}}},
		{name: "a turn the owner did not start", tool: "task_plan", from: chat, args: plan("money"), turn: []proto.Item{patrol, running},
			want: []cardAnchor{{chat, "plan", "", ""}}},
		{name: "a card for another conversation", tool: "agent_start", from: sideChat, args: start, turn: []proto.Item{owner, running},
			want: []cardAnchor{{sideChat, "task", "u1#0", "u1#0"}, {chat, "task", "", ""}}},
		// These two write the card and its row in one transaction instead of through the common append.
		{name: "a view", tool: "view_show", from: chat, args: show, turn: []proto.Item{owner, followUp, running},
			want: []cardAnchor{{chat, "view", "u1#0", "u2#0"}}},
		{name: "a dashboard's preview", tool: "page", from: chat, args: page, turn: []proto.Item{owner, running},
			want: []cardAnchor{{chat, "view", "u1#0", "u1#0"}}},
		{name: "a view in a turn the owner did not start", tool: "view_show", from: chat, args: show, turn: []proto.Item{patrol, running},
			want: []cardAnchor{{chat, "view", "", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, database := openTailService(t, chat)
			must(t, database.PutSetting(t.Context(), "assistant", assistant.Settings{Main: chat, MachineID: machine, Dashboards: new(true)}))
			store := repositorystore.New(database)
			told := &toldCards{}
			service := assistant.New(assistant.Options{Hub: turnHub{turn: tc.turn, told: told}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
			res := service.Tool(t.Context(), assistant.ToolCall{Name: tc.tool, MachineID: machine, SessionID: tc.from, Arguments: tc.args})
			if got := cardAnchors(t); res.IsError || !slices.Equal(got, tc.want) {
				t.Fatalf("cards %+v, want %+v (the tool said %+v)", got, tc.want, res)
			}
			// A card moves on screen if its live frame and its stored row name different messages.
			told.mu.Lock()
			defer told.mu.Unlock()
			for _, card := range told.cards {
				if !slices.Contains(tc.want, card) {
					t.Errorf("the apps were told of %+v, the feed holds %+v", card, tc.want)
				}
			}
			if len(told.cards) < len(tc.want) {
				t.Errorf("the apps were told of %d cards, want %d", len(told.cards), len(tc.want))
			}
		})
	}
}
