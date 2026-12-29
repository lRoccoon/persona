package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func textFieldMap(tx *texts) map[string]string {
	v := reflect.ValueOf(*tx)
	out := make(map[string]string, v.NumField())
	for i := range v.NumField() {
		out[v.Type().Field(i).Name] = v.Field(i).String()
	}
	return out
}

func TestLocalesCompleteAndJapaneseSpacing(t *testing.T) {
	formatCounts := map[string]map[string]int{
		"boardsTruncated":        {"%d": 1},
		"labelsTruncated":        {"%d": 1},
		"activeFocusFilter":      {"%s": 1, "%d": 1},
		"markdownTruncated":      {"%d": 2},
		"markdownHeader":         {"%d": 1, "%s": 1},
		"markdownHeaderUntitled": {"%d": 1},
		"markdownBoard":          {"%s": 1},
		"markdownItemID":         {"%d": 1},
		"markdownCreated":        {"%s": 1},
		"markdownUpdated":        {"%s": 1},
		"markdownColumnLine":     {"%s": 2},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t\x{3000}]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t\x{3000}]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	spacedJaPunct := regexp.MustCompile(`[：、。][ \t\x{3000}]+[A-Za-z0-9%]`)
	for _, sample := range []string{"最初の %d件", "%d 件の課題", "monday の課題", "API トークン", "2000 文字", "課題 #READ-1", "設定　Nextcloud"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	if !spacedJaPunct.MatchString("期限： %s") {
		t.Fatal("Japanese punctuation spacing regex does not catch a spaced placeholder")
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "mondayの課題", "2000文字", "Markdown課題概要", "# 課題#READ-1", "期限：%s"} {
		if spacedJa.MatchString(sample) || spacedJaPunct.MatchString(sample) {
			t.Fatalf("Japanese spacing regex flags a clean string %q", sample)
		}
	}
	base := textFieldMap(locales["en"])
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := locales[locale]
		if tx == nil {
			t.Fatalf("missing locale %s", locale)
		}
		fields := textFieldMap(tx)
		if len(fields) != len(base) {
			t.Fatalf("%s has %d fields, want %d", locale, len(fields), len(base))
		}
		for name, value := range fields {
			if strings.TrimSpace(value) == "" {
				t.Fatalf("%s.%s is empty", locale, name)
			}
			if _, ok := base[name]; !ok {
				t.Fatalf("%s.%s has no English counterpart", locale, name)
			}
			if want, ok := formatCounts[name]; ok {
				for verb, count := range want {
					if got := strings.Count(value, verb); got != count {
						t.Fatalf("%s.%s has %d %s, want %d: %q", locale, name, got, verb, count, value)
					}
				}
				for _, verb := range []string{"%s", "%d"} {
					if _, expected := want[verb]; !expected && strings.Contains(value, verb) {
						t.Fatalf("%s.%s has unexpected %s: %q", locale, name, verb, value)
					}
				}
			} else if strings.Contains(value, "%") {
				t.Fatalf("%s.%s has an unexpected placeholder: %q", locale, name, value)
			}
			if locale == "en" {
				for _, r := range value {
					if unicode.Is(unicode.Han, r) {
						t.Fatalf("en.%s contains Han rune %q: %q", name, r, value)
					}
				}
			}
			if locale == "ja" {
				if match := spacedJa.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space between Japanese and English/numbers (%q): %q", name, match, value)
				}
				if match := spacedJaPunct.FindString(value); match != "" {
					t.Fatalf("ja.%s puts a space after Japanese punctuation (%q): %q", name, match, value)
				}
			}
		}
		for _, name := range []string{"focusAll", "focusRecent", "focusStale"} {
			if got := utf8.RuneCountInString(fields[name]); got > maxSegmentedTitleRunes {
				t.Fatalf("%s.%s is %d characters, segmented limit is %d", locale, name, got, maxSegmentedTitleRunes)
			}
		}
	}
	loadedWording := map[string]string{"en": "loaded items", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み項目"}
	for locale, want := range loadedWording {
		fields := textFieldMap(locales[locale])
		for _, name := range []string{"activeFocusFilter", "noFocusMatches", "noFocusMatchesMore"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded items (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	f := focusPageFakeDefault(t, now)
	a := f.app(now)
	noConfig := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
			missing, err := noConfig.render(t.Context(), r)
			if err != nil {
				t.Fatalf("%s v%d missing config: %v", locale, version, err)
			}
			if err := wire.CheckView(missing); err != nil {
				t.Fatalf("%s v%d missing config CheckView: %v", locale, version, err)
			}
			if first := missing.Sections[0].Items[0]; first.Title != tx.missingConfig {
				t.Fatalf("%s v%d missing config = %q, want %q", locale, version, first.Title, tx.missingConfig)
			}
			for _, st := range []pageState{
				{},
				{FocusFilter: "recent"},
				{FocusFilter: "stale"},
				{Mode: "items", BoardID: 7, BoardName: "Reading"},
				{Mode: "items", BoardID: 7, BoardName: "Reading", FocusFilter: "recent"},
				{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 1},
				{Mode: "detail", BoardID: 7, BoardName: "Reading", ItemID: 1, ShowMarkdown: true},
				{Mode: "create", BoardID: 7, BoardName: "Reading", DraftID: "draft-3"},
				{Mode: "review-create", BoardID: 7, BoardName: "Reading", DraftID: "draft-4", Name: "Item draft"},
			} {
				v, err := a.page(t.Context(), r, st)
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
				if st.Mode == "items" {
					if focusPageSection(v, tx.focusFilter) == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := focusPageSection(v, tx.markdownTitle)
					if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) != 1 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
				}
			}
		}
	}
	// Empty filtered result shows the localized no-match message.
	emptyItems := []item{focusItem(9, "Old", now.Add(-30*24*time.Hour).Format("2006-01-02T15:04:05Z"), "", focusColumn("status", "Done"))}
	emptyF := newFocusPageFake(t, now, map[string]itemsPage{"": {Items: emptyItems}}, emptyItems, sampleBoard())
	emptyApp := emptyF.app(now)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "items", BoardID: 7, BoardName: "Reading", FocusFilter: "recent"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		empty := focusPageFind(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noFocusMatches {
			t.Fatalf("%s empty filter state = %+v, want %q", locale, empty, tx.noFocusMatches)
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
			t.Fatalf("textsFor(%q) did not fall back to %s", locale, want)
		}
	}
}

var _ = fmt.Sprintf
