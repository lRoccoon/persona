package main

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func randomToken(rng *rand.Rand, alphabet string, minLen, maxLen int) string {
	n := minLen + rng.IntN(maxLen-minLen+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

func TestRedactionSeededProperty(t *testing.T) {
	const seeds = 20
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_/+=@"
	prose := []string{
		"Basic setup instructions",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Bearer token authentication",
		"Basic Configuration.Settings.Development",
		"Basic version.2026.01.release",
		"Basic some_very_long_variable_name",
		"https://medium.com/@alice/post",
		"https://example.com/path?x=a@b",
		"X-Not-Authorization: plain-value",
	}
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		token := randomToken(rng, alphabet, 6, 18)
		proxyUser := "pu" + randomToken(rng, "abcdefghijklmnopqrstuvwxyz0123456789", 4, 8)
		proxyPass := "pp" + randomToken(rng, "abcdefghijklmnopqrstuvwxyz0123456789", 4, 8)
		t.Setenv("HTTPS_PROXY", "http://"+proxyUser+":"+proxyPass+"@proxy.example:8080")
		t.Setenv("HTTP_PROXY", "")
		t.Setenv("ALL_PROXY", "")

		pieces := []string{
			"plain text",
			"Authorization: Bearer " + token,
			"Bearer " + token,
			"Proxy-Authorization: Basic " + token,
			"X-API-Key: " + token,
			"token=" + token,
			"encoded=" + url.QueryEscape(token),
			"path=" + url.PathEscape(token),
			"https://" + proxyUser + ":" + proxyPass + "@host.example/path",
			"https://user:p@ss@host.example/path",
			"proxy " + proxyUser + " and " + proxyPass,
		}
		// Randomly interleave prose and secrets.
		var in strings.Builder
		for i := 0; i < 12; i++ {
			switch rng.IntN(3) {
			case 0:
				in.WriteString(prose[rng.IntN(len(prose))])
			case 1:
				in.WriteString(pieces[rng.IntN(len(pieces))])
			default:
				in.WriteString(randomToken(rng, "abcdefghijklmnopqrstuvwxyz ", 3, 10))
			}
			in.WriteString(" | ")
		}
		text := in.String()
		out1 := redactSecrets(text, token)
		out2 := redactSecrets(text, token)
		if out1 != out2 {
			t.Fatalf("seed %d not deterministic", seed)
		}
		if out3 := redactSecrets(out1, token); out3 != out1 {
			t.Fatalf("seed %d not idempotent:\n%q\n%q", seed, out1, out3)
		}
		for _, leak := range []string{token, url.QueryEscape(token), url.PathEscape(token), proxyUser, proxyPass} {
			if leak != "" && strings.Contains(strings.ToLower(out1), strings.ToLower(leak)) {
				t.Fatalf("seed %d leaked %q in %q", seed, leak, out1)
			}
		}
		if len(out1) > len(text)*3+2000 {
			t.Fatalf("seed %d output grew too much: %d -> %d", seed, len(text), len(out1))
		}
		for _, sample := range prose {
			if strings.Contains(sample, token) || strings.Contains(sample, proxyUser) || strings.Contains(sample, proxyPass) {
				continue
			}
			if got := redactSecrets(sample, token); got != sample {
				t.Fatalf("seed %d altered prose %q -> %q", seed, sample, got)
			}
		}
	}
}

func TestFocusReportSeededProperty(t *testing.T) {
	const seeds = 20
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ms := now.UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	summaries := []string{"alpha", "beta", "gamma", "题号", "emoji 😀", "Invisible \u200b split", "old", "recent"}
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		count := rng.IntN(90)
		issues := make([]issue, 0, count)
		for i := 0; i < count; i++ {
			updated := ms - rng.Int64N(30*day)
			if rng.IntN(4) == 0 {
				updated = ms - rng.Int64N(5*day)
			}
			proj := []struct{ id, name, short string }{
				{"0-7", "Reading", "READ"},
				{"0-8", "Ops", "OPS"},
			}[rng.IntN(2)]
			item := focusIssue(
				fmt.Sprintf("2-%d", i+1),
				fmt.Sprintf("%s-%d", proj.short, i+1),
				summaries[rng.IntN(len(summaries))],
				proj.id, proj.name, proj.short,
				updated, rng.IntN(4),
			)
			if rng.IntN(3) == 0 {
				item.Description = strings.Repeat("详", 10+rng.IntN(200))
			}
			if rng.IntN(10) == 0 {
				item.Summary = "token " + testToken + " " + item.Summary
			}
			issues = append(issues, item)
		}
		pages := make([][]issue, 0, 2)
		for i := 0; i < len(issues); i += focusPageSize {
			end := min(i+focusPageSize, len(issues))
			pages = append(pages, issues[i:end])
		}
		scan := focusScan{Pages: len(pages)}
		for _, batch := range pages {
			scan.Issues = append(scan.Issues, batch...)
		}
		if len(pages) > 0 && len(pages[len(pages)-1]) == focusPageSize && len(pages) < maxFocusScanPages {
			scan.HasMore = true
		}
		filters := []string{"all", "recent", "discussed"}
		req := focusRequest{
			Filter: filters[rng.IntN(len(filters))],
			Days:   1 + rng.IntN(maxFocusDays),
			Pages:  1 + rng.IntN(maxFocusScanPages),
			Limit:  1 + rng.IntN(maxFocusLimit),
		}
		if rng.IntN(2) == 0 {
			req.Project = []string{"READ", "read", "0-8"}[rng.IntN(3)]
		}
		if rng.IntN(3) == 0 {
			req.Query = []string{"alpha", "题", "READ", "al\u200bpha"}[rng.IntN(4)]
		}
		shown, counts := summarizeFocus(scan, req, now, testToken)
		out := formatFocusReport(scan, req, shown, counts, now, testToken)
		if utf8RuneCount(out) > maxFocusOutputRunes || len(out) > maxFocusOutputBytes {
			t.Fatalf("seed %d exceeds budget: runes=%d bytes=%d", seed, utf8RuneCount(out), len(out))
		}
		if strings.Contains(out, testToken) {
			t.Fatalf("seed %d leaked token in focus output", seed)
		}
		if out != formatFocusReport(scan, req, shown, counts, now, testToken) {
			t.Fatalf("seed %d not deterministic", seed)
		}
		if out != formatFocusReport(scan, req, shown, counts, now.In(time.FixedZone("Z+14", 14*3600)), testToken) {
			t.Fatalf("seed %d depends on local zone", seed)
		}
		// Verify the header showing count matches emitted blocks.
		lines := strings.Split(out, "\n")
		header := lines[0]
		showing := -1
		if _, err := fmt.Sscanf(header[strings.Index(header, "showing: "):], "showing: %d", &showing); err != nil || showing < 0 {
			t.Fatalf("seed %d bad header: %q", seed, header)
		}
		blocks := strings.Count(out, "\n- Issue ")
		if blocks != showing {
			t.Fatalf("seed %d showing=%d blocks=%d", seed, showing, blocks)
		}
		if strings.Contains(out, "(output cap reached)") {
			// A cap footer is only valid when something matched was not emitted.
			if showing >= counts.Matched {
				t.Fatalf("seed %d false cap footer: showing=%d matched=%d", seed, showing, counts.Matched)
			}
		} else if counts.Matched > showing {
			if !strings.Contains(out, "Showing first ") || !strings.Contains(out, "matched issues;") {
				t.Fatalf("seed %d missing limit footer: showing=%d matched=%d", seed, showing, counts.Matched)
			}
		}
		// Sorting invariant on the summarized matches.
		matched := append([]issue(nil), shown...)
		for i := 1; i < len(matched); i++ {
			a, b := matched[i-1], matched[i]
			if a.Updated < b.Updated || (a.Updated == b.Updated && a.IDReadable > b.IDReadable) {
				t.Fatalf("seed %d sort violated: %+v then %+v", seed, a, b)
			}
		}
	}
}

func utf8RuneCount(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}

func TestBoundStateSeededProperty(t *testing.T) {
	const seeds = 20
	modes := []string{"", "projects", "detail", "create", "review-create"}
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		mode := modes[rng.IntN(len(modes))]
		st := pageState{
			Mode:         mode,
			IssueID:      "2-1",
			Skip:         rng.IntN(5) * 50,
			ProjectID:    "0-7",
			ProjectName:  strings.Repeat("P", rng.IntN(maxProjectNameChars+1)),
			DraftID:      "draft-1",
			Summary:      strings.Repeat("题", rng.IntN(maxSummaryChars+1)),
			Description:  strings.Repeat("详", rng.IntN(12000)),
			FocusFilter:  []string{"", "recent", "discussed"}[rng.IntN(3)],
			ShowMarkdown: mode == "detail" && rng.IntN(2) == 0,
		}
		if mode == "detail" && rng.IntN(4) == 0 {
			st.IssueID = strings.Repeat("i", rng.IntN(200))
		}
		if (mode == "create" || mode == "review-create") && rng.IntN(5) == 0 {
			st.ProjectID = ""
		}
		bound, raw := boundStateForView(st)
		if len(raw) > wire.StateMost {
			t.Fatalf("seed %d bound state exceeds limit: %d", seed, len(raw))
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("seed %d degraded state rejected: %v (%s)", seed, err, raw[:min(len(raw), 120)])
		}
		if bound.Mode == "create" || bound.Mode == "review-create" {
			// Never silently drop the pending core payload: either all of
			// ProjectID, DraftID, Summary and Description survive or the state
			// falls back to the empty root.
			if raw == "{}" {
				continue
			}
			if bound.ProjectID != st.ProjectID || bound.DraftID != st.DraftID || bound.Summary != st.Summary || bound.Description != st.Description {
				t.Fatalf("seed %d dropped draft core: %+v", seed, bound)
			}
		}
		if mode == "detail" && raw != "{}" && bound.IssueID != st.IssueID {
			t.Fatalf("seed %d dropped detail identity: %+v", seed, bound)
		}
	}
}
