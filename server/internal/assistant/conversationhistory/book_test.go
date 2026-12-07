package conversationhistory

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeBook struct {
	origins map[string]db.ConversationOrigin
	titles  map[string]string
	spaces  map[string]string
	last    map[string]time.Time
	reads   int
	fail    bool
}

func (f *fakeBook) ConversationOrigins(context.Context) (map[string]db.ConversationOrigin, error) {
	f.reads++
	if f.fail {
		return nil, errors.New("down")
	}
	return f.origins, nil
}
func (f *fakeBook) ConversationTitles(context.Context) (map[string]string, error) {
	return f.titles, nil
}
func (f *fakeBook) SearchLastActivity(context.Context) (map[string]time.Time, error) {
	return f.last, nil
}
func (f *fakeBook) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if sp, ok := f.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

// The chat search index's list past the live one (#25046): the manager's own conversations by its origin book, with
// their computer, title and origin; never one the live list has, a deleted one or one noted in the health space; the
// books read again only after BookRefresh, and kept when they cannot be read.
func TestBookListsTheManagersOwnConversations(t *testing.T) {
	at := time.Date(2026, 11, 14, 14, 7, 0, 0, time.UTC)
	st := &fakeBook{
		origins: map[string]db.ConversationOrigin{
			"recent":  {MachineID: "hub", Origin: "user", At: at},
			"old":     {MachineID: "hub", Origin: "user", At: at},
			"deleted": {MachineID: "hub", Origin: "user", At: at},
			"health":  {MachineID: "hub", Origin: "user", At: at},
			"worker":  {MachineID: "hub", Origin: "subagent", At: at},
			"lark":    {MachineID: "hub", Origin: "lark_agent", Ext: "example-lark", At: at},
			"nomach":  {Origin: "user", At: at},
		},
		titles: map[string]string{"old": "Find a flat"},
		spaces: map[string]string{"old": "", "health": "health"},
		last:   map[string]time.Time{"old": at.Add(time.Hour)},
	}
	deleted := func(_ context.Context, machine, id string) (struct{}, bool, error) {
		return struct{}{}, id == "deleted", nil
	}
	live := []proto.Session{{MachineID: "hub", SessionID: "recent", Title: "Live", Assistant: true}}
	var b Book[struct{}]
	got := b.Sessions(context.Background(), st, live, deleted)
	var ids []string
	for _, c := range got {
		ids = append(ids, c.MachineID+"/"+c.SessionID)
	}
	if want := []string{"hub/recent", "hub/lark", "hub/old"}; !slices.Equal(ids, want) || got[0].Title != "Live" {
		t.Fatalf("listed %v (first %q), want %v", ids, got[0].Title, want)
	}
	old := got[2]
	if old.Title != "Find a flat" || old.Origin != "user" || !old.Assistant || old.Status != proto.StatusOffline || !old.UpdatedAt.Equal(at.Add(time.Hour)) ||
		!got[1].UpdatedAt.IsZero() {
		t.Fatalf("a booked row: %+v", old)
	}
	if got[1].OpenedBy != "example-lark" {
		t.Fatalf("an extension's conversation keeps its opener: %+v", got[1])
	}
	st.fail = true
	if got := b.Sessions(context.Background(), st, nil, deleted); len(got) != 3 || st.reads != 1 {
		t.Fatalf("within BookRefresh the books are not read again (%d reads), and their rows stay: %d rows", st.reads, len(got))
	}
	b.at = b.at.Add(-BookRefresh)
	if got := b.Sessions(context.Background(), st, nil, deleted); len(got) != 3 || st.reads != 2 {
		t.Fatalf("a book that cannot be read keeps the rows it had: %d rows, %d reads", len(got), st.reads)
	}
	if got := b.Sessions(context.Background(), nil, live, deleted); len(got) != 3 {
		t.Fatalf("no store: the rows it had stay (%d)", len(got))
	}
	var none Book[struct{}]
	if got := none.Sessions(context.Background(), nil, live, deleted); len(got) != 1 {
		t.Fatalf("no store, nothing read: the live list alone (%d)", len(got))
	}
}

// A computer's not_found answer is a missing transcript; any other failure is not.
func TestMissing(t *testing.T) {
	if !Missing(&rpc.Error{Code: "not_found", Message: "no transcript"}) || Missing(errors.New("offline")) || Missing(nil) ||
		Missing(&rpc.Error{Code: "conversation_deleted"}) {
		t.Fatal("Missing")
	}
}
