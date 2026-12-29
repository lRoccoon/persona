package agentprefs

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub's deletion notes: a row deleted while it was finished stays hidden until it runs or is used again; notes
// without a machine or a session are dropped; SetHubDeleted says whether the notes changed.
func TestHubDeletedNotes(t *testing.T) {
	c, _ := newPrefs(t, nil)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	before, after := at.Add(-time.Hour), at.Add(time.Hour)
	done := func(id string, updated time.Time) proto.Session {
		return proto.Session{SessionID: id, Status: proto.StatusDone, UpdatedAt: updated}
	}
	list := []proto.Session{done("s1", before), done("s2", after), done("s3", before), done("s4", before)}
	if c.SessionHiddenByHubDeletion("mac", list[0]) {
		t.Fatal("hidden before any note")
	}
	if got := c.WithoutHubDeleted("mac", list); &got[0] != &list[0] || len(got) != 4 {
		t.Fatal("WithoutHubDeleted copied a list nothing hides")
	}

	notes := assistantwire.DeletedSessions{Sessions: []assistantwire.DeletedSession{
		{MachineID: "mac", SessionID: "s1", DeletedAt: at},
		{MachineID: "mac", SessionID: "s2", DeletedAt: at},
		{MachineID: "mac", SessionID: "s4", DeletedAt: at},
		{MachineID: "", SessionID: "s3", DeletedAt: at},
		{MachineID: "mac", SessionID: "", DeletedAt: at},
		{MachineID: "pc", SessionID: "s3", DeletedAt: at},
	}}
	if !c.SetHubDeleted(notes) {
		t.Fatal("the first notes changed nothing")
	}
	same := notes
	same.Sessions = append([]assistantwire.DeletedSession(nil), notes.Sessions...)
	same.Sessions[0].DeletedAt = at.In(time.FixedZone("UTC+8", 8*3600)) // the same instant
	if c.SetHubDeleted(same) {
		t.Fatal("the same notes again changed them")
	}
	if got, want := c.hubDeletedAt("mac"), map[string]time.Time{"s1": at, "s2": at, "s4": at}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notes for mac: %v, want %v", got, want)
	}
	later := notes
	later.Sessions = append([]assistantwire.DeletedSession(nil), notes.Sessions...)
	later.Sessions[0].DeletedAt = after
	if !c.SetHubDeleted(later) {
		t.Fatal("a session deleted again later changed nothing")
	}
	if got, want := c.hubDeletedAt("mac"), map[string]time.Time{"s1": after, "s2": at, "s4": at}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notes for mac after the later deletion: %v, want %v", got, want)
	}
	if !c.SetHubDeleted(notes) {
		t.Fatal("the first notes again changed nothing")
	}
	for i, want := range []bool{true, false, false, true} {
		if got := c.SessionHiddenByHubDeletion("mac", list[i]); got != want {
			t.Fatalf("%s hidden %v, want %v", list[i].SessionID, got, want)
		}
	}
	if c.SessionHiddenByHubDeletion("pc", done("s1", before)) || !c.SessionHiddenByHubDeletion("pc", done("s3", before)) {
		t.Fatal("notes are per machine")
	}

	got := c.WithoutHubDeleted("mac", list)
	if want := []proto.Session{list[1], list[2]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("WithoutHubDeleted: %v, want %v", got, want)
	}
	if &got[0] == &list[1] || list[0].SessionID != "s1" {
		t.Fatal("WithoutHubDeleted wrote into its argument")
	}
	inPlace := append([]proto.Session(nil), list...)
	if n := testing.AllocsPerRun(50, func() {
		copy(inPlace, list)
		c.FilterHubDeletedInPlace("mac", inPlace)
	}); n != 0 {
		t.Fatalf("filtering an owned list allocated %v times", n)
	}
	copy(inPlace, list)
	kept := c.FilterHubDeletedInPlace("mac", inPlace)
	if want := []proto.Session{list[1], list[2]}; !reflect.DeepEqual(kept, want) || &kept[0] != &inPlace[0] {
		t.Fatalf("FilterHubDeletedInPlace: %v, want %v in the same array", kept, want)
	}
	if got := c.FilterHubDeletedInPlace("tv", list); len(got) != 4 || &got[0] != &list[0] {
		t.Fatal("a machine without notes keeps its list")
	}

	if !c.SetHubDeleted(assistantwire.DeletedSessions{}) || c.SessionHiddenByHubDeletion("mac", list[0]) {
		t.Fatal("notes taken back")
	}
}

func TestHubSessionHidden(t *testing.T) {
	c, _ := newPrefs(t, nil)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	before, after := at.Add(-time.Hour), at.Add(time.Hour)
	c.SetHubDeleted(assistantwire.DeletedSessions{Sessions: []assistantwire.DeletedSession{
		{MachineID: "mac", SessionID: "s-del", DeletedAt: at},
	}})

	if c.HubSessionHidden("", "s-del", proto.Session{}, false) || c.HubSessionHidden("mac", "", proto.Session{}, false) {
		t.Fatal("empty machine or session must not be hidden")
	}
	if !c.HubSessionHidden("mac", "s-del", proto.Session{}, false) {
		t.Fatal("unlisted deleted session must be hidden")
	}
	if c.HubSessionHidden("mac", "s-other", proto.Session{}, false) {
		t.Fatal("unlisted non-deleted session must stay visible")
	}
	if !c.HubSessionHidden("mac", "s-del", proto.Session{SessionID: "s-del", Status: proto.StatusDone, UpdatedAt: before}, true) {
		t.Fatal("listed session older than deletion must be hidden")
	}
	if c.HubSessionHidden("mac", "s-del", proto.Session{SessionID: "s-del", Status: proto.StatusDone, UpdatedAt: after}, true) {
		t.Fatal("listed session revived with newer activity must stay visible")
	}
}

func TestAssistantConversationPointLookup(t *testing.T) {
	c, _ := newPrefs(t, nil)
	ctx := context.Background()
	row := proto.Session{SessionID: "target", Assistant: true}
	reads := 0
	archive := func(_ context.Context, machine, id string) (proto.Session, bool, error) {
		reads++
		return row, machine == "box" && id == row.SessionID, nil
	}
	visible := func(_ context.Context, machine string, rows []proto.Session, complete bool) []proto.Session {
		if len(rows) != 1 || complete {
			t.Fatal("expected a single partial row")
		}
		if machine == "hidden" {
			return nil
		}
		return rows
	}
	if c.VisibleAssistant(ctx, "hidden", "target", row, visible) || c.VisibleAssistant(ctx, "box", "other", row, visible) {
		t.Fatal("hidden or mismatched hub row accepted")
	}
	check := func(machine string, live proto.Session, found bool, err error) bool {
		return c.AssistantConversation(ctx, machine, "target", func() (proto.Session, bool, error) {
			return live, found, err
		}, archive, visible)
	}
	if !check("box", row, true, nil) || check("hidden", row, true, nil) ||
		check("box", proto.Session{SessionID: "target"}, true, nil) ||
		check("box", proto.Session{}, false, context.Canceled) || reads != 0 {
		t.Fatal("live lookup fell through to the archive or ignored visibility")
	}
	if !check("box", proto.Session{}, false, nil) || check("other", proto.Session{}, false, nil) || reads != 2 {
		t.Fatal("archive lookup did not use the machine and session key")
	}
}
