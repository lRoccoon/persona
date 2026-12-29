package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMain(m *testing.M) {
	for _, key := range proxyEnvVars {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range proxyEnvVars {
		t.Setenv(key, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-shortcut-token-abc123"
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
		"url userinfo":     "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@shortcut.example/api\" failed",
		"auth header":      "Authorization: Bearer " + splitBidi,
		"shortcut token":   "Shortcut-Token: " + splitZero,
		"proxy header":     "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":          "X-API-Key: " + splitControl,
		"auth token":       "X-Auth-Token: " + splitVariation,
		"proxy env":        "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"newline split":    "Title " + splitNewline,
		"space split":      "Title " + splitSpace,
		"percent encoded":  "q=" + url.QueryEscape(token),
		"url split secret": "https://u:" + splitVariation + "@shortcut.example/x",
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
	token := "synthetic-shortcut-token-abc123"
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
	token := "synthetic-shortcut-token-abc123"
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
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob go files: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, forbidden := range []string{"\u2028", "\u2029", "\u200b", "\u200c", "\u200d", "\u202e"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s contains raw invisible character U+%04X", file, []rune(forbidden)[0])
			}
		}
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-shortcut-token-abc123"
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
	a := newApp()
	cl := newClient("https://api.app.shortcut.com/api/v3", token)
	a.install(cl, nil, nil)
	a.recordFor(cl, fmt.Errorf("Post \"https://user:pass@shortcut.example/api\": Shortcut-Token: %s", split))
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
	if out := redactSecrets("Basic setup instructions", "synthetic-shortcut-token-abc123"); out != "Basic setup instructions" {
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
			for _, fragment := range []string{"def", "tail", `"`, ")", ";"} {
				if fragment != "" && fragment != `"` && strings.Contains(out, fragment) {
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
	token := "synthetic-shortcut-token-abc123"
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
		"https://user\n:pass@host/x":               "https://[REDACTED]@host/x",
		"https://user:pass\n@host/x":               "https://[REDACTED]@host/x",
	}
	for input, want := range multilineCases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	for _, text := range []string{
		"https://host:8080\nfoo@bar.com",
		"https://example.com\nfoo@bar.com",
		"Please use Bearer\nAbCdEfGh12345678",
	} {
		if got := redactSecretsMultiline(text, "unrelated-token"); got != text {
			t.Fatalf("cross-line false positive: %q -> %q", text, got)
		}
	}
}

func TestRedactSecretsAuthHeaderVariants(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		input  string
		leaks  []string
		prefix string
	}{
		{"Authorization: Bearer abc123", []string{"abc123"}, "Authorization: [REDACTED]"},
		{"Shortcut-Token: abc123", []string{"abc123"}, "Shortcut-Token: [REDACTED]"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", []string{"dXNlcjpwYXNz"}, "Proxy-Authorization: [REDACTED]"},
		{"X-API-Key: key-123", []string{"key-123"}, "X-API-Key: [REDACTED]"},
		{"X-Auth-Token: tok-456", []string{"tok-456"}, "X-Auth-Token: [REDACTED]"},
		{`Authorization: Digest username="u", realm="r", response="abc"`, []string{"username", "realm", "response", "abc"}, "Authorization: [REDACTED]"},
		{"Authorization: Negotiate YIIHbgYGKwYBBQUCoIIH", []string{"YIIHbgYGKwYBBQUCoIIH"}, "Authorization: [REDACTED]"},
		{"Authorization:\n  Bearer secret-789", []string{"secret-789"}, "Authorization:\n  [REDACTED]"},
		{"X-API-Key:\n  key-123", []string{"key-123"}, "X-API-Key:\n  [REDACTED]"},
		{"Shortcut-Token:\n  abc123", []string{"abc123"}, "Shortcut-Token:\n  [REDACTED]"},
		{"Authorization: Bearer abc123, X-API-Key: key-456", []string{"abc123", "key-456"}, "Authorization: [REDACTED]"},
		{"Authorization: Digest username=\"u\",\n  realm=\"r\", response=\"abc\"", []string{"username", "realm", "response", "abc"}, "Authorization: [REDACTED]"},
		{"X-API-Key:\n  abcdef", []string{"abcdef"}, "X-API-Key:\n  [REDACTED]"},
		{"Authorization:\n  abcdef", []string{"abcdef"}, "Authorization:\n  [REDACTED]"},
		{"X-Auth-Token:\n  ABCDEFGHIJKLMNOP", []string{"ABCDEFGHIJKLMNOP"}, "X-Auth-Token:\n  [REDACTED]"},
		{"Authorization: Bearer\n  secret", []string{"secret"}, "Authorization: [REDACTED]"},
		{"Authorization: Basic\n  dXNlcjpwYXNz", []string{"dXNlcjpwYXNz"}, "Authorization: [REDACTED]"},
		{"Proxy-Authorization: Bearer\n  my-secret-pat", []string{"my-secret-pat"}, "Proxy-Authorization: [REDACTED]"},
		{`X-Not-Authorization: Digest username="u", realm="r"`, nil, `X-Not-Authorization: Digest username="u", realm="r"`},
		{"X-Not-Authorization: dXNlcjpwYXNz", nil, "X-Not-Authorization: dXNlcjpwYXNz"},
		{"X-Not-Authorization: Bearer\n  secret", nil, "X-Not-Authorization: Bearer\n  secret"},
		{"Not-Authorization: dXNlcjpwYXNz", nil, "Not-Authorization: dXNlcjpwYXNz"},
		{"foo_Authorization: dXNlcjpwYXNz", nil, "foo_Authorization: dXNlcjpwYXNz"},
	}
	for _, tc := range cases {
		out := redactSecretsMultiline(tc.input, "unrelated-token")
		if out != tc.prefix {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", tc.input, out, tc.prefix)
		}
		for _, leak := range tc.leaks {
			if strings.Contains(out, leak) {
				t.Fatalf("header input %q leaked %q in %q", tc.input, leak, out)
			}
		}
	}
	if out := redactSecretsMultiline("Authorization: Bearer abc\nnote: keep", "unrelated-token"); out != "Authorization: [REDACTED]\nnote: keep" {
		t.Fatalf("bearer value swallowed unindented next line: %q", out)
	}
}

func TestRedactSecretsQuotedHeaderValuesPreserveJSONTail(t *testing.T) {
	clearProxyEnv(t)
	cases := map[string]string{
		`{"Authorization":"Bearer abc123","note":"keep"}`:      `{"Authorization":[REDACTED],"note":"keep"}`,
		`{"Authorization":"Bearer abc123"}`:                    `{"Authorization":[REDACTED]}`,
		`"X-API-Key": "secretvalue", "next": 1`:                `"X-API-Key": [REDACTED], "next": 1`,
		`Authorization: "Bearer abc" trailing`:                 `Authorization: [REDACTED]`,
		`Authorization: "Bearer abc" , "note":"keep"`:          `Authorization: [REDACTED] , "note":"keep"`,
		`Authorization: "Bearer abc, tail`:                     `Authorization: [REDACTED], tail`,
		`Authorization: "Bearer \"abc\"", next`:                `Authorization: [REDACTED], next`,
		`Authorization: "Bearer abc\ttrailing`:                 `Authorization: [REDACTED]`,
		"Authorization:\n  \"Bearer abc\", \"note\": \"keep\"": "Authorization:\n  [REDACTED], \"note\": \"keep\"",
		`Authorization: "Bearer abc"]`:                         `Authorization: [REDACTED]]`,
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, "unrelated-token"); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	if got := redactSecretsMultiline(`{"Authorization":"Bearer abc123","note":"keep"}`, "unrelated-token"); strings.Contains(got, "abc123") || !strings.Contains(got, `"note":"keep"`) {
		t.Fatalf("JSON tail lost or secret leaked: %q", got)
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
	token := "synthetic-shortcut-token-abc123"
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
		{"https://user:pass@shortcut.example/x", "user:pass", "https://[REDACTED]@shortcut.example/x"},
		{"https://user:pass@shortcut.example/x", "pass@shortcut.example", "https://[REDACTED]/x"},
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

func TestSecretVariantsCoverCleanedAndPercentEncodedForms(t *testing.T) {
	clearProxyEnv(t)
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

func TestCreateStoryFormDraftPreservedAndReviewRedacted(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeShortcut(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	rawName := "Draft " + testToken
	rawDesc := "Notes with " + testToken
	create, err := a.page(t.Context(), r, pageState{Mode: "create", DraftID: "draft-1", Name: rawName, Description: rawDesc, Deadline: "2026-11-30"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(create); err != nil {
		t.Fatal(err)
	}
	var nameField, descField *wire.Component
	for i := range create.Sections[0].Items {
		item := &create.Sections[0].Items[i]
		if item.Type == wire.ComponentField && item.Name == "name" {
			nameField = item
		}
		if item.Type == wire.ComponentField && item.Name == "description" {
			descField = item
		}
	}
	if nameField == nil || nameField.Value != rawName || descField == nil || descField.Value != rawDesc {
		t.Fatalf("create form draft was altered: name=%+v description=%+v", nameField, descField)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "draft-1"}),
		Values: map[string]string{"name": rawName, "description": rawDesc, "state_id": "10", "story_type": "feature", "deadline": "2026-11-30"},
	}})
	if err != nil || review.View == nil || wire.CheckView(review.View) != nil {
		t.Fatalf("review-create: %v %+v", err, review)
	}
	reviewText := allViewText(review.View)
	if strings.Contains(reviewText, testToken) || !strings.Contains(reviewText, "[REDACTED]") {
		t.Fatalf("review display did not redact: %s", reviewText)
	}
	var state pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: review.View.State}}).DecodeState(&state); err != nil {
		t.Fatal(err)
	}
	if state.Name != rawName || state.Description != rawDesc {
		t.Fatalf("review state draft was altered: %+v", state)
	}
	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "confirm-create", State: review.View.State}})
	if err != nil || !confirm.Pop || len(f.creates) != 1 {
		t.Fatalf("confirm-create: %v %+v creates=%v", err, confirm, f.creates)
	}
	if f.creates[0]["name"] != rawName || f.creates[0]["description"] != rawDesc {
		t.Fatalf("confirm sent altered draft: %v", f.creates[0])
	}
}

func TestToolOutputsRedactSplitSecretsAndCredentialLinks(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := story{
		ID:          42,
		Name:        "Story " + splitZero,
		Description: "Description " + splitBidi + " https://user:secretpass@shortcut.example/x",
		AppURL:      "https://app.shortcut.com/example/story/" + token,
		StoryType:   "feature",
		Deadline:    "2026-12-28",
		WorkflowID:  1, WorkflowStateID: 10,
		Comments: []comment{{ID: 1, Text: "Comment " + splitZero, AuthorID: "member-" + splitZero}, {ID: 2, Text: "Deleted " + splitZero, Deleted: true}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/member":
			_ = json.NewEncoder(w).Encode(member{ID: "member-1", MentionName: "reader"})
		case "/search/stories":
			_ = json.NewEncoder(w).Encode(storyPage{Data: []story{item}})
		case "/stories/42":
			_ = json.NewEncoder(w).Encode(item)
		case "/stories":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		case "/workflows":
			_ = json.NewEncoder(w).Encode([]workflow{{ID: 1, Name: "Workflow " + splitZero, States: []state{{ID: 10, Name: "State " + splitBidi, Type: "unstarted"}}}})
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
		{"shortcut_stories", `{}`},
		{"shortcut_story", `{"story_id":42}`},
		{"shortcut_workflows", `{}`},
		{"shortcut_due", `{}`},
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
		if tc.tool == "shortcut_story" && strings.Contains(out, "app.shortcut.com") {
			t.Fatalf("shortcut_story rendered credential link: %s", out)
		}
	}
	raw, _ := json.Marshal(map[string]any{"name": "Created " + splitZero, "workflow_state_id": 10, "description": "Notes " + splitZero})
	out, err := a.doAction(t.Context(), "create-redact-1", "shortcut_create_story", raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out["text"].(string), token) || strings.Contains(out["text"].(string), splitZero) || strings.Contains(out["text"].(string), splitBidi) || !strings.Contains(out["text"].(string), "[REDACTED]") {
		t.Fatalf("create response not redacted: %q", out["text"])
	}
}

func TestDescribeActionRedactsSummary(t *testing.T) {
	clearProxyEnv(t)
	f := newFakeShortcut(t)
	a := f.app()
	args, _ := json.Marshal(map[string]any{
		"name":              "Title " + testToken,
		"workflow_state_id": 10,
		"description":       "https://user:secretpass@shortcut.example/x Authorization: Bearer secret-123",
	})
	envelope, _ := json.Marshal(map[string]any{"name": "shortcut_create_story", "args": json.RawMessage(args)})
	raw, err := a.connector(t.Context(), "actions.describe", envelope)
	if err != nil {
		t.Fatal(err)
	}
	desc := raw.(map[string]any)
	summary, _ := desc["summary"].(string)
	if !strings.Contains(summary, "[REDACTED]") {
		t.Fatalf("summary missing redaction: %s", summary)
	}
	for _, leaked := range []string{testToken, "secretpass", "user:secretpass", "secret-123"} {
		if strings.Contains(summary, leaked) {
			t.Fatalf("summary leaked %q: %s", leaked, summary)
		}
	}
	updateArgs, _ := json.Marshal(map[string]any{"story_id": 42, "workflow_state_id": 11})
	updateEnvelope, _ := json.Marshal(map[string]any{"name": "shortcut_update_story_state", "args": json.RawMessage(updateArgs)})
	raw, err = a.connector(t.Context(), "actions.describe", updateEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.(map[string]any)["summary"].(string); !ok {
		t.Fatalf("update summary missing: %+v", raw)
	}
	if _, err := describeAction("shortcut_create_story", args); err != nil {
		t.Fatalf("describeAction wrapper failed: %v", err)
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

func TestRedactionConcurrentDeterministic(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-shortcut-token-abc123"
	inputs := []string{
		"Story " + token[:5] + "\u200b" + token[5:] + " end",
		"Authorization: Bearer dXNlcjpwYXNz\nhttps://user:pass@shortcut.example/x",
		"Shortcut-Token: " + token,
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
