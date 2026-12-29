package memoryapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func inferredEntry(t *testing.T, text string) Entry {
	t.Helper()
	w := wire.MemoryEntry{
		ID:          "obs-1",
		Text:        text,
		Status:      "active",
		Layer:       "fact",
		SourceRef:   "person:larkx-123",
		SourceRefs:  []string{"person:larkx-123", "project:atlas"},
		Observation: true,
	}
	e, ok, _ := FromWire(w)
	if !ok {
		t.Fatal("valid entry rejected")
	}
	return e.AtSource("hindsight-memory", true, true)
}

// Internal source coordinates must never be embedded in model-facing text or
// user-visible text; they stay in the structured SourceRefs field.
func TestInferencePrefixNotWrittenIntoText(t *testing.T) {
	e := inferredEntry(t, "We prefer rail transport.")
	if strings.Contains(e.record.Text, "Inference from") || strings.Contains(e.record.Text, "larkx-123") {
		t.Fatalf("source id leaked into stored text: %q", e.record.Text)
	}
	if !strings.Contains(e.PromptText("en"), "Inferred summary") || !strings.HasSuffix(e.PromptText("en"), "We prefer rail transport.") {
		t.Fatalf("model text lost the semantic marker: %q", e.PromptText("en"))
	}
	if strings.Contains(e.PromptText("en"), "larkx-123") || strings.Contains(e.PromptText("en"), "project:atlas") {
		t.Fatalf("source coordinates leaked into prompt text: %q", e.PromptText("en"))
	}
	assistant := e.Assistant("en").Text
	if strings.Contains(assistant, "Inferred summary") || strings.Contains(assistant, "larkx-123") {
		t.Fatalf("user projection must stay clean: %q", assistant)
	}
	if !e.Inferred() || e.SourceRef() != "person:larkx-123" || len(e.record.SourceRefs) != 2 {
		t.Fatal("structured provenance fields were lost")
	}
}

func TestDirectEvidenceHasNoInferenceMarker(t *testing.T) {
	w := wire.MemoryEntry{ID: "fact-1", Text: "Pack lightly.", Status: "active", Layer: "fact", SourceRef: "project:atlas"}
	e, ok, _ := FromWire(w)
	if !ok {
		t.Fatal("valid entry rejected")
	}
	if e.PromptText("en") != "Pack lightly." {
		t.Fatalf("direct evidence got a marker: %q", e.PromptText("en"))
	}
}
