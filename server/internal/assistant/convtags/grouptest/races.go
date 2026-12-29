package grouptest

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func Seed(t *testing.T, st platform.Store, machine string) {
	t.Helper()
	Put(t, st, settings.ProfileKey, map[string]any{"machine_id": machine, "main": Main, "conversation_groups": json.RawMessage(Planning), "conversation_tag_filters": []string{"planning", "trip"}, "todos_v2_digest_window_minutes": 30})
	Put(t, st, convtags.BookKey, convtags.Records{Main: {MachineID: machine, Tags: []string{"planning", "misc"}, By: "user"}, Other: {MachineID: machine, Tags: []string{"planning", "keep"}, By: "user"}})
}
func Tombstone(t *testing.T, st platform.Store, machine string) {
	t.Helper()
	Put(t, st, db.ConversationDeletionsKey, map[string]any{archiveread.RuntimeListID(machine, Other): map[string]any{"machine_id": machine, "session_id": Other, "at": time.Now().UTC()}})
}
func WantTrip(t *testing.T, st platform.Store, machine string) {
	t.Helper()
	v := Read[struct {
		Groups []w.ConversationGroup `json:"conversation_groups"`
	}](t, st, settings.ProfileKey)
	book := Read[convtags.Records](t, st, convtags.BookKey)
	m, s := book[Main], book[Other]
	if !slices.Equal(v.Groups, []w.ConversationGroup{{Tag: "planning", Color: "blue"}, {Tag: "trip", Color: "green"}}) || m == nil || s == nil || !slices.Equal(m.Tags, []string{"planning", "misc"}) || !slices.Equal(s.Tags, []string{"keep", "trip"}) || s.MachineID != machine || s.By != "user" {
		t.Fatalf("committed groups=%v main=%+v member=%+v", v.Groups, m, s)
	}
}

type Edit struct {
	Method, Path, Body string
	Status             int
}

func (e Edit) Refused(t *testing.T, s http.Handler) {
	t.Helper()
	p := new(Trace)
	p.Edit(t, s, e.Method, e.Path, e.Body, e.Status, false)
	p.WantCAS(t, 0, nil)
}

// These refusals are checked both at the wire/store boundary and against a non-loading
// snapshot of the manager's private cache. FullTags makes the candidate an eleventh tag.
var FullTags = []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10"}

func NoOpAndInvalid() []Edit {
	return []Edit{
		{http.MethodPut, Groups, `{"expected_conversation_groups":` + Planning + `,"conversation_groups":` + Planning + `}`, 200},
		{http.MethodPut, Move, Trip, 400}, {http.MethodPut, Move, `{"group":"removed","expected_conversation_groups":[{"tag":"planning","color":"blue"},{"tag":"removed","color":"green"}]}`, 409},
		{http.MethodPut, Groups, `{"conversation_groups":[]}`, 400}, {http.MethodPut, Groups, `{"conversation_groups":[],"expected_conversation_groups":null}`, 400},
		{http.MethodPut, Groups, `{"expected_conversation_groups":[]}`, 400}, {http.MethodPut, Groups, `{"conversation_groups":null,"expected_conversation_groups":[]}`, 400},
	}
}
func AfterExplicitEmpty() []Edit {
	var out []Edit
	for _, e := range []Edit{{http.MethodPut, Move, `"group":"trip"`, 0}, {http.MethodPost, Rename, `"from":"planning","to":"plans"`, 0}} {
		for _, expected := range []string{`,"expected_conversation_groups":null`, `,"expected_conversation_group":[]`} {
			out = append(out, Edit{e.Method, e.Path, "{" + e.Body + expected + "}", 400})
		}
		out = append(out, Edit{e.Method, e.Path, "{" + e.Body + `,"expected_conversation_groups":` + Planning + "}", 409})
	}
	return append(out, Edit{http.MethodPost, Rename, `{"from":"planning","to":"plans","expected_conversation_groups":[]}`, 404})
}
func BatchOnly() []Edit {
	return []Edit{{http.MethodPut, Groups, `{"conversation_groups":` + Planning + `,"expected_conversation_groups":` + Planning + `}`, http.StatusBadRequest}, {http.MethodPut, Move, Trip, http.StatusBadRequest}, {http.MethodPost, Rename, `{"from":"planning","to":"trip","expected_conversation_groups":` + Planning + `}`, http.StatusBadRequest}}
}

// RaceMove changes one durable row after the move captured its revisions, or fails
// the transaction. The recorded pair is the winner, not the loser's proposed values.
func RaceMove(t *testing.T, st *Store, h http.Handler, which string) {
	t.Helper()
	before := Pair(t, st)
	winner := before
	p := new(Trace)
	status := http.StatusOK
	switch which {
	case "profile":
		status = 409
		p.BeforeCAS = func() {
			profile := Read[map[string]json.RawMessage](t, st, settings.ProfileKey)
			profile["conversation_groups"] = json.RawMessage(`[{"tag":"planning","color":"blue"},{"tag":"elsewhere","color":"amber"}]`)
			Put(t, st, settings.ProfileKey, profile)
			winner[0] = ReadRow(t, st, settings.ProfileKey)
		}
	case "tags":
		status = 409
		p.BeforeCAS = func() {
			book := Read[convtags.Records](t, st, convtags.BookKey)
			book[Main].Tags = append(book[Main].Tags, "other-device")
			Put(t, st, convtags.BookKey, book)
			winner[1] = ReadRow(t, st, convtags.BookKey)
		}
	case "failure":
		status = 500
		st.FailPuts(errors.New("test write failure"))
		defer st.FailPuts(nil)
	case "success":
	default:
		t.Fatalf("unknown competing write %q", which)
	}
	interleave := p.BeforeCAS
	p.BeforeCAS = func() {
		if Pair(t, st) != before {
			t.Fatal("move changed a durable row before its conditional transaction")
		}
		if interleave != nil {
			interleave()
		}
	}
	p.Edit(t, h, http.MethodPut, Move, Trip, status, status == 200)
	p.WantCAS(t, 1, map[string]int64{settings.ProfileKey: before[0].Rev, convtags.BookKey: before[1].Rev, db.ConversationDeletionsKey: 0}, settings.ProfileKey, convtags.BookKey)
	after := Pair(t, st)
	if status == 200 {
		if after[0].Rev != before[0].Rev+1 || after[1].Rev != before[1].Rev+1 {
			t.Fatal("move must advance both revisions once")
		}
	} else if after != winner {
		t.Fatal("failed move wrote a row or lost the winner")
	}
}

// LosingWriter runs an ordinary writer on one Service; the other Service commits a full move
// inside its CAS. Written side rows must exist before arming the race so their entire values
// and revisions can be checked afterwards. No success publication belongs to the loser.
func LosingWriter(t *testing.T, st *CompositeStore, winner http.Handler, machine string, expected map[string]int64, writes, sideRows []string, run func(*Trace)) {
	t.Helper()
	sides := map[string]Row{}
	for _, k := range sideRows {
		sides[k] = ReadRow(t, st, k)
	}
	before := Pair(t, st)
	var won [2]Row
	p := &Trace{BeforeCAS: func() {
		if Pair(t, st) != before {
			t.Fatal("loser changed a row before the winning move")
		}
		new(Trace).Edit(t, winner, http.MethodPut, Move, Trip, 200, true)
		WantTrip(t, st, machine)
		// Moving a conversation into a tag group makes it resident, so the winner also records its direction (#45710).
		// What the loser must leave alone is the rows as the winner left them.
		for _, k := range sideRows {
			sides[k] = ReadRow(t, st, k)
		}
		won = Pair(t, st)
		if won[0].Rev != before[0].Rev+1 || won[1].Rev != before[1].Rev+1 {
			t.Fatal("winning move must advance both rows once")
		}
	}}
	run(p)
	p.WantCAS(t, 1, expected, writes...)
	p.WantEvents(t, 0)
	if won != Pair(t, st) {
		t.Fatal("loser changed the winning profile or tag book")
	}
	for k, row := range sides {
		if ReadRow(t, st, k) != row {
			t.Fatalf("loser changed %s", k)
		}
	}
}
