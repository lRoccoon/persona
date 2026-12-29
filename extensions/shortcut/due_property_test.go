package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const duePropertySeeds = 20

type propDueStory struct {
	item   story
	day    string
	hasDue bool
}

func propParseDue(item story) propDueStory {
	raw := strings.TrimSpace(item.Deadline)
	if raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return propDueStory{item: item, day: u.Format("2006-01-02"), hasDue: true}
		}
		if parsed, err := time.Parse("2006-01-02", raw); err == nil && parsed.Year() > 1 {
			u := parsed.UTC()
			return propDueStory{item: item, day: u.Format("2006-01-02"), hasDue: true}
		}
	}
	return propDueStory{item: item}
}

func propStoryInScope(item story, storyType string, workflowID int64) bool {
	if storyType != "all" && storyType != "" && item.StoryType != storyType {
		return false
	}
	if workflowID != 0 && item.WorkflowID != workflowID {
		return false
	}
	return true
}

type propDueResult struct {
	scanned, scoped, overdue, today, upcoming, noDue, matched, shown int
	shownIDs                                                         []int64
	pagesScanned                                                     int
	hasMore                                                          bool
	sawDuplicate, sawInvalidID, sawCompleted, sawNoDue               bool
}

func propSummarize(chunks [][]story, args dueArgs, now time.Time) propDueResult {
	pageCount := len(chunks)
	if pageCount == 0 {
		pageCount = 1
	}
	scannedPages := min(args.pages, pageCount)
	seen := map[int64]bool{}
	var considered []propDueStory
	for page := 0; page < scannedPages; page++ {
		var items []story
		if page < len(chunks) {
			items = chunks[page]
		}
		for _, item := range items {
			if item.ID <= 0 {
				continue
			}
			if item.Completed {
				continue
			}
			if seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			considered = append(considered, propParseDue(item))
		}
	}
	res := propDueResult{scanned: len(considered), pagesScanned: scannedPages, hasMore: args.pages < pageCount}
	seenObserved := map[int64]bool{}
	for page := 0; page < scannedPages; page++ {
		var items []story
		if page < len(chunks) {
			items = chunks[page]
		}
		for _, item := range items {
			if item.ID <= 0 {
				res.sawInvalidID = true
				continue
			}
			if item.Completed {
				res.sawCompleted = true
				continue
			}
			if seenObserved[item.ID] {
				res.sawDuplicate = true
			}
			seenObserved[item.ID] = true
		}
	}
	today := now.UTC().Format("2006-01-02")
	end := now.UTC().AddDate(0, 0, args.days).Format("2006-01-02")
	var matched []propDueStory
	for _, c := range considered {
		if !propStoryInScope(c.item, args.storyType, args.workflowID) {
			continue
		}
		res.scoped++
		overdue := c.hasDue && c.day < today
		todayFlag := c.hasDue && c.day == today
		upcoming := c.hasDue && c.day >= today && c.day <= end
		if overdue {
			res.overdue++
		}
		if todayFlag {
			res.today++
		}
		if upcoming {
			res.upcoming++
		}
		if !c.hasDue {
			res.noDue++
			res.sawNoDue = true
		}
		match := false
		switch args.bucket {
		case "all":
			match = true
		case "overdue":
			match = overdue
		case "today":
			match = todayFlag
		case "upcoming":
			match = upcoming
		}
		if match {
			matched = append(matched, c)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && a.day != b.day {
			return a.day < b.day
		}
		return a.item.ID < b.item.ID
	})
	res.matched = len(matched)
	if len(matched) > args.limit {
		matched = matched[:args.limit]
	}
	res.shown = len(matched)
	for _, c := range matched {
		res.shownIDs = append(res.shownIDs, c.item.ID)
	}
	return res
}

func buildDuePages(all []story) (map[string][]story, map[string]string, [][]story) {
	var chunks [][]story
	for start := 0; start < len(all); start += 20 {
		end := min(start+20, len(all))
		chunks = append(chunks, all[start:end])
	}
	pages := map[string][]story{}
	next := map[string]string{}
	for i, chunk := range chunks {
		key := ""
		if i > 0 {
			key = fmt.Sprintf("tok-%d", i+1)
		}
		pages[key] = chunk
		if i+1 < len(chunks) {
			next[key] = fmt.Sprintf("tok-%d", i+2)
		}
	}
	return pages, next, chunks
}

func TestDueToolPropertyBoundedAndDeterministic(t *testing.T) {
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	outputIDs := regexp.MustCompile(`(?m)^- Story #(\d+):`)
	for seed := range duePropertySeeds {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 17)))
		now := time.Date(2026, 12, 29, 8+seed%12, 15, 0, 0, time.UTC)
		total := 8 + rng.Intn(40)
		switch {
		case seed%5 == 0:
			total = 0
		case seed%16 == 0:
			total = 530
		case seed%8 == 0:
			total = 230
		case seed%7 == 0:
			total = 130
		case seed%16 == 3:
			total = 130
		case seed%4 == 1:
			total = 60
		}
		if total == 0 {
			note("empty_scan")
		} else {
			note("non_empty")
		}
		dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		all := make([]story, 0, total)
		for i := range total {
			id := int64(i + 1)
			if i > 0 && i%31 == 0 {
				id = int64(i)
			}
			if i%29 == 0 {
				id = 0
			}
			item := story{
				ID:         id,
				Name:       fmt.Sprintf("Story %d 任务", i),
				StoryType:  []string{"feature", "bug", "chore"}[i%3],
				WorkflowID: int64(1 + i%3),
			}
			if i%23 == 0 {
				item.Completed = true
			}
			switch i % 8 {
			case 0:
				item.Deadline = now.AddDate(0, 0, -(1 + i%3)).Format("2006-01-02")
			case 1:
				item.Deadline = dayStart.Format("2006-01-02")
			case 2:
				item.Deadline = now.Add(time.Duration(1+i%6) * time.Hour).Format(time.RFC3339)
			case 3:
				item.Deadline = now.AddDate(0, 0, 40+i).Format("2006-01-02")
			case 4:
				item.Deadline = "not-a-date"
			case 5:
				// no deadline
			case 6:
				item.Deadline = now.AddDate(0, 0, 1+i%5).Format("2006-01-02")
			case 7:
				item.Deadline = now.AddDate(0, 0, 1).Format("2006-01-02") + "T23:59:59-02:00"
			}
			if i%5 == 0 {
				item.Name = "Split " + testToken[:4] + "\u200b" + testToken[4:] + " 任务"
			}
			if i%7 == 0 {
				item.Description = "Line one https://user:pass@shortcut.example/x\nLine two " + testToken[:5] + "\u202e" + testToken[5:]
			}
			all = append(all, item)
		}
		pages, next, chunks := buildDuePages(all)
		f := newDueServer(t, pages, next)

		bucket := []string{"all", "overdue", "today", "upcoming"}[seed%4]
		days := 1 + rng.Intn(maxDueDays)
		switch {
		case seed%11 == 0:
			days = 1
		case seed%13 == 0:
			days = maxDueDays
		}
		pagesReq := 1 + rng.Intn(maxDueScanPages)
		switch {
		case seed%6 == 0:
			pagesReq = 1
		case seed%8 == 0:
			pagesReq = maxDueScanPages
		case seed%4 == 1:
			pagesReq = 1
		case seed%16 == 3:
			pagesReq = 1
		case seed%16 == 0 && seed > 0:
			pagesReq = maxDueScanPages
		}
		limit := 1 + rng.Intn(maxDueLimit)
		if seed%9 == 0 {
			limit = 1
		}
		storyType := "all"
		if seed%3 == 0 {
			storyType = []string{"feature", "bug", "chore"}[seed%3]
		}
		var workflowID int64
		if seed%4 == 0 {
			workflowID = int64(1 + seed%4)
		}
		args := dueArgs{storyType: storyType, workflowID: workflowID, bucket: bucket, days: days, pages: pagesReq, limit: limit}
		argMap := map[string]any{"bucket": bucket, "days": days, "pages": pagesReq, "limit": limit, "story_type": storyType}
		if workflowID != 0 {
			argMap["workflow_id"] = workflowID
		}
		raw, _ := json.Marshal(argMap)

		expected := propSummarize(chunks, args, now)
		zone := []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)}[seed%3]
		a := f.app(now.In(zone))
		out, err := a.callTool(t.Context(), "shortcut_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		workflowLabel := "all"
		if workflowID != 0 {
			workflowLabel = fmt.Sprint(workflowID)
		}
		expectedHeader := fmt.Sprintf("Shortcut due | bucket: %s | story type: %s | workflow: %s | stories scanned: %d | pages scanned: %d | has more pages: %s | scoped stories: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no deadline: %d | matched: %d | showing: %d\n",
			bucket, storyType, workflowLabel, expected.scanned, expected.pagesScanned, yesNo(expected.hasMore), expected.scoped, expected.overdue, expected.today, days, expected.upcoming, expected.noDue, expected.matched, expected.shown)
		if !strings.HasPrefix(out, expectedHeader) {
			t.Fatalf("seed %d header mismatch\nexpected: %q\ngot:\n%s", seed, expectedHeader, out)
		}
		var gotIDs []int64
		for _, match := range outputIDs.FindAllStringSubmatch(out, -1) {
			var id int64
			if _, err := fmt.Sscan(match[1], &id); err != nil {
				t.Fatalf("seed %d bad id %q", seed, match[1])
			}
			gotIDs = append(gotIDs, id)
		}
		if len(gotIDs) != len(expected.shownIDs) {
			t.Fatalf("seed %d shown IDs = %v, want %v", seed, gotIDs, expected.shownIDs)
		}
		for i := range gotIDs {
			if gotIDs[i] != expected.shownIDs[i] {
				t.Fatalf("seed %d shown ID %d = %d, want %d", seed, i, gotIDs[i], expected.shownIDs[i])
			}
		}
		if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
			t.Fatalf("seed %d output bounds exceeded", seed)
		}
		if strings.Contains(out, testToken) || strings.Contains(out, "\u200b") || strings.Contains(out, "\u202e") || strings.Contains(out, "user:pass") {
			t.Fatalf("seed %d output leaked secret or invisible character:\n%s", seed, out)
		}
		if strings.Contains(out, "Split [REDACTED]") || strings.Contains(out, "Line two [REDACTED]") {
			note("split_secret_redacted")
		}
		if strings.Contains(out, "任务") {
			note("cjk_output")
		}
		if expected.overdue > 0 {
			note("overdue_positive")
		}
		if expected.today > 0 {
			note("today_positive")
		}
		if expected.upcoming > 0 {
			note("upcoming_positive")
		}
		if expected.noDue > 0 {
			note("nodue_positive")
		}
		if expected.matched == 0 {
			note("matched_zero")
		}
		if expected.matched > 0 {
			note("matched_positive")
		}
		if expected.shown < expected.matched {
			note("shown_less_than_matched")
		}
		if expected.hasMore {
			note("has_more_true")
		} else {
			note("has_more_false")
		}
		if storyType != "all" {
			note("story_type_filter")
		}
		if workflowID != 0 {
			note("workflow_filter")
		}
		note("bucket_" + bucket)
		if days == 1 {
			note("days_1")
		}
		if days == maxDueDays {
			note("days_30")
		}
		if expected.pagesScanned == 1 {
			note("pages_1")
		}
		if expected.pagesScanned == maxDueScanPages {
			note("pages_5")
		}
		if limit == 1 {
			note("limit_1")
		}
		if expected.sawDuplicate {
			note("duplicate_id")
		}
		if expected.sawInvalidID {
			note("invalid_id")
		}
		if expected.sawCompleted {
			note("completed_skipped")
		}
		if expected.sawNoDue {
			note("zero_date")
		}

		utcOut, err := f.app(now).callTool(t.Context(), "shortcut_due", json.RawMessage(raw))
		if err != nil {
			t.Fatalf("seed %d UTC: %v", seed, err)
		}
		if utcOut != out {
			t.Fatalf("seed %d output depends on local zone:\n%s\n---\n%s", seed, out, utcOut)
		}
		if v := f.takeViolations(); len(v) > 0 {
			t.Fatalf("seed %d query violations: %v", seed, v)
		}
	}
	for _, key := range []string{
		"empty_scan", "non_empty", "overdue_positive", "today_positive", "upcoming_positive", "nodue_positive",
		"matched_zero", "matched_positive", "shown_less_than_matched", "has_more_true", "has_more_false",
		"story_type_filter", "workflow_filter", "bucket_all", "bucket_overdue", "bucket_today", "bucket_upcoming",
		"days_1", "days_30", "pages_1", "pages_5", "limit_1", "duplicate_id", "invalid_id", "completed_skipped",
		"zero_date", "split_secret_redacted", "cjk_output",
	} {
		if coverage[key] == 0 {
			t.Fatalf("property coverage missed %q: %v", key, coverage)
		}
	}
}
