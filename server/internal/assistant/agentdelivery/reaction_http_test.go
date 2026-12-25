package agentdelivery_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReactionHTTPAndToolRealPostgres(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, processDatabase(t), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	p := db.ConversationPage{MachineID: "test", SessionID: "chat", History: "initial", ThroughSeq: 1, Tail: true, Items: []proto.Item{
		{ID: "msg", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "Ready."},
	}}
	if err = d.PutConversationPage(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err = d.AdoptConversation(ctx, "test", "chat", "first", "example", "initial"); err != nil {
		t.Fatal(err)
	}
	events := 0
	service := agentdelivery.Reactions{
		Store: func() any { return d },
		Session: func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{Assistant: true}, true
		},
		Broadcast: func(context.Context, string, string, string, int64) { events++ },
	}
	mux := http.NewServeMux()
	service.Routes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	call := func(method, role, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/sessions/test/chat/reactions", strings.NewReader(body))
		r.Header.Set(assistantwire.RoleHeader, role)
		r.Header.Set(assistantwire.DeviceIDHeader, "device")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("%s %d: %s", method, out.Code, out.Body)
		}
		return out.Body.Bytes()
	}
	const put = `{"history":"initial","item_id":"msg","key":"ok","op_id":"tap","expected_item_revision":0}`
	call("PUT", "readonly", put, 403)
	call("PUT", "full", put, 200)
	var replay db.ReactionResult
	if err = json.Unmarshal(call("PUT", "full", put, 200), &replay); err != nil || !replay.Replayed || events != 1 {
		t.Fatal(replay, events, err)
	}
	call("PUT", "full", strings.Replace(put, ":0", ":1", 1), 409)
	tool := json.RawMessage(`{"history":"initial","item_id":"msg","key":"heart","op_id":"reply","expected_item_revision":0}`)
	for range 2 {
		if _, err = service.Tool(ctx, "test", "chat", tool); err != nil {
			t.Fatal(err)
		}
	}
	var page db.ReactionPage
	if err = json.Unmarshal(call("GET", "readonly", "", 200), &page); err != nil || page.CanWrite || len(page.Items) != 2 || page.Revision != 2 || events != 2 {
		t.Fatal(page, events, err)
	}
	call("DELETE", "full", `{"history":"initial","item_id":"msg","key":"ok","op_id":"remove","expected_item_revision":1}`, 200)
	var after db.ReactionPage
	if err = json.Unmarshal(call("GET", "full", "", 200), &after); err != nil || !after.CanWrite || len(after.Items) != 1 || after.Items[0].Actor != "assistant" || events != 3 {
		t.Fatal(after, events, err)
	}
}
