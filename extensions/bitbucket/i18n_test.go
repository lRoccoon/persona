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
	pr := focusPR(42, "Localized PR")
	pr.Description = "Keep notes with their source"
	pr.Reviewers = append(pr.Reviewers, struct {
		User     user   `json:"user"`
		Approved bool   `json:"approved"`
		Status   string `json:"status"`
	}{User: user{Name: "reviewer", DisplayName: "Reviewer"}, Approved: true, Status: "APPROVED"})
	act := activity{ID: 1}
	act.Comment.Text = "Looks good"
	act.Comment.Author = user{Name: "reviewer", DisplayName: "Reviewer"}
	f := newBitbucketPageFake(t, map[int]prPage{0: {Values: []pullRequest{pr}, IsLastPage: true}}, map[int64]pullRequest{42: pr}, map[int64][]activity{42: {act}})
	a := f.app()
	loadedWording := map[string]string{"en": "loaded pull requests", "zh-Hans": "当前已加载 PR", "ja": "読み込み済みPR"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			for _, st := range []pageState{
				{Project: "ENG", Repo: "reader", Mode: "list"},
				{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42},
				{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, ShowMarkdown: true},
			} {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
					t.Fatalf("%s v%d %+v state rejected: %v", locale, version, st, err)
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
	page1 := make([]pullRequest, 0, 50)
	for i := int64(1); i <= 50; i++ {
		page1 = append(page1, listPR(i, "unapproved-"+string(rune('A'+i%26))))
	}
	approved := focusPR(51, "approved-51")
	addReviewer(&approved, "rev", "Reviewer", "APPROVED", true)
	f := newBitbucketPageFake(t, map[int]prPage{
		0:  {Values: page1, NextPageStart: intPtr(50)},
		50: {Values: []pullRequest{approved}, IsLastPage: true},
	}, nil, nil)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Project: "ENG", Repo: "reader", Mode: "list", FocusFilter: "approved"})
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
	noNext := newBitbucketPageFake(t, map[int]prPage{0: {Values: []pullRequest{listPR(1, "unapproved-1")}, IsLastPage: true}}, nil, nil)
	v, err := noNext.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Project: "ENG", Repo: "reader", Mode: "list", FocusFilter: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != tx.noFocusMatches {
		t.Fatalf("no-next empty = %+v, want %q", empty, tx.noFocusMatches)
	}
	if v.Sections[0].More != nil {
		t.Fatalf("no-next empty view mounted More: %+v", v.Sections[0].More)
	}
	if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noFocusMatchesMorePages)
	}) != nil {
		t.Fatalf("no-next empty view claimed more pages: %+v", v.Sections[0].Items)
	}
}
