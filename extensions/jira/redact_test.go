package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range proxyEnvVars {
		t.Setenv(key, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-jira-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitVariation := token[:6] + "\ufe0f" + token[6:]
	splitSuppVariation := token[:6] + "\U000E0100" + token[6:]
	splitCGJ := token[:5] + "\u034f" + token[5:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":       "Title " + splitZero,
		"bidi override":    "Title " + splitBidi,
		"control char":     "Title " + splitControl,
		"zwj":              "Title " + splitJoin,
		"variation":        "Title " + splitVariation,
		"supp variation":   "Title " + splitSuppVariation,
		"cgj split":        "Title " + splitCGJ,
		"url userinfo":     "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@jira.example.com/api\" failed",
		"auth header":      "Authorization: Bearer " + splitBidi,
		"api key header":   "X-API-Key: " + splitZero,
		"proxy header":     "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":          "X-API-Key: " + splitControl,
		"auth token":       "X-Auth-Token: " + splitVariation,
		"proxy env":        "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"newline split":    "Title " + splitNewline,
		"space split":      "Title " + splitSpace,
		"percent encoded":  "q=" + url.QueryEscape(token),
		"url split secret": "https://u:" + splitVariation + "@jira.example.com/x",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecrets(input, token)
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("missing redaction marker: %q", out)
			}
			for _, leaked := range []string{
				token, splitZero, splitBidi, splitControl, splitJoin, splitVariation, splitSuppVariation, splitCGJ,
				splitNewline, splitSpace, "proxypass", "proxyuser", "user:" + token, "cHJveHk6cGFzcw==",
			} {
				if leaked != "" && strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d", "\ufe0f", "\U000E0100", "\u034f"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-jira-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	out := redactSecretsMultiline("first "+split+"\nsecond https://user:pass@example.com/x\nthird "+token, token)
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("line breaks changed: %q", out)
	}
	for _, leaked := range []string{token, split, "user:pass", "user:pass@example.com"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("leaked %q in %q", leaked, out)
		}
	}
	if strings.Contains(out, "\u200b") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("unexpected multiline redaction: %q", out)
	}
	splitNewline := token[:6] + "\n" + token[6:]
	crossLine := redactSecretsMultiline("first "+splitNewline+"\nsecond line", token)
	if strings.Contains(crossLine, token) || strings.Contains(crossLine, token[:6]) || strings.Contains(crossLine, token[6:]) || !strings.Contains(crossLine, "[REDACTED]") {
		t.Fatalf("cross-line secret leaked: %q", crossLine)
	}
	if strings.Count(crossLine, "\n") != 1 || !strings.HasSuffix(crossLine, "\nsecond line") {
		t.Fatalf("cross-line redaction changed ordinary line breaks: %q", crossLine)
	}
	if normal := redactSecrets("hello world", token); normal != "hello world" {
		t.Fatalf("normal text changed: %q", normal)
	}
	if normal := redactSecretsMultiline("first line\nsecond line", token); normal != "first line\nsecond line" {
		t.Fatalf("normal multiline changed: %q", normal)
	}
}

func TestCleanTextRemovesInvisibleCharacters(t *testing.T) {
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg\ufe0fh\U000E0100i\u034fj")
	if inline != "abcd e fghij" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("a\r\nb\u200b\nc\u202ed\te\x00f\ufe0f\u034fg")
	if multiline != "a\nb\ncd efg" {
		t.Fatalf("cleanMultilineText = %q", multiline)
	}
	invalid := cleanInlineText(string([]byte{'a', 0xff, 'b'}))
	if invalid != "ab" {
		t.Fatalf("invalid UTF-8 was not repaired: %q", invalid)
	}
}

func TestCleanTextStripsANSISequences(t *testing.T) {
	token := "synthetic-jira-token-abc123"
	if got := cleanInlineText("Safe\x1b[31mRed\x1b[0mText"); got != "SafeRedText" {
		t.Fatalf("CSI sequence not stripped: %q", got)
	}
	if got := cleanMultilineText("Line1 \x1b]8;;https://x\x07link\x1b]8;;\x07\nLine2"); got != "Line1 link\nLine2" {
		t.Fatalf("OSC sequence not stripped: %q", got)
	}
	if got := redactSecrets("Safe\x1b[31m"+token[:6]+"\x1b[0m"+token[6:], token); strings.Contains(got, token) || strings.Contains(got, "\x1b") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("ANSI-split token leaked: %q", got)
	}
	if got := redactSecretsMultiline("first \x1b[1m"+token[:5]+"\x1b[0m"+token[5:]+"\nsecond", token); strings.Contains(got, token) || strings.Contains(got, "\x1b") || !strings.Contains(got, "\nsecond") {
		t.Fatalf("ANSI multiline redaction wrong: %q", got)
	}
}

func TestRedactionSourceHasNoRawInvisibleCharacters(t *testing.T) {
	var files []string
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".md", ".json", ".sum", ".mod", ".txt", ".yaml", ".yml":
			files = append(files, path)
		}
		return nil
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("walk extension files: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, r := range text {
			if r == '\n' || r == '\r' || r == '\t' {
				continue
			}
			if unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) || isVariationSelector(r) || unicode.Is(unicode.Cf, r) {
				t.Fatalf("%s contains raw invisible character U+%04X", file, r)
			}
		}
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-jira-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	raw := errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	err := sanitizeTransportError(context.Background(), raw, token)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
	}
	if !errors.Is(err, raw) {
		t.Fatalf("error chain lost the underlying transport error: %v", err)
	}
	for _, leaked := range []string{token, split, "secretpass", "user:secretpass", "proxyuser", "proxypass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	if strings.Contains(err.Error(), "\u200b") {
		t.Fatalf("transport error kept invisible character: %q", err.Error())
	}
	deadline := sanitizeTransportError(context.Background(), context.DeadlineExceeded, token)
	if !errors.Is(deadline, errUnavailable) || !errors.Is(deadline, context.DeadlineExceeded) {
		t.Fatalf("deadline chain lost: %v", deadline)
	}
	wrappedDeadline := fmt.Errorf("proxy failed for %s: %w", "http://user:secretpass@proxy.example", context.DeadlineExceeded)
	chained := sanitizeTransportError(context.Background(), wrappedDeadline, token)
	if !errors.Is(chained, errUnavailable) || !errors.Is(chained, context.DeadlineExceeded) || !errors.Is(chained, wrappedDeadline) {
		t.Fatalf("wrapped deadline chain lost: %v", chained)
	}
	if strings.Contains(chained.Error(), "secretpass") || strings.Contains(chained.Error(), "user:secretpass") {
		t.Fatalf("wrapped deadline error leaked credentials: %v", chained)
	}
	canceled := sanitizeTransportError(context.Background(), context.Canceled, token)
	if !errors.Is(canceled, errUnavailable) || !errors.Is(canceled, context.Canceled) {
		t.Fatalf("canceled chain lost: %v", canceled)
	}
	a := &app{client: newClient("https://jira.example.com", token), receipts: newWriteStore("")}
	a.recordFor(a.client, fmt.Errorf("Post \"https://user:pass@jira.example.com/api\": X-API-Key: %s", split))
	statusError, _ := a.status()["error"].(string)
	for _, leaked := range []string{token, split, "user:pass"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
}

func TestRedactSecretsShortAndKeywordSecrets(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		secret string
		input  string
		want   string
	}{
		{"A", "Authorization: Bearer my-secret-99", "Authorization: [REMOVED]"},
		{"Bearer", "Authorization: Bearer my-secret-99", "Authorization: [REDACTED]"},
		{"Basic", "Basic dXNlcjpwYXNz", "[REDACTED] [REDACTED]"},
		{"http", "http://user:pass@example.com/path", "[REDACTED]://[REDACTED]@example.com/path"},
	}
	for _, tc := range cases {
		t.Run(tc.secret, func(t *testing.T) {
			out := redactSecrets(tc.input, tc.secret)
			if out != tc.want {
				t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.input, tc.secret, out, tc.want)
			}
			marker := chooseRedactionMarker(collectKnownSecrets(tc.secret))
			if strings.Contains(strings.ToLower(marker), strings.ToLower(tc.secret)) {
				t.Fatalf("marker %q contains secret %q", marker, tc.secret)
			}
		})
	}
	if out := redactSecrets("Basic setup instructions", "synthetic-jira-token-abc123"); out != "Basic setup instructions" {
		t.Fatalf("keyword prose changed: %q", out)
	}
	if out := redactSecrets("Bearer Bearer", "Bearer"); strings.Contains(out, "Bearer") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("keyword token not fully redacted: %q", out)
	}
}

func TestRedactSecretsPunctuatedSecretsAfterBearer(t *testing.T) {
	clearProxyEnv(t)
	secrets := []string{
		"abc,def",
		"abc;def",
		`abc"def`,
		"abc)def",
		"abc123,def)",
		`a,b;c"d)`,
		"secret123;tail",
	}
	for _, secret := range secrets {
		for _, scheme := range []string{"Bearer", "Basic"} {
			text := scheme + " " + secret + " next"
			out := redactSecrets(text, secret)
			if strings.Contains(out, secret) {
				t.Fatalf("%s %q leaked in %q", scheme, secret, out)
			}
			for _, fragment := range []string{"def", "tail", ")", ";"} {
				if strings.Contains(out, fragment) {
					t.Fatalf("%s secret %q left suffix %q in %q", scheme, secret, fragment, out)
				}
			}
			if !strings.Contains(out, "[REDACTED]") || !strings.HasSuffix(out, " next") {
				t.Fatalf("%s secret %q output wrong: %q", scheme, secret, out)
			}
			trimmed := strings.TrimSuffix(out, " next")
			if strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, scheme), " ")) != "[REDACTED]" {
				t.Fatalf("%s secret %q left a suffix: %q", scheme, secret, out)
			}
		}
	}
}

func TestRedactSecretsPreservesOrdinaryProseAndFilenames(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-jira-token-abc123"
	samples := []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Bearer token overview",
		"Basic instructions manual",
		"Basic Report.Final.Draft",
		"Basic version.2026.01.release",
		"Bearer example.domain.name",
		"Read the Authorization section carefully",
		"https://medium.com/@alice/post",
		"See https://example.com/user@example.com/path",
		"https://@host/path",
		"Link https://example.com\n@bob please check",
		"See https://example.com\nuser@example.com",
		"See https://example.com:8080\nuser@example.com",
		"See https://example.com:443\n@bob please check",
		"monkey=banana and keyboard=mechanical",
	}
	for _, sample := range samples {
		if out := redactSecretsMultiline(sample, token); out != sample {
			t.Fatalf("ordinary text changed: %q -> %q", sample, out)
		}
	}
}

func TestRedactSecretsURLUserinfoRules(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		"https://medium.com/@alice/post":                       "https://medium.com/@alice/post",
		"https://@host/path":                                   "https://@host/path",
		"https://example.com/a@b/c":                            "https://example.com/a@b/c",
		"https://example.com?email=a@b.example":                "https://example.com?email=a@b.example",
		"https://example.com#a@b":                              "https://example.com#a@b",
		"https://user:pass@example.com/x":                      "https://[REDACTED]@example.com/x",
		"https://user@example.com/x":                           "https://[REDACTED]@example.com/x",
		"https://:pass@example.com/x":                          "https://[REDACTED]@example.com/x",
		"https://alice:p@ssword@proxy.example:8080/api failed": "https://[REDACTED]@proxy.example:8080/api failed",
		"socks5h://u:s3cr3t@proxy.example:1080":                "socks5h://[REDACTED]@proxy.example:1080",
	}
	for input, want := range cases {
		if out := redactSecrets(input, "unrelated-token"); out != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, out, want)
		}
	}
	multilineCases := map[string]string{
		"https://user@host\nfoo@bar.com":           "https://[REDACTED]@host\nfoo@bar.com",
		"https://user:pass@host:8080\nfoo@bar.com": "https://[REDACTED]@host:8080\nfoo@bar.com",
		"https://user:secret\npass@host/x":         "https://[REDACTED]@host/x",
	}
	for input, want := range multilineCases {
		if out := redactSecretsMultiline(input, "unrelated-token"); out != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, out, want)
		}
	}
}

func TestRedactSecretsAuthHeaderVariants(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		"Authorization: Basic secret-123":                 "Authorization: [REDACTED]",
		"Authorization: Bearer secret-123":                "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic cHJveHk6cGFzcw==":     "Proxy-Authorization: [REDACTED]",
		"X-API-Key: secret-123":                           "X-API-Key: [REDACTED]",
		"X-Auth-Token: secret-123":                        "X-Auth-Token: [REDACTED]",
		"X-Not-Authorization: keep-me":                    "X-Not-Authorization: keep-me",
		"X-Auth-Token:\n  secret-123":                     "X-Auth-Token:\n  [REDACTED]",
		"Authorization: Bearer\n  secret-123":             "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic realm=\"x\", abc":     "Proxy-Authorization: [REDACTED]",
		`{"Authorization":"Bearer abc123","note":"keep"}`: `{"Authorization":[REDACTED],"note":"keep"}`,
		`{"X-API-Key":"secret-123","note":"keep"}`:        `{"X-API-Key":[REDACTED],"note":"keep"}`,
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecretsQueryKeysAndAPIKeyVariants(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-jira-token-abc123"
	encoded := url.QueryEscape(token)
	inputs := []string{
		"?key=" + token,
		"&api_key=" + token,
		"?token=" + token,
		"?access_token=" + token,
		"?password=" + token,
		"?secret=" + token,
		"?api_key=" + encoded,
		"api_key: " + token,
	}
	for _, input := range inputs {
		out := redactSecrets(input, token)
		if strings.Contains(out, token) || strings.Contains(out, encoded) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("query secret leaked for %q: %q", input, out)
		}
	}
	// Query keys not in the sensitive set stay readable.
	if got := redactSecrets("https://jira.example.com/issues?project_id=7&status=open", token); got != "https://jira.example.com/issues?project_id=7&status=open" {
		t.Fatalf("ordinary query changed: %q", got)
	}
	// Raw, inline, multiline and percent-encoded forms of the configured api_key.
	set := map[string]struct{}{}
	addSecretVariants(set, "sec\u200bret token")
	for _, want := range []string{"secret+token", "secret%20token", "sec%E2%80%8Bret+token"} {
		if _, ok := set[want]; !ok {
			t.Fatalf("addSecretVariants missed %q: %v", want, set)
		}
	}
	if got := redactSecrets("x secret+token y", "sec\u200bret token"); got != "x [REDACTED] y" {
		t.Fatalf("cleaned percent-encoded variant leaked: %q", got)
	}
	multi := map[string]struct{}{}
	addSecretVariants(multi, "alpha\u2028beta")
	if _, ok := multi["alpha%0Abeta"]; !ok {
		t.Fatalf("addSecretVariants missed multiline percent-encoded variant: %v", multi)
	}
	if got := redactSecrets("x alpha%0Abeta y", "alpha\u2028beta"); got != "x [REDACTED] y" {
		t.Fatalf("multiline percent-encoded variant leaked: %q", got)
	}
}

func TestRedactSecretsQueryKeyBoundaries(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		"https://jira.example.com/issues?key=abc&token=xyz":     "https://jira.example.com/issues?key=[REDACTED]&token=[REDACTED]",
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

func TestRedactSecretsShortOverlappingBoundaryMatch(t *testing.T) {
	clearProxyEnv(t)
	if got := redactSecrets("aa-a-a", "a-a"); got != "aa-[REDACTED]" {
		t.Fatalf("short overlapping secret match = %q, want %q", got, "aa-[REDACTED]")
	}
}

func TestRedactSecretsPercentEncodedHexCaseInsensitive(t *testing.T) {
	clearProxyEnv(t)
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
	clearProxyEnv(t)
	for _, secrets := range [][]string{
		{"REDACTED"},
		{"A"},
		{"REMOVED"},
		{"*"},
		{"…"},
		{"["},
		{"red"},
		{"ACTED"},
	} {
		marker := chooseRedactionMarker(secrets)
		for _, s := range secrets {
			if strings.Contains(strings.ToLower(marker), strings.ToLower(s)) {
				t.Fatalf("chooseRedactionMarker(%v) = %q contains secret %q", secrets, marker, s)
			}
		}
	}
	token := "synthetic-jira-token-abc123"
	input := "Title " + token + " https://user:pass@example.com/x Authorization: Bearer abc123"
	once := redactSecrets(input, token)
	twice := redactSecrets(once, token)
	if once != twice {
		t.Fatalf("redaction is not idempotent:\n%q\n%q", once, twice)
	}
	redactedToken := "REDACTED"
	out := redactSecrets("value "+redactedToken+" end", redactedToken)
	if strings.Contains(out, redactedToken) || !strings.Contains(out, "[REMOVED]") {
		t.Fatalf("marker for REDACTED secret wrong: %q", out)
	}
}

func TestRedactSecretsMergesOverlappingSpansOnce(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		text, token, want string
	}{
		{"Bearer abc123456789", "abc123456789", "Bearer [REDACTED]"},
		{"https://user:pass@jira.example.com/x", "user:pass", "https://[REDACTED]@jira.example.com/x"},
		{"https://user:pass@jira.example.com/x", "pass@jira.example.com", "https://[REDACTED]/x"},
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

func TestRedactSecretsBareSchemeTokenShapes(t *testing.T) {
	clearProxyEnv(t)
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature"
	out := redactSecrets("Bearer "+jwt+" next", "unrelated-token")
	if out != "Bearer [REDACTED] next" {
		t.Fatalf("JWT after bare Bearer = %q", out)
	}
	for _, digitFreeJWT := range []string{
		"eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.AbCdEfGhIjKlMnOp",
		"AbCdEfGhIjKlMnOp.QrStUvWxYzAbCdEf.MnOpQrStUvWxYzAb",
	} {
		got := redactSecrets("Bearer "+digitFreeJWT+" next", "unrelated-token")
		if got != "Bearer [REDACTED] next" {
			t.Fatalf("digit-free 3-segment JWT %q not redacted: %q", digitFreeJWT, got)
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
		"Basic long_snake_case_configuration_name_here",
		"Bearer another_long_snake_case_token_name",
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

func TestProxyCredentialVariantsRespectLengthThreshold(t *testing.T) {
	clearProxyEnv(t)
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

	clearProxyEnv(t)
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
	if got := redactSecrets("please pass this along", "unrelated-token"); got != "please pass this along" {
		t.Fatalf("long proxy variant mis-redacted prose: %q", got)
	}

	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	for _, s := range collectKnownSecrets("unrelated-token") {
		if s == "pw" || s == "u:pw" {
			t.Fatalf("short proxy credential registered as secret: %q", s)
		}
	}
	if got := redactSecrets("the pw variable stays plain", "unrelated-token"); got != "the pw variable stays plain" {
		t.Fatalf("short proxy credential corrupted prose: %q", got)
	}
}

func allViewText(v *wire.View) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(v.Title)
	for _, section := range v.Sections {
		b.WriteString("\n" + section.Title + "\n" + section.Footer)
		for _, item := range section.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail)
			if item.Action != nil && item.Action.Confirm != "" {
				b.WriteString("\n" + item.Action.Confirm)
			}
			for _, choice := range item.Choices {
				b.WriteString("\n" + choice.Title + "\n" + choice.Value)
			}
		}
	}
	return b.String()
}

func TestCreateIssueFormDraftPreservedAndReviewRedacted(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeJira(t)
	a := f.app()
	rawSummary := "Draft " + testToken
	rawDesc := "Notes with " + testToken
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "draft-1", Focus: "recent"}),
		Values: map[string]string{"project_id": "project-eng", "issuetype_id": "task", "summary": rawSummary, "description": rawDesc},
	}})
	if err != nil || review.View == nil || wire.CheckView(review.View) != nil {
		t.Fatalf("review-create: %v %+v", err, review)
	}
	reviewText := allViewText(review.View)
	if strings.Contains(reviewText, testToken) || !strings.Contains(reviewText, "[REDACTED]") {
		t.Fatalf("review display did not redact: %s", reviewText)
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: review.View.State}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Create.Summary != rawSummary || st.Create.Description != rawDesc || st.DraftID != "draft-1" || st.Focus != "recent" {
		t.Fatalf("review state draft was altered: %+v", st)
	}
	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-create", State: review.View.State}})
	if err != nil || !confirm.Pop || len(f.creates) != 1 {
		t.Fatalf("confirm-create: %v %+v creates=%v", err, confirm, f.creates)
	}
	fields, _ := f.creates[0]["fields"].(map[string]any)
	if adfText(fields["description"]) != rawDesc || fields["summary"] != rawSummary {
		t.Fatalf("confirm sent altered draft: %v", f.creates[0])
	}
}

func TestCreateViewRedactsProjectNamesAndKeepsDraftFocus(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/project":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "project-eng", "key": "ENG", "name": "Project " + token}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "create", DraftID: "d1", Focus: "stale"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	text := allViewText(v)
	if strings.Contains(text, token) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("project choice leaked token: %s", text)
	}
	if !strings.Contains(v.State, `"f":"stale"`) {
		t.Fatalf("create state lost focus filter: %s", v.State)
	}
}

func TestToolOutputsRedactSplitSecretsAndCredentialLinks(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	issueJSON := map[string]any{
		"id":  "10001",
		"key": "ENG-123",
		"fields": map[string]any{
			"summary":     "Issue " + splitZero,
			"description": map[string]any{"type": "doc", "content": []map[string]any{{"type": "paragraph", "content": []map[string]any{{"type": "text", "text": "Description " + splitBidi + " https://user:secretpass@jira.example.com/x"}}}}},
			"status":      map[string]any{"id": "1", "name": "Status " + splitZero},
			"project":     map[string]any{"id": "project-eng", "key": "ENG", "name": "Project " + splitZero},
			"priority":    map[string]any{"id": "2", "name": "Priority " + splitBidi},
			"issuetype":   map[string]any{"id": "task", "name": "Type " + splitBidi},
			"assignee":    map[string]any{"accountId": "u1", "displayName": "User " + splitZero},
			"updated":     "2026-12-29T10:00:00.000+0000",
			"comment": map[string]any{"comments": []map[string]any{{
				"id":      "comment-1",
				"author":  map[string]any{"accountId": "u2", "displayName": "Reviewer " + splitZero},
				"created": "2026-12-29T11:00:00Z",
				"body":    map[string]any{"type": "doc", "content": []map[string]any{{"type": "paragraph", "content": []map[string]any{{"type": "text", "text": "Note " + splitZero}}}}},
			}}, "total": 1},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/search/jql":
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []any{issueJSON}, "isLast": true})
		case r.URL.Path == "/issue/ENG-123" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(issueJSON)
		case r.URL.Path == "/project":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "project-eng", "key": "ENG", "name": "Project " + splitZero}})
		case r.URL.Path == "/issuetype":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "task", "name": "Type " + splitBidi, "subtask": false}})
		case r.URL.Path == "/issue" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"10002","key":"ENG-`+token+`"}`)
		case strings.HasPrefix(r.URL.Path, "/issue/") && strings.HasSuffix(r.URL.Path, "/comment") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"c1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, token), receipts: newWriteStore(""), now: func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }}
	for _, tc := range []struct {
		tool string
		raw  string
	}{
		{"jira_assigned", `{}`},
		{"jira_issue", `{"key":"ENG-123"}`},
		{"jira_projects", `{"project_id":"project-eng"}`},
		{"jira_focus", `{}`},
	} {
		out, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%s missing redaction marker: %s", tc.tool, out)
		}
		for _, leaked := range []string{token, splitZero, splitBidi, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("%s leaked %q: %s", tc.tool, leaked, out)
			}
		}
	}
	rawCreate, _ := json.Marshal(map[string]any{"project_id": "project-eng", "issuetype_id": "task", "summary": "Created " + splitZero, "description": "Notes " + splitZero})
	created, err := a.doAction(t.Context(), "create-redact-1", "jira_create", rawCreate)
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := created["text"].(string); strings.Contains(text, token) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("create response not redacted: %q", text)
	}
	rawComment, _ := json.Marshal(map[string]any{"key": token, "body": "Notes " + splitZero})
	commented, err := a.doAction(t.Context(), "comment-redact-1", "jira_comment", rawComment)
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := commented["text"].(string); strings.Contains(text, token) || !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("comment response not redacted: %q", text)
	}
}

func TestDescribeActionRedactsSummary(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeJira(t)
	a := f.app()
	args, _ := json.Marshal(map[string]any{
		"project_id":   "project-eng",
		"issuetype_id": "task",
		"summary":      "Title " + testToken,
		"description":  "https://user:secretpass@jira.example.com/x Authorization: Bearer secret-123",
		"assignee_id":  "acct-99",
	})
	envelope, _ := json.Marshal(map[string]any{"name": "jira_create", "args": json.RawMessage(args)})
	raw, err := a.connector(t.Context(), "actions.describe", envelope)
	if err != nil {
		t.Fatal(err)
	}
	desc, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("describe result type = %T", raw)
	}
	summary, _ := desc["summary"].(string)
	if !strings.Contains(summary, "[REDACTED]") {
		t.Fatalf("summary missing redaction: %s", summary)
	}
	for _, leaked := range []string{testToken, "secretpass", "user:secretpass", "secret-123"} {
		if strings.Contains(summary, leaked) {
			t.Fatalf("summary leaked %q: %s", leaked, summary)
		}
	}
	if _, err := describeAction("jira_create", args); err != nil {
		t.Fatalf("describeAction wrapper failed: %v", err)
	}
}

func TestJiraBasicAndTokenVariantsRedacted(t *testing.T) {
	clearProxyEnv(t)
	token := "shortpass"
	basic := basicToken(token)
	if basic == "" || basic == token {
		t.Fatalf("basic token not built: %q", basic)
	}
	splitToken := token[:4] + "\u200b" + token[4:]
	splitBasic := basic[:4] + "\ufe0f" + basic[4:]
	cases := map[string]string{
		"raw token":       "x " + token + " y",
		"bearer token":    "Authorization: Bearer " + token,
		"inline split":    "x " + splitToken + " y",
		"multiline split": "line1 " + token[:4] + "\n" + token[4:] + "\nline2",
		"percent token":   "x " + url.QueryEscape(token) + " y",
		"basic raw":       "x " + basic + " y",
		"basic split":     "x " + splitBasic + " y",
		"basic percent":   "x " + url.QueryEscape(basic) + " y",
		"basic lower hex": "x " + strings.ReplaceAll(url.QueryEscape(basic), "%3D", "%3d") + " y",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecretsMultiline(input, token)
			for _, leaked := range []string{token, basic, splitToken, splitBasic, url.QueryEscape(token), url.QueryEscape(basic)} {
				if strings.Contains(strings.ToLower(out), strings.ToLower(leaked)) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Fatalf("missing marker: %q", out)
			}
		})
	}
}

func TestAuthHeaderUnclosedQuoteTruncation(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		`Authorization: "abc123, keep`:                             `Authorization: [REDACTED], keep`,
		`Authorization: "abc123}`:                                  `Authorization: [REDACTED]}`,
		`X-API-Key: 'abc123)`:                                      `X-API-Key: [REDACTED])`,
		`Authorization: "abc123] tail`:                             `Authorization: [REDACTED]] tail`,
		"Authorization: \"abc123\nnext line":                       "Authorization: [REDACTED]\nnext line",
		`Authorization: Digest username="u", realm="r", nonce="n"`: `Authorization: [REDACTED]`,
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactionConcurrentDeterministic(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-jira-token-abc123"
	inputs := []string{
		"Issue " + token[:5] + "\u200b" + token[5:] + " end",
		"Authorization: Bearer dXNlcjpwYXNz\nhttps://user:pass@jira.example.com/x",
		"X-API-Key: " + token,
		"Basic " + basicToken(token),
	}
	want := make([]string, len(inputs))
	for i, in := range inputs {
		want[i] = redactSecretsMultiline(in, token)
	}
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i, in := range inputs {
				if got := redactSecretsMultiline(in, token); got != want[i] {
					t.Errorf("worker %d input %d = %q, want %q", w, i, got, want[i])
				}
				if got := redactedInline(in, token); strings.Contains(got, token) {
					t.Errorf("worker %d inline leaked token: %q", w, got)
				}
			}
		}(w)
	}
	wg.Wait()
}
