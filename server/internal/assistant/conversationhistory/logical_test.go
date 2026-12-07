package conversationhistory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// logicalIndexFixture is the same physical-to-logical mapping shape as the manager's cached index. The lookup
// counts calls so a history page cannot silently degrade into one database read per row.
type logicalIndexFixture struct {
	convs map[[2]string]*db.LogicalConversation
	err   error
	calls int
}

func (f *logicalIndexFixture) lookup(machine, session string) (*db.LogicalConversation, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.convs[[2]string{machine, session}], nil
}

func logicalFixtureConversation(machine, id string, updated time.Time, deleted bool) *db.LogicalConversation {
	var c db.LogicalConversation
	c.MachineID, c.SessionID, c.UpdatedAt, c.Deleted = machine, id, updated, deleted
	return &c
}

func historyCallFor(rows []sessionhistory.Row) CallFunc {
	return func(ctx context.Context, machine, method string, params, out any) error {
		ans := out.(*sessionhistory.Answer)
		ans.Rows = rows
		ans.Complete = true
		return nil
	}
}

func TestRunFoldsPrivateSegmentsAndHidesDeletedConversations(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	root := logicalFixtureConversation("machine-a", "root-chat", time.Time{}, false)
	deleted := logicalFixtureConversation("machine-a", "deleted-root", time.Time{}, true)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"machine-a", "root-chat"}:       root,
		{"machine-a", "segment-two"}:     root,
		{"machine-a", "deleted-root"}:    deleted,
		{"machine-a", "deleted-segment"}: deleted,
	}}
	liveRoot := proto.Session{
		MachineID: "machine-a", SessionID: "root-chat", Title: "Root title",
		UpdatedAt: now.Add(-40 * 24 * time.Hour),
	}
	rows := []sessionhistory.Row{
		testRow("segment-two", now.Add(-20*24*time.Hour), func(r *sessionhistory.Row) {
			r.Session.MachineID = "machine-a"
			r.Session.Title = "Private segment title"
		}),
		testRow("deleted-segment", now.Add(-19*24*time.Hour), nil),
		testRow("plain-chat", now.Add(-25*24*time.Hour), nil),
	}
	for _, includeArchived := range []bool{false, true} {
		t.Run(map[bool]string{false: "old-window", true: "include-archived"}[includeArchived], func(t *testing.T) {
			index.calls = 0
			opts := NewOptions(includeArchived, []string{"machine-a"}, func(m string) string { return m },
				historyCallFor(rows), func() time.Time { return now }).
				Logical(index.lookup, func(a, b string) bool { return a == b }).
				Read(since, time.Time{}, 50, 0, "")
			res := Run(context.Background(), opts, []proto.Session{liveRoot})
			if res.Total != 2 || len(res.Items) != 2 {
				t.Fatalf("total/items = %d/%d, want 2: %+v", res.Total, len(res.Items), res.Items)
			}
			if res.Items[0].ID != "root-chat" || res.Items[1].ID != "plain-chat" {
				t.Fatalf("ids = %s, %s; want root-chat, plain-chat", res.Items[0].ID, res.Items[1].ID)
			}
			if !res.Items[0].Updated.Equal(now.Add(-20 * 24 * time.Hour)) {
				t.Errorf("root updated = %v, want the private segment's newer activity", res.Items[0].Updated)
			}
			if res.Items[0].Title != "Root title" {
				t.Errorf("root title = %q, live decoration must win", res.Items[0].Title)
			}
			for _, item := range res.Items {
				switch item.ID {
				case "segment-two", "deleted-segment", "deleted-root":
					t.Errorf("private/deleted id leaked: %s", item.ID)
				}
			}
			if index.calls == 0 {
				t.Fatal("logical index was not consulted")
			}
		})
	}
}

func TestRunKeepsOneRootWhenHistoryUsesAMachineAlias(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	since := now.Add(-30 * 24 * time.Hour)
	root := logicalFixtureConversation("machine-a", "root-chat", now.Add(-26*24*time.Hour), false)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"machine-old", "root-chat"}:   root,
		{"machine-old", "segment-two"}: root,
	}}
	rows := []sessionhistory.Row{
		testRow("root-chat", now.Add(-24*24*time.Hour), nil),
		testRow("segment-two", now.Add(-23*24*time.Hour), nil),
	}
	sameMachine := func(a, b string) bool {
		return (a == "machine-old" && b == "machine-a") || (a == b)
	}
	opts := NewOptions(false, []string{"machine-old"}, func(m string) string { return m },
		historyCallFor(rows), func() time.Time { return now }).
		Logical(index.lookup, sameMachine).
		Read(since, time.Time{}, 50, 0, "")
	live := []proto.Session{{MachineID: "machine-a", SessionID: "root-chat", UpdatedAt: now.Add(-26 * 24 * time.Hour)}}
	res := Run(context.Background(), opts, live)
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root-chat" {
		t.Fatalf("alias root result = %+v, want exactly one root-chat", res.Items)
	}
	if !res.Items[0].Updated.Equal(now.Add(-23 * 24 * time.Hour)) {
		t.Errorf("root updated = %v, want newest segment activity", res.Items[0].Updated)
	}
}

func TestRunFailsClosedWhenTheLogicalIndexIsUnavailable(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	index := &logicalIndexFixture{err: errors.New("index unavailable")}
	rows := []sessionhistory.Row{testRow("plain-chat", now.Add(-20*24*time.Hour), nil)}
	opts := NewOptions(true, []string{"machine-a"}, func(m string) string { return m },
		historyCallFor(rows), func() time.Time { return now }).
		Logical(index.lookup, nil).
		Read(now.Add(-30*24*time.Hour), time.Time{}, 50, 0, "")
	res := Run(context.Background(), opts, nil)
	if res.Total != 0 || len(res.Items) != 0 {
		t.Fatalf("history rows leaked with an unavailable index: %+v", res.Items)
	}
}

func TestFindRejectsPrivateAndDeletedSegments(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	root := logicalFixtureConversation("machine-a", "root-chat", time.Time{}, false)
	deleted := logicalFixtureConversation("machine-a", "deleted-root", time.Time{}, true)
	index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
		{"machine-old", "root-chat"}:       root,
		{"machine-old", "segment-two"}:     root,
		{"machine-old", "deleted-segment"}: deleted,
	}}
	rows := []sessionhistory.Row{
		testRow("root-chat", now.Add(-20*24*time.Hour), nil),
		testRow("segment-two", now.Add(-20*24*time.Hour), nil),
		testRow("deleted-segment", now.Add(-20*24*time.Hour), nil),
	}
	opts := NewOptions(true, []string{"machine-old"}, func(m string) string { return m },
		historyCallFor(rows), func() time.Time { return now }).
		Logical(index.lookup, func(a, b string) bool {
			return (a == "machine-old" && b == "machine-a") || a == b
		})

	found, err := Find(ctx, opts, nil, "root-chat")
	if err != nil || found == nil {
		t.Fatalf("root Find = %v, %v", found, err)
	}
	if found.MachineID != "machine-a" || found.SessionID != "root-chat" {
		t.Fatalf("root identity = %s/%s, want machine-a/root-chat", found.MachineID, found.SessionID)
	}
	for _, id := range []string{"segment-two", "deleted-segment"} {
		if _, err := Find(ctx, opts, nil, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%q) error = %v, want ErrNotFound", id, err)
		}
	}

	// A private id already present in a stale live slice is refused too.
	livePrivate := []proto.Session{{MachineID: "machine-old", SessionID: "segment-two"}}
	if _, err := Find(ctx, opts, livePrivate, "segment-two"); !errors.Is(err, ErrNotFound) {
		t.Errorf("live private Find error = %v, want ErrNotFound", err)
	}

	// An index read error cannot degrade into treating the requested id as ordinary.
	index.err = errors.New("index unavailable")
	if _, err := Find(ctx, opts, nil, "root-chat"); !errors.Is(err, ErrNotFound) {
		t.Errorf("index-error Find error = %v, want ErrNotFound", err)
	}
}
