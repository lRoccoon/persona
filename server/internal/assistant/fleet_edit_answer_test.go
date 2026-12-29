//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/proto"
)

func editableAnswerFleet(t *testing.T) (*fleetTest, proto.Interaction, <-chan proto.Resolution) {
	t.Helper()
	ft := newFleetTest(t)
	ix := proto.Interaction{ID: "ix_edit", MachineID: "mac", SessionID: "agent", Kind: proto.IxPermission, ToolName: "Bash",
		EditableText: "original text", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
	return ft, ix, cardbooktest.AnswersTo(t, &ft.s.fleet.cards, pendCard(ft.s, cardbooktest.Card{Ix: ix}))
}

func TestEditedTextAnswerValidation(t *testing.T) {
	ft, ix, done := editableAnswerFleet(t)
	yes := true
	for _, tc := range []struct {
		name string
		r    proto.Resolution
	}{
		{name: "not an editable card", r: proto.Resolution{Allow: &yes, EditedText: "changed"}},
		{name: "deny with edited text", r: proto.Resolution{Allow: new(bool), EditedText: "changed"}},
		{name: "always with edited text", r: proto.Resolution{Allow: &yes, EditedText: "changed", Always: true}},
		{name: "deny note with edited text", r: proto.Resolution{Allow: &yes, EditedText: "changed", Message: "why"}},
		{name: "answers with edited text", r: proto.Resolution{Allow: &yes, EditedText: "changed", Answers: map[string]string{"q": "a"}}},
		{name: "blank text", r: proto.Resolution{Allow: &yes, EditedText: "  \n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := ft
			if tc.name == "not an editable card" {
				ft, _, _ = editableAnswerFleet(t)
				cardbooktest.Change(t, &ft.s.fleet.cards, ix.ID, func(ix *proto.Interaction) { ix.EditableText = "" })
			}
			if err := ft.s.resolve(ix.ID, tc.r); !errors.Is(err, cardanswer.ErrInvalidEditedAnswer) {
				t.Fatalf("resolve(%+v) = %v, want cardanswer.ErrInvalidEditedAnswer", tc.r, err)
			}
			if _, ok := ft.s.pendingIx(ix.ID); !ok {
				t.Fatal("an invalid edit consumed the card")
			}
		})
	}

	if err := ft.s.resolve(ix.ID, proto.Resolution{Allow: &yes, EditedText: "edited text"}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.EditedText != "edited text" {
		t.Fatalf("the hook received %+v", got)
	}
}

func TestEditedTextRouteRejectsInvalidCombination(t *testing.T) {
	ft, ix, _ := editableAnswerFleet(t)
	h := ft.s.fleetHandler(http.NotFoundHandler())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(`{"allow":true,"edited_text":"changed","message":"extra"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid edit returned %d %s", w.Code, w.Body)
	}
	if _, ok := ft.s.pendingIx(ix.ID); !ok {
		t.Fatal("the route consumed the invalid edit's card")
	}
}

func TestEditedTextRouteScrubsEditedFrom(t *testing.T) {
	ft, ix, done := editableAnswerFleet(t)
	h := ft.s.fleetHandler(http.NotFoundHandler())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(`{"allow":true,"edited_text":"changed","edited_from":"spoofed"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("resolve with scrubbed edited_from returned %d %s", w.Code, w.Body)
	}
	got := <-done
	if got.EditedText != "changed" || got.EditedFrom != "" {
		t.Fatalf("hook resolution = %+v, want EditedText=changed and EditedFrom empty", got)
	}
}

func TestDenyNoteStillReachesTheHook(t *testing.T) {
	ft, ix, done := editableAnswerFleet(t)
	no := false
	if err := ft.s.resolve(ix.ID, proto.Resolution{Allow: &no, Message: "change the greeting"}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.Message != "change the greeting" {
		t.Fatalf("deny reason = %q", got.Message)
	}
}
