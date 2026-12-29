package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFocusToolPropertyBoundedAndDeterministic(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	updatedFormats := []string{
		"", "not-a-date", "2026-12-28T10:00:00Z", "2026-12-22T12:00:00Z",
		"2026-12-22T11:59:59Z", "2026-12-28T05:00:00.000-0700",
		"2026-12-20T10:00:00.000+0800", "2026-01-01T00:00:00Z",
	}
	projects := [][2]string{{"ENG", "Engineering"}, {"OPS", "Operations"}, {"", ""}}
	priorities := []string{"High", "Low", "Medium", ""}
	filters := []string{"all", "recent", "stale"}
	token := testToken
	for seed := int64(0); seed < 20; seed++ {
		rng := rand.New(rand.NewSource(20261229 + seed))
		for iter := 0; iter < 12; iter++ {
			n := rng.Intn(40)
			scan := focusScan{Pages: 1 + rng.Intn(maxFocusScanPages), HasMore: rng.Intn(2) == 0}
			for i := 0; i < n; i++ {
				key := fmt.Sprintf("ENG-%d", rng.Intn(80)+1)
				if rng.Intn(5) == 0 {
					key = ""
				}
				proj := projects[rng.Intn(len(projects))]
				summary := strings.Repeat("字", rng.Intn(12)) + fmt.Sprintf(" issue %d", i)
				if rng.Intn(6) == 0 {
					summary += " " + token
				}
				item := issue{ID: fmt.Sprint(rng.Intn(80) + 1), Key: key}
				item.Fields.Summary = summary
				item.Fields.Project.Key, item.Fields.Project.Name = proj[0], proj[1]
				item.Fields.Priority.Name = priorities[rng.Intn(len(priorities))]
				item.Fields.Status.Name = []string{"To Do", "In Progress", "Done"}[rng.Intn(3)]
				item.Fields.IssueType.Name = []string{"Task", "Bug", "Story"}[rng.Intn(3)]
				item.Fields.Updated = updatedFormats[rng.Intn(len(updatedFormats))]
				if rng.Intn(4) == 0 {
					item.Fields.Assignee = &user{DisplayName: "User " + fmt.Sprint(i)}
				}
				scan.Items = append(scan.Items, focusIssueInfo(item))
			}
			args := focusArgs{
				filter: filters[rng.Intn(len(filters))],
				days:   1 + rng.Intn(maxFocusDays),
				limit:  1 + rng.Intn(maxFocusLimit),
				pages:  scan.Pages,
			}
			if rng.Intn(2) == 0 {
				args.project = []string{"eng", "ENGINEERING", "OPS", "missing"}[rng.Intn(4)]
			}
			if rng.Intn(2) == 0 {
				args.priority = []string{"high", "LOW", "Medium", "urgent"}[rng.Intn(4)]
			}
			if rng.Intn(2) == 0 {
				args.query = []string{"issue", "task", "ENG", "字", "bug", "missing"}[rng.Intn(6)]
			}
			candidates, counts := summarizeFocus(scan, args, now)
			if counts.Scanned != len(scan.Items) || counts.Scoped > counts.Scanned || counts.Matched > counts.Scoped || counts.Matched != len(candidates) {
				t.Fatalf("seed %d iter %d inconsistent counts: %+v scanned=%d candidates=%d", seed, iter, counts, len(scan.Items), len(candidates))
			}
			for i := 1; i < len(candidates); i++ {
				a, b := candidates[i-1], candidates[i]
				if a.hasUpdated != b.hasUpdated {
					if !a.hasUpdated {
						t.Fatalf("seed %d iter %d unparseable updated before parsed", seed, iter)
					}
					continue
				}
				if a.hasUpdated && a.updated.Before(b.updated) {
					t.Fatalf("seed %d iter %d updated order broken: %v < %v", seed, iter, a.updated, b.updated)
				}
				if (!a.hasUpdated || a.updated.Equal(b.updated)) && a.item.Key > b.item.Key {
					t.Fatalf("seed %d iter %d tie key order broken: %q > %q", seed, iter, a.item.Key, b.item.Key)
				}
			}
			for _, fi := range candidates {
				if !focusInScope(fi, args.project, args.priority) || !focusQueryMatches(fi.item, args.query) || !focusFilterMatches(fi, args.filter, now, args.days) {
					t.Fatalf("seed %d iter %d matched out-of-scope issue: %+v args=%+v", seed, iter, fi, args)
				}
			}
			out := formatFocusReport(scan, args, candidates, counts, now, token)
			if utf8.RuneCountInString(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
				t.Fatalf("seed %d iter %d output bounds exceeded: runes=%d bytes=%d", seed, iter, utf8.RuneCountInString(out), len(out))
			}
			if strings.Contains(out, token) {
				t.Fatalf("seed %d iter %d output leaked token", seed, iter)
			}
			emitted := strings.Count(out, "\n- ")
			if emitted > args.limit || emitted > len(candidates) {
				t.Fatalf("seed %d iter %d emitted %d > limit %d / matched %d", seed, iter, emitted, args.limit, len(candidates))
			}
			if !strings.Contains(out, fmt.Sprintf("matched: %d | showing: %d\n", counts.Matched, emitted)) {
				t.Fatalf("seed %d iter %d header showing mismatch: emitted=%d counts=%+v\n%s", seed, iter, emitted, counts, out[:min(len(out), 300)])
			}
			if emitted < min(args.limit, len(candidates)) && !strings.Contains(out, "(output cap reached)") {
				t.Fatalf("seed %d iter %d short output without cap notice: emitted=%d limit=%d matched=%d", seed, iter, emitted, args.limit, len(candidates))
			}
			if len(candidates) == 0 && !strings.Contains(out, fmt.Sprintf("No issues match filter %q in the scanned pages.", args.filter)) {
				t.Fatalf("seed %d iter %d empty report wording missing:\n%s", seed, iter, out)
			}
			again := formatFocusReport(scan, args, candidates, counts, now, token)
			if again != out {
				t.Fatalf("seed %d iter %d report not deterministic", seed, iter)
			}
		}
	}
}
