package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestBoundStateForViewFitsStateMostAndChecksView(t *testing.T) {
	states := []pageState{
		{},
		{Mode: "recent", Focus: "unread", Tags: strings.Repeat("字", 200)},
		{Mode: "archive", Start: 50000, Focus: "annotated", Tags: strings.Repeat("t", 700)},
		{Mode: "detail", Href: "https://articles.example.com/context", Focus: "unread", ShowMarkdown: true},
		{Mode: "detail", Href: "https://articles.example.com/context", Title: strings.Repeat("T", 1000), Notes: strings.Repeat("N", 20000), ShowMarkdown: true},
		{Mode: "create", DraftID: "draft-1", Focus: "unread", ListMode: "archive", Tags: "reading", Start: 50},
		{Mode: "review-create", DraftID: "draft-1", URL: "https://articles.example.com/" + strings.Repeat("a", 2100), Title: "Long", Notes: strings.Repeat("n", 3000), NewTags: "reading", Focus: "unread"},
		{Mode: "review-create", DraftID: "draft-1", URL: "https://articles.example.com/huge", Title: "Huge", Notes: strings.Repeat("x", 20000)},
	}
	for _, st := range states {
		bounded, raw := boundStateForView(st)
		if len(raw) > wire.StateMost {
			t.Fatalf("state %+v encoded to %d bytes", st, len(raw))
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil && bounded.Mode == "detail" {
			t.Fatalf("bounded detail state %+v rejected: %v", bounded, err)
		}
	}
	// The large detail snapshot drops its snapshot fields but keeps its identity.
	bounded, raw := boundStateForView(pageState{Mode: "detail", Href: "https://articles.example.com/context", Notes: strings.Repeat("N", 20000), ShowMarkdown: true})
	if bounded.Mode != "detail" || bounded.Href == "" || len(raw) > wire.StateMost {
		t.Fatalf("large detail state degraded wrongly: %+v (%d bytes)", bounded, len(raw))
	}
	// A review draft whose core payload cannot fit falls back to the safe root state.
	bounded, raw = boundStateForView(pageState{Mode: "review-create", DraftID: "d1", URL: "https://example.com/a", Title: "T", Notes: strings.Repeat("x", 20000)})
	if bounded.Mode == "review-create" || len(raw) > wire.StateMost {
		t.Fatalf("oversized review state did not degrade: %+v", bounded)
	}
}

func TestDetailStateRoundTripKeepsOriginalJSONTags(t *testing.T) {
	st := pageState{Mode: "archive", Tags: "reading", Start: 50, DraftID: "d1", URL: "https://articles.example.com/u", Title: "Title", Notes: "notes", NewTags: "reading later", Focus: "unread", ShowMarkdown: false}
	raw := ext.EncodeState(st)
	for _, tag := range []string{`"m":"archive"`, `"t":"reading"`, `"s":50`, `"d":"d1"`, `"u":"https://articles.example.com/u"`, `"a":"Title"`, `"b":"notes"`, `"g":"reading later"`, `"f":"unread"`} {
		if !strings.Contains(raw, tag) {
			t.Fatalf("state %s missing original tag %s", raw, tag)
		}
	}
	decoded, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil || decoded.Tags != st.Tags || decoded.Start != st.Start || decoded.Focus != st.Focus {
		t.Fatalf("state round-trip: %+v %v", decoded, err)
	}
}
