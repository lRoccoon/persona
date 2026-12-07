package proto

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOneTapQuestionRequiresOpeningVisualEvidence(t *testing.T) {
	ix := Interaction{Kind: IxQuestion, Questions: []Question{{Question: "Roll out now?",
		Options: []QuestionOption{{Label: "Roll out"}, {Label: "Wait"}}}}}
	if _, ok := ix.OneTapQuestion(); !ok {
		t.Fatal("ordinary single question is not eligible for one-tap answering")
	}
	ix.ContextView = wire.ContextViewJSON(`{"fallback":"Canary covers one region.","sections":[{"items":[{"type":"text","text":"One region"}]}]}`)
	if _, ok := ix.OneTapQuestion(); ok {
		t.Fatal("question with evidence is eligible for one-tap answering")
	}
}

func TestQuestionBodyWireAndOneTap(t *testing.T) {
	const legacy = `{"question":"Send the draft?","multi_select":false,"options":[{"label":"Send"}]}`
	var q Question
	if err := json.Unmarshal([]byte(legacy), &q); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(q); err != nil || string(raw) != legacy {
		t.Fatalf("legacy question = %s, %v", raw, err)
	}
	ix := Interaction{Kind: IxQuestion, Questions: []Question{q}}
	ix.Questions[0].Body = "\n\u2003 "
	if _, ok := ix.OneTapQuestion(); !ok {
		t.Fatal("blank body must leave a question eligible for one-tap answers")
	}
	ix.Questions[0].Body, ix.Questions[0].BodyFormat = "**A draft**", "markdown"
	if _, ok := ix.OneTapQuestion(); ok {
		t.Fatal("a body preview must be opened before answering")
	}
	raw, err := json.Marshal(ix.Questions[0])
	if err != nil {
		t.Fatal(err)
	}
	var restored Question
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Question != q.Question || restored.Body != "**A draft**" || restored.BodyFormat != "markdown" {
		t.Fatalf("restored question = %+v", restored)
	}
	stripped := ix.WithoutQuestionBodies().Questions[0]
	if stripped.Body != "" || stripped.BodyFormat != "" || stripped.Question != q.Question || ix.Questions[0].Body != restored.Body {
		t.Fatalf("stripping changed the original question or kept the preview: %+v", stripped)
	}
}
