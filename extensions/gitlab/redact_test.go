package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func clearRedactProxyEnv(t *testing.T) {
	t.Helper()
	for _, name := range proxyEnvVars {
		t.Setenv(name, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "glpat-synthetic-token-abc123"
	split := token[:5] + "\u200b" + token[5:9] + "\u034f" + token[9:15] + "\ufe0f" + token[15:]
	cases := map[string]string{
		"token " + token + " end":                 "token [REDACTED] end",
		"token " + split + " end":                 "token [REDACTED] end",
		"token \x1b[31m" + token + "\x1b[0m end":  "token [REDACTED] end",
		"token \x1b]0;title\x07" + token + " end": "token [REDACTED] end",
		"token \u202e" + token + "\u2066 end":     "token [REDACTED] end",
	}
	for input, want := range cases {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
	// ANSI CSI/OSC stripping happens before normalization and leaves surrounding text.
	if got := stripANSI("a\x1b[1mb\x1b[0mc"); got != "abc" {
		t.Fatalf("stripANSI CSI = %q", got)
	}
	if got := stripANSI("a\x1b]0;title\x07b\x1b]8;;https://x\x1b\\c"); got != "abc" {
		t.Fatalf("stripANSI OSC = %q", got)
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "glpat-synthetic-token-abc123"
	input := "first line\nsecond " + token + "\nthird\x1b[31m red"
	got := redactSecretsMultiline(input, token)
	if strings.Contains(got, token) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("multiline redaction = %q", got)
	}
	if strings.Count(got, "\n") != 2 {
		t.Fatalf("line breaks lost: %q", got)
	}
}

func TestCleanTextRemovesInvisibleCharacters(t *testing.T) {
	clearRedactProxyEnv(t)
	input := "a\u200bb\u034fc\u202ed\ufe0fe\u2060f\ufeffg\u00adh"
	if got := cleanInlineText(input); got != "abcdefgh" {
		t.Fatalf("cleanInlineText = %q", got)
	}
	if got := cleanMultilineText("a\u200b\nb\u202ec\u034f"); got != "a\nbc" {
		t.Fatalf("cleanMultilineText = %q", got)
	}
}

func TestRedactionSourceHasNoRawInvisibleCharacters(t *testing.T) {
	forbidden := func(r rune) bool {
		if r == '\n' || r == '\r' || r == '\t' {
			return false
		}
		return r == 0x1b || unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) || isVariationSelector(r) || unicode.Is(unicode.Cf, r)
	}
	var files []string
	_ = filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".md", ".json":
			files = append(files, path)
		}
		return nil
	})
	if len(files) == 0 {
		t.Fatal("no source files found to scan")
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for i, r := range text {
			if forbidden(r) {
				t.Fatalf("%s contains raw invisible character U+%04X at byte %d", path, r, i)
			}
		}
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "glpat-synthetic-token-abc123"
	base := errors.New("dial " + token + " failed")
	err := sanitizeTransportError(context.Background(), fmt.Errorf("wrap: %w", base), token)
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("sanitizeTransportError = %v", err)
	}
	if !errors.Is(err, errUnavailable) || !errors.Is(err, base) {
		t.Fatalf("error chain lost: %v", err)
	}
	canceled := sanitizeTransportError(context.Background(), fmt.Errorf("request %s: %w", token, context.Canceled), token)
	if !errors.Is(canceled, errUnavailable) || !errors.Is(canceled, context.Canceled) || strings.Contains(canceled.Error(), token) {
		t.Fatalf("canceled error = %v", canceled)
	}
	deadline := sanitizeTransportError(context.Background(), fmt.Errorf("request %s: %w", token, context.DeadlineExceeded), token)
	if !errors.Is(deadline, errUnavailable) || !errors.Is(deadline, context.DeadlineExceeded) || strings.Contains(deadline.Error(), token) {
		t.Fatalf("deadline error = %v", deadline)
	}
}

func TestRedactSecretsShortAndKeywordSecrets(t *testing.T) {
	clearRedactProxyEnv(t)
	for _, secret := range []string{"a", "ab", "key", "token", "glpat-x"} {
		input := "x " + secret + " y"
		got := redactSecrets(input, secret)
		if strings.Contains(got, secret) || !strings.Contains(got, "[") {
			t.Fatalf("secret %q leaked: %q", secret, got)
		}
	}
}

func TestRedactSecretsAuthHeaderVariantsAndUnclosedQuote(t *testing.T) {
	clearRedactProxyEnv(t)
	cases := map[string]string{
		"PRIVATE-TOKEN: glpat-abc123":                     "PRIVATE-TOKEN: [REDACTED]",
		"Authorization: Bearer secret-123":                "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic cHJveHk6cGFzcw==":     "Proxy-Authorization: [REDACTED]",
		"X-API-Key: secret-123":                           "X-API-Key: [REDACTED]",
		"X-Auth-Token: secret-123":                        "X-Auth-Token: [REDACTED]",
		"X-Not-Authorization: keep-me":                    "X-Not-Authorization: keep-me",
		"PRIVATE-TOKEN:\n  glpat-abc123":                  "PRIVATE-TOKEN:\n  [REDACTED]",
		"Authorization: Bearer\n  secret-123":             "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic realm=\"x\", abc":     "Proxy-Authorization: [REDACTED]",
		`{"Authorization":"Bearer abc123","note":"keep"}`: `{"Authorization":[REDACTED],"note":"keep"}`,
		`{"PRIVATE-TOKEN":"glpat-abc123","note":"keep"}`:  `{"PRIVATE-TOKEN":[REDACTED],"note":"keep"}`,
		// Unclosed quotes stop at the first , } ] ) or the line end.
		`{"Authorization":"Bearer abc123, "note":"keep"}`: `{"Authorization":[REDACTED], "note":"keep"}`,
		`{"Authorization":"Bearer abc123} tail`:           `{"Authorization":[REDACTED]} tail`,
		`{"Authorization":"Bearer abc123) tail`:           `{"Authorization":[REDACTED]) tail`,
		`Authorization: "Bearer abc123`:                   `Authorization: [REDACTED]`,
		"Authorization: Bearer abc123\nnext line":         "Authorization: [REDACTED]\nnext line",
		// Unclosed quoted values with no delimiter extend over indented folded continuation lines.
		"X-API-Key: \"first\n  unknown-secret\"":  "X-API-Key: [REDACTED]",
		"X-API-Key: \"first\n  second\n\tthird\"": "X-API-Key: [REDACTED]",
		"X-API-Key: \"first\" trailing\n  next":   "X-API-Key: [REDACTED]",
		// A delimiter stops the unclosed quoted value; non-indented next lines stay intact.
		"{\"Authorization\":\"Bearer secret}\n  other=1": "{\"Authorization\":[REDACTED]}\n  other=1",
		"Authorization: \"Bearer secret\nother=1":        "Authorization: [REDACTED]\nother=1",
		// A cleanly closed quoted value at line end does not swallow the next indented line.
		"X-API-Key: \"first\"\n  next=1": "X-API-Key: [REDACTED]\n  next=1",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecretsQueryKeysAndBoundaries(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "synthetic-gitlab-token-abc123"
	encoded := url.QueryEscape(token)
	for _, input := range []string{
		"?key=" + token,
		"&api_key=" + token,
		"?token=" + token,
		"?access_token=" + token,
		"?password=" + token,
		"?secret=" + token,
		"?api_key=" + encoded,
		"?private_token=" + token,
	} {
		out := redactSecrets(input, token)
		if strings.Contains(out, token) || strings.Contains(out, encoded) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("query secret leaked for %q: %q", input, out)
		}
	}
	cases := map[string]string{
		"https://gitlab.example/mr?key=abc&token=xyz":           "https://gitlab.example/mr?key=[REDACTED]&token=[REDACTED]",
		"?api_key=abc&access_token=def&password=ghi&secret=jkl": "?api_key=[REDACTED]&access_token=[REDACTED]&password=[REDACTED]&secret=[REDACTED]",
		"?key=abc&next=1":         "?key=[REDACTED]&next=1",
		"?key=abc&token=xyz#frag": "?key=[REDACTED]&token=[REDACTED]#frag",
		"?key=abc}":               "?key=[REDACTED]}",
		`?key="abc"&next=1`:       `?key=[REDACTED]&next=1`,
		"?project_id=7&token=xyz": "?project_id=7&token=[REDACTED]",
		"sort(key=len)":           "sort(key=len)",
		`dict(key="id")`:          `dict(key="id")`,
		"primary key=1":           "primary key=1",
		"token=abc and secret=value and password=hunter2": "token=abc and secret=value and password=hunter2",
		"?monkey=banana": "?monkey=banana",
		"?key =abc":      "?key =abc",
		"?key= abc":      "?key= abc",
		"x&y=z":          "x&y=z",
		"https://gitlab.example/issues?project_id=7&status=open": "https://gitlab.example/issues?project_id=7&status=open",
	}
	for input, want := range cases {
		if got := redactSecrets(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecretsURLUserinfoRules(t *testing.T) {
	clearRedactProxyEnv(t)
	cases := map[string]string{
		"https://user:pass@gitlab.example/x":         "https://[REDACTED]@gitlab.example/x",
		"https://medium.com/@alice/post":             "https://medium.com/@alice/post",
		"https://gitlab.example/@alice?x=1#frag":     "https://gitlab.example/@alice?x=1#frag",
		"https://example.com\nemail@example.com":     "https://example.com\nemail@example.com",
		"https://example.com\nuser:pass@example.com": "https://example.com\nuser:pass@example.com",
		"https://user@gitlab.example/x":              "https://[REDACTED]@gitlab.example/x",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecretsBareSchemeTokenShapes(t *testing.T) {
	clearRedactProxyEnv(t)
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature"
	if got := redactSecrets("Bearer "+jwt+" next", "unrelated-token"); got != "Bearer [REDACTED] next" {
		t.Fatalf("JWT after bare Bearer = %q", got)
	}
	for _, digitFreeJWT := range []string{
		"eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.AbCdEfGhIjKlMnOp",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb",
	} {
		if got := redactSecrets("Bearer "+digitFreeJWT+" next", "unrelated-token"); got != "Bearer [REDACTED] next" {
			t.Fatalf("digit-free JWT %q not redacted: %q", digitFreeJWT, got)
		}
	}
	for _, sample := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Report.Final.Draft",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Basic version.2026.01.release",
		"Basic Configuration.Settings.Development",
		"Bearer Configuration.Settings.Development",
		"Bearer token overview",
		"Bearer example.domain.name",
		"Bearer very_long_snake_case_identifier_name_here",
	} {
		if got := redactSecrets(sample, "unrelated-token"); got != sample {
			t.Fatalf("ordinary text %q changed to %q", sample, got)
		}
	}
	for _, credential := range []string{
		"dXNlcjpwYXNz",
		"aBcDeFgHiJkLmN",
		"ghp_16C7e42F292c6912E7710c838347Ae178B4a",
		"abc+def=",
		"dXNlcjpwYXNz==",
		"abcdef0123456789abcdef0123456789",
		"Zx9Qw8Er7Tz6",
		"quoted-secret-99",
		"12345678901234567890",
	} {
		got := redactSecrets("Bearer "+credential+" next", "unrelated-token")
		if strings.Contains(got, credential) || got != "Bearer [REDACTED] next" {
			t.Fatalf("credential-shaped token %q not redacted: %q", credential, got)
		}
	}
}

func TestRedactSecretsSplitSecretAcrossSeparators(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "synthetic-gitlab-token"
	split := token[:8] + "\u200b \n" + token[8:14] + "\t" + token[14:]
	got := redactSecretsMultiline("value "+split+" end", token)
	if strings.Contains(got, "synthetic") || strings.Contains(got, "gitlab") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("split secret leaked: %q", got)
	}
	if got := redactSecrets("aa-a-a", "a-a"); got != "aa-[REDACTED]" {
		t.Fatalf("short overlapping boundary match = %q", got)
	}
}

func TestRedactSecretsPercentEncodedHexCaseInsensitive(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "©/?"
	upper := url.QueryEscape(token)
	lower := strings.ToLower(upper)
	mixed := strings.ToLower(upper[:2]) + upper[2:4] + strings.ToLower(upper[4:6]) + upper[6:]
	for _, encoded := range []string{upper, lower, mixed} {
		out := redactSecrets("token="+encoded, token)
		if strings.Contains(out, encoded) || strings.Contains(strings.ToLower(out), strings.ToLower(upper)) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded token %q leaked: %q", encoded, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://u:ab%2Fcd@proxy.example:8080")
	for _, encoded := range []string{"ab%2Fcd", "ab%2fcd"} {
		out := redactSecrets("proxy auth failed for "+encoded, token)
		if strings.Contains(strings.ToLower(out), "ab%2fcd") || strings.Contains(out, "ab/cd") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("percent-encoded proxy password %q leaked: %q", encoded, out)
		}
	}
}

func TestRedactSecretsMarkerSafeAndIdempotent(t *testing.T) {
	clearRedactProxyEnv(t)
	for _, secrets := range [][]string{{"REDACTED"}, {"A"}, {"REMOVED"}, {"*"}, {"…"}, {"["}, {"red"}, {"ACTED"}} {
		marker := chooseRedactionMarker(secrets)
		for _, s := range secrets {
			if strings.Contains(strings.ToLower(marker), strings.ToLower(s)) {
				t.Fatalf("chooseRedactionMarker(%v) = %q contains secret %q", secrets, marker, s)
			}
		}
	}
	token := "synthetic-gitlab-token-abc123"
	input := "Title " + token + " https://user:pass@example.com/x Authorization: Bearer abc123"
	once := redactSecrets(input, token)
	twice := redactSecrets(once, token)
	if once != twice {
		t.Fatalf("redaction not idempotent:\n%q\n%q", once, twice)
	}
	redactedToken := "REDACTED"
	out := redactSecrets("value "+redactedToken+" end", redactedToken)
	if strings.Contains(out, redactedToken) || !strings.Contains(out, "[REMOVED]") {
		t.Fatalf("marker for REDACTED secret wrong: %q", out)
	}
}

func TestRedactSecretsMergesOverlappingSpansOnce(t *testing.T) {
	clearRedactProxyEnv(t)
	cases := []struct{ text, token, want string }{
		{"Bearer abc123456789", "abc123456789", "Bearer [REDACTED]"},
		{"https://user:pass@gitlab.example/x", "user:pass", "https://[REDACTED]@gitlab.example/x"},
		{"https://user:pass@gitlab.example/x", "pass@gitlab.example", "https://[REDACTED]/x"},
		{"Authorization: Bearer tok123456789", "tok123456789", "Authorization: [REDACTED]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
		if got := redactSecretPatterns(cleanInlineText(tc.text), tc.token); got != tc.want {
			t.Fatalf("redactSecretPatterns(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
	}
}

func TestProxyCredentialVariantsRespectLengthThreshold(t *testing.T) {
	clearRedactProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pa\u200bss@proxy.example:8080")
	secrets := map[string]bool{}
	for _, s := range collectKnownSecrets("unrelated-token") {
		secrets[s] = true
	}
	if secrets["pass"] || secrets["pa\u200bss"] {
		t.Fatalf("short cleaned proxy variant was registered: %v", secrets)
	}
	if got := redactSecrets("please pass this along", "unrelated-token"); got != "please pass this along" {
		t.Fatalf("short cleaned proxy variant mis-redacted prose: %q", got)
	}
	if got := redactSecrets("proxy failed for u:pass", "unrelated-token"); got != "proxy failed for [REDACTED]" {
		t.Fatalf("long proxy auth pair was not redacted: %q", got)
	}

	clearRedactProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pa\u200bss1@proxy.example:8080")
	secrets = map[string]bool{}
	for _, s := range collectKnownSecrets("unrelated-token") {
		secrets[s] = true
	}
	if !secrets["pass1"] {
		t.Fatalf("long cleaned proxy variant was not registered: %v", secrets)
	}
	if got := redactSecrets("proxy failed for pass1", "unrelated-token"); got != "proxy failed for [REDACTED]" {
		t.Fatalf("long proxy variant leaked: %q", got)
	}

	clearRedactProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	for _, s := range collectKnownSecrets("unrelated-token") {
		if s == "pw" || s == "u:pw" {
			t.Fatalf("short proxy credential registered as secret: %q", s)
		}
	}
	if got := redactSecrets("the pw variable stays plain", "unrelated-token"); got != "the pw variable stays plain" {
		t.Fatalf("short proxy credential corrupted prose: %q", got)
	}

	// Proxy credentials shorter than five runes are rejected even when their bytes exceed five.
	clearRedactProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:ééé@proxy.example:8080")
	for _, s := range collectKnownSecrets("unrelated-token") {
		if s == "ééé" {
			t.Fatalf("short multibyte proxy credential registered as secret: %q", s)
		}
	}
	if got := redactSecrets("value ééé end", "unrelated-token"); got != "value ééé end" {
		t.Fatalf("short multibyte proxy credential corrupted prose: %q", got)
	}

	// Base64-encoded proxy authorization remains redacted.
	clearRedactProxyEnv(t)
	t.Setenv("HTTP_PROXY", "http://proxyuser:supersecretpass@proxy.example:8080")
	basic := base64.StdEncoding.EncodeToString([]byte("proxyuser:supersecretpass"))
	if got := redactSecrets("basic="+basic, "unrelated-token"); strings.Contains(got, basic) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("base64 proxy credential leaked: %q", got)
	}
}

func TestToolAndStatusOutputsRedactSecrets(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "glpat-tool-secret-token"
	item := sampleMR()
	item.Title = "Title " + token
	item.Description = "Description " + token
	item.Author.Name = "Author " + token
	item.SourceBranch = "feature/" + token
	item.WebURL = "https://user:pass@gitlab.example.com/group/repo/-/merge_requests/42?token=abc"
	item.References.Full = "group/repo!42"
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		return []mergeRequest{item}, ""
	})
	f.detail = item
	f.notes = []note{{ID: 1, Body: "Comment " + token, Author: user{Name: "Reviewer " + token, Username: "reviewer"}}}
	f.token = token
	a := &app{client: newClient(f.srv.URL, token), receipts: newWriteStore(""), now: focusTestNow}
	listOut, err := a.callTool(t.Context(), "gitlab_merge_requests", json.RawMessage(`{"scope":"assigned_to_me"}`))
	if err != nil {
		t.Fatal(err)
	}
	detailOut, err := a.callTool(t.Context(), "gitlab_merge_request", json.RawMessage(`{"project":"17","iid":42}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{listOut, detailOut} {
		if strings.Contains(out, token) {
			t.Fatalf("tool output leaked token:\n%s", out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("tool output missing marker:\n%s", out)
		}
	}
	if strings.Contains(detailOut, "user:pass@") {
		t.Fatalf("tool output leaked URL userinfo:\n%s", detailOut)
	}

	// Action summaries refuse credential-bearing comment bodies instead of showing redacted text.
	if _, err := describeActionWithToken("gitlab_comment", json.RawMessage(`{"project":"17","iid":42,"body":"Post `+token+`"}`), token); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("describeActionWithToken credential body err = %v", err)
	}
	if _, err := describeActionWithToken("gitlab_comment", json.RawMessage(`{"project":"17","iid":42,"body":"Authorization: Bearer abc123456789"}`), ""); err == nil {
		t.Fatal("describeActionWithToken accepted a recognized credential body")
	}
	cleanSummary, err := describeActionWithToken("gitlab_comment", json.RawMessage(`{"project":"17","iid":42,"body":"Looks good"}`), token)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(cleanSummary); !strings.Contains(string(raw), "Looks good") || strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("clean comment summary wrong: %s", raw)
	}
	approveSummary, err := describeActionWithToken("gitlab_approve", json.RawMessage(`{"project":"17","iid":42}`), token)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(approveSummary); strings.Contains(string(raw), token) {
		t.Fatalf("approve summary leaked: %s", raw)
	}

	// Status error text is redacted.
	a.mu.Lock()
	a.lastErr = errors.New("upstream failed with " + token)
	a.mu.Unlock()
	st := a.status()
	errText, _ := st["error"].(string)
	if strings.Contains(errText, token) || !strings.Contains(errText, "[REDACTED]") {
		t.Fatalf("status error leaked: %q", errText)
	}
}

func TestCommentFormDraftPreservedAndCredentialBodyRejected(t *testing.T) {
	clearRedactProxyEnv(t)
	token := testToken
	f := newFakeGitLab(t)
	a := f.app()
	rawBody := "Draft with " + token + " and notes"
	comment := briefRender(t, a, "en", 6, pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-1", Body: rawBody})
	var field *wire.Component
	for i := range comment.Sections[0].Items {
		if comment.Sections[0].Items[i].Type == wire.ComponentField && comment.Sections[0].Items[i].Name == "body" {
			field = &comment.Sections[0].Items[i]
		}
	}
	if field == nil || field.Value != rawBody {
		t.Fatalf("comment form draft was altered: %+v", field)
	}
	// Review and execution refuse the credential-bearing body so the preview and sent text stay consistent.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-comment",
		State: ext.EncodeState(pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-1"}), Values: map[string]string{"body": rawBody}}}); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("review-comment credential body err = %v", err)
	}
	if _, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "review-comment", Project: "17", IID: 42, DraftID: "draft-1", Body: rawBody}); err == nil {
		t.Fatal("review-comment render accepted a token-bearing comment body")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-comment",
		State: ext.EncodeState(pageState{Mode: "review-comment", Project: "17", IID: 42, DraftID: "draft-1", Body: rawBody})}}); err == nil {
		t.Fatal("confirm-comment accepted a token-bearing comment body")
	}
	if len(f.comments) != 0 {
		t.Fatalf("credential-bearing comment was posted: %v", f.comments)
	}
}

func TestCommentPreviewMatchesSubmittedTextAndRejectsCredentials(t *testing.T) {
	clearRedactProxyEnv(t)
	f := newFakeGitLab(t)
	a := f.app()
	ctx := t.Context()

	// A clean body is previewed exactly as typed and posted byte for byte.
	cleanBody := "Looks good.\nKeep the tests."
	summary, err := describeActionWithToken("gitlab_comment", mustMarshal(t, commentArgs{Project: "17", IID: 42, Body: cleanBody}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if summaryText, _ := summary["summary"].(string); !strings.Contains(summaryText, cleanBody) || strings.Contains(summaryText, "[REDACTED]") {
		t.Fatalf("clean action summary = %q", summaryText)
	}
	review, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-clean"}),
		Values: map[string]string{"body": cleanBody}}})
	if err != nil || review == nil || review.View == nil {
		t.Fatalf("clean review-comment: %v %+v", err, review)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatalf("clean review CheckView: %v", err)
	}
	var previewLines []string
	for _, comp := range review.View.Sections[0].Items {
		if comp.Type == wire.ComponentText {
			previewLines = append(previewLines, comp.Text)
		}
	}
	if previewText := strings.Join(previewLines, "\n"); previewText != cleanBody {
		t.Fatalf("preview = %q, want %q", previewText, cleanBody)
	}
	confirmed, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-comment", State: review.View.State}})
	if err != nil || confirmed == nil || !confirmed.Pop {
		t.Fatalf("clean confirm-comment: %v %+v", err, confirmed)
	}
	if len(f.comments) != 1 || f.comments[0] != cleanBody {
		t.Fatalf("posted comment = %v, want %q", f.comments, cleanBody)
	}

	// Credential-bearing and hidden-formatting bodies are refused on the action and page paths.
	badBodies := map[string]struct {
		body       string
		needsToken bool
	}{
		"configured token":       {"Post " + testToken + " please", true},
		"split configured token": {"Post " + testToken[:6] + "\u200b" + testToken[6:] + " please", true},
		"auth header":            {"Authorization: Bearer abc123456789", false},
		"url userinfo":           {"see https://user:pass@example.com/x", false},
		"query token":            {"see https://gitlab.example/mr?token=abc123", false},
		"hidden formatting":      {"hidden\u200btext", false},
		"tab formatting":         {"tab\ttext", false},
	}
	i := 0
	for name, tc := range badBodies {
		i++
		body := tc.body
		t.Run(name, func(t *testing.T) {
			tokens := []string{testToken}
			if !tc.needsToken {
				tokens = append(tokens, "")
			}
			for _, token := range tokens {
				if _, err := describeActionWithToken("gitlab_comment", mustMarshal(t, commentArgs{Project: "17", IID: 42, Body: body}), token); err == nil {
					t.Fatalf("describeActionWithToken(token=%q) accepted %q", token, body)
				}
			}
			if _, err := a.doAction(ctx, "bad-comment-"+fmt.Sprint(i), "gitlab_comment", mustMarshal(t, commentArgs{Project: "17", IID: 42, Body: body})); err == nil {
				t.Fatalf("doAction accepted %q", body)
			}
			if _, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-comment",
				State:  ext.EncodeState(pageState{Mode: "comment", Project: "17", IID: 42, DraftID: "draft-bad"}),
				Values: map[string]string{"body": body}}}); err == nil {
				t.Fatalf("review-comment accepted %q", body)
			}
			if _, err := a.page(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "review-comment", Project: "17", IID: 42, DraftID: "draft-bad", Body: body}); err == nil {
				t.Fatalf("review-comment render accepted %q", body)
			}
			if _, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-comment",
				State: ext.EncodeState(pageState{Mode: "review-comment", Project: "17", IID: 42, DraftID: "draft-bad", Body: body})}}); err == nil {
				t.Fatalf("confirm-comment accepted %q", body)
			}
		})
	}
	if len(f.comments) != 1 {
		t.Fatalf("rejected bodies reached GitLab: %v", f.comments)
	}
}

func TestComponentKeyHashedWhenItContainsSecret(t *testing.T) {
	clearRedactProxyEnv(t)
	token := "1001"
	item := pfMR(1001, 1, 17, "Secret key row", false, 0)
	f := newPageFocusServer(t, func(scope, query string, page int) ([]mergeRequest, string) {
		return []mergeRequest{item}, ""
	})
	f.token = token
	a := &app{client: newClient(f.srv.URL, token), receipts: newWriteStore(""), now: focusTestNow}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	row := pfFindComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil {
		t.Fatal("missing row")
	}
	if strings.Contains(row.Key, token) {
		t.Fatalf("row key leaked secret-bearing ID: %q", row.Key)
	}
	if !strings.HasPrefix(row.Key, "mr-") || len(row.Key) > 128 {
		t.Fatalf("hashed row key malformed: %q", row.Key)
	}
}

func TestUnconfiguredCommentActionDoesNotPanic(t *testing.T) {
	raw := json.RawMessage(`{"project":"17","iid":42,"body":"Looks good"}`)
	a := &app{}
	if _, err := a.doAction(t.Context(), "unconfigured-comment-1", "gitlab_comment", raw); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured doAction err = %v, want not configured", err)
	}
	var nilApp app
	if _, err := nilApp.executeAction(t.Context(), "unconfigured-comment-2", "gitlab_comment", raw); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured executeAction err = %v, want not configured", err)
	}
	// A credential-bearing body is still refused before any configuration check.
	if _, err := a.doAction(t.Context(), "unconfigured-comment-3", "gitlab_comment", json.RawMessage(`{"project":"17","iid":42,"body":"Authorization: Bearer abc123456789"}`)); err == nil || strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured credential body err = %v, want validation error", err)
	}
}
