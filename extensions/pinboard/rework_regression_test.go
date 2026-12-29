package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFocusQueryMatchesRedactedFieldsOnly(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	secret := strings.TrimPrefix(token, "reader:")
	items := bookmarkList{
		{
			Href: "https://articles.example.com/secret?auth_token=" + token, Description: "Title " + secret,
			Extended: "Note " + secret, Tags: "tag " + secret, Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes",
		},
		{
			Href: "https://articles.example.com/visible", Description: "Visible title",
			Extended: "Visible note", Tags: "visible", Time: "2026-11-09T10:00:00Z", Shared: "no", ToRead: "no",
		},
	}
	f := newFocusFake(t, map[string]bookmarkList{"0": items})
	a := f.app()
	out, err := a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"query":"`+secret+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 0") || !strings.Contains(out, "showing: 0") {
		t.Fatalf("query matched raw secret in count side channel:\n%s", out)
	}
	if strings.Contains(out, secret) || strings.Contains(out, token) {
		t.Fatalf("output leaked secret:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "pinboard_focus", json.RawMessage(`{"query":"visible"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "Visible title") || strings.Contains(out, "secret") {
		t.Fatalf("visible query report:\n%s", out)
	}
	scan := focusScan{Items: items, Scanned: len(items), Pages: 1}
	matched, counts := summarizeFocus(scan, focusArgs{Filter: "all", Query: secret}, token)
	if len(matched) != 0 || counts.Matched != 0 {
		t.Fatalf("summarizeFocus matched raw secret: %d %+v", len(matched), counts)
	}
}

func TestSafeBookmarkDisplayLinkDiscardsRedactedURLs(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	raw := "https://articles.example.com/context?auth_token=" + token
	if got := safeBookmarkDisplayLink(raw, token); got != "" {
		t.Fatalf("redacted URL was kept: %q", got)
	}
	if got := safeBookmarkDisplayLink("https://articles.example.com/context", token); got != "https://articles.example.com/context" {
		t.Fatalf("clean URL was dropped: %q", got)
	}
	block := formatFocusBookmarkBlock(bookmark{
		Href: raw, Description: "Title", Extended: "Note", Tags: "tag",
		Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes",
	}, token)
	if strings.Contains(block, "URL:") || strings.Contains(block, token) {
		t.Fatalf("focus block printed unsafe URL line:\n%s", block)
	}
	safeBlock := formatFocusBookmarkBlock(bookmark{
		Href: "https://articles.example.com/context", Description: "Title", Tags: "tag",
		Time: "2026-11-10T10:00:00Z", Shared: "no", ToRead: "yes",
	}, token)
	if !strings.Contains(safeBlock, "  URL: https://articles.example.com/context\n") {
		t.Fatalf("focus block missing safe URL line:\n%s", safeBlock)
	}
	md := buildMarkdownBrief(bookmark{Href: raw, Description: "Title", Extended: "Note"}, textsFor("en"), token)
	if strings.Contains(md.Text, "URL:") || strings.Contains(md.Text, token) {
		t.Fatalf("markdown brief printed unsafe URL line:\n%s", md.Text)
	}
}

func TestEnterDetailStateUsesOnlyHrefAndBoundsDetailInOrder(t *testing.T) {
	st := enterDetailState(pageState{Mode: "recent", Tags: "reading", Start: 50, Focus: "unread"}, "https://articles.example.com/1")
	if st.Href != "https://articles.example.com/1" || st.URL != "" || st.Mode != "detail" {
		t.Fatalf("enterDetailState duplicated URL or lost identity: %+v", st)
	}
	if raw := ext.EncodeState(st); strings.Contains(raw, `"u":`) {
		t.Fatalf("detail state JSON contains duplicate URL: %s", raw)
	}

	// Snapshot overflow trims Focus and snapshot fields before ShowMarkdown.
	bounded, raw := boundStateForView(pageState{
		Mode: "detail", Href: "https://articles.example.com/context", Focus: "unread",
		Notes: strings.Repeat("N", 20000), ShowMarkdown: true,
	})
	if len(raw) > wire.StateMost || bounded.Mode != "detail" || bounded.Href != "https://articles.example.com/context" ||
		!bounded.ShowMarkdown || bounded.Notes != "" || bounded.Focus != "" {
		t.Fatalf("detail bound order wrong: %+v (%d bytes)", bounded, len(raw))
	}

	// Find a valid-length Href that only fits after ShowMarkdown is trimmed.
	var boundaryHref string
	for n := 4000; n <= 4096; n++ {
		href := strings.Repeat("😀", n)
		without := len(ext.EncodeState(pageState{Mode: "detail", Href: href}))
		with := len(ext.EncodeState(pageState{Mode: "detail", Href: href, ShowMarkdown: true}))
		if without <= wire.StateMost && with > wire.StateMost {
			boundaryHref = href
			break
		}
	}
	if boundaryHref == "" {
		t.Skip("no state boundary size available")
	}
	bounded, raw = boundStateForView(pageState{Mode: "detail", Href: boundaryHref, ShowMarkdown: true})
	if len(raw) > wire.StateMost || bounded.Mode != "detail" || bounded.Href != boundaryHref || bounded.ShowMarkdown {
		t.Fatalf("detail ShowMarkdown fallback wrong: %+v (%d bytes)", bounded, len(raw))
	}
}

func TestCreateViewKeepsMultilineNotesAndListMoreChecksNextState(t *testing.T) {
	a := newApp()
	v := a.createView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}}, pageState{
		Mode: "create", DraftID: "draft-1", URL: "https://articles.example.com/a", Title: "T",
		Notes: "line one\nline two",
	})
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("create view CheckView: %v", err)
	}
	notes := findComp(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentField && c.Name == "notes"
	})
	if notes == nil || !strings.Contains(notes.Value, "line one\nline two") {
		t.Fatalf("create view flattened notes: %+v", notes)
	}

	items := focusBookmarks("m", 50)
	st := pageState{Mode: "archive", Start: 0, Tags: strings.Repeat("字", 801)}
	view := a.listView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st, items, testToken)
	if view.Sections[0].More != nil {
		t.Fatalf("More shown although next state cannot keep Start/Tags: %+v", view.Sections[0].More)
	}
	normal := a.listView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "archive", Start: 0, Tags: "reading"}, items, testToken)
	if normal.Sections[0].More == nil {
		t.Fatal("normal archive page missing More")
	}
}
