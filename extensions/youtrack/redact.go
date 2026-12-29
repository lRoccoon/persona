package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
// descriptions and the Markdown brief export.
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

// addSecretVariantsMin registers s and its escaped and normalized variants
// only when every candidate stays at least minBytes long both as written and
// after removing whitespace and invisible format characters.
func addSecretVariantsMin(dst map[string]struct{}, s string, minBytes int) {
	if s == "" {
		return
	}
	add := func(v string) {
		if v == "" || len(v) < minBytes {
			return
		}
		if minBytes > 0 {
			if len(cleanInlineText(v)) < minBytes || len(cleanMultilineText(v)) < minBytes || len(string(flattenSecretRunes(v))) < minBytes {
				return
			}
		}
		dst[v] = struct{}{}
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
			add(cleaned)
			add(url.QueryEscape(cleaned))
			add(url.PathEscape(cleaned))
		}
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme. Proxy user/pass raw strings and
// every normalized, de-formatted and flattened variant must be at least 5
// bytes, so short common words and fragments such as "pass" from
// "pa\u200bss" are not replaced in ordinary text.
func collectProxyURLSecrets(dst map[string]struct{}, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	addProxyParts := func(ui string) {
		if ui == "" {
			return
		}
		addSecretVariantsMin(dst, ui, minProxySecretBytes)
		if uPart, pPart, ok := strings.Cut(ui, ":"); ok {
			addSecretVariantsMin(dst, uPart, minProxySecretBytes)
			addSecretVariantsMin(dst, pPart, minProxySecretBytes)
		}
	}
	if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
		addProxyParts(u.User.String())
		addSecretVariantsMin(dst, u.User.Username(), minProxySecretBytes)
		if pass, ok := u.User.Password(); ok {
			addSecretVariantsMin(dst, pass, minProxySecretBytes)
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

func collectKnownSecrets(token string) []string {
	return knownSecrets(token)
}

func knownSecrets(token string) []string {
	set := map[string]struct{}{}
	addSecretVariants(set, token)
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
	out := make([]redactSpan, 0, len(valid))
	for _, sp := range valid {
		if len(out) == 0 || sp.start > out[len(out)-1].end {
			out = append(out, sp)
			continue
		}
		if sp.end > out[len(out)-1].end {
			out[len(out)-1].end = sp.end
		}
	}
	return out
}

func mergeSpans(spans []byteSpan) []byteSpan {
	return mergeRedactionSpans(spans)
}

func applyRedaction(text string, spans []redactSpan, marker string) string {
	if text == "" || len(spans) == 0 {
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

// collectShortSecretSpans finds a short secret at word boundaries on the
// normalized text. scanText has the same byte length as text with percent
// escapes lowercased, so offsets line up. When a boundary check fails the scan
// advances by one byte from the match start, never past it, so an overlapping
// boundary-valid match is not skipped.
func collectShortSecretSpans(spans *[]redactSpan, text, scan, needle string) {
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
			*spans = append(*spans, redactSpan{start, end})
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

func collectSeparatorSkippingSecretSpans(spans *[]redactSpan, scan string, needle string) {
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
					*spans = append(*spans, redactSpan{start, end})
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

func collectSecretSpans(spans *[]redactSpan, text string, secrets []string) {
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

func isHeaderBoundaryPrev(r rune) bool {
	return !(isASCIIWordRune(r) || r == '-')
}

var authHeaderNames = []string{"proxy-authorization", "authorization", "x-api-key", "x-auth-token"}

func isAuthSchemeOnly(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "bearer", "basic", "digest", "negotiate":
		return true
	default:
		return false
	}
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

func looksLikeAuthParamLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if trimmed[0] == ',' || trimmed[0] == ';' {
		return true
	}
	eq := strings.IndexByte(trimmed, '=')
	if eq <= 0 {
		return false
	}
	for _, r := range trimmed[:eq] {
		if !(isASCIIWordRune(r) || r == '-') {
			return false
		}
	}
	return true
}

// extendAuthParamsContinuation includes an unindented continuation line when
// it looks like another scheme parameter (key=value or a leading comma).
func extendAuthParamsContinuation(text string, end int) int {
	for end < len(text) && text[end] == '\n' {
		nextStart := end + 1
		if nextStart >= len(text) {
			break
		}
		nextEnd := nextLineEnd(text, nextStart)
		line := text[nextStart:nextEnd]
		if strings.TrimSpace(line) == "" {
			break
		}
		if line[0] == ' ' || line[0] == '\t' || looksLikeAuthParamLine(line) {
			end = nextEnd
			continue
		}
		break
	}
	return end
}

// collectAuthHeaderSpans collects colon auth headers on one line or across
// lines, covering the whole value including Bearer, Basic, Digest, Negotiate
// and multi-parameter schemes. Header names are bounded by characters that are
// not word characters or '-', so "X-Not-Authorization:" is never matched. A
// quoted value stops at its closing quote only when the next non-space
// character is ',', '}', ']', ')' or the line ends; otherwise the rest of the
// line is redacted too so trailing credentials cannot leak.
func collectAuthHeaderSpans(spans *[]redactSpan, text string) {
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
		quoted := false
		unclosedQuote := false
		if valueStart < lineEnd && (text[valueStart] == '"' || text[valueStart] == '\'') {
			quote := text[valueStart]
			p := valueStart + 1
			closed := false
			for p < lineEnd {
				if text[p] == '\\' && p+1 < lineEnd {
					p += 2
					continue
				}
				if text[p] == quote {
					spanEnd = p + 1
					quoted = true
					closed = true
					break
				}
				p++
			}
			if quoted {
				after := spanEnd
				for after < lineEnd && (text[after] == ' ' || text[after] == '\t') {
					after++
				}
				if after < lineEnd && !strings.ContainsRune(",}])", rune(text[after])) {
					quoted = false
				}
			}
			if !closed {
				unclosedQuote = true
				spanEnd = valueStart
				for spanEnd < lineEnd && !strings.ContainsRune(",}])", rune(text[spanEnd])) {
					spanEnd++
				}
				if spanEnd == lineEnd {
					// An unclosed quote that runs to the end of the line keeps
					// fail-closed folded continuation lines covered.
					spanEnd = extendFoldedContinuation(text, lineEnd)
				}
			}
		}
		switch {
		case quoted, unclosedQuote:
		case valueOnLine == "":
			if lineEnd < len(text) {
				nextStart := lineEnd + 1
				nextEnd := nextLineEnd(text, nextStart)
				if strings.TrimSpace(text[nextStart:nextEnd]) != "" {
					trimmedStart := nextStart
					for trimmedStart < nextEnd && (text[trimmedStart] == ' ' || text[trimmedStart] == '\t') {
						trimmedStart++
					}
					spanStart = trimmedStart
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
			if strings.ContainsAny(valueOnLine, ",=") {
				spanEnd = extendAuthParamsContinuation(text, spanEnd)
			}
		}
		if spanEnd > spanStart {
			*spans = append(*spans, redactSpan{spanStart, spanEnd})
		}
		i = j
	}
}

func isStrongCredentialSymbol(r rune) bool {
	switch r {
	case '=', '+', '~', '@', '%', '$', '^', '&', '*', '#', '|', '\\':
		return true
	}
	return false
}

// looksLikeFileNameToken reports tokens shaped like a filename with a short
// letter extension, such as guide.md, guide2.md, readme_v2.md or
// note_v1.2.md.
func looksLikeFileNameToken(tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return false
	}
	ext := parts[len(parts)-1]
	if ext == "" || len(ext) > 5 {
		return false
	}
	for _, r := range ext {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	for _, stem := range parts[:len(parts)-1] {
		if stem == "" {
			return false
		}
		for _, r := range stem {
			if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

// isBase64URLTokenSegment reports whether seg looks like one base64url
// segment of a token (JWT header, payload or signature) rather than an
// ordinary dotted phrase word: at least 8 ASCII base64url characters, with a
// digit or URL-safe symbol, or at least two case transitions that mixed-case
// random base64url text has and title-case prose words do not.
func isBase64URLTokenSegment(seg string) bool {
	if len(seg) < 8 {
		return false
	}
	transitions := 0
	prevUpper, prevLower := false, false
	hasDigitOrSymbol := false
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= 'A' && c <= 'Z':
			if prevLower {
				transitions++
			}
			prevUpper, prevLower = true, false
		case c >= 'a' && c <= 'z':
			if prevUpper {
				transitions++
			}
			prevUpper, prevLower = false, true
		case c >= '0' && c <= '9', c == '-', c == '_':
			hasDigitOrSymbol = true
			prevUpper, prevLower = false, false
		default:
			return false
		}
	}
	return hasDigitOrSymbol || transitions >= 2
}

// looksLikeJWTToken reports a strict three-segment base64url token whose long
// segments resemble a JWT, while ordinary dotted phrases stay untouched. It
// does not require digits in every segment.
func looksLikeJWTToken(tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || len(tok) < 24 {
		return false
	}
	hasUpper, hasLower := false, false
	for _, part := range parts {
		if !isBase64URLTokenSegment(part) {
			return false
		}
		for i := 0; i < len(part); i++ {
			switch c := part[i]; {
			case c >= 'A' && c <= 'Z':
				hasUpper = true
			case c >= 'a' && c <= 'z':
				hasLower = true
			}
		}
	}
	return hasUpper && hasLower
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

// isPaddedBase64Token reports a base64-shaped token with = padding and at
// least four alphanumeric characters.
func isPaddedBase64Token(tok string) bool {
	if !strings.HasSuffix(tok, "=") || utf8.RuneCountInString(tok) < 8 {
		return false
	}
	alnum := 0
	for _, r := range tok {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			alnum++
		case r == '+' || r == '/' || r == '_' || r == '-' || r == '=':
		default:
			return false
		}
	}
	return alnum >= 4
}

// isHexLikeToken reports a long hexadecimal string with at least three
// distinct digits, such as a hash or API secret.
func isHexLikeToken(tok string) bool {
	if utf8.RuneCountInString(tok) < 16 {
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

// looksLikeYearSuffix reports a lowercase word ending in a four-digit year,
// such as report2024, which is prose rather than a credential.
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

// looksLikeCredentialToken accepts a single credential-shaped token after a
// bare Bearer or Basic keyword using multi-feature / high-entropy checks.
// Ordinary prose such as "setup", "phase1" or "2026-01", paths such as
// "notes/plan.md", filenames such as "guide.md" or "readme_v2.md", dotted
// phrases and long snake_case names stay untouched, while padded base64,
// strong symbols, high-entropy mixed tokens, short hyphenated tokens, long
// hexadecimal strings and three-segment JWTs are still redacted.
func looksLikeCredentialToken(tok string) bool {
	if tok == "" || len(tok) > 1<<20 || !utf8.ValidString(tok) {
		return false
	}
	if looksLikeFileNameToken(tok) {
		return false
	}
	if looksLikeJWTToken(tok) {
		return true
	}
	if isPaddedBase64Token(tok) {
		return true
	}
	if isHexLikeToken(tok) {
		return true
	}
	runes, digits, upper, lower, strong, transitions, weakPunct := 0, 0, 0, 0, 0, 0, 0
	lastCase := 0 // 1 upper, 2 lower
	for _, r := range tok {
		runes++
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsUpper(r):
			upper++
			if lastCase == 2 {
				transitions++
			}
			lastCase = 1
		case unicode.IsLower(r):
			lower++
			if lastCase == 1 {
				transitions++
			}
			lastCase = 2
		case r == '.' || r == '-' || r == '_':
			weakPunct++
		case isStrongCredentialSymbol(r):
			strong++
		case r == '/':
		default:
			return false
		}
	}
	letters := upper + lower
	// Short hyphenated tokens such as b-tok after a bare Bearer/Basic keyword
	// are credentials; longer hyphenated prose and digit-only ranges stay.
	if digits == 0 && strong == 0 && upper == 0 && weakPunct == 1 && runes >= 5 && runes <= 8 &&
		strings.Contains(tok, "-") && !strings.ContainsAny(tok, "./_") && letters >= 3 {
		return true
	}
	if runes < 6 {
		return false
	}
	if digits >= 3 && letters >= 3 && !looksLikeYearSuffix(tok) {
		if !strings.Contains(tok, ".") || hasMixedAlnumSegment(tok) {
			return true
		}
	}
	if digits >= 6 && letters == 0 && weakPunct == 0 {
		return true
	}
	if upper >= 1 && lower >= 1 && digits >= 2 && runes >= 8 && transitions >= 2 {
		return true
	}
	if strong > 0 && runes >= 8 {
		return true
	}
	if upper >= 12 && lower == 0 && digits == 0 && strong == 0 && weakPunct == 0 {
		return true
	}
	if lower >= 24 && upper == 0 && digits == 0 && strong == 0 && weakPunct == 0 {
		return true
	}
	// An 8-character mixed-case token such as dXNlcjpw (two uppercase
	// letters with exactly two case transitions) stays redacted even without
	// digits, while CamelCase product names of other shapes stay intact.
	if runes == 8 && upper == 2 && lower == 6 && transitions == 2 && digits == 0 && weakPunct == 0 && strong == 0 {
		return true
	}
	return upper >= 2 && lower >= 2 && runes >= 12 && transitions >= 2 && weakPunct == 0
}

// collectBareSchemeSpans collects a single credential-shaped token after a
// bare Bearer or Basic keyword. It never crosses whitespace to swallow the
// rest of a line and leaves ordinary prose and filenames untouched.
func collectBareSchemeSpans(spans *[]redactSpan, text string) {
	for i := 0; i < len(text); {
		matched := ""
		for _, kw := range []string{"bearer", "basic"} {
			if asciiWordAt(text, i, kw) {
				matched = kw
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
		after := i + len(matched)
		if after >= len(text) || (text[after] != ' ' && text[after] != '\t') {
			i += len(matched)
			continue
		}
		j := after
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j >= len(text) {
			break
		}
		if text[j] == '"' || text[j] == '\'' {
			quote := text[j]
			p := j + 1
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
			if p < len(text) && text[p] == quote {
				if looksLikeCredentialToken(text[j+1 : p]) {
					*spans = append(*spans, redactSpan{j, p + 1})
				}
				i = p + 1
				continue
			}
			if p > j+1 && looksLikeCredentialToken(text[j+1:p]) {
				*spans = append(*spans, redactSpan{j, p})
			}
			i = p
			if i == j {
				i++
			}
			continue
		}
		tokenStart := j
		if strings.ContainsRune("([{<", rune(text[j])) {
			innerStart := j + 1
			k := innerStart
			for k < len(text) {
				r, size := utf8.DecodeRuneInString(text[k:])
				if isBareTokenStop(r) {
					break
				}
				k += size
			}
			if k > innerStart && looksLikeCredentialToken(text[innerStart:k]) {
				*spans = append(*spans, redactSpan{innerStart, k})
			}
			i = k
			if i == j {
				i++
			}
			continue
		}
		k := j
		for k < len(text) {
			r, size := utf8.DecodeRuneInString(text[k:])
			if isBareTokenStop(r) {
				break
			}
			k += size
		}
		end := k
		for end > tokenStart {
			last := text[end-1]
			if strings.ContainsRune(".:!?", rune(last)) {
				end--
				continue
			}
			break
		}
		if end > tokenStart && looksLikeCredentialToken(text[tokenStart:end]) {
			*spans = append(*spans, redactSpan{tokenStart, end})
		}
		i = k
		if i == tokenStart {
			i++
		}
	}
}

func findExactSecretSpans(text, scanText, needle string) []redactSpan {
	var spans []redactSpan
	collectShortSecretSpans(&spans, text, scanText, needle)
	return spans
}

func findAuthHeaderSpans(text string) []redactSpan {
	var spans []redactSpan
	collectAuthHeaderSpans(&spans, text)
	return spans
}

func findBareBearerBasicSpans(text string) []redactSpan {
	var spans []redactSpan
	collectBareSchemeSpans(&spans, text)
	return spans
}

func findURLUserinfoSpans(text string) []redactSpan {
	var spans []redactSpan
	collectURLUserinfoSpans(&spans, text)
	return spans
}

func isBareTokenStop(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(",;()[]{}<>\"'`", r)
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

// validURLUserinfo reports whether the text before '@' is a non-empty
// userinfo span. A span crossing a newline is accepted only when the line
// before the break looks like userinfo (or the next line starts with ':') and
// not like a host:port followed by unrelated text.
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
	if strings.HasSuffix(before, ":") || looksLikeHostPort(before) {
		return false
	}
	if strings.HasPrefix(after, ":") {
		return true
	}
	return strings.Contains(before, ":")
}

// collectURLUserinfoSpans collects non-empty authority userinfo in URLs. It
// never looks for '@' across '/', '?' or '#', so a path like
// https://medium.com/@alice/post stays intact. When the first line after the
// scheme already contains '@' or looks like host:port, it never crosses a
// newline to swallow an email on the next line.
func collectURLUserinfoSpans(spans *[]redactSpan, text string) {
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
			if r == '/' || r == '?' || r == '#' || r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' ||
				r == ' ' || r == '\t' || r == '\r' || r == '\\' {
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
			hostAfterAt := auth[at+1:]
			emailLike := crossedNewline && strings.Contains(hostAfterAt, ".") &&
				(j >= len(text) || (text[j] != '/' && text[j] != '?' && text[j] != '#'))
			if ui != "" && !emailLike && validURLUserinfo(ui, crossedNewline) {
				*spans = append(*spans, redactSpan{start, start + at})
			}
		}
		pos = start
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
	return spans
}

// redactNormalized collects all intervals on the normalized text, merges
// overlapping or adjacent intervals and replaces each merged interval once.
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
// secrets, proxy credentials, auth headers, bare credentials and URL userinfo.
func redactSecrets(text, token string) string {
	return redactNormalized(cleanInlineText(text), token)
}

// redactSecretsMultiline normalizes text while keeping line breaks before
// redacting the same secrets as redactSecrets.
func redactSecretsMultiline(text, token string) string {
	return redactNormalized(cleanMultilineText(text), token)
}

func redactSensitiveText(msg, token string) string {
	return redactSecrets(msg, token)
}

func redactedInline(text, token string) string {
	return strings.TrimSpace(redactSecrets(text, token))
}

func redactedMultiline(text, token string) string {
	return strings.TrimSpace(redactSecretsMultiline(text, token))
}

func idContainsSecret(id, token string) bool {
	return id != "" && redactedInline(id, token) != id
}

// keyIDFor keeps ordinary IDs stable in component keys while hashing any ID
// that would otherwise echo a known secret into the view JSON.
func keyIDFor(id, token string) string {
	if !idContainsSecret(id, token) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "h-" + hex.EncodeToString(sum[:16])
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// sanitizeTransportError redacts secrets from a transport error while keeping
// its error chain (errUnavailable, context cancellation and the original error).
func sanitizeTransportError(ctx context.Context, err error, token string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		if err == context.DeadlineExceeded {
			return fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %w: %w", errUnavailable, context.DeadlineExceeded, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		if err == context.Canceled {
			return fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		return fmt.Errorf("%w: %w: %w", errUnavailable, context.Canceled, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
	}
	return fmt.Errorf("%w: %w", errUnavailable, &redactedError{msg: redactSecrets(err.Error(), token), err: err})
}
