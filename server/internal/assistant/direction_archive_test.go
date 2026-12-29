//go:build !assistant_shard || assistant_todo

package assistant

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
)

func TestArchiveEndsDirection(t *testing.T) {
	for _, via := range []string{"tool", "http"} {
		t.Run(via, func(t *testing.T) {
			s, _ := directionRouteEnv(t, "side1", "side2")
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"side1", "side2"} })
			readBack := probeProfileWrite(t, s.store())
			path := "/api/v1/assistant/conversations/side1"
			if w := serve(s, "DELETE", path, `{"machine_id":"server"}`); w.Code != 400 {
				t.Fatalf("delete active direction: %d %s", w.Code, w.Body)
			}
			if via == "tool" {
				if _, err := runJSON(t, s, "conv1", "conversation_archive", map[string]any{"id": "side1"}); err != nil {
					t.Fatal(err)
				}
			} else if w := serve(s, "POST", path+"/archive", ""); w.Code != 200 {
				t.Fatalf("archive: %d %s", w.Code, w.Body)
			}
			if !s.archive().Has("side1") || !slices.Equal(s.settings(ctx).Leaders, []string{"side2"}) || !slices.Equal(readBack().Leaders, []string{"side2"}) {
				t.Fatalf("archived=%v, leaders=%v", s.archive().Has("side1"), s.settings(ctx).Leaders)
			}
			s.directionsSync(ctx)
			if d := s.directions().Of("side1"); d == nil || d.EndedAt == nil {
				t.Fatalf("direction record after archive: %+v", d)
			}
			if _, err := s.makeDirection(ctx, "side1", "", "", ""); err == nil {
				t.Fatal("pinned an archived conversation")
			}
			if via == "tool" {
				if _, err := runJSON(t, s, "conv1", "conversation_unarchive", map[string]any{"id": "side1"}); err != nil {
					t.Fatal(err)
				}
				if s.isLeader(ctx, "side1") || s.archive().Has("side1") {
					t.Fatal("restoring a chat must leave it an ordinary conversation")
				}
			}
			if w := serve(s, "DELETE", path, `{"machine_id":"server"}`); w.Code != 200 {
				t.Fatalf("delete former direction: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestLegacyArchivedDirectionSlots(t *testing.T) {
	ctx := t.Context()
	var active []string
	for i := range 17 {
		active = append(active, fmt.Sprintf("side-%d", i))
	}
	s, f := directionRouteEnv(t, append(slices.Clone(active[1:]), "new-side")...)
	// One of the active chats belongs to an offline computer with an empty inventory.
	f.setSessions("laptop")
	f.mu.Lock()
	f.offline["laptop"] = true
	f.mu.Unlock()
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m[active[0]] = &directionowner.Direction{MachineID: "laptop", By: directionowner.ByUser}
	})
	saved, _ := s.directions().All(ctx)
	mustDo(t, s.store().PutSetting(ctx, settings.DirectionsKey, saved))
	if err := s.commitConversationDeletion(ctx, deletedConversation{Machine: "other", ID: active[0]}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old-a", "old-b", "old-c"} {
		if _, err := s.archive().Set(ctx, "server", id, true, titleByUser); err != nil {
			t.Fatal(err)
		}
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = append(slices.Clone(active), "old-a", "old-b", "old-c") })
	if got := s.view(ctx, false).Leaders; !slices.Equal(got, active) {
		t.Fatalf("profile leaders before pin: %q, want %q", got, active)
	}
	if w := serve(s, http.MethodPost, "/api/v1/assistant/directions/new-side/make", ""); w.Code != 200 {
		t.Fatalf("pin with 17 active directions: %d %s", w.Code, w.Body)
	}
	if want := append(slices.Clone(active), "new-side"); !slices.Equal(s.settings(ctx).Leaders, want) {
		t.Fatalf("leaders = %v, want %v", s.settings(ctx).Leaders, want)
	}
}

// Old settings could name a leader before its hosting computer was recorded.
func TestLegacyArchivedDirectionSlotsUnknownHost(t *testing.T) {
	s, _ := directionRouteEnv(t)
	ctx := t.Context()
	if err := s.commitConversationDeletion(ctx, deletedConversation{Machine: "server", ID: "unlocated"}); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"unlocated"} })
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.directionsSync(ctx)
		if !s.isLeader(ctx, "unlocated") {
			t.Fatal("a deletion on an unverified host ended a direction")
		}
	}
}

func TestArchiveHandsDirectionTasksToMain(t *testing.T) {
	e := newUnpinEnv(t)
	ctx := t.Context()
	reminder, err := e.s.createTodo(ctx, "Collect the results", "", "lead1", "")
	if err != nil {
		t.Fatal(err)
	}
	direction, at := "lead1", time.Now().UTC().Add(24*time.Hour).Truncate(time.Second)
	if _, err := e.s.editTodo(ctx, reminder.ID, db.TodoEdit{DirectionID: &direction, SetRemind: true, RemindAt: &at}); err != nil {
		t.Fatal(err)
	}
	if w := serve(e.s, "POST", "/api/v1/assistant/conversations/lead1/archive", ""); w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body)
	}
	e.handedBack(e.s)
	e.delivered()
	if got := todoNow(e.s, reminder.ID); got.Supervision != nil || got.RemindAt == nil || !got.RemindAt.Equal(at) || got.DirectionID != "" || got.Origin != "lead1" {
		t.Fatalf("archiving must clear the ended direction label and preserve the reminder: %+v", got)
	}
	if w := serve(e.s, "POST", "/api/v1/assistant/conversations/lead1/unarchive", ""); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	e.restartAndRepin()
}

func TestDirectionArchiveFailureAndStaleApproval(t *testing.T) {
	s, _ := directionRouteEnv(t, "first", "second")
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"first"} })
	proposal, err := s.setLeaders(ctx, []byte(`["first","second"]`))
	if err != nil {
		t.Fatal(err)
	}
	store := s.store().(*memStore)
	store.FailPuts(errors.New("write failed"))
	if _, err := s.archive().Set(ctx, "server", "first", true, titleByUser); err == nil || s.archive().Has("first") || !s.isLeader(ctx, "first") {
		t.Fatalf("archive write failure: %v, leaders %v", err, s.settings(ctx).Leaders)
	}
	store.FailPuts(nil)
	if _, err := s.archive().Set(ctx, "server", "second", true, titleByUser); err != nil {
		t.Fatal(err)
	}
	if _, err := proposal.apply(ctx); err == nil || s.isLeader(ctx, "second") {
		t.Fatal("a proposal approved after archive pinned the archived conversation")
	}
}

func TestOutsideDirectionReusesArchivedSlot(t *testing.T) {
	e := outsideDirectionEnv(t, &memStore{})
	ctx := t.Context()
	first, err := e.s.createOutsideDirection(ctx, directionCreateInput{Name: "Outside", Project: "release"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.archive().Set(ctx, "server", "old", true, titleByUser); err != nil {
		t.Fatal(err)
	}
	leaders := []string{first.ID, "old"}
	for i := len(leaders); i < leadersMost; i++ {
		leaders = append(leaders, fmt.Sprintf("kept-%d", i))
	}
	setSettings(t, e.s, func(v *Settings) { v.Leaders = leaders })
	next, err := e.s.createOutsideDirection(ctx, directionCreateInput{Name: "New outside", Project: "release"})
	if err != nil {
		t.Fatal(err)
	}
	got := e.s.settings(ctx).Leaders
	if len(got) != leadersMost || got[0] != first.ID || got[len(got)-1] != next.ID || slices.Contains(got, "old") {
		t.Fatalf("outside directions after repair: %q", got)
	}
	if _, err := e.s.createOutsideDirection(ctx, directionCreateInput{Name: "Too many", Project: "release"}); !errors.Is(err, directionowner.ErrConflict) {
		t.Fatalf("real limit: %v", err)
	}
}
