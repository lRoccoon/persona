//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"strings"
	"testing"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
)

func directionSessionTitle(t *testing.T, snap Snapshot, id string) string {
	t.Helper()
	for _, session := range snap.Sessions {
		if session.SessionID == id {
			return session.Title
		}
	}
	t.Fatalf("snapshot has no conversation %s", id)
	return ""
}

func TestDirectionSessionTitleIsItsNameAndRestoresTheOrdinaryTitle(t *testing.T) {
	e := directionTitleEnv(t)
	ctx := t.Context()
	raw, _ := e.s.titles.Snapshot()
	snap := e.s.snapshotWithCards(ctx)
	if got, _, _ := switchAllConversation(e.s, ctx, "", "lead0001"); got != "Platform supervisor" || directionSessionTitle(t, snap, "lead0001") != "Platform supervisor" {
		t.Fatalf("active direction title: snapshot=%q switchAll=%q", directionSessionTitle(t, snap, "lead0001"), got)
	}
	if from, _ := e.s.decisionBackground(ctx, Todo{ID: "todo_x", Origin: "lead0001"}); from.Title != "Platform supervisor" {
		t.Fatalf("a decision from the leader is not named by its direction: %+v", from) // #29059
	}
	if got, _, _ := switchAllConversation(e.s, ctx, "", "conv_main"); got != "Persona" || directionSessionTitle(t, snap, "conv_main") != "Persona" {
		t.Fatalf("main title changed: %q", got)
	}
	if got, _, _ := switchAllConversation(e.s, ctx, "", "agy-a1b2c3d4-unnamed"); got != "" || directionSessionTitle(t, snap, "side0001") != raw["side0001"].Title() {
		t.Fatalf("unnamed=%q side0001=%q", got, directionSessionTitle(t, snap, "side0001"))
	}
	e.s.pubMu.Lock()
	before := e.s.seq
	e.s.pubMu.Unlock()
	if err := e.s.setDirectionName(ctx, "lead0001", "Release supervisor", directionowner.ByUser); err != nil {
		t.Fatal(err)
	}
	e.s.pubMu.Lock()
	after := e.s.seq
	e.s.pubMu.Unlock()
	if after <= before || directionSessionTitle(t, e.f.lastSnapshot(), "lead0001") != "Release supervisor" {
		t.Fatal("the name change did not publish its new session title immediately")
	}
	if err := e.s.setDirectionName(ctx, "lead0001", "", directionowner.ByUser); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := switchAllConversation(e.s, ctx, "", "lead0001"); got != "Handoff notes" || directionSessionTitle(t, e.s.snapshotWithCards(ctx), "lead0001") != "Handoff notes" {
		t.Fatalf("cleared name's fallback: switchAll=%q", got)
	}
	if from, _ := e.s.decisionBackground(ctx, Todo{ID: "todo_x", Origin: "lead0001"}); from.Title == "Platform supervisor" {
		t.Fatalf("an unnamed direction's decision keeps the old name: %+v", from)
	}
	stored, _ := e.s.titles.Snapshot()
	if stored["lead0001"] != raw["lead0001"] {
		t.Fatal("display projection rewrote the stored ordinary title")
	}
	e.leaders()
	if got := directionSessionTitle(t, e.s.snapshotWithCards(ctx), "lead0001"); got != raw["lead0001"].Title() {
		t.Fatalf("ended direction did not restore its ordinary title: %q", got)
	}
}

func TestDirectionSessionTitleKeepsTheCanonicalOfflineProjectName(t *testing.T) {
	e := directionTitleEnv(t)
	editDirections(t, e.s, func(m map[string]*directionowner.Direction) {
		d := m["lead0001"]
		d.Name, d.NameBy, d.Project = "", "", "platform"
		d.Told = &directionowner.LeaderTold{Name: "Platform project", Project: "platform"}
	})
	if got := directionSessionTitle(t, e.s.snapshot(t.Context()), "lead0001"); got != "Platform project" {
		t.Fatalf("offline project fallback differs from the direction tree: %q", got)
	}
}

func TestDirectionConversationRenameUsesAPlainName(t *testing.T) {
	e := directionTitleEnv(t)
	ctx := context.Background()
	for _, caller := range []string{"lead0001", "side0001"} {
		if _, err := runJSON(t, e.s, caller, "conversation_rename", map[string]any{"id": "lead0001", "name": "Other supervisor"}); err == nil || !strings.Contains(err.Error(), "only the main conversation") {
			t.Fatalf("direction-name permission from %s: %v", caller, err)
		}
	}
	if _, err := runJSON(t, e.s, "conv_main", "conversation_rename", map[string]any{"id": "lead0001", "name": "Release supervisor"}); err != nil {
		t.Fatalf("plain name without kind/topic: %v", err)
	}
	if got := directionSessionTitle(t, e.s.snapshotWithCards(ctx), "lead0001"); got != "Release supervisor" {
		t.Fatalf("plain rename gained a date or kind: %q", got)
	}
	if err := e.s.setDirectionName(ctx, "lead0001", "Owner project", directionowner.ByUser); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"id": "lead0001", "name": "New supervisor"}
	if _, err := runJSON(t, e.s, "conv_main", "conversation_rename", args); err == nil || !strings.Contains(err.Error(), "user_asked") {
		t.Fatalf("user-chosen name was not protected: %v", err)
	}
	args["user_asked"] = true
	if _, err := runJSON(t, e.s, "conv_main", "conversation_rename", args); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, e.s, "conv_main", "conversation_rename", map[string]any{
		"id": "side0001", "kind": "研究", "topic": "A question", "user_asked": true}); err != nil {
		t.Fatalf("ordinary kind/topic rename: %v", err)
	}
	stored, _ := e.s.titles.Snapshot()
	if !strings.Contains(stored["side0001"].Title(), " | ") || stored["lead0001"].Title() != "1117 | 文档 | Handoff notes" {
		t.Fatal("ordinary-title storage or formatting changed")
	}
}

func TestDirectionSessionTitleDoesNotOpenTheKnowledgeBase(t *testing.T) {
	e := directionTitleEnv(t)
	e.s.knowledge = newKnowledge(e.s, &knowledge.Options{Dir: t.TempDir()})
	e.f.mu.Lock()
	e.f.hello.KB = &KBSettings{}
	e.f.mu.Unlock()
	t.Cleanup(e.s.knowledge.End)
	if e.s.knowledge.Current() != nil {
		t.Fatal("the test's knowledge base was already open")
	}
	if got := directionSessionTitle(t, e.s.snapshot(t.Context()), "lead0001"); got != "Platform supervisor" {
		t.Fatalf("name before the knowledge base opens: %q", got)
	}
	if e.s.knowledge.Current() != nil {
		t.Fatal("title projection opened the knowledge base on the snapshot path")
	}
}

func TestDirectionConversationRenameFromTheAppUpdatesTheName(t *testing.T) {
	e := directionTitleEnv(t)
	before, _ := e.s.titles.Snapshot()
	if _, err := e.s.Rename(t.Context(), RenameParams{MachineID: "server", SessionID: "lead0001",
		Params: map[string]any{"title": "App-chosen supervisor"}}); err != nil {
		t.Fatal(err)
	}
	d := e.s.directions().Of("lead0001")
	if d.Name != "App-chosen supervisor" || d.NameBy != directionowner.ByUser {
		t.Fatalf("App rename did not set the canonical user name: %+v", d)
	}
	if got := directionSessionTitle(t, e.f.lastSnapshot(), "lead0001"); got != d.Name {
		t.Fatalf("App rename did not publish its display name: %q", got)
	}
	after, _ := e.s.titles.Snapshot()
	if after["lead0001"] != before["lead0001"] {
		t.Fatal("App direction rename changed the ordinary stored title")
	}
}
