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
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	redactedMarker               = "[REDACTED]"
	minCrossSeparatorSecretRunes = 4
	minProxySecretRunes          = 5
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
// (including emoji selectors, Mongolian free variation selectors and the
// combining grapheme joiner) that renders invisibly and could otherwise split
// a secret.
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
// Unicode format (Cf) characters and variation selectors, so a credential
// split by removable characters cannot be reassembled and leak after
// redaction.
func isRemovableFormat(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r) || isInvisibleFormat(r) ||
		unicode.Is(unicode.Cf, r) || isVariationSelector(r)
}

// cleanInlineText removes control characters, BiDi overrides, invisible
// format characters, Unicode format characters and variation selectors,
// turning line breaks and tabs into spaces so a value stays on one line.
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
// format characters, Unicode format characters and variation selectors while
// keeping line breaks for descriptions, comments and the Markdown brief.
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

// addSecretVariantsDepth registers s, its percent-encoded forms and the
// percent-encoded forms of both normalized variants, so an explicit API token
// matches raw, normalized and encoded text.
func addSecretVariantsDepth(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	dst[s] = struct{}{}
	if q := url.QueryEscape(s); q != "" {
		dst[q] = struct{}{}
	}
	if p := url.PathEscape(s); p != "" {
		dst[p] = struct{}{}
	}
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addSecretVariantsDepth(dst, cleaned, depth+1)
		}
	}
}

// proxySecretStrongEnough requires the raw proxy credential, its normalized
// forms and its flattened form to stay at least minProxySecretRunes long in
// both runes and bytes, so a credential such as "pa\u200bss" never registers
// the common word "pass".
func proxySecretStrongEnough(s string) bool {
	if s == "" {
		return false
	}
	flattened := string(flattenSecretRunes(s))
	for _, v := range []string{s, cleanInlineText(s), cleanMultilineText(s), flattened} {
		if v == "" || utf8.RuneCountInString(v) < minProxySecretRunes || len(v) < minProxySecretRunes {
			return false
		}
	}
	return true
}

// addProxySecretVariants registers a proxy credential component and its
// normalized and percent-encoded variants only when each variant stays long
// enough before and after de-formatting.
func addProxySecretVariants(dst map[string]struct{}, s string, depth int) {
	if s == "" || depth > 2 {
		return
	}
	if proxySecretStrongEnough(s) {
		dst[s] = struct{}{}
	}
	for _, encoded := range []string{url.QueryEscape(s), url.PathEscape(s)} {
		if encoded != "" && encoded != s && proxySecretStrongEnough(encoded) {
			dst[encoded] = struct{}{}
		}
	}
	for _, cleaned := range []string{cleanInlineText(s), cleanMultilineText(s)} {
		if cleaned != "" && cleaned != s {
			addProxySecretVariants(dst, cleaned, depth+1)
		}
	}
}

// collectProxyURLSecrets extracts proxy credentials from raw even when the
// proxy URL is malformed or omits a scheme, adding rawUI, auth, user and pass
// components and their variants under the five-rune threshold.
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

// collectKnownSecrets registers the configured Gitea personal access token and
// its raw, normalized and percent-encoded variants, plus any proxy credentials
// from the environment. Proxy components are only registered when every
// variant stays at least five bytes long so short common words cannot be
// redacted by mistake.
func collectKnownSecrets(token string) []string {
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
		redactedMarker, "[REMOVED]", "[***]", "***", "[###]", "[…]", "…",
		"[███]", "■■■", "[□□□]", "□□□", "(□□□)", "[◆◆◆]",
	}
	for _, c := range candidates {
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for _, r := range "■□◆◇○●△▲※★☆§¤¶†‡▣▤▥▦▧▨▩" {
		c := strings.Repeat(string(r), 3)
		if !markerContainsSecret(c, secrets) {
			return c
		}
	}
	for r := rune(0x2500); r < 0x3000; r++ {
		if markerContainsSecret(string(r), secrets) {
			continue
		}
		cand := strings.Repeat(string(r), 3)
		if !markerContainsSecret(cand, secrets) {
			return cand
		}
	}
	return "***"
}

type byteSpan struct {
	start int
	end   int
}

func mergeSpans(spans []byteSpan) []byteSpan {
	if len(spans) == 0 {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	out := make([]byteSpan, 0, len(spans))
	for _, sp := range spans {
		if sp.end <= sp.start {
			continue
		}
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

// looksLikeAuthParamLine reports whether line looks like another scheme
// parameter (key=value or a leading comma).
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
		if !(isSecretWordRune(r) || r == '-') {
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

func isHeaderValueDelimiter(b byte) bool {
	switch b {
	case ',', '}', ']', ')':
		return true
	}
	return false
}

// quotedHeaderValueSpan finds the span of a quoted header value starting at
// valueStart. A closed quoted value ends at its closing quote unless unquoted
// trailing text follows on the same line, in which case the line tail is
// included; an unclosed quoted value stops at a JSON delimiter or the line end.
// The second result reports whether the span reached lineEnd because an
// unclosed quote had no delimiter or closed-quote trailing text ran to the line
// end, so the caller can extend it across folded continuation lines.
func quotedHeaderValueSpan(text string, valueStart, lineEnd int) (byteSpan, bool) {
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
				return byteSpan{start: valueStart, end: lineEnd}, true
			}
			return byteSpan{start: valueStart, end: end}, false
		}
		p++
	}
	end := lineEnd
	for q := valueStart + 1; q < lineEnd; q++ {
		if isHeaderValueDelimiter(text[q]) {
			return byteSpan{start: valueStart, end: q}, false
		}
	}
	return byteSpan{start: valueStart, end: end}, true
}

// collectAuthHeaderSpans redacts the complete value after a colon auth header
// (Authorization, Proxy-Authorization, X-API-Key, X-Auth-Token),
// on the same line or on the next line, covering Bearer, Basic, Digest,
// Negotiate and multi-parameter schemes and folded continuation lines. The
// header name boundary includes '-', so X-Not-Authorization is not a header.
// Quoted values end at their closing quote so JSON fields after them stay
// intact, while unquoted values still cover the rest of the line.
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
			if strings.ContainsAny(valueOnLine, ",=") {
				spanEnd = extendAuthParamsContinuation(text, spanEnd)
			}
		}
		if spanStart < valueLineEnd && (text[spanStart] == '"' || text[spanStart] == '\'') {
			span, extend := quotedHeaderValueSpan(text, spanStart, valueLineEnd)
			if extend {
				span.end = extendFoldedContinuation(text, valueLineEnd)
			}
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

// looksLikeCredentialToken reports whether value after a bare Bearer or Basic
// keyword looks like a credential rather than ordinary prose. A single digit,
// a single '.' or '-', or an ordinary path or filename such as "notes/plan.md",
// "readme_v2.md", "phase1" or "2026-01" is never enough, while base64 padding,
// strong symbols, high-entropy mixed tokens, hex strings and strict
// three-segment base64url JWTs are still recognized.
func looksLikeCredentialToken(value string) bool {
	if len(value) < 6 {
		return false
	}
	hasUpper, hasLower := false, false
	digits, strongSym, weakSym, dots := 0, 0, 0, 0
	var prevClass byte
	caseTransitions := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		var class byte
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
			class = 1
		case c >= 'A' && c <= 'Z':
			hasUpper = true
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
			class = 5
		default:
			return false
		}
		if i > 0 && (class == 1 || class == 2) && (prevClass == 1 || prevClass == 2) && class != prevClass {
			caseTransitions++
		}
		prevClass = class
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
	if digits == len(value) && digits >= 16 {
		return true
	}
	if digits >= 3 && len(value) >= 16 && weakSym <= 1 && (hasUpper || hasLower) {
		return true
	}
	if digits >= 2 && len(value) >= 12 && (hasUpper || hasLower) && weakSym <= 2 && !strings.ContainsAny(value, "./_") {
		return true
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
// bare Bearer, Basic or token keyword without ever swallowing the rest of the
// line.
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
		} else if asciiWordAt(text, i, "token") {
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
				if looksLikeCredentialToken(text[tokenStart+1 : p]) {
					*spans = append(*spans, byteSpan{start: tokenStart, end: p + 1})
				}
				i = p + 1
				continue
			}
			if p > tokenStart+1 && looksLikeCredentialToken(text[tokenStart+1:p]) {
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

// collectKVSpans redacts values of sensitive URL query parameters (key=,
// api_key=, token=, access_token=, password=, secret= and similar). A key is
// only recognized directly after a query boundary (? or &) and must be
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

// redactNormalized collects every redaction interval on the same normalized
// text from independent rules, sorts and merges overlapping or adjacent
// intervals, and replaces each merged interval once with a marker that
// contains none of the known secrets.
func redactNormalized(text, token string) string {
	if text == "" {
		return text
	}
	secrets := collectKnownSecrets(token)
	var spans []byteSpan
	collectSecretSpans(&spans, text, secrets)
	collectAuthHeaderSpans(&spans, text)
	collectBareSchemeSpans(&spans, text)
	collectURLUserinfoSpans(&spans, text)
	collectKVSpans(&spans, text)
	spans = mergeSpans(spans)
	if len(spans) == 0 {
		return text
	}
	marker := chooseRedactionMarker(secrets)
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

// redactSecretPatterns redacts already-normalized text with the single-source
// interval engine.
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

// sanitizeInline normalizes untrusted text to one line and redacts secret
// patterns when no configured token is available.
func sanitizeInline(s string) string {
	return strings.TrimSpace(redactSecrets(s, ""))
}

// sanitizeBody normalizes multiline untrusted text and redacts secret patterns
// when no configured token is available.
func sanitizeBody(s string) string {
	return redactSecretsMultiline(s, "")
}
