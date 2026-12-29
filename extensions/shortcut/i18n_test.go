package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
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
		"activeDueFilter":        {"%s": 1, "%d": 1},
		"filteredTruncated":      {"%d": 1},
		"markdownTruncated":      {"%d": 2},
		"markdownHeader":         {"%s": 2},
		"markdownHeaderUntitled": {"%s": 1},
		"markdownType":           {"%s": 1},
		"markdownStatus":         {"%s": 1},
		"markdownDeadline":       {"%s": 1},
	}
	spacedJa := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+#?[A-Za-z0-9%]|[A-Za-z0-9%][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	for _, sample := range []string{"最初の %d件", "%d 件のストーリー", "Shortcut のストーリー", "API トークン", "2000 文字", "タスク #task"} {
		if !spacedJa.MatchString(sample) {
			t.Fatalf("Japanese spacing regex does not catch %q", sample)
		}
	}
	for _, sample := range []string{"最初の%d件", "%d/%d行", "Shortcutのストーリー", "2000文字", "Markdownストーリー概要", "# ストーリー#task"} {
		if spacedJa.MatchString(sample) {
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
			}
		}
		for _, name := range []string{"allDue", "overdueDue", "upcomingDue"} {
			if got := utf8.RuneCountInString(fields[name]); got > maxSegmentedTitleRunes {
				t.Fatalf("%s.%s is %d characters, segmented limit is %d", locale, name, got, maxSegmentedTitleRunes)
			}
		}
	}
	loadedWording := map[string]string{"en": "loaded stories", "zh-Hans": "当前已加载故事", "ja": "読み込み済みストーリー"}
	for locale, want := range loadedWording {
		fields := textFieldMap(locales[locale])
		for _, name := range []string{"activeDueFilter", "noDueMatches", "noDueMatchesMorePages", "filteredTruncated"} {
			if !strings.Contains(fields[name], want) {
				t.Fatalf("%s.%s must mention loaded stories (%q): %q", locale, name, want, fields[name])
			}
		}
	}
}

func TestLocalesRenderWithoutRawPlaceholdersAcrossVersions(t *testing.T) {
	longDesc := strings.Repeat("context line\n", 30)
	items := []story{
		{ID: 1, Name: "Overdue", Description: "Keep source context.", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-12-28"},
		{ID: 2, Name: "Today", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 11, Deadline: "2026-12-29T18:00:00Z"},
		{ID: 3, Name: "Upcoming", StoryType: "feature", WorkflowID: 2, WorkflowStateID: 20, Deadline: "2026-12-31"},
		{ID: 4, Name: "Long description", Description: longDesc, StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10},
		{ID: 5, Name: "Completed story", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 12, Deadline: "2026-12-31", Completed: true},
	}
	f := newListPageServer(t, map[string][]story{"": items}, nil, sampleWorkflows())
	a := f.app(pageTestNow())
	noConfig := newApp()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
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
				{DueFilter: "overdue"},
				{DueFilter: "upcoming"},
				{Mode: "detail", StoryID: 1, DraftID: "draft-1"},
				{Mode: "detail", StoryID: 4, DraftID: "draft-2", ShowMarkdown: true},
				{Mode: "detail", StoryID: 5, DraftID: "draft-5"},
				{Mode: "create", DraftID: "draft-3"},
				{Mode: "review-create", DraftID: "draft-4", Name: "Story draft", Description: "Notes draft", WorkflowStateID: 10, StoryType: "feature", Deadline: "2026-12-31"},
				{Mode: "edit", StoryID: 1, DraftID: "draft-6", WorkflowStateID: 10},
				{Mode: "review-edit", StoryID: 1, DraftID: "draft-7", WorkflowStateID: 11},
			} {
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > wire.ItemsMost {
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
				if st.Mode == "" {
					if sectionByTitle(v, tx.dueFilter) == nil {
						t.Fatalf("%s v%d missing filter section", locale, version)
					}
					status := findComponent(sectionByTitle(v, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
					if status == nil || !strings.Contains(status.Text, map[string]string{"en": "loaded stories", "zh-Hans": "当前已加载故事", "ja": "読み込み済みストーリー"}[locale]) {
						t.Fatalf("%s v%d status = %+v", locale, version, status)
					}
				}
				if st.Mode == "detail" && st.ShowMarkdown {
					sec := markdownSection(v)
					if sec == nil || sec.Title != tx.markdownTitle || len(sec.Items) == 0 {
						t.Fatalf("%s v%d markdown section = %+v", locale, version, sec)
					}
				}
			}
		}
	}
	emptyServer := newListPageServer(t, map[string][]story{"": {{ID: 9, Name: "Undated", StoryType: "feature", WorkflowID: 1, WorkflowStateID: 10}}}, nil, sampleWorkflows())
	emptyApp := emptyServer.app(pageTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := emptyApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty filter state = %+v, want %q", locale, empty, tx.noDueMatches)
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
