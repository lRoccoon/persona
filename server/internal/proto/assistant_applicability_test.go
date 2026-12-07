package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// H1 contract types: the optional applicability triple on an AssistantEntry (the assembler's canonical entry shape)
// marshals in the wire order with omitempty, round-trips through both decode paths, and the strict write-boundary
// decoder still refuses an unknown field inside a new block. A zero entry keeps its exact old wire (the pinned
// TestAssistantEntryZeroWire golden plus the explicit absence check here).
func TestAssistantEntryApplicabilityWire(t *testing.T) {
	e := AssistantEntry{
		ID:     "memory-extension:qa-1",
		Status: AssistantEntryStatusActive,
		Where: &AssistantEntryWhere{Mode: AssistantEntryApplicabilityLimited,
			Places:   []AssistantEntryPlace{{Kind: AssistantEntryPlaceProject, ID: "qa-project-a", Name: "QA Project A"}},
			Excluded: []AssistantEntryPlace{{Kind: AssistantEntryPlaceTask, ID: "qa-task-once"}},
		},
		Who:  &AssistantEntryWho{Mode: AssistantEntryApplicabilityAny, Executors: []string{"main"}},
		When: &AssistantEntryWhen{Mode: AssistantEntryApplicabilityUnstated, End: &AssistantEntryWhenEnd{Event: "todo_closed", Ref: "qa-todo-1"}},
	}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	wire := string(data)
	for _, want := range []string{
		`"where":{"mode":"limited"`,
		`"places":[{"kind":"project","id":"qa-project-a","name":"QA Project A"}]`,
		`"excluded":[{"kind":"task","id":"qa-task-once"}]`,
		`"who":{"mode":"any","executors":["main"]}`,
		`"when":{"mode":"unstated","end":{"event":"todo_closed","ref":"qa-todo-1"}}`,
	} {
		if !strings.Contains(wire, want) {
			t.Errorf("wire %s missing %s", wire, want)
		}
	}

	// The lenient storage/read path round-trips the blocks.
	var got AssistantEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("lenient decode: %v", err)
	}
	if got.Where == nil || got.Where.Mode != AssistantEntryApplicabilityLimited || len(got.Where.Places) != 1 ||
		got.Where.Places[0].Kind != AssistantEntryPlaceProject || got.Where.Places[0].Name != "QA Project A" ||
		len(got.Where.Excluded) != 1 || got.Where.Excluded[0].ID != "qa-task-once" {
		t.Errorf("where round-trip wrong: %+v", got.Where)
	}
	if got.Who == nil || got.Who.Mode != AssistantEntryApplicabilityAny || !equalStrings(got.Who.Executors, []string{"main"}) {
		t.Errorf("who round-trip wrong: %+v", got.Who)
	}
	if got.When == nil || got.When.Mode != AssistantEntryApplicabilityUnstated || got.When.End == nil ||
		got.When.End.Event != "todo_closed" || got.When.End.Ref != "qa-todo-1" {
		t.Errorf("when round-trip wrong: %+v", got.When)
	}

	// The strict write-boundary decoder knows the new fields and accepts them.
	var strict AssistantEntry
	if err := strict.UnmarshalJSONStrict(data); err != nil {
		t.Fatalf("strict decode of known applicability blocks: %v", err)
	}
	if strict.Where == nil || strict.Who == nil || strict.When == nil {
		t.Fatal("strict decode lost the applicability blocks")
	}

	// An unknown field inside a new block is refused by the strict decoder (the entry boundary's existing rule).
	bad := []byte(`{"id":"qa-x","where":{"mode":"limited","unknown_dimension":1}}`)
	var badEntry AssistantEntry
	if err := badEntry.UnmarshalJSONStrict(bad); err == nil {
		t.Error("strict decode accepted an unknown field inside where")
	}

	// A zero entry emits none of the new keys, so entries without the triple keep byte-identical wire.
	zero, err := json.Marshal(AssistantEntry{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"where"`, `"who"`, `"when"`} {
		if strings.Contains(string(zero), key) {
			t.Errorf("zero entry wire %s unexpectedly contains %s", zero, key)
		}
	}

	// The closed-set classifiers.
	for _, m := range []AssistantEntryApplicabilityMode{AssistantEntryApplicabilityLimited, AssistantEntryApplicabilityAny, AssistantEntryApplicabilityUnstated} {
		if !m.Valid() {
			t.Errorf("mode %q should be valid", m)
		}
	}
	if AssistantEntryApplicabilityMode("global").Valid() {
		t.Error("unknown applicability mode classified valid")
	}
	for _, k := range []AssistantEntryPlaceKind{AssistantEntryPlaceSystem, AssistantEntryPlaceSpace, AssistantEntryPlaceProject, AssistantEntryPlaceTask} {
		if !k.Valid() {
			t.Errorf("place kind %q should be valid", k)
		}
	}
	if AssistantEntryPlaceKind("continent").Valid() {
		t.Error("unknown place kind classified valid")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
