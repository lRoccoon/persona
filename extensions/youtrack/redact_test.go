package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactionNormalizesControlBiDiInvisibleAndANSI(t *testing.T) {
	token := "perm-token-123"
	split := "perm-token-\u200b12\u034f3"
	if got := redactSecrets("value "+split, token); strings.Contains(got, "perm-token") || strings.Contains(got, "12") {
		t.Fatalf("split token leaked: %q", got)
	}
	raw := "\x1b[31mAuthorization\x1b[0m: Bearer \u202e" + token + "\u2060\ufeff\xad\ufe0f"
	out := redactSecrets(raw, token)
	if strings.Contains(out, token) || strings.Contains(out, "\x1b") || strings.Contains(out, "\u202e") || strings.Contains(out, "\u2060") || strings.Contains(out, "\ufeff") || strings.Contains(out, "\xad") || strings.Contains(out, "\ufe0f") {
		t.Fatalf("normalization/redaction failed: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("marker missing: %q", out)
	}
	// Multiline normalization keeps real line breaks and converts Unicode
	// line separators; inline normalization turns them into spaces.
	ml := redactSecretsMultiline("line1\u2028line2\r\nline3\u200bend", token)
	if strings.Contains(ml, "\u2028") || strings.Contains(ml, "\u200b") {
		t.Fatalf("multiline kept invisible characters: %q", ml)
	}
	if strings.Count(ml, "\n") != 2 || !strings.HasPrefix(ml, "line1\nline2\nline3") {
		t.Fatalf("multiline line breaks: %q", ml)
	}
	if inline := cleanInlineText("a\u2028b\tc"); inline != "a b c" {
		t.Fatalf("inline separators: %q", inline)
	}
}

func TestRedactionExplicitTokenVariants(t *testing.T) {
	token := "perm-yt/tok+with=chars"
	variants := []string{
		token,
		url.QueryEscape(token),
		url.PathEscape(token),
		"perm-yt%2Ftok%2Bwith%3Dchars",
		"perm-yt%2ftok%2bwith%3dchars",
	}
	for _, v := range variants {
		out := redactSecrets("prefix "+v+" suffix", token)
		if strings.Contains(strings.ToLower(out), strings.ToLower(v)) && v != "" {
			t.Fatalf("variant %q leaked in %q", v, out)
		}
	}
	// A token split by an invisible character in the source text is matched
	// through its normalized variant.
	if out := redactSecrets("x perm-token-\u200b12y", "perm-token-12y"); strings.Contains(out, "perm-token") {
		t.Fatalf("normalized token variant leaked: %q", out)
	}
}

func TestProxySecretVariantsRequireFiveBytes(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://pa\u200bss:wo\u200brd@proxy.example:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	out := redactSecrets("pass word pass:word end", "")
	if !strings.Contains(out, "pass word") {
		t.Fatalf("short fragments over-redacted: %q", out)
	}
	if strings.Contains(out, "pass:word") {
		t.Fatalf("de-formatted proxy credential not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "http://abcd:efgh@proxy.example:8080")
	out = redactSecrets("abcd efgh", "")
	if out != "abcd efgh" {
		t.Fatalf("4-byte proxy parts redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "http://abcde:fghij@proxy.example:8080")
	out = redactSecrets("abcde fghij", "")
	if strings.Contains(out, "abcde") || strings.Contains(out, "fghij") {
		t.Fatalf("5-byte proxy parts not redacted: %q", out)
	}
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("ALL_PROXY", "proxyuser:secret@proxy.example:8080")
	if out := redactSecrets("proxyuser secret", ""); strings.Contains(out, "secret") || strings.Contains(out, "proxyuser") {
		t.Fatalf("scheme-less proxy credentials not redacted: %q", out)
	}
}

func TestShortSecretWordBoundariesAndOverlapScan(t *testing.T) {
	out := redactSecrets("abc xabcx (abc) abcabc", "abc")
	if !strings.Contains(out, "xabcx") || !strings.Contains(out, "abcabc") {
		t.Fatalf("word boundaries not respected: %q", out)
	}
	if strings.Contains(out, "(abc)") || strings.Contains(out, "abc xabcx") {
		t.Fatalf("standalone short secret not redacted: %q", out)
	}
	if out != "[REDACTED] xabcx ([REDACTED]) abcabc" {
		t.Fatalf("short secret output = %q", out)
	}
	// Direct span collection: a boundary miss advances by one byte so a later
	// boundary-valid match is still found and spans never loop.
	var spans []redactSpan
	collectShortSecretSpans(&spans, "xab- ab-", "xab- ab-", "ab-")
	if len(spans) != 1 || spans[0].start != 5 || spans[0].end != 8 {
		t.Fatalf("short secret spans = %+v", spans)
	}
	spans = nil
	collectShortSecretSpans(&spans, "aaa", "aaa", "a")
	if len(spans) != 0 {
		t.Fatalf("single-letter secret without boundaries = %+v", spans)
	}
}

func TestLongSecretMatchesAcrossSeparatorsAndPercentCase(t *testing.T) {
	token := "abcd1234"
	out := redactSecrets("xx ab\u200bcd 12 34 yy", token)
	if strings.Contains(out, "ab") && strings.Contains(out, "34") || !strings.Contains(out, "xx [REDACTED] yy") {
		t.Fatalf("separator-skipping match failed: %q", out)
	}
	token = "tok+with=chars"
	for _, encoded := range []string{"tok%2bwith%3dchars", "tok%2Bwith%3Dchars"} {
		out = redactSecrets("v="+encoded+";", token)
		if strings.Contains(strings.ToLower(out), strings.ToLower(encoded)) {
			t.Fatalf("percent-encoded token leaked: %q", out)
		}
	}
}

func TestAuthHeadersSameLineCrossLineQuotedAndBoundary(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Authorization: Bearer secretvalue", "Authorization: [REDACTED]"},
		{"Authorization: Basic cHJveHk6cGFzcw==", "Authorization: [REDACTED]"},
		{"Proxy-Authorization: Basic cHJveHk6cGFzcw==", "Proxy-Authorization: [REDACTED]"},
		{"X-API-Key: header-secret-val", "X-API-Key: [REDACTED]"},
		{"X-Auth-Token: header-secret-val", "X-Auth-Token: [REDACTED]"},
		{"Authorization:\n  Bearer secretvalue", "Authorization:\n  [REDACTED]"},
		{"Authorization: Bearer\n  secretvalue", "Authorization: [REDACTED]"},
		{"Authorization: Digest username=\"a\",\n realm=\"b\"", "Authorization: [REDACTED]"},
		{"Authorization: Basic abc\n  def", "Authorization: [REDACTED]"},
		{`Authorization: "Bearer" , next`, "Authorization: [REDACTED] , next"},
		{`Authorization: "Bearer" secret_tail`, "Authorization: [REDACTED]"},
		{`Authorization: 'Bearer' secret_tail`, "Authorization: [REDACTED]"},
		{`Authorization: "Bearer", next`, "Authorization: [REDACTED], next"},
		{`X-API-Key: "sec" }`, "X-API-Key: [REDACTED] }"},
		{`X-API-Key: "sec" ]`, "X-API-Key: [REDACTED] ]"},
		{`X-API-Key: "sec" )`, "X-API-Key: [REDACTED] )"},
		{`X-API-Key: "sec" , next`, "X-API-Key: [REDACTED] , next"},
		{`Authorization: Bearer "sec" }`, "Authorization: [REDACTED]"},
		{"X-API-Key: \"sec\", other", "X-API-Key: [REDACTED], other"},
		{"Authorization: Bearer \"sec\" trailing", "Authorization: [REDACTED]"},
		{"Authorization: Bearer \"unclosed secret", "Authorization: [REDACTED]"},
		{"X-Not-Authorization: secret-value", "X-Not-Authorization: secret-value"},
		{"FooAuthorization: Bearer plain", "FooAuthorization: Bearer plain"},
		{`{"Authorization":"Bearer ` + testToken + `"}`, `{"Authorization":[REDACTED]}`},
		{`"X-API-Key": "secretvalue"`, `"X-API-Key": [REDACTED]`},
		{`Bearer "abc123456789" tail`, "Bearer [REDACTED] tail"},
		{`Bearer 'abc123456789' tail`, "Bearer [REDACTED] tail"},
		{"Authorization: Bearer secretvalue\nnext line", "Authorization: [REDACTED]\nnext line"},
		{"X-API-Key:\nsecretvalue", "X-API-Key:\n[REDACTED]"},
		{"Authorization: Digest username=\"a\",\n  nonce=\"secret\"", "Authorization: [REDACTED]"},
		{"Authorization: Digest username=\"a\",\nnonce=\"secret\"", "Authorization: [REDACTED]"},
		{`Authorization: "Bearer secret, other=1`, "Authorization: [REDACTED], other=1"},
		{`Authorization: "Bearer secret}`, "Authorization: [REDACTED]}"},
		{`{"Authorization":"Bearer secret}`, `{"Authorization":[REDACTED]}`},
		{`X-API-Key: 'unclosed secret, next`, "X-API-Key: [REDACTED], next"},
		{"X-API-Key: \"first\n  unknown-secret\"", "X-API-Key: [REDACTED]"},
		{"{\"Authorization\":\"Bearer secret}\n  other=1", "{\"Authorization\":[REDACTED]}\n  other=1"},
		{"Authorization: \"Bearer secret\nother=1", "Authorization: [REDACTED]\nother=1"},
	}
	for _, tc := range cases {
		if got := redactSecretsMultiline(tc.in, ""); got != tc.want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBareBearerBasicCredentialShapesAndProse(t *testing.T) {
	token := "synthetic-youtrack-token"
	redacted := []string{
		"Bearer " + token,
		"Basic cHJveHk6cGFzcw==",
		"Basic dXNlcjpwYXNz",
		"Basic dXNlcjpwYXNz==",
		"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc12345",
		"Bearer AbCdEfGh.IjKlMnOp.QrStUvWx",
		"Bearer 123456",
		"Basic 12345678",
		`Basic "cHJveHk6cGFzcw=="`,
		"Bearer abc123456789 tail",
		"Bearer sk_live_abc12345.xyz987654",
		"Bearer Ab3dEf9h.Gh1jKl2m",
		"Bearer deadbeefcafebabe",
		"Bearer aB3dE5fG",
		"Bearer abc+defghijkl",
		"Bearer b-tok",
		"Basic dXNlcjpw",
	}
	for _, sample := range redacted {
		out := redactSecrets(sample, token)
		for _, part := range []string{token, "cHJveHk6cGFzcw==", "dXNlcjpwYXNz", "eyJhbGciOiJIUzI1NiJ9", "AbCdEfGh", "IjKlMnOp", "QrStUvWx", "123456", "12345678", "abc123456789", "sk_live_abc12345", "xyz987654", "Ab3dEf9h", "Gh1jKl2m", "deadbeefcafebabe", "aB3dE5fG", "abc+defghijkl", "b-tok", "dXNlcjpw"} {
			if strings.Contains(out, part) {
				t.Fatalf("sample %q leaked %q in %q", sample, part, out)
			}
		}
	}
	if out := redactSecrets("Bearer abc123456789 tail", token); out != "Bearer [REDACTED] tail" {
		t.Fatalf("tail output = %q", out)
	}
	if out := redactSecrets("Bearer (abc123456789)", token); out != "Bearer ([REDACTED])" {
		t.Fatalf("paren output = %q", out)
	}
	if out := redactSecrets("Bearer abc123456789,next", token); out != "Bearer [REDACTED],next" {
		t.Fatalf("comma output = %q", out)
	}
	preserved := []string{
		"Basic setup instructions",
		"Basic guide.md",
		"Basic Guide.md",
		"Basic README.md",
		"Basic notes/plan.md",
		"Basic readme_v2.md",
		"Basic phase1",
		"Basic 2026-01",
		"Basic guide2.md",
		"Bearer token authentication",
		"Bearer is a scheme",
		"Basic archive.tar.gz",
		"Basic documentation.tar.gz",
		"Basic my_file.name",
		"Basic notes_2024",
		"Basic note_v1.2.md",
		"Basic some_long_variable",
		"Bearer report2024",
		"Bearer v1.2.3",
		"Basic version.2026.01.release",
		"Basic Version.Release.Candidate",
		"Basic Configuration.Settings.Development",
		"Basic architecture.planning.document",
		"Basic Report.Final.Draft",
		"Bearer service.internal.test",
		"Bearer alpha.beta.gamma",
		"Bearer example.domain.name",
		"Bearer Release.Candidate.Notes",
		"Basic some_very_long_variable_name",
		"Basic my_live_token_abcdefgh.xyzabcdefgh",
	}
	for _, sample := range preserved {
		if got := redactSecrets(sample, token); got != sample {
			t.Fatalf("ordinary text %q was redacted to %q", sample, got)
		}
	}
}

func TestURLUserinfoSpans(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://user:pass@example.com/path", "https://[REDACTED]@example.com/path"},
		{"https://user:p@ss@example.com/x", "https://[REDACTED]@example.com/x"},
		{"https://medium.com/@alice/post", "https://medium.com/@alice/post"},
		{"https://example.com/path?x=a@b", "https://example.com/path?x=a@b"},
		{"https://example.com\nuser@example.com", "https://example.com\nuser@example.com"},
		{"https://host:8080\nuser@example.com", "https://host:8080\nuser@example.com"},
		{"https://user:pass@host:8080\nuser2@example.com", "https://[REDACTED]@host:8080\nuser2@example.com"},
		{"https://example.com#frag@x", "https://example.com#frag@x"},
		{"https://user@example.com/x", "https://[REDACTED]@example.com/x"},
		{"https://:pass@example.com/x", "https://[REDACTED]@example.com/x"},
		{"https://@example.com/x", "https://@example.com/x"},
		{"https://example.com/a/b@c", "https://example.com/a/b@c"},
		{"https://user\n:pass@host/x", "https://[REDACTED]@host/x"},
		{"https://user:secret\npass@host/x", "https://[REDACTED]@host/x"},
		{"https://user:pass\n@host/x", "https://[REDACTED]@host/x"},
		{"https://user@host\nfoo@bar.com", "https://[REDACTED]@host\nfoo@bar.com"},
	}
	for _, tc := range cases {
		if got := redactSecretsMultiline(tc.in, ""); got != tc.want {
			t.Fatalf("redactSecretsMultiline(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestChooseRedactionMarkerAvoidsSecrets(t *testing.T) {
	for _, secrets := range [][]string{
		{"red"},
		{"[redacted]"},
		{"[", "]", "***", "…", "██"},
		{"REMOVED", "hidden", "masked"},
		{"■", "□", "◆", "…", "###"},
	} {
		marker := chooseRedactionMarker(secrets)
		if marker == "" {
			t.Fatalf("empty marker for %v", secrets)
		}
		if markerContainsSecret(marker, secrets) {
			t.Fatalf("marker %q contains a secret from %v", marker, secrets)
		}
	}
}

func TestRedactionSpansMergeOverlappingAndAdjacentOnce(t *testing.T) {
	token := "abc123456789"
	if got := redactSecrets("Bearer "+token, token); got != "Bearer [REDACTED]" {
		t.Fatalf("overlapping bare/known spans = %q", got)
	}
	if got := redactSecrets("Authorization: Bearer tok123456789", "tok123456789"); got != "Authorization: [REDACTED]" {
		t.Fatalf("overlapping header/known spans = %q", got)
	}
	spans := mergeRedactionSpans([]redactSpan{{start: 5, end: 9}, {start: 1, end: 5}, {start: 7, end: 12}, {start: 20, end: 20}, {start: 15, end: 12}})
	if len(spans) != 1 || spans[0].start != 1 || spans[0].end != 12 {
		t.Fatalf("merged spans = %+v", spans)
	}
	if got := applyRedaction("0123456789abcdef", []redactSpan{{start: 1, end: 4}, {start: 5, end: 8}}, "[X]"); got != "0[X]4[X]89abcdef" {
		t.Fatalf("applyRedaction = %q", got)
	}
}

func TestRedactionSourceHasNoRawInvisibleCharacters(t *testing.T) {
	err := filepath.WalkDir(".", func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		ext := filepath.Ext(name)
		if ext != ".go" && ext != ".md" && ext != ".json" {
			return nil
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		text := string(data)
		if !utf8.ValidString(text) {
			t.Fatalf("%s is not valid UTF-8", name)
		}
		for i, r := range text {
			if r == '\n' || r == '\t' {
				continue
			}
			if r == 0x1b || isRemovableFormat(r) || (isLineSeparator(r) && r != '\n') {
				t.Fatalf("%s contains raw invisible character %U at byte %d", name, r, i)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
