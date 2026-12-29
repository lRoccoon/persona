package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func propertySeeds() []uint64 {
	seeds := make([]uint64, 20)
	for i := range seeds {
		seeds[i] = uint64(1000 + i*7919)
	}
	return seeds
}

func randomASCII(rng *rand.Rand, alphabet string, minLen, maxLen int) string {
	n := minLen
	if maxLen > minLen {
		n += rng.IntN(maxLen - minLen + 1)
	}
	var b strings.Builder
	for range n {
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

func flattenForTest(s string) string {
	var b strings.Builder
	for _, r := range s {
		if !secretMatchSkip(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestRedactionPropertyAcrossSeeds(t *testing.T) {
	clearRedactProxyEnv(t)
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	const textAlpha = "abc XYZ 0123 ._-/:?&=()[]{}"
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		for range 12 {
			secret := randomASCII(rng, alpha, 4, 28)
			var parts []string
			for range rng.IntN(6) {
				parts = append(parts, randomASCII(rng, textAlpha, 0, 12))
			}
			pos := rng.IntN(len(parts) + 1)
			inserted := make([]string, 0, len(parts)+1)
			inserted = append(inserted, parts[:pos]...)
			inserted = append(inserted, secret)
			inserted = append(inserted, parts[pos:]...)
			sep := []string{" ", "\n", "\t", " \u200b ", "\u034f"}
			text := strings.Join(inserted, sep[rng.IntN(len(sep))])
			out := redactSecretsMultiline(text, secret)
			if strings.Contains(out, secret) {
				t.Fatalf("seed=%d secret leaked: secret=%q text=%q out=%q", seed, secret, text, out)
			}
			if strings.Contains(flattenForTest(out), secret) {
				t.Fatalf("seed=%d flattened secret leaked: secret=%q out=%q", seed, secret, out)
			}
			if again := redactSecretsMultiline(out, secret); again != out {
				t.Fatalf("seed=%d redaction not idempotent:\nsecret=%q\nonce=%q\ntwice=%q", seed, secret, out, again)
			}
			if len(out) > len(text)*4+64 {
				t.Fatalf("seed=%d redaction output grew unexpectedly: in=%d out=%d", seed, len(text), len(out))
			}
		}
	}
}

func TestQueryRedactionPropertyAcrossSeeds(t *testing.T) {
	clearRedactProxyEnv(t)
	keys := []string{"key", "token", "api_key", "access_token", "password", "secret", "client_secret"}
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed+17))
		for range 10 {
			value := randomASCII(rng, "abcdefghijklmnopqrstuvwxyz0123456789", 3, 24)
			key := keys[rng.IntN(len(keys))]
			otherKey := "project_id"
			otherValue := fmt.Sprintf("%d", rng.IntN(1000))
			text := fmt.Sprintf("https://gitlab.example/mr?%s=%s&%s=%s", key, value, otherKey, otherValue)
			out := redactSecrets(text, "unrelated-token")
			if strings.Contains(out, value) || !strings.Contains(out, "[") {
				t.Fatalf("seed=%d query value leaked: %q", seed, out)
			}
			if !strings.Contains(out, "?"+key+"=[") || !strings.Contains(out, "&"+otherKey+"="+otherValue) {
				t.Fatalf("seed=%d query structure changed: %q", seed, out)
			}
			for _, code := range []string{
				"sort(key=len)",
				`dict(key="id")`,
				"primary key=1",
				"token=abc and secret=value",
				"?monkey=banana",
			} {
				if got := redactSecrets(code, "unrelated-token"); got != code {
					t.Fatalf("seed=%d ordinary code changed: %q -> %q", seed, code, got)
				}
			}
		}
	}
}

func TestBareSchemeAndJWTRedactionPropertyAcrossSeeds(t *testing.T) {
	clearRedactProxyEnv(t)
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed+31))
		for range 8 {
			var segs []string
			for range 3 {
				seg := randomASCII(rng, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_", 10, 20)
				// Guarantee credential-like mixed case without relying on digits.
				seg = strings.ToUpper(seg[:1]) + strings.ToLower(seg[1:3]) + strings.ToUpper(seg[3:4]) + seg[4:]
				segs = append(segs, seg)
			}
			jwt := strings.Join(segs, ".")
			out := redactSecrets("Bearer "+jwt+" next", "unrelated-token")
			if strings.Contains(out, jwt) || out != "Bearer [REDACTED] next" {
				t.Fatalf("seed=%d digit-free JWT not redacted: jwt=%q out=%q", seed, jwt, out)
			}
		}
		for _, prose := range []string{
			"Bearer Configuration.Settings.Development",
			"Basic notes/plan.md",
			"Basic readme_v2.md",
			"Bearer token overview",
			"Bearer very_long_snake_case_identifier_name",
		} {
			if got := redactSecrets(prose, "unrelated-token"); got != prose {
				t.Fatalf("seed=%d prose changed: %q -> %q", seed, prose, got)
			}
		}
	}
}

func TestBoundStatePropertyAcrossSeeds(t *testing.T) {
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed+41))
		for range 25 {
			st := pageState{Scope: "assigned_to_me", Query: "q", Page: rng.IntN(maxViewListPages + 1), FocusFilter: "ready"}
			switch rng.IntN(5) {
			case 1:
				st.Mode = "detail"
				st.Project = "17"
				st.IID = int64(1 + rng.IntN(1000))
				st.DraftID = "draft-1"
				st.ShowMarkdown = rng.IntN(2) == 0
			case 2:
				st.Mode = "comment"
				st.Project = "17"
				st.IID = int64(1 + rng.IntN(1000))
				st.DraftID = "draft-1"
				st.Body = strings.Repeat("文", rng.IntN(6000))
			case 3:
				st.Mode = "review-comment"
				st.Project = "17"
				st.IID = int64(1 + rng.IntN(1000))
				st.DraftID = "draft-1"
				st.Body = strings.Repeat("a", 1+rng.IntN(18000))
			}
			if rng.IntN(3) == 0 {
				st.Query = strings.Repeat("q", 200)
			}
			bound, raw := boundStateForView(st)
			if len(raw) > wire.StateMost {
				t.Fatalf("seed=%d bound state too large: %d", seed, len(raw))
			}
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
				t.Fatalf("seed=%d bound state unreadable: %v raw=%q", seed, err, raw[:min(len(raw), 120)])
			}
			if st.Mode == "comment" || st.Mode == "review-comment" {
				core := st
				core.Query = ""
				core.FocusFilter = ""
				core.Scope = ""
				core.ShowMarkdown = false
				core.Page = 0
				coreValid := st.Mode == "comment" || validComment(st.Body) == nil
				if coreValid && len(ext.EncodeState(stateForMode(core))) <= wire.StateMost {
					if bound.Mode != st.Mode || bound.Project != st.Project || bound.IID != st.IID || bound.DraftID != st.DraftID || bound.Body != st.Body {
						t.Fatalf("seed=%d comment core was dropped though it fits: st=%+v bound=%+v", seed, st, bound)
					}
				} else if bound != (pageState{}) {
					t.Fatalf("seed=%d over-limit comment state did not fall back to root: %+v", seed, bound)
				}
			}
		}
	}
}

func TestFocusReportBudgetPropertyAcrossSeeds(t *testing.T) {
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed+53))
		count := rng.IntN(12)
		items := make([]mergeRequest, count)
		for i := range items {
			items[i] = focusMR(int64(i+1), int64(i+1), int64(10+rng.IntN(3)), fmt.Sprintf("MR %d %s", i+1, strings.Repeat("名", rng.IntN(30))), "2026-12-29T10:00:00Z")
			if rng.IntN(3) == 0 {
				items[i].Description = strings.Repeat("注", rng.IntN(400))
			}
		}
		scan := focusScan{Items: items, Pages: 1}
		req := focusRequest{Scope: "all", Filter: "all", Days: 7, Pages: 2, Limit: 1 + rng.IntN(5)}
		shown, counts := summarizeFocus(scan, req, focusTestNow(), "")
		maxRunes := 200 + rng.IntN(4000)
		maxBytes := 200 + rng.IntN(4000)
		out := formatFocusReportBudget(scan, req, shown, counts, focusTestNow(), "", maxRunes, maxBytes)
		if utf8.RuneCountInString(out) > maxRunes || len(out) > maxBytes {
			t.Fatalf("seed=%d focus report exceeds budget: runes=%d/%d bytes=%d/%d", seed, utf8.RuneCountInString(out), maxRunes, len(out), maxBytes)
		}
		if out != formatFocusReportBudget(scan, req, shown, counts, focusTestNow(), "", maxRunes, maxBytes) {
			t.Fatalf("seed=%d focus report not deterministic", seed)
		}
		emitted := strings.Count(out, "\n- MR !")
		if emitted > len(shown) {
			t.Fatalf("seed=%d emitted=%d > shown=%d", seed, emitted, len(shown))
		}
		if strings.Contains(out, "- MR !") {
			if !strings.Contains(out, fmt.Sprintf("showing: %d\n", emitted)) && !strings.Contains(out, fmt.Sprintf("showing: %d", emitted)) {
				// Only valid when the final clip cut the header; accept any header showing <= emitted then.
				if !strings.Contains(out, "GitLab MR focus") {
					t.Fatalf("seed=%d missing header: %q", seed, out[:min(len(out), 80)])
				}
			}
			lines := strings.Split(out, "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "- MR !") {
					if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Project: ") {
						t.Fatalf("seed=%d partial block at line %d: %q", seed, i, line)
					}
				}
			}
		}
	}
}

func TestMarkdownBriefPropertyAcrossSeeds(t *testing.T) {
	for _, seed := range propertySeeds() {
		rng := rand.New(rand.NewPCG(seed, seed+67))
		token := "glpat-prop-" + fmt.Sprintf("%d", seed)
		item := mergeRequest{
			ID:           int64(seed),
			IID:          int64(seed),
			ProjectID:    17,
			Title:        strings.Repeat("Title ", rng.IntN(60)),
			Description:  strings.Repeat("desc line\n", rng.IntN(200)) + "token " + token,
			State:        "opened",
			SourceBranch: "feature/x",
			TargetBranch: "main",
			UpdatedAt:    "2026-12-29T10:00:00Z",
			Author:       user{Name: "Author", Username: "author"},
		}
		item.References.Full = fmt.Sprintf("group/repo!%d", seed)
		notes := make([]note, rng.IntN(5))
		for i := range notes {
			notes[i] = note{
				ID:     int64(i + 1),
				Body:   strings.Repeat("comment\n", rng.IntN(30)) + token,
				Author: user{Name: "Reviewer", Username: "reviewer"},
				System: i%2 == 1,
			}
		}
		md := buildMarkdownBrief(item, notes, textsFor("en"), token)
		if !md.HasContent || md.Text == "" {
			t.Fatalf("seed=%d brief empty for content-bearing item", seed)
		}
		if utf8.RuneCountInString(md.Text) > maxMarkdownRunes || len(md.Text) > maxMarkdownBytes {
			t.Fatalf("seed=%d brief exceeds limits: runes=%d bytes=%d", seed, utf8.RuneCountInString(md.Text), len(md.Text))
		}
		if strings.Contains(md.Text, token) {
			t.Fatalf("seed=%d brief leaked token:\n%s", seed, md.Text)
		}
		if again := buildMarkdownBrief(item, notes, textsFor("en"), token); again != md {
			t.Fatalf("seed=%d brief not deterministic", seed)
		}
		if md.Shown <= 0 || md.Shown > md.Total {
			t.Fatalf("seed=%d brief counts invalid: shown=%d total=%d", seed, md.Shown, md.Total)
		}
	}
}
