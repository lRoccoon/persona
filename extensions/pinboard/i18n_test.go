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

func TestLocalizedViewsAcrossLocalesAndVersions(t *testing.T) {
	a := pageFilterApp(t)
	loadedWording := map[string]string{"en": "loaded bookmarks", "zh-Hans": "当前已加载书签", "ja": "読み込み済みブックマーク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			for _, st := range []pageState{
				{},
				{Mode: "detail", Href: "https://articles.example.com/1"},
				{Mode: "detail", Href: "https://articles.example.com/1", ShowMarkdown: true},
				{Mode: "create", DraftID: "draft-1", Focus: "unread"},
				{Mode: "review-create", DraftID: "draft-1", URL: "https://articles.example.com/context", Title: "Reading context", Notes: "Keep context.", NewTags: "reading later", Focus: "annotated"},
			} {
				v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				n := 0
				for _, sec := range v.Sections {
					n += len(sec.Items)
				}
				if n > wire.ItemsMost {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				if st.Mode == "" || st.Mode == "recent" || st.Mode == "archive" {
					sec := sectionByTitle(v, tx.focusFilter)
					if sec == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					status := findComp(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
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
