package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := map[string]string{}
	t := v.Type()
	for i := range t.NumField() {
		out[t.Field(i).Name] = v.Field(i).String()
	}
	return out
}

var formatVerbRe = regexp.MustCompile(`%[a-zA-Z%]`)

func formatVerbs(s string) string {
	return strings.Join(formatVerbRe.FindAllString(s, -1), ",")
}

func TestLocalesCompleteTrilingualAndJapaneseSpacing(t *testing.T) {
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"日本語 English", "English 日本語", "課題 3件", "3 件の課題"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("spacedJa regex does not match %q", sample)
		}
	}
	for _, sample := range []string{"日本語English", "課題3件", "3件の課題", "設定 › 拡張機能"} {
		if spacedJa.MatchString(sample) {
			t.Fatalf("spacedJa regex falsely matches %q", sample)
		}
	}
	base := textFieldMap(locales["en"])
	if len(base) == 0 {
		t.Fatal("empty en locale")
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		m := textFieldMap(tx)
		if len(m) != len(base) {
			t.Fatalf("%s has %d fields, want %d", locale, len(m), len(base))
		}
		for name, baseValue := range base {
			value, ok := m[name]
			if !ok {
				t.Fatalf("%s missing field %s", locale, name)
			}
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if strings.Contains(value, "%!") {
				t.Fatalf("%s.%s contains a raw placeholder: %q", locale, name, value)
			}
			if got, want := formatVerbs(value), formatVerbs(baseValue); got != want {
				t.Fatalf("%s.%s verbs = %q, want %q (%q)", locale, name, got, want, value)
			}
			if locale == "ja" {
				if match := spacedJa.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
			}
		}
	}
}

func TestTextsForLocaleFallback(t *testing.T) {
	cases := map[string]string{
		"en":         "en",
		"en-US":      "en",
		"zh-Hans":    "zh-Hans",
		"zh-Hans-CN": "zh-Hans",
		"zh_CN":      "zh-Hans",
		"zh-CN":      "zh-Hans",
		"ja":         "ja",
		"ja-JP":      "ja",
		"fr-FR":      "en",
	}
	for locale, want := range cases {
		if got := textsFor(locale); got != locales[want] {
			t.Fatalf("textsFor(%q) did not resolve to %s", locale, want)
		}
	}
}

func findComponent(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func sectionByTitle(v *wire.View, title string) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func rowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func viewItemCount(v *wire.View) int {
	n := 0
	if v == nil {
		return 0
	}
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%s") || strings.Contains(s, "%d") || strings.Contains(s, "%v") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func TestLocalizedViewsAcrossLocalesAndVersions(t *testing.T) {
	f := newFakeJira(t)
	a := f.app()
	loadedWording := map[string]string{"en": "loaded issues", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み課題"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			for _, st := range []pageState{
				{},
				{Mode: "detail", IssueKey: "ENG-123"},
				{Mode: "detail", IssueKey: "ENG-123", ShowMarkdown: true},
				{Mode: "create", DraftID: "draft-1", Focus: "recent"},
				{Mode: "review", DraftID: "draft-1", Create: createArgs{ProjectID: "project-eng", IssueTypeID: "task", Summary: "Keep context", Description: "Preserve the source."}, Focus: "stale"},
			} {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewItemCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				for _, section := range v.Sections {
					checkNoRawPlaceholder(t, locale, version, section.Title)
					checkNoRawPlaceholder(t, locale, version, section.Footer)
					for _, item := range section.Items {
						checkNoRawPlaceholder(t, locale, version, item.Title)
						checkNoRawPlaceholder(t, locale, version, item.Text)
						checkNoRawPlaceholder(t, locale, version, item.Detail)
						checkNoRawPlaceholder(t, locale, version, item.Subtitle)
						for _, choice := range item.Choices {
							checkNoRawPlaceholder(t, locale, version, choice.Title)
						}
					}
				}
				if st.Mode == "" || st.Mode == "list" {
					sec := sectionByTitle(v, tx.focusFilter)
					if sec == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					status := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
					if status == nil || !strings.Contains(status.Text, loadedWording[locale]) {
						t.Fatalf("%s v%d status = %+v", locale, version, status)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := sectionByTitle(v, tx.markdownTitle)
					if sec == nil || len(sec.Items) == 0 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
				}
			}
		}
	}
}

func TestLocalizedEmptyFilterWording(t *testing.T) {
	old := focusIssueJSON("ENG-9", "9", "Old issue", "ENG", "Engineering", "High", "To Do", "Task", "2026-11-01T10:00:00Z")
	p1 := focusPageJSON([]map[string]any{old}, "page-2", false)
	p2 := focusPageJSON(nil, "", true)
	f := newFocusFake(t, map[string]string{"": p1, "page-2": p2})
	a := f.app(focusTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Focus: "recent"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noFocusMatches {
			t.Fatalf("%s empty = %+v, want %q", locale, empty, tx.noFocusMatches)
		}
		text := findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
		})
		if text == nil {
			t.Fatalf("%s missing more-pages wording: %+v", locale, v.Sections[0].Items)
		}
		if v.Sections[0].More == nil {
			t.Fatalf("%s missing More with a next page", locale)
		}
	}
	noNext := focusPageJSON([]map[string]any{old}, "", true)
	f2 := newFocusFake(t, map[string]string{"": noNext})
	v, err := f2.app(focusTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Focus: "recent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
	}) != nil {
		t.Fatalf("no-next empty view claimed more pages: %+v", v.Sections[0].Items)
	}
	if v.Sections[0].More != nil {
		t.Fatalf("no-next empty view mounted More: %+v", v.Sections[0].More)
	}
}
