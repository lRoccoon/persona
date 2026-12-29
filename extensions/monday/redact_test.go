package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
}

func TestRedactSecretsNormalizesBeforeRedacting(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	splitZero := token[:6] + "\u200b" + token[6:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitJoin := token[:4] + "\u200d" + token[4:]
	splitVariation := token[:5] + "\ufe0f" + token[5:]
	splitNewline := token[:6] + "\n" + token[6:]
	splitSpace := token[:6] + " " + token[6:]
	cases := map[string]string{
		"zero width":    "Title " + splitZero,
		"bidi override": "Title " + splitBidi,
		"control char":  "Title " + splitControl,
		"zwj":           "Title " + splitJoin,
		"variation":     "Title " + splitVariation,
		"url userinfo":  "Post \"https://user:" + token[:3] + "\u200b" + token[3:] + "@monday.example/api/v1/user\" failed",
		"auth header":   "Authorization: Bearer " + splitBidi,
		"proxy header":  "Proxy-Authorization: Basic " + "cHJveHk6cGFzcw=="[:5] + "\u200b" + "cHJveHk6cGFzcw=="[5:],
		"api key":       "X-API-Key: " + splitControl,
		"proxy env":     "proxyconnect http://proxyuser:proxy\u200bpass@proxy.example:8080 failed",
		"newline split": "Title " + splitNewline,
		"space split":   "Title " + splitSpace,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			out := redactSecrets(input, token)
			if !strings.Contains(out, chooseRedactionMarker(knownSecrets(token))) {
				t.Fatalf("missing redaction marker: %q", out)
			}
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitJoin, splitVariation, splitNewline, splitSpace, "proxypass", "proxyuser", "cHJveHk6cGFzcw=="} {
				if strings.Contains(out, leaked) {
					t.Fatalf("leaked %q in %q", leaked, out)
				}
			}
			for _, invisible := range []string{"\u200b", "\u202e", "\x00", "\u200d", "\ufe0f"} {
				if strings.Contains(out, invisible) {
					t.Fatalf("invisible character %q survived: %q", invisible, out)
				}
			}
		})
	}
}

func TestRedactSecretsMultilinePreservesLineBreaks(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-token-abc123"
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
	if strings.Contains(out, "\u200b") {
		t.Fatalf("invisible character survived: %q", out)
	}
	if normal := redactSecrets("hello world", token); normal != "hello world" {
		t.Fatalf("normal text changed: %q", normal)
	}
}

func TestCleanTextRemovesInvisibleAndANSI(t *testing.T) {
	clearProxyEnv(t)
	inline := cleanInlineText("a\u200bb\u202ec\x00d\ne\tf\u200dg\ufe0fh")
	if inline != "abcd e fgh" {
		t.Fatalf("cleanInlineText = %q", inline)
	}
	multiline := cleanMultilineText("a\r\nb\u200b\nc\u202ed\te\x00f\ufe0f")
	if multiline != "a\nb\ncd ef" {
		t.Fatalf("cleanMultilineText = %q", multiline)
	}
	invalid := cleanInlineText(string([]byte{'a', 0xff, 'b'}))
	if invalid != "ab" {
		t.Fatalf("invalid UTF-8 was not repaired: %q", invalid)
	}
	if got := redactSecrets("Safe\x1b[31mRed\u202eText", "tok"); got != "SafeRedText" {
		t.Fatalf("ANSI sequence not stripped cleanly: %q", got)
	}
	if got := redactSecretsMultiline("Line1 \x1b]8;;https://x\x07link\x1b]8;;\x07\nLine2", "tok"); got != "Line1 link\nLine2" {
		t.Fatalf("OSC ANSI sequence not stripped cleanly: %q", got)
	}
}

func TestChooseRedactionMarkerAvoidsSecrets(t *testing.T) {
	clearProxyEnv(t)
	for _, secrets := range [][]string{
		{"A"}, {"a"}, {"Bearer"}, {"Basic"}, {"http"}, {"RED"}, {"ACT"}, {"REDACTED"}, {"e"}, {"*"}, {"█"},
	} {
		marker := chooseRedactionMarker(secrets)
		if marker == "" {
			t.Fatalf("empty marker for %v", secrets)
		}
		for _, s := range secrets {
			if strings.Contains(marker, s) || strings.Contains(strings.ToLower(marker), strings.ToLower(s)) {
				t.Fatalf("marker %q contains secret %q (secrets %v)", marker, s, secrets)
			}
		}
	}
}

func TestRedactSecretsShortAndKeywordSecretsKeepSyntax(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		name      string
		secret    string
		input     string
		multiline bool
		want      []string
		reject    []string
	}{
		{
			name:      "secret A avoids marker and keeps header syntax",
			secret:    "A",
			input:     "Authorization: Bearer tok123456789\nplain A here",
			multiline: true,
			want:      []string{"Authorization: [hidden]\nplain ", " here"},
			reject:    []string{"tok123456789", "[REDACTED]"},
		},
		{
			name:   "secret Bearer keeps auth header whole value",
			secret: "Bearer",
			input:  "Authorization: Bearer synthetic-monday-api-key",
			want:   []string{"Authorization: [REDACTED]"},
			reject: []string{"Bearer", "synthetic-monday-api-key"},
		},
		{
			name:   "secret Basic keeps proxy header whole value",
			secret: "Basic",
			input:  "Proxy-Authorization: Basic cHJveHk6cGFzcw==",
			want:   []string{"Proxy-Authorization: [REDACTED]"},
			reject: []string{"Basic", "cHJveHk6cGFzcw=="},
		},
		{
			name:   "secret http still redacts URL userinfo",
			secret: "http",
			input:  "See https://user:pass@monday.example/x now",
			want:   []string{"s://[REDACTED]@monday.example/x"},
			reject: []string{"http", "user:pass", "user:pass@monday.example"},
		},
		{
			name:   "short punctuation secret after Bearer is fully removed",
			secret: "a,b",
			input:  "Bearer a,b tail",
			want:   []string{"Bearer [REDACTED] tail"},
			reject: []string{"a,b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactSecrets(tc.input, tc.secret)
			if tc.multiline {
				out = redactSecretsMultiline(tc.input, tc.secret)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q in %q", want, out)
				}
			}
			for _, bad := range tc.reject {
				if strings.Contains(out, bad) {
					t.Fatalf("leaked %q in %q", bad, out)
				}
			}
		})
	}
}

func TestRedactSecretsMergesOverlappingSpansOnce(t *testing.T) {
	clearProxyEnv(t)
	cases := []struct {
		text, token, want string
	}{
		{"Bearer abc123456789", "abc123456789", "Bearer [REDACTED]"},
		{"https://user:pass@monday.example/x", "user:pass", "https://[REDACTED]@monday.example/x"},
		{"https://user:pass@monday.example/x", "pass@monday.example", "https://[REDACTED]/x"},
		{"Authorization: Bearer tok123456789", "tok123456789", "Authorization: [REDACTED]"},
	}
	for _, tc := range cases {
		if got := redactSecrets(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecrets(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
		if got := redactSecretPatterns(tc.text, tc.token); got != tc.want {
			t.Fatalf("redactSecretPatterns(%q, %q) = %q, want %q", tc.text, tc.token, got, tc.want)
		}
	}
}

func TestRedactSecretsPreservesOrdinaryProseAndURLPaths(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	for _, text := range []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Guide.md",
		"Basic README.md",
		"Bearer token authentication",
		"Bearer is a scheme",
		"https://medium.com/@alice/post",
		"See https://medium.com/@alice/post for details",
		"https://@example.com/empty",
		"sort(key=len) and dict(key=\"id\")",
		"primary key=1 stays code",
	} {
		if got := redactSecrets(text, token); got != text {
			t.Fatalf("ordinary text changed: %q -> %q", text, got)
		}
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("ordinary multiline text changed: %q -> %q", text, got)
		}
	}
	for _, text := range []string{
		"Link https://example.com\n@bob please check",
		"See https://monday.example\nuser@example.com",
	} {
		if got := redactSecretsMultiline(text, token); got != text {
			t.Fatalf("ordinary multiline text changed: %q -> %q", text, got)
		}
	}
}

func TestRedactSecretsURLQueryCredentialsAndCodeBoundaries(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	cases := map[string]string{
		"https://monday.example/x?api_token=secret123":              "https://monday.example/x?api_token=[REDACTED]",
		"https://monday.example/x?a=1&api_token=secret123&b=2":      "https://monday.example/x?a=1&api_token=[REDACTED]&b=2",
		"https://monday.example/x?api_token=secret123}":             "https://monday.example/x?api_token=[REDACTED]}",
		`{"url":"https://monday.example/x?api_token=secret123"}`:    `{"url":"https://monday.example/x?api_token=[REDACTED]"}`,
		"https://monday.example/x?api_token=secret123#frag":         "https://monday.example/x?api_token=[REDACTED]#frag",
		"https://monday.example/x?api_token=\"secret123\" tail":     "https://monday.example/x?api_token=[REDACTED] tail",
		"code sort(key=len) and api_token=secret123 in prose stays": "code sort(key=len) and api_token=secret123 in prose stays",
		"map key=secret123 stays":                                   "map key=secret123 stays",
	}
	for input, want := range cases {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
	// A closing brace terminates the query value without being consumed.
	if got := redactSecrets("?api_token=}", token); got != "?api_token=}" {
		t.Fatalf("empty query value changed: %q", got)
	}
}

func TestRedactSecretsBareBearerBasicCredentialShapes(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	redacted := []string{
		"Bearer " + token,
		"Basic cHJveHk6cGFzcw==",
		"Basic dXNlcjpwYXNz",
		"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig",
		"Bearer 123456",
		`Basic "cHJveHk6cGFzcw=="`,
		"Bearer abc123456789 tail",
		"Bearer === tail",
		"Basic b-tok tail",
	}
	for _, text := range redacted {
		out := redactSecrets(text, token)
		if !strings.Contains(out, chooseRedactionMarker(knownSecrets(token))) {
			t.Fatalf("bare credential not redacted: %q -> %q", text, out)
		}
		for _, part := range []string{token, "cHJveHk6cGFzcw==", "dXNlcjpwYXNz", "eyJhbGciOiJIUzI1NiJ9", "123456", "abc123456789"} {
			if strings.Contains(out, part) {
				t.Fatalf("bare credential leaked %q: %q -> %q", part, text, out)
			}
		}
	}
	if out := redactSecrets("Bearer abc123456789 tail", token); out != "Bearer [REDACTED] tail" {
		t.Fatalf("bare token swallowed the line: %q", out)
	}
	for _, text := range []string{"Basic setup instructions", "Basic guide.md", "Basic notes/plan.md", "Bearer == tail", "Bearer --- tail", "Basic ... tail", "Basic a=1 tail"} {
		if out := redactSecrets(text, token); out != text {
			t.Fatalf("ordinary prose or filename changed: %q -> %q", text, out)
		}
	}
}

func TestRedactSecretsAuthHeadersSameLineAndAcrossLines(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	cases := map[string]string{
		"X-API-Key: secretvalue":                                    "X-API-Key: [REDACTED]",
		"X-Auth-Token: secretvalue":                                 "X-Auth-Token: [REDACTED]",
		"Authorization: Bearer secretvalue":                         "Authorization: [REDACTED]",
		"Authorization: Basic cHJveHk6cGFzcw==":                     "Authorization: [REDACTED]",
		"Authorization: Digest username=\"a\", realm=\"b\"":         "Authorization: [REDACTED]",
		"Proxy-Authorization: Basic cHJveHk6cGFzcw==":               "Proxy-Authorization: [REDACTED]",
		"Authorization: Bearer secretvalue\nnext line":              "Authorization: [REDACTED]\nnext line",
		"X-API-Key:\nsecretvalue":                                   "X-API-Key:\n[REDACTED]",
		"Authorization: Bearer\nsecretvalue":                        "Authorization: [REDACTED]",
		"Authorization: Digest username=\"a\",\n  nonce=\"secret\"": "Authorization: [REDACTED]",
		`{"Authorization":"Bearer secret","other":1}`:               `{"Authorization":[REDACTED],"other":1}`,
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactSecretsURLUserinfoRules(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	cases := map[string]string{
		"https://user:pass@monday.example/x":       "https://[REDACTED]@monday.example/x",
		"https://user@monday.example/x":            "https://[REDACTED]@monday.example/x",
		"https://:pass@monday.example/x":           "https://[REDACTED]@monday.example/x",
		"https://@monday.example/x":                "https://@monday.example/x",
		"https://medium.com/@alice/post":           "https://medium.com/@alice/post",
		"https://monday.example?email=a@b.example": "https://monday.example?email=a@b.example",
		"https://monday.example#a@b":               "https://monday.example#a@b",
		"https://monday.example/a/b@c":             "https://monday.example/a/b@c",
	}
	for input, want := range cases {
		if got := redactSecrets(input, token); got != want {
			t.Fatalf("redactSecrets(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRedactProxyCredentialsFiveByteThreshold(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-token-abc123"
	t.Setenv("HTTPS_PROXY", "http://user:pa\u200bss@proxy.example:8080")
	for _, secret := range knownSecrets(token) {
		if secret == "pass" {
			t.Fatalf("de-formatted 4-byte proxy fragment registered as secret: %q", secret)
		}
	}
	out := redactSecretsMultiline("please pass the test\nproxy http://user:pa\u200bss@proxy.example:8080 failed", token)
	if !strings.Contains(out, "please pass the test") {
		t.Fatalf("ordinary prose pass was redacted: %q", out)
	}
	if strings.Contains(out, "user:pa") || strings.Contains(out, "user:pass") || !strings.Contains(out, "[REDACTED]@proxy.example:8080") {
		t.Fatalf("proxy URL userinfo not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "http://u:pw@proxy.example:8080")
	for _, secret := range knownSecrets(token) {
		if secret == "pw" || secret == "u:pw" {
			t.Fatalf("short proxy credential registered as secret: %q", secret)
		}
	}
	if out := redactSecrets("the pw variable stays plain", token); out != "the pw variable stays plain" {
		t.Fatalf("short proxy credential corrupted prose: %q", out)
	}
}

func TestRedactPercentEncodedHexCaseInsensitive(t *testing.T) {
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
}

func TestRedactDoesNotCorruptRedactionMarker(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://u:EDACT@proxy.example:8080")
	out := redactSecrets("longsecret-token", "longsecret-token")
	if strings.Contains(out, "longsecret-token") || strings.Contains(out, "EDACT") || strings.Contains(out, "RED[") {
		t.Fatalf("secret corrupted or leaked through marker: %q", out)
	}
	if out != chooseRedactionMarker(knownSecrets("longsecret-token")) {
		t.Fatalf("unexpected marker: %q", out)
	}
}

func TestSanitizeTransportErrorRedactsAndKeepsChain(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	raw := errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	err := sanitizeTransportError(context.Background(), raw, token)
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
	}
	for _, leaked := range []string{token, split, "secretpass", "user:secretpass", "proxyuser", "proxypass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	deadline := sanitizeTransportError(context.Background(), context.DeadlineExceeded, token)
	if !errors.Is(deadline, errUnavailable) || !errors.Is(deadline, context.DeadlineExceeded) {
		t.Fatalf("deadline chain lost: %v", deadline)
	}
	canceled := sanitizeTransportError(context.Background(), context.Canceled, token)
	if !errors.Is(canceled, errUnavailable) || !errors.Is(canceled, context.Canceled) {
		t.Fatalf("canceled chain lost: %v", canceled)
	}
}

func TestSafeBoardLinkRejectsCredentialsAndRedactionTraces(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	for _, raw := range []string{
		"https://monday.com/boards/7",
		"https://example.monday.com/boards/7?view=main",
	} {
		if got := safeBoardLink(raw, token); got != raw {
			t.Fatalf("clean link %q was dropped: %q", raw, got)
		}
		if got := safeBoardLink(raw); got != raw {
			t.Fatalf("clean link without token %q was dropped: %q", raw, got)
		}
	}
	for _, raw := range []string{
		"http://monday.com/boards/7",
		"https://evil.example/boards/7",
		"https://monday.com.evil.example/boards/7",
		"https://user:pass@monday.com/boards/7",
		"https://monday.com/boards/7?api_token=secret123",
		"https://monday.com/boards/7?token=" + token,
		"https://monday.com/boards/7?q=" + token,
		"https://monday.com/boards/" + token,
		"https://monday.com/boards/[REDACTED]",
		"https://monday.com/boards/%5BREDACTED%5D",
		"https://monday.com/boards/7#Authorization: Bearer abc123456789",
		"https://monday.com/boards/7 with space",
		"https://monday.com/boards/7\u200b",
		"https://monday.com/boards/7?api_token=abc}",
	} {
		if got := safeBoardLink(raw, token); got != "" {
			t.Fatalf("unsafe or credential-bearing link %q was kept as %q", raw, got)
		}
	}
}

func TestSourceHasNoRawInvisibleUnicode(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, text string) {
		for _, r := range text {
			if r == 0x200B || r == 0x200C || r == 0x200D || r == 0xFEFF || isBiDiControl(r) || isInvisibleFormat(r) || isVariationSelector(r) {
				t.Fatalf("%s contains raw invisible rune U+%04X", name, r)
			}
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".md") && !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.Valid(data) {
			t.Fatalf("%s is not valid UTF-8", name)
		}
		check(name, string(data))
	}
}

func TestToolOutputsPreserveNewlines(t *testing.T) {
	clearProxyEnv(t)
	now := focusPageNow()
	items := []item{
		focusItem(1, "First "+testToken, now.Add(-time.Hour).Format(time.RFC3339), "", focusColumn("status", "To Do")),
		focusItem(2, "Second", now.Add(-2*time.Hour).Format(time.RFC3339), "", focusColumn("status", "Done")),
	}
	boardInfo := sampleBoard()
	boardInfo.Columns = append(boardInfo.Columns, column{ID: "notes", Title: "Notes", Type: "text", SettingsStr: `{"labels":{}}`})
	f := newFocusFake(t, map[string]itemsPage{"": {Items: items}}, boardInfo)
	a := f.app(now)

	boardsOut, err := a.callTool(t.Context(), "monday_boards", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(boardsOut, "\n") < 2 || !strings.Contains(boardsOut, "\n  URL: ") {
		t.Fatalf("monday_boards flattened newlines: %q", boardsOut)
	}

	itemsOut, err := a.callTool(t.Context(), "monday_items", json.RawMessage(`{"board_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(itemsOut, testToken) || !strings.Contains(itemsOut, "[REDACTED]") {
		t.Fatalf("monday_items did not redact token: %q", itemsOut)
	}
	if strings.Count(itemsOut, "\n") < 4 || !strings.HasPrefix(itemsOut, "- Item #1:") || !strings.Contains(itemsOut, "\n- Item #2:") {
		t.Fatalf("monday_items flattened newlines: %q", itemsOut)
	}

	boardOut, err := a.callTool(t.Context(), "monday_board", json.RawMessage(`{"board_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(boardOut, "\n") < 3 || !strings.Contains(boardOut, "\n- Column status:") {
		t.Fatalf("monday_board flattened newlines: %q", boardOut)
	}
}

func TestAuthHeaderUnclosedQuoteFoldedContinuation(t *testing.T) {
	clearProxyEnv(t)
	token := "synthetic-monday-api-key"
	cases := map[string]string{
		"X-API-Key: \"first\n  unknown-secret\"":            "X-API-Key: [REDACTED]",
		"X-API-Key: \"first\n  unknown-secret\"\nnext line": "X-API-Key: [REDACTED]\nnext line",
		`{"Authorization":"Bearer secret}` + "\n  other=1":  `{"Authorization":[REDACTED]}` + "\n  other=1",
		"Authorization: \"Bearer secret\nother=1":           "Authorization: [REDACTED]\nother=1",
	}
	for input, want := range cases {
		if got := redactSecretsMultiline(input, token); got != want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", input, got, want)
		}
	}
	folded := redactSecretsMultiline("X-API-Key: \"first\n  unknown-secret\"", token)
	for _, leaked := range []string{"first", "unknown-secret"} {
		if strings.Contains(folded, leaked) {
			t.Fatalf("folded continuation leaked %q: %q", leaked, folded)
		}
	}
	body := redactSecretsMultiline("Authorization: \"Bearer secret\nother=1", token)
	if !strings.Contains(body, "\nother=1") {
		t.Fatalf("non-indented body line was swallowed: %q", body)
	}
	sameLine := redactSecretsMultiline(`{"Authorization":"Bearer secret}`+"\n  other=1", token)
	if !strings.Contains(sameLine, "}\n  other=1") {
		t.Fatalf("same-line brace terminator swallowed following text: %q", sameLine)
	}
}

type redactRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn redactRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestClientTransportErrorRedactsCredentials(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := "synthetic-token-abc123"
	split := token[:5] + "\u200b" + token[5:]
	c := newClient("https://api.monday.com/v2", token)
	c.http = &http.Client{Transport: redactRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("proxyconnect http://user:secretpass@proxy.example failed: Authorization: Bearer " + split)
	})}
	_, err := c.boards(t.Context())
	if err == nil || !errors.Is(err, errUnavailable) {
		t.Fatalf("transport error chain lost errUnavailable: %v", err)
	}
	for _, leaked := range []string{token, split, "secretpass", "user:secretpass", "proxyuser", "proxypass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %v", leaked, err)
		}
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("transport error missing redaction marker: %v", err)
	}
}
