package main

import (
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	redactedMarker               = "[REDACTED]"
	minCrossSeparatorSecretRunes = 4
	minProxySecretBytes          = 5
)

var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}

// isInvisibleFormat reports whether r is a BiDi override or a character that
// renders as nothing on its own (zero-width space, BOM, word joiner, soft
// hyphen, invisible math operators).
func isInvisibleFormat(r rune) bool {
	switch {
	case isBiDiControl(r):
		return true
	case r == 0x00AD, r == 0x180E, r == 0x200B, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x2061 && r <= 0x2064:
		return true
	default:
		return false
	}
}

// isVariationSelector reports whether r is a Unicode variation selector
// (including the combining grapheme joiner, emoji selectors and Mongolian
// free variation selectors) that renders invisibly and could split a secret.
func isVariationSelector(r rune) bool {
	return r == 0x034F ||
		(r >= 0xFE00 && r <= 0xFE0F) ||
		(r >= 0xE0100 && r <= 0xE01EF) ||
		(r >= 0x180B && r <= 0x180D) ||
		r == 0x180F
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

// stripANSI removes ANSI CSI and OSC terminal escape sequences from untrusted
// text before normalization, so escape parameters cannot survive as text or
// split a credential.
func stripANSI(s string) string {
	if !strings.ContainsRune(s, 0x1b) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 >= len(s) {
			break
		}
		switch s[i+1] {
		case '[':
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
		case ']':
			i += 2
			for i < len(s) {
				if s[i] == 0x07 {
					i++
					break
				}
				if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
		default:
			i += 2
		}
	}
	return b.String()
}

// isRemovableFormat reports whether r must be removed before secret
// redaction: control characters, BiDi overrides, invisible format characters,
// variation selectors and all Unicode format (Cf) characters, so a credential
// split by removable characters cannot be reassembled and leak after
// redaction.
func isRemovableFormat(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) ||
		isVariationSelector(r) || unicode.Is(unicode.Cf, r)
}

// cleanInlineText removes control characters, BiDi overrides, invisible
// format characters and variation selectors, turning line breaks and tabs
// into spaces so a value stays on one line.
func cleanInlineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = stripANSI(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case isLineSeparator(r) || r == '\t':
			b.WriteByte(' ')
		case isRemovableFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cleanMultilineText removes control characters, BiDi overrides, invisible
// format characters and variation selectors while keeping line breaks for
// notes and the Markdown brief export.
func cleanMultilineText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = stripANSI(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\u2028' || r == '\u2029' || r == '\u0085':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteByte(' ')
		case isRemovableFormat(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiWordAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	for j := range len(word) {
		if asciiLowerByte(text[i+j]) != asciiLowerByte(word[j]) {
			return false
		}
	}
	return true
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isSecretWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func isPercentHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// lowerPercentHex lowercases hexadecimal letters in percent-encoded escapes
// while preserving byte length, so encoded credentials match regardless of
// hex case without changing replacement offsets.
func lowerPercentHex(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := []byte(s)
	changed := false
	for i := 0; i+2 < len(b); i++ {
		if b[i] != '%' || !isPercentHexByte(b[i+1]) || !isPercentHexByte(b[i+2]) {
			continue
		}
		if b[i+1] >= 'A' && b[i+1] <= 'F' {
			b[i+1] += 'a' - 'A'
			changed = true
		}
		if b[i+2] >= 'A' && b[i+2] <= 'F' {
			b[i+2] += 'a' - 'A'
			changed = true
		}
		i += 2
	}
	if !changed {
		return s
	}
	return string(b)
}

func addSecretVariants(dst map[string]struct{}, s string) {
	addSecretVariantsDepth(dst, s, 0)
}

// addSecretVariantsDepth registers the original secret, its percent-encoded
// and quoted spellings, and its inline and multiline normalized forms, each
// with their own escaped spellings.
func addSecretVariantsDepth(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	if _, seen := dst[s]; seen {
		return
	}
	dst[s] = struct{}{}
	addEscapes := func(v string) {
		if q := url.QueryEscape(v); q != "" {
			dst[q] = struct{}{}
		}
		if p := url.PathEscape(v); p != "" {
			dst[p] = struct{}{}
		}
		if quoted := strconv.Quote(v); len(quoted) >= 2 {
			if inner := quoted[1 : len(quoted)-1]; inner != "" && inner != v {
				dst[inner] = struct{}{}
			}
		}
	}
	addEscapes(s)
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addSecretVariantsDepth(dst, cleaned, depth+1)
		}
	}
}

func secretStrongEnough(s string, minBytes int) bool {
	if s == "" {
		return false
	}
	for _, v := range []string{s, cleanInlineText(s), cleanMultilineText(s), string(flattenSecretRunes(s))} {
		if v == "" || len(v) < minBytes || utf8.RuneCountInString(v) < minBytes {
			return false
		}
	}
	return true
}

// addProxySecretVariants registers a proxy credential component and its
// normalized and percent-encoded variants only when every variant stays at
// least five bytes and five characters long before and after de-formatting.
func addProxySecretVariants(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	add := func(v string) {
		if secretStrongEnough(v, minProxySecretBytes) {
			dst[v] = struct{}{}
		}
	}
	add(s)
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	if quoted := strconv.Quote(s); len(quoted) >= 2 {
		if inner := quoted[1 : len(quoted)-1]; inner != s {
			add(inner)
		}
	}
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addProxySecretVariants(dst, cleaned, depth+1)
		}
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme. Every variant must stay at least
// five bytes and five characters long, so short common words and fragments
// such as "pass" from "pa\u200bss" are not replaced in ordinary text.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	addProxyParts := func(ui string) {
		if ui == "" {
			return
		}
		addProxySecretVariants(dst, ui, 0)
		if uPart, pPart, ok := strings.Cut(ui, ":"); ok {
			addProxySecretVariants(dst, uPart, 0)
			addProxySecretVariants(dst, pPart, 0)
		}
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		if rawUI := u.User.String(); rawUI != "" {
			addProxyParts(rawUI)
		}
		if user := u.User.Username(); user != "" {
			addProxySecretVariants(dst, user, 0)
		}
		if pass, ok := u.User.Password(); ok && pass != "" {
			addProxySecretVariants(dst, pass, 0)
		}
	}
	rest := raw
	if idx := strings.Index(rest, "://"); idx >= 0 {
		rest = rest[idx+3:]
	}
	if end := strings.IndexAny(rest, "/?# \t\r\n\"'"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at > 0 {
		addProxyParts(rest[:at])
	}
}

// collectKnownSecrets registers the configured Pinboard auth_token value, the
// secret segment after its ':' separator when at least five bytes long, and
// their normalized and percent-encoded variants, plus proxy credentials from
// the environment.
func collectKnownSecrets(token string) []string {
	return knownSecrets(token)
}

func knownSecrets(token string) []string {
	set := map[string]struct{}{}
	addSecretVariants(set, token)
	if _, secretPart, ok := strings.Cut(token, ":"); ok && len(secretPart) >= minProxySecretBytes {
		addSecretVariants(set, secretPart)
	}
	for _, envKey := range proxyEnvVars {
		collectProxyURLSecrets(set, os.Getenv(envKey))
	}
	out := make([]string, 0, len(set))
	for s := range set {
		if s != "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func markerContainsSecret(marker string, secrets []string) bool {
	lowerMarker := strings.ToLower(lowerPercentHex(marker))
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if strings.Contains(marker, s) {
			return true
		}
		needle := strings.ToLower(lowerPercentHex(s))
		if needle != "" && strings.Contains(lowerMarker, needle) {
			return true
		}
	}
	return false
}

// chooseRedactionMarker returns a replacement marker that contains none of the
// known secrets as a substring, so emitting the marker can never leak a short
// or unusual credential.
func chooseRedactionMarker(secrets []string) string {
	candidates := []string{
		redactedMarker, "[redacted]", "[REMOVED]", "[removed]", "[hidden]", "[masked]", "[***]", "***", "[###]", "…",
		"[███]", "■■■", "□□□", "[◆◆◆]",
	}
	for _, c := range candidates {
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for _, r := range "■□◆◇○●△▲※★☆§¤¶†‡▣▤▥▦▧▨▩#@!?%&+=^_|" {
		c := strings.Repeat(string(r), 3)
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for r := rune(0x2500); r < 0x3000; r++ {
		c := strings.Repeat(string(r), 3)
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	return redactedMarker
}

type redactSpan struct {
	start int
	end   int
}

// byteSpan is an alias kept for callers that name redaction intervals by byte
// offsets.
type byteSpan = redactSpan

// mergeRedactionSpans sorts byte intervals, skips empty or reversed intervals
// and merges overlapping or adjacent intervals.
func mergeRedactionSpans(spans []redactSpan) []redactSpan {
	if len(spans) == 0 {
		return nil
	}
	valid := make([]redactSpan, 0, len(spans))
	for _, sp := range spans {
		if sp.start < sp.end {
			valid = append(valid, sp)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	sort.Slice(valid, func(i, j int) bool {
		if valid[i].start != valid[j].start {
			return valid[i].start < valid[j].start
		}
		return valid[i].end > valid[j].end
	})
	out := valid[:1]
	for _, sp := range valid[1:] {
		last := &out[len(out)-1]
		if sp.start <= last.end {
			if sp.end > last.end {
				last.end = sp.end
			}
			continue
		}
		out = append(out, sp)
	}
	return out
}

func mergeSpans(spans []byteSpan) []byteSpan { return mergeRedactionSpans(spans) }

func applyRedaction(text string, spans []redactSpan, marker string) string {
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, sp := range spans {
		if sp.start < last || sp.start >= sp.end || sp.end > len(text) {
			continue
		}
		b.WriteString(text[last:sp.start])
		b.WriteString(marker)
		last = sp.end
	}
	b.WriteString(text[last:])
	return b.String()
}

func collectShortSecretSpans(spans *[]byteSpan, text, scan, needle string) {
	if needle == "" {
		return
	}
	needleRunes := []rune(needle)
	firstWord := isSecretWordRune(needleRunes[0])
	lastWord := isSecretWordRune(needleRunes[len(needleRunes)-1])
	for pos := 0; pos+len(needle) <= len(scan); {
		rel := strings.Index(scan[pos:], needle)
		if rel < 0 {
			break
		}
		start := pos + rel
		end := start + len(needle)
		prevOK, nextOK := true, true
		if firstWord && start > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:start]); isSecretWordRune(r) {
				prevOK = false
			}
		}
		if lastWord && end < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[end:]); isSecretWordRune(r) {
				nextOK = false
			}
		}
		if prevOK && nextOK {
			*spans = append(*spans, byteSpan{start: start, end: end})
			pos = end
		} else {
			pos = start + 1
		}
	}
}

func secretMatchSkip(r rune) bool {
	return unicode.IsSpace(r) || isRemovableFormat(r)
}

func flattenSecretRunes(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if !secretMatchSkip(r) {
			out = append(out, r)
		}
	}
	return out
}

func secretPrefixFunction(p []rune) []int {
	pi := make([]int, len(p))
	for i := 1; i < len(p); i++ {
		j := pi[i-1]
		for j > 0 && p[i] != p[j] {
			j = pi[j-1]
		}
		if p[i] == p[j] {
			j++
		}
		pi[i] = j
	}
	return pi
}

// collectSeparatorSkippingSecretSpans finds a long secret with a KMP scan that
// skips whitespace and invisible format characters, so a credential split by
// spaces, line breaks or format characters cannot leak after redaction.
func collectSeparatorSkippingSecretSpans(spans *[]byteSpan, scan string, needle string) {
	needleRunes := flattenSecretRunes(needle)
	if len(needleRunes) == 0 {
		return
	}
	pi := secretPrefixFunction(needleRunes)
	q := 0
	starts := make([]int, 0, len(needleRunes))
	for i, r := range scan {
		if secretMatchSkip(r) {
			continue
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		for q > 0 && r != needleRunes[q] {
			q = pi[q-1]
			if q == 0 {
				starts = starts[:0]
			} else {
				starts = starts[len(starts)-q:]
			}
		}
		if r == needleRunes[q] {
			if q == 0 {
				starts = append(starts[:0], i)
			} else {
				starts = append(starts, i)
			}
			q++
			if q == len(needleRunes) {
				start := starts[0]
				end := i + size
				if end > start {
					*spans = append(*spans, byteSpan{start: start, end: end})
				}
				q = pi[q-1]
				if q == 0 {
					starts = starts[:0]
				} else {
					starts = starts[len(starts)-q:]
				}
			}
		} else {
			starts = starts[:0]
		}
	}
}

func collectSecretSpans(spans *[]byteSpan, text string, secrets []string) {
	scan := lowerPercentHex(text)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		needle := lowerPercentHex(secret)
		if needle == "" {
			continue
		}
		if utf8.RuneCountInString(needle) < minCrossSeparatorSecretRunes {
			collectShortSecretSpans(spans, text, scan, needle)
		} else {
			collectSeparatorSkippingSecretSpans(spans, scan, needle)
		}
	}
}

var authHeaderNames = [...]string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"}

func isAuthSchemeOnly(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "bearer", "basic", "digest", "negotiate":
		return true
	default:
		return false
	}
}

func isHeaderBoundaryPrev(r rune) bool {
	return !(isSecretWordRune(r) || r == '-')
}

func nextLineEnd(text string, from int) int {
	if idx := strings.IndexByte(text[from:], '\n'); idx >= 0 {
		return from + idx
	}
	return len(text)
}

// extendFoldedContinuation includes HTTP header continuation lines that start
// with whitespace.
func extendFoldedContinuation(text string, end int) int {
	for end < len(text) && text[end] == '\n' {
		nextStart := end + 1
		if nextStart >= len(text) || (text[nextStart] != ' ' && text[nextStart] != '\t') {
			break
		}
		nextEnd := nextLineEnd(text, nextStart)
		if strings.TrimSpace(text[nextStart:nextEnd]) == "" {
			break
		}
		end = nextEnd
	}
	return end
}

func isHeaderValueDelimiter(b byte) bool {
	switch b {
	case ',', '}', ']', ')':
		return true
	}
	return false
}

// quotedHeaderValueSpan finds the span of a quoted header value starting at
// valueStart. A closed quoted value ends at its closing quote when the next
// non-space byte is a delimiter or the line ends; a closed quote followed by
// other same-line text, and an unclosed quote that reaches the line end
// without an inline delimiter, extend through folded continuation lines so a
// split credential stays covered. An unclosed quote that meets an inline
// delimiter stops there so surrounding JSON stays intact.
func quotedHeaderValueSpan(text string, valueStart, lineEnd int) byteSpan {
	quote := text[valueStart]
	p := valueStart + 1
	for p < lineEnd {
		if text[p] == '\\' && p+1 < lineEnd {
			p += 2
			continue
		}
		if text[p] == quote {
			end := p + 1
			rest := strings.TrimLeft(text[end:lineEnd], " \t")
			if rest != "" && !isHeaderValueDelimiter(rest[0]) {
				end = extendFoldedContinuation(text, lineEnd)
			}
			return byteSpan{start: valueStart, end: end}
		}
		p++
	}
	end := lineEnd
	for q := valueStart + 1; q < lineEnd; q++ {
		if isHeaderValueDelimiter(text[q]) {
			end = q
			break
		}
	}
	if end == lineEnd {
		end = extendFoldedContinuation(text, lineEnd)
	}
	return byteSpan{start: valueStart, end: end}
}

// collectAuthHeaderSpans redacts the complete value after a colon auth header
// (Authorization, Proxy-Authorization, X-API-Key, X-Auth-Token),
// on the same line or on the next line, covering Bearer, Basic, Digest,
// Negotiate and multi-parameter schemes and folded continuation lines. The
// header name boundary includes '-', so X-Not-Authorization is not a header.
// Quoted values end at their closing quote so JSON fields after them stay
// intact, while unclosed quotes and trailing same-line text stay fail-closed
// across folded continuation lines.
func collectAuthHeaderSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		matched := ""
		for _, name := range authHeaderNames {
			if asciiWordAt(text, i, name) {
				matched = name
				break
			}
		}
		if matched == "" {
			_, size := utf8.DecodeRuneInString(text[i:])
			if size < 1 {
				size = 1
			}
			i += size
			continue
		}
		if i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:i]); !isHeaderBoundaryPrev(r) {
				i += len(matched)
				continue
			}
		}
		j := i + len(matched)
		if j < len(text) && (text[j] == '"' || text[j] == '\'') {
			j++
		}
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j >= len(text) || text[j] != ':' {
			i += len(matched)
			continue
		}
		j++
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		valueStart := j
		lineEnd := nextLineEnd(text, valueStart)
		valueOnLine := strings.TrimSpace(text[valueStart:lineEnd])
		spanStart, spanEnd := valueStart, lineEnd
		valueLineEnd := lineEnd
		switch {
		case valueOnLine == "":
			// Value may start on the following line.
			if lineEnd < len(text) {
				nextStart := lineEnd + 1
				nextEnd := nextLineEnd(text, nextStart)
				if strings.TrimSpace(text[nextStart:nextEnd]) != "" {
					trimmedStart := nextStart
					for trimmedStart < nextEnd && (text[trimmedStart] == ' ' || text[trimmedStart] == '\t') {
						trimmedStart++
					}
					spanStart = trimmedStart
					valueLineEnd = nextEnd
					spanEnd = extendFoldedContinuation(text, nextEnd)
				}
			}
		case isAuthSchemeOnly(valueOnLine) && lineEnd < len(text):
			nextStart := lineEnd + 1
			nextEnd := nextLineEnd(text, nextStart)
			if strings.TrimSpace(text[nextStart:nextEnd]) != "" {
				spanEnd = extendFoldedContinuation(text, nextEnd)
			} else {
				spanEnd = extendFoldedContinuation(text, lineEnd)
			}
		default:
			spanEnd = extendFoldedContinuation(text, lineEnd)
		}
		if spanStart < valueLineEnd && (text[spanStart] == '"' || text[spanStart] == '\'') {
			span := quotedHeaderValueSpan(text, spanStart, valueLineEnd)
			if span.end > span.start {
				*spans = append(*spans, span)
			}
			i = j
			continue
		}
		if spanEnd > spanStart {
			*spans = append(*spans, byteSpan{start: spanStart, end: spanEnd})
		}
		i = j
	}
}

func isBareTokenStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\v', '\f', '"', '\'', ',', ';', ')', ']', '}', '>', '<', '(', '[', '{', '`':
		return true
	}
	return false
}

// isStrictJWTSegment reports whether seg is an 8+ character base64url segment
// with a credential-like feature: a digit, '-' or '_', or at least two ASCII
// case switches. Ordinary dotted names such as Configuration.Settings.
// Development fail this check on every segment.
func isStrictJWTSegment(seg string) bool {
	if len(seg) < 8 {
		return false
	}
	hasDigitOrSym := false
	caseTransitions := 0
	var prev byte
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
			hasDigitOrSym = true
		case c == '-' || c == '_':
			hasDigitOrSym = true
		default:
			return false
		}
		if i > 0 {
			prevUpper := prev >= 'A' && prev <= 'Z'
			prevLower := prev >= 'a' && prev <= 'z'
			curUpper := c >= 'A' && c <= 'Z'
			curLower := c >= 'a' && c <= 'z'
			if (prevUpper && curLower) || (prevLower && curUpper) {
				caseTransitions++
			}
		}
		prev = c
	}
	return hasDigitOrSym || caseTransitions >= 2
}

func looksLikeYearSuffix(tok string) bool {
	i := len(tok)
	for i > 0 && tok[i-1] >= '0' && tok[i-1] <= '9' {
		i--
	}
	if len(tok)-i != 4 || i == 0 {
		return false
	}
	for _, r := range tok[:i] {
		if !(r >= 'a' && r <= 'z') && r != '_' && r != '-' {
			return false
		}
	}
	year := tok[i:]
	return strings.HasPrefix(year, "19") || strings.HasPrefix(year, "20")
}

func hasMixedAlnumSegment(tok string) bool {
	for _, part := range strings.Split(tok, ".") {
		hasLetter, hasDigit := false, false
		for _, r := range part {
			if unicode.IsLetter(r) {
				hasLetter = true
			} else if unicode.IsDigit(r) {
				hasDigit = true
			}
		}
		if hasLetter && hasDigit {
			return true
		}
	}
	return false
}

func isHexLikeToken(tok string) bool {
	if len(tok) < 16 {
		return false
	}
	distinct := map[rune]struct{}{}
	for _, r := range tok {
		if r >= 'A' && r <= 'F' {
			r = r - 'A' + 'a'
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
		distinct[r] = struct{}{}
	}
	return len(distinct) >= 3
}

// looksLikeCredentialToken reports whether value after a bare Bearer or Basic
// keyword looks like a credential rather than ordinary prose. A single digit,
// a single '.' or '-', or an ordinary path or filename such as "notes/plan.md",
// "readme_v2.md", "phase1" or "2026-01" is never enough, while base64 padding,
// strong symbols, high-entropy mixed tokens, hex strings, lowercase
// multi-segment hyphenated tokens and strict three-segment base64url JWTs are
// still recognized.
func looksLikeCredentialToken(value string) bool {
	if value == "" || len(value) > 1<<20 || !utf8.ValidString(value) {
		return false
	}
	hasUpper, hasLower := false, false
	digits, letters, upper, lower, strongSym, weakSym, hyphens, dots := 0, 0, 0, 0, 0, 0, 0, 0
	var prevClass byte
	caseTransitions := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		var class byte
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
			lower++
			letters++
			class = 1
		case c >= 'A' && c <= 'Z':
			hasUpper = true
			upper++
			letters++
			class = 2
		case c >= '0' && c <= '9':
			digits++
			class = 3
		case c == '+' || c == '=' || c == '~':
			strongSym++
			class = 4
		case c == '/' || c == '_' || c == '-' || c == '.':
			weakSym++
			if c == '.' {
				dots++
			}
			if c == '-' {
				hyphens++
			}
			class = 5
		default:
			return false
		}
		if i > 0 && (class == 1 || class == 2) && (prevClass == 1 || prevClass == 2) && class != prevClass {
			caseTransitions++
		}
		prevClass = class
	}
	// Short hyphenated tokens such as b-tok after a bare Bearer/Basic keyword
	// are credentials; longer hyphenated prose and digit-only ranges stay.
	if digits == 0 && strongSym == 0 && !hasUpper && hasLower && hyphens == 1 && weakSym == 1 &&
		len(value) >= 5 && len(value) <= 8 && !strings.ContainsAny(value, "./_") {
		letters := len(value) - 1
		if letters >= 3 {
			return true
		}
	}
	if len(value) < 6 {
		return false
	}
	if digits >= 2 && upper >= 1 && lower >= 1 && caseTransitions >= 2 && len(value) >= 8 {
		return true
	}
	if len(value) == 8 && upper == 2 && lower == 6 && caseTransitions == 2 && digits == 0 && weakSym == 0 && strongSym == 0 {
		return true
	}
	if isHexLikeToken(value) {
		return true
	}
	if digits >= 3 && letters >= 3 && !looksLikeYearSuffix(value) {
		if !strings.Contains(value, ".") || hasMixedAlnumSegment(value) {
			return true
		}
	}
	if strongSym > 0 {
		if strings.HasSuffix(value, "=") && len(value) >= 8 {
			trimmed := strings.TrimRight(value, "=")
			if len(value)-len(trimmed) <= 2 && len(trimmed) >= 6 && !strings.Contains(trimmed, "=") {
				return true
			}
		}
		if (strings.Contains(value, "+") || strings.Contains(value, "~")) && len(value) >= 8 {
			return true
		}
		return false
	}
	if hasUpper && hasLower {
		if digits > 0 && len(value) >= 10 {
			return true
		}
		if caseTransitions >= 4 && len(value) >= 12 && weakSym == 0 {
			return true
		}
		if len(value) >= 20 && weakSym <= 1 {
			return true
		}
	}
	if digits >= 4 && len(value) >= 12 && weakSym == 0 {
		return true
	}
	if digits == len(value) && digits >= 6 {
		return true
	}
	if digits == len(value) && digits >= 16 {
		return true
	}
	if digits >= 3 && len(value) >= 16 && weakSym <= 1 && (hasUpper || hasLower) {
		return true
	}
	if digits >= 2 && len(value) >= 12 && (hasUpper || hasLower) && weakSym <= 2 && !strings.ContainsAny(value, "./_") {
		return true
	}
	if !hasUpper && hasLower && digits == 0 && hyphens >= 2 && weakSym == hyphens && len(value) >= 12 &&
		!strings.ContainsAny(value, "./_") {
		parts := strings.Split(value, "-")
		allWords := true
		for _, part := range parts {
			if len(part) < 2 {
				allWords = false
				break
			}
			for i := 0; i < len(part); i++ {
				if part[i] < 'a' || part[i] > 'z' {
					allWords = false
					break
				}
			}
			if !allWords {
				break
			}
		}
		if allWords && len(parts) >= 3 {
			return true
		}
	}
	if dots >= 2 && len(value) >= 24 && hasUpper && hasLower {
		segs := strings.Split(value, ".")
		if len(segs) == 3 {
			ok := true
			for _, seg := range segs {
				if !isStrictJWTSegment(seg) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	if len(value) >= 32 && weakSym <= 1 {
		return true
	}
	return false
}

// collectBareSchemeSpans redacts the single credential-shaped token after a
// bare Bearer or Basic keyword without ever swallowing the rest of the line.
// Quoted values after the keyword are always treated as credentials.
func collectBareSchemeSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if i > 0 && isASCIIWordByte(text[i-1]) {
			i++
			continue
		}
		kwLen := 0
		if asciiWordAt(text, i, "bearer") {
			kwLen = 6
		} else if asciiWordAt(text, i, "basic") {
			kwLen = 5
		}
		if kwLen == 0 {
			i++
			continue
		}
		k := i + kwLen
		ws := k
		for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
			k++
		}
		if k == ws || k >= len(text) || text[k] == '\r' || text[k] == '\n' {
			i++
			continue
		}
		tokenStart := k
		if text[k] == '"' || text[k] == '\'' {
			quote := text[k]
			p := k + 1
			for p < len(text) && text[p] != '\n' && text[p] != '\r' {
				if text[p] == '\\' && p+1 < len(text) && text[p+1] != '\n' && text[p+1] != '\r' {
					p += 2
					continue
				}
				if text[p] == quote {
					break
				}
				p++
			}
			closed := p < len(text) && text[p] == quote
			if closed {
				if p > tokenStart+1 {
					*spans = append(*spans, byteSpan{start: tokenStart, end: p + 1})
				}
				i = p + 1
				continue
			}
			if p > tokenStart+1 {
				*spans = append(*spans, byteSpan{start: tokenStart, end: p})
			}
			i = p
			if i == tokenStart {
				i++
			}
			continue
		}
		end := tokenStart
		for end < len(text) && !isBareTokenStop(text[end]) {
			end++
		}
		if end > tokenStart && looksLikeCredentialToken(text[tokenStart:end]) {
			*spans = append(*spans, byteSpan{start: tokenStart, end: end})
		}
		i = end
		if i == tokenStart {
			i++
		}
	}
}

func isURLAuthorityStop(r rune) bool {
	switch r {
	case '/', '?', '#', '"', '\'', '<', '>', '`', ' ', '\t', '\r', '\\':
		return true
	}
	return false
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func looksLikeHostPort(s string) bool {
	host, port, ok := strings.Cut(s, ":")
	if !ok || host == "" || strings.Contains(host, "@") || !allASCIIDigits(port) {
		return false
	}
	return true
}

// validURLUserinfo reports whether the text before '@' is a non-empty userinfo
// span. A span crossing a newline is accepted only when the line before the
// break looks like userinfo and not like a host:port followed by unrelated
// text.
func validURLUserinfo(ui string, crossedNewline bool) bool {
	if !crossedNewline {
		return true
	}
	if !strings.Contains(ui, ":") {
		return false
	}
	before, after, ok := strings.Cut(ui, "\n")
	if !ok {
		return true
	}
	if looksLikeHostPort(before) {
		return false
	}
	if strings.HasPrefix(after, ":") {
		return true
	}
	return strings.Contains(before, ":")
}

// collectURLUserinfoSpans collects non-empty authority userinfo in URLs. It
// never looks for '@' across '/', '?' or '#', so a path like
// https://medium.com/@alice/post stays intact, and it never crosses a newline
// when the first line already contains '@' or a host:port, so a second-line
// email address is not swallowed.
func collectURLUserinfoSpans(spans *[]byteSpan, text string) {
	pos := 0
	for {
		idx := strings.Index(text[pos:], "://")
		if idx < 0 {
			break
		}
		i := pos + idx
		start := i + 3
		if start >= len(text) {
			break
		}
		j := start
		crossedNewline := false
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if isURLAuthorityStop(r) {
				break
			}
			if r == '\n' {
				if crossedNewline {
					break
				}
				firstLine := text[start:j]
				if strings.Contains(firstLine, "@") || looksLikeHostPort(firstLine) {
					break
				}
				crossedNewline = true
				j += size
				continue
			}
			j += size
		}
		auth := text[start:j]
		if at := strings.LastIndexByte(auth, '@'); at > 0 {
			ui := auth[:at]
			if ui != "" && validURLUserinfo(ui, crossedNewline) {
				*spans = append(*spans, byteSpan{start: start, end: start + at})
			}
		}
		pos = start
	}
}

var kvCredentialKeys = [...]string{
	"client_secret", "refresh_token", "access_token", "auth_token", "session_token",
	"api_token", "api_key", "apikey", "password", "passwd", "secret", "token", "key",
}

func isKVValueStop(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '&', '#', '"', '\'', ',', ';', ')', ']', '>', '`', '}':
		return true
	}
	return false
}

// collectKVSpans redacts values of sensitive URL query parameters (auth_token,
// key=, api_key=, token=, access_token=, password=, secret= and similar). A
// key is only recognized directly after a query boundary (? or &) and must be
// followed immediately by =, so ordinary prose and code such as sort(key=len),
// dict(key="id") or primary key=1 stay intact. Values end at whitespace,
// another parameter, a closing delimiter such as } or the end of the text.
func collectKVSpans(spans *[]byteSpan, text string) {
	for i := 0; i < len(text); {
		if text[i] != '?' && text[i] != '&' {
			i++
			continue
		}
		keyStart := i + 1
		matched := ""
		for _, key := range kvCredentialKeys {
			if !asciiWordAt(text, keyStart, key) {
				continue
			}
			if eq := keyStart + len(key); eq < len(text) && text[eq] == '=' {
				matched = key
				break
			}
		}
		if matched == "" {
			i++
			continue
		}
		valueStart := keyStart + len(matched) + 1
		if valueStart >= len(text) {
			break
		}
		if quote := text[valueStart]; quote == '"' || quote == '\'' {
			p := valueStart + 1
			for p < len(text) && text[p] != quote && text[p] != '\r' && text[p] != '\n' && text[p] != '&' && text[p] != ' ' && text[p] != '\t' {
				p++
			}
			end := p
			if p < len(text) && text[p] == quote {
				end = p + 1
			}
			if end > valueStart+1 {
				*spans = append(*spans, byteSpan{start: valueStart, end: end})
			}
			i = p
			continue
		}
		p := valueStart
		for p < len(text) && !isKVValueStop(text[p]) {
			p++
		}
		if p > valueStart {
			*spans = append(*spans, byteSpan{start: valueStart, end: p})
		}
		i = p
	}
}

// collectRedactionSpans collects every redaction byte interval on the same
// normalized text from independent rules.
func collectRedactionSpans(text, token string) []redactSpan {
	if text == "" {
		return nil
	}
	secrets := knownSecrets(token)
	var spans []redactSpan
	collectSecretSpans(&spans, text, secrets)
	collectAuthHeaderSpans(&spans, text)
	collectBareSchemeSpans(&spans, text)
	collectURLUserinfoSpans(&spans, text)
	collectKVSpans(&spans, text)
	return spans
}

// redactNormalized collects all intervals on the normalized text from every
// rule, sorts and merges overlapping or adjacent intervals and replaces each
// merged interval once with a marker that contains none of the known secrets.
func redactNormalized(text, token string) string {
	if text == "" {
		return text
	}
	secrets := knownSecrets(token)
	spans := collectRedactionSpans(text, token)
	merged := mergeRedactionSpans(spans)
	if len(merged) == 0 {
		return text
	}
	return applyRedaction(text, merged, chooseRedactionMarker(secrets))
}

// redactSecretPatterns redacts already-normalized text with the single-source
// interval engine. It is kept as a named entry point for callers and tests.
func redactSecretPatterns(text, token string) string {
	return redactNormalized(text, token)
}

// redactSecrets normalizes text to one line before redacting configured
// secrets, proxy credentials, auth headers, bare credentials, URL userinfo and
// sensitive query key values.
func redactSecrets(text, token string) string {
	return redactNormalized(cleanInlineText(text), token)
}

// redactSecretsMultiline normalizes text while keeping line breaks before
// redacting the same secrets as redactSecrets.
func redactSecretsMultiline(text, token string) string {
	return redactNormalized(cleanMultilineText(text), token)
}

// redactSensitiveText is the named entry point used by status and tests.
func redactSensitiveText(msg, token string) string {
	return redactSecrets(msg, token)
}

func redactedInline(text, token string) string {
	return strings.TrimSpace(redactSecrets(text, token))
}

func redactedMultiline(text, token string) string {
	return strings.TrimSpace(redactSecretsMultiline(text, token))
}

// redactNetworkError removes the API token, ambient proxy credentials, auth
// headers, bare credentials, URL userinfo and sensitive query values from
// transport errors.
func redactNetworkError(message, secret string) string {
	return redactSecrets(message, secret)
}

func idContainsSecret(id, token string) bool {
	return id != "" && redactedInline(id, token) != id
}

func hasAnyFormatChar(s string) bool {
	for _, r := range s {
		if isRemovableFormat(r) {
			return true
		}
	}
	return false
}
