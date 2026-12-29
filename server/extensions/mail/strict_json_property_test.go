package mail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

type jsonASTKind int

const (
	jsonASTNull jsonASTKind = iota
	jsonASTBool
	jsonASTNumber
	jsonASTString
	jsonASTArray
	jsonASTObject
)

type jsonASTField struct {
	key string
	val jsonAST
}

type jsonAST struct {
	kind   jsonASTKind
	b      bool
	num    string
	str    string
	elems  []jsonAST
	fields []jsonASTField
}

func (n jsonAST) toAny() any {
	switch n.kind {
	case jsonASTNull:
		return nil
	case jsonASTBool:
		return n.b
	case jsonASTNumber:
		return json.Number(n.num)
	case jsonASTString:
		return n.str
	case jsonASTArray:
		out := make([]any, len(n.elems))
		for i, e := range n.elems {
			out[i] = e.toAny()
		}
		return out
	case jsonASTObject:
		out := make(map[string]any, len(n.fields))
		for _, f := range n.fields {
			out[f.key] = f.val.toAny()
		}
		return out
	default:
		return nil
	}
}

var (
	strictJSONWhitespace = []string{"", " ", "\t", "\n", "\r\n", "  \t\n "}
	strictJSONKeyPool    = []string{
		"a", "b", "c", "d", "id", "uid", "seen", "key", "name", "text",
		"alpha", "beta", "gamma", "delta", "items", "nested", "value",
		"k0", "k1", "k2", "k3", "k4",
		"quote\"key", "slash\\key", "line\nkey", "tab\tkey",
		"caf\u00e9", "\u03b1lpha", "\u0430bc", "emoji\U0001f600",
	}
	strictJSONNumbers = []string{
		"0", "-0", "1", "-1", "42", "4294967295",
		"9007199254740992", "9007199254740993",
		"9223372036854775807", "-9223372036854775808",
		"18446744073709551615",
		"123456789012345678901234567890",
		"0.1", "0.000001", "-0.0", "1e10", "1.25e-5", "3.14159265358979323846",
	}
	strictJSONFoldPairs = [][2]string{
		{"uid", "UID"},
		{"seen", "Seen"},
		{"seen", "\u017feen"},
		{"S", "\u017f"},
		{"key", "\u212aey"},
		{"k", "\u212a"},
		{"\u00c9", "\u00e9"},
		{"\u03a3", "\u03c3"},
		{"\u03c3", "\u03c2"},
		{"\u0410", "\u0430"},
		{"\U00010400", "\U00010428"},
	}
	strictJSONTrailingTokens = []string{
		"{}", "[]", "0", "123", `"extra"`, "true", "false", "null", "garbage",
	}
)

func drawStrictJSONNumber(rt *rapid.T, label string) string {
	switch rapid.IntRange(0, 3).Draw(rt, label+"_mode") {
	case 0:
		return rapid.SampledFrom(strictJSONNumbers).Draw(rt, label+"_preset")
	case 1:
		return strconv.FormatInt(rapid.Int64().Draw(rt, label+"_i64"), 10)
	case 2:
		return strconv.FormatUint(rapid.Uint64().Draw(rt, label+"_u64"), 10)
	default:
		neg := ""
		if rapid.Bool().Draw(rt, label+"_neg") {
			neg = "-"
		}
		whole := rapid.Uint64Range(0, 999999999999).Draw(rt, label+"_whole")
		frac := rapid.Uint64Range(0, 999999).Draw(rt, label+"_frac")
		exp := rapid.IntRange(-20, 20).Draw(rt, label+"_exp")
		return fmt.Sprintf("%s%d.%de%d", neg, whole, frac, exp)
	}
}

func drawStrictJSONString(rt *rapid.T, label string) string {
	switch rapid.IntRange(0, 3).Draw(rt, label+"_mode") {
	case 0:
		return rapid.SampledFrom([]string{
			"", "hello", "quote\"here", "back\\slash", "ctrl\n\r\t\b\f\x00end",
			"html<tag>&amp;>ok", "slash/path",
			"latin\u00e9", "long\u017fs", "kelvin\u212a", "sigma\u03a3\u03c3\u03c2",
			"rocket\U0001f680", "deseret\U00010400",
		}).Draw(rt, label+"_sample")
	case 1:
		return rapid.StringMatching(`[A-Za-z0-9 _./:@-]{0,16}`).Draw(rt, label+"_ascii")
	case 2:
		return rapid.StringN(0, 12, -1).Draw(rt, label+"_utf8")
	default:
		return fmt.Sprintf("v-%d-%s",
			rapid.IntRange(-999, 999).Draw(rt, label+"_n"),
			rapid.SampledFrom([]string{"a\"b", "c\\d", "e\nf", "\u017f", "\u212a", "\U0001f600"}).Draw(rt, label+"_sfx"))
	}
}

func drawJSONAST(rt *rapid.T, depth int, allowNull, foldDistinctKeys bool) jsonAST {
	if depth <= 0 {
		minKind := 0
		if !allowNull {
			minKind = 1
		}
		switch rapid.IntRange(minKind, 3).Draw(rt, "leaf") {
		case 0:
			return jsonAST{kind: jsonASTNull}
		case 1:
			return jsonAST{kind: jsonASTBool, b: rapid.Bool().Draw(rt, "bool")}
		case 2:
			return jsonAST{kind: jsonASTNumber, num: drawStrictJSONNumber(rt, "num")}
		default:
			return jsonAST{kind: jsonASTString, str: drawStrictJSONString(rt, "str")}
		}
	}
	minKind := 0
	if !allowNull {
		minKind = 1
	}
	switch rapid.IntRange(minKind, 5).Draw(rt, "node") {
	case 0:
		return jsonAST{kind: jsonASTNull}
	case 1:
		return jsonAST{kind: jsonASTBool, b: rapid.Bool().Draw(rt, "bool")}
	case 2:
		return jsonAST{kind: jsonASTNumber, num: drawStrictJSONNumber(rt, "num")}
	case 3:
		return jsonAST{kind: jsonASTString, str: drawStrictJSONString(rt, "str")}
	case 4:
		n := rapid.IntRange(0, 4).Draw(rt, "arr_len")
		elems := make([]jsonAST, n)
		for i := range n {
			elems[i] = drawJSONAST(rt, depth-1, true, foldDistinctKeys)
		}
		return jsonAST{kind: jsonASTArray, elems: elems}
	default:
		n := rapid.IntRange(0, 4).Draw(rt, "obj_len")
		seen := make(map[string]struct{}, n)
		seenFold := make(map[string]struct{}, n)
		fields := make([]jsonASTField, 0, n)
		for range n {
			key := rapid.SampledFrom(strictJSONKeyPool).Draw(rt, "key")
			if _, ok := seen[key]; ok {
				continue
			}
			folded := foldJSONKey(key)
			if foldDistinctKeys {
				if _, ok := seenFold[folded]; ok {
					continue
				}
			}
			seen[key] = struct{}{}
			seenFold[folded] = struct{}{}
			fields = append(fields, jsonASTField{
				key: key,
				val: drawJSONAST(rt, depth-1, true, foldDistinctKeys),
			})
		}
		return jsonAST{kind: jsonASTObject, fields: fields}
	}
}

func encodeJSONStringWithEscapes(s string, escapeMask uint64) string {
	var b strings.Builder
	b.WriteByte('"')
	idx := uint(0)
	for _, r := range s {
		forceEscape := (escapeMask & (1 << (idx % 64))) != 0
		idx++
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(&b, `\u%04x`, r)
		case forceEscape && r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		case forceEscape && r > 0xffff:
			// Encode supplementary-plane rune as UTF-16 surrogate pair.
			u := r - 0x10000
			hi := 0xd800 + (u >> 10)
			lo := 0xdc00 + (u & 0x3ff)
			fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func renderJSONAST(rt *rapid.T, n jsonAST, tag string) string {
	ws := func(name string) string {
		return rapid.SampledFrom(strictJSONWhitespace).Draw(rt, tag+"_"+name)
	}
	var b strings.Builder
	b.WriteString(ws("pre"))
	switch n.kind {
	case jsonASTNull:
		b.WriteString("null")
	case jsonASTBool:
		if n.b {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case jsonASTNumber:
		b.WriteString(n.num)
	case jsonASTString:
		mask := rapid.Uint64().Draw(rt, tag+"_smask")
		b.WriteString(encodeJSONStringWithEscapes(n.str, mask))
	case jsonASTArray:
		b.WriteByte('[')
		b.WriteString(ws("aopen"))
		for i, elem := range n.elems {
			if i > 0 {
				b.WriteString(ws("acomma_pre"))
				b.WriteByte(',')
			}
			b.WriteString(renderJSONAST(rt, elem, fmt.Sprintf("%s_e%d", tag, i)))
		}
		b.WriteString(ws("aclose"))
		b.WriteByte(']')
	case jsonASTObject:
		order := make([]int, len(n.fields))
		for i := range order {
			order[i] = i
		}
		for i := len(order) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("%s_swap%d", tag, i))
			order[i], order[j] = order[j], order[i]
		}
		b.WriteByte('{')
		b.WriteString(ws("oopen"))
		for pos, idx := range order {
			if pos > 0 {
				b.WriteString(ws("ocomma_pre"))
				b.WriteByte(',')
			}
			f := n.fields[idx]
			b.WriteString(ws("kpre"))
			mask := rapid.Uint64().Draw(rt, fmt.Sprintf("%s_kmask%d", tag, pos))
			b.WriteString(encodeJSONStringWithEscapes(f.key, mask))
			b.WriteString(ws("colon_pre"))
			b.WriteByte(':')
			b.WriteString(renderJSONAST(rt, f.val, fmt.Sprintf("%s_v%d", tag, pos)))
		}
		b.WriteString(ws("oclose"))
		b.WriteByte('}')
	}
	b.WriteString(ws("post"))
	return b.String()
}

func decodeUseNumber(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func buildNestedContainers(depth int, pattern int) []byte {
	var open, closeBuf strings.Builder
	for i := range depth {
		useObj := false
		switch pattern {
		case 0:
			useObj = false
		case 1:
			useObj = true
		default:
			useObj = (i % 2) == 0
		}
		if useObj {
			open.WriteString(`{"a":`)
		} else {
			open.WriteByte('[')
		}
	}
	for i := depth - 1; i >= 0; i-- {
		useObj := false
		switch pattern {
		case 0:
			useObj = false
		case 1:
			useObj = true
		default:
			useObj = (i % 2) == 0
		}
		if useObj {
			closeBuf.WriteByte('}')
		} else {
			closeBuf.WriteByte(']')
		}
	}
	return []byte(open.String() + "1" + closeBuf.String())
}

func buildTokenArray(tokenCount int) []byte {
	// "[" + N zeros + "]" produces N + 2 JSON tokens.
	elems := tokenCount - 2
	var b bytes.Buffer
	b.Grow(elems*2 + 2)
	b.WriteByte('[')
	for i := range elems {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('0')
	}
	b.WriteByte(']')
	return b.Bytes()
}

// TestStrictJSONDeterministicEdgeCases verifies concrete boundary scenarios unconditionally,
// independent of -short or -rapid.checks flags.
func TestStrictJSONDeterministicEdgeCases(t *testing.T) {
	t.Run("exact_and_escaped_duplicate_keys", func(t *testing.T) {
		dups := []struct {
			name string
			raw  string
		}{
			{"top_level", `{"a":1,"a":2}`},
			{"nested_object", `{"outer":{"k":"x","k":"y"}}`},
			{"array_element", `[{"k":1},{"k":2,"k":3}]`},
			{"unicode_escape_ascii", `{"id":1,"\u0069d":2}`},
			{"surrogate_pair_escape", "{\"emoji\U0001f600\":1,\"emoji\\uD83D\\uDE00\":2}"},
			{"after_container_value", `{"arr":[1,2],"arr":[3]}`},
			{"after_nested_null", `{"n":null,"n":true}`},
		}
		for _, tc := range dups {
			if err := DecodeStrictJSONFold([]byte(tc.raw), nil, false, false); err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("%s: DecodeStrictJSONFold(fold=false) err = %v, want duplicate JSON key", tc.name, err)
			}
			if err := DecodeStrictJSONFold([]byte(tc.raw), nil, true, true); err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("%s: DecodeStrictJSONFold(fold=true) err = %v, want duplicate JSON key", tc.name, err)
			}
			if _, err := CanonicalJSON([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("%s: CanonicalJSON err = %v, want duplicate JSON key", tc.name, err)
			}
		}
	})

	t.Run("unicode_simplefold_pairs", func(t *testing.T) {
		for _, pair := range strictJSONFoldPairs {
			a, b := pair[0], pair[1]
			if !strings.EqualFold(a, b) {
				t.Fatalf("test table pair (%q, %q) is not EqualFold", a, b)
			}
			if foldJSONKey(a) != foldJSONKey(b) {
				t.Fatalf("foldJSONKey(%q)=%q != foldJSONKey(%q)=%q", a, foldJSONKey(a), b, foldJSONKey(b))
			}
			if foldJSONKey(foldJSONKey(a)) != foldJSONKey(a) {
				t.Fatalf("foldJSONKey not idempotent for %q", a)
			}
			for _, wrap := range []bool{false, true} {
				raw := fmt.Sprintf(`{%s:1,%s:2}`, encodeJSONStringWithEscapes(a, 0), encodeJSONStringWithEscapes(b, ^uint64(0)))
				if wrap {
					raw = fmt.Sprintf(`{"nested":[%s]}`, raw)
				}
				if err := DecodeStrictJSONFold([]byte(raw), nil, false, true); err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
					t.Fatalf("pair (%q,%q) wrap=%v fold=true err = %v, want duplicate JSON key", a, b, wrap, err)
				}
				if err := DecodeStrictJSONFold([]byte(raw), nil, false, false); err != nil {
					t.Fatalf("pair (%q,%q) wrap=%v fold=false unexpected err = %v", a, b, wrap, err)
				}
				canon, err := CanonicalJSON([]byte(raw))
				if err != nil {
					t.Fatalf("pair (%q,%q) wrap=%v CanonicalJSON err = %v", a, b, wrap, err)
				}
				canon2, err := CanonicalJSON(canon)
				if err != nil || !bytes.Equal(canon, canon2) {
					t.Fatalf("pair (%q,%q) CanonicalJSON not idempotent: %s vs %s (%v)", a, b, canon, canon2, err)
				}
			}
		}
	})

	t.Run("depth_boundary", func(t *testing.T) {
		for pattern := range 3 {
			atLimit := buildNestedContainers(maxStrictJSONDepth, pattern)
			if err := DecodeStrictJSON(atLimit, nil, true); err != nil {
				t.Fatalf("pattern=%d exact depth %d rejected: %v", pattern, maxStrictJSONDepth, err)
			}
			if _, err := CanonicalJSON(atLimit); err != nil {
				t.Fatalf("pattern=%d exact depth %d CanonicalJSON rejected: %v", pattern, maxStrictJSONDepth, err)
			}
			overLimit := buildNestedContainers(maxStrictJSONDepth+1, pattern)
			if err := DecodeStrictJSON(overLimit, nil, true); err == nil || !strings.Contains(err.Error(), "depth") {
				t.Fatalf("pattern=%d over depth %d err = %v, want depth error", pattern, maxStrictJSONDepth+1, err)
			}
			if _, err := CanonicalJSON(overLimit); err == nil || !strings.Contains(err.Error(), "depth") {
				t.Fatalf("pattern=%d over depth %d CanonicalJSON err = %v, want depth error", pattern, maxStrictJSONDepth+1, err)
			}
		}
	})

	t.Run("token_limit_boundary", func(t *testing.T) {
		exact := buildTokenArray(maxStrictJSONTokens)
		if err := DecodeStrictJSON(exact, nil, false); err != nil {
			t.Fatalf("exact token count %d rejected: %v", maxStrictJSONTokens, err)
		}
		if _, err := CanonicalJSON(exact); err != nil {
			t.Fatalf("exact token count %d CanonicalJSON rejected: %v", maxStrictJSONTokens, err)
		}
		over := buildTokenArray(maxStrictJSONTokens + 1)
		if err := DecodeStrictJSON(over, nil, false); err == nil || !strings.Contains(err.Error(), "token limit") {
			t.Fatalf("token count %d err = %v, want token limit", maxStrictJSONTokens+1, err)
		}
		if _, err := CanonicalJSON(over); err == nil || !strings.Contains(err.Error(), "token limit") {
			t.Fatalf("token count %d CanonicalJSON err = %v, want token limit", maxStrictJSONTokens+1, err)
		}
	})

	t.Run("canonical_size_boundary", func(t *testing.T) {
		exact := make([]byte, maxCanonicalBytes)
		exact[0] = '"'
		for i := 1; i < maxCanonicalBytes-1; i++ {
			exact[i] = 'a'
		}
		exact[maxCanonicalBytes-1] = '"'
		out, err := CanonicalJSON(exact)
		if err != nil || !bytes.Equal(out, exact) {
			t.Fatalf("exact maxCanonicalBytes err=%v len=%d", err, len(out))
		}
		over := make([]byte, maxCanonicalBytes+1)
		over[0] = '"'
		for i := 1; i < maxCanonicalBytes; i++ {
			over[i] = 'a'
		}
		over[maxCanonicalBytes] = '"'
		if _, err := CanonicalJSON(over); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("over maxCanonicalBytes err = %v, want too large", err)
		}
	})

	t.Run("number_fidelity", func(t *testing.T) {
		for _, num := range strictJSONNumbers {
			raw := []byte(`{"n":` + num + `}`)
			canon, err := CanonicalJSON(raw)
			if err != nil {
				t.Fatalf("CanonicalJSON(%s) err = %v", raw, err)
			}
			want := `{"n":` + num + `}`
			if string(canon) != want {
				t.Fatalf("CanonicalJSON(%s) = %s, want %s", raw, canon, want)
			}
		}
	})

	t.Run("nested_and_escaped_valid_cases", func(t *testing.T) {
		valid := []string{
			`{"a":{"a":1},"b":[{"a":2},{"a":null}]}`,
			`{"esc":"quote\"slash\\ctrl\b\f\n\r\t\u0000","sur":"\uD83D\uDE80"}`,
			`[true,false,null,0,-0,{"k":"v"}]`,
			`"plain string"`,
			`42`,
			`false`,
		}
		for _, raw := range valid {
			if err := DecodeStrictJSON([]byte(raw), nil, true); err != nil {
				t.Fatalf("valid %s rejected by DecodeStrictJSON: %v", raw, err)
			}
			canon, err := CanonicalJSON([]byte(raw))
			if err != nil {
				t.Fatalf("valid %s rejected by CanonicalJSON: %v", raw, err)
			}
			canon2, err := CanonicalJSON(canon)
			if err != nil || !bytes.Equal(canon, canon2) {
				t.Fatalf("valid %s CanonicalJSON not idempotent: %s vs %s (%v)", raw, canon, canon2, err)
			}
		}
	})

	t.Run("malformed_variants", func(t *testing.T) {
		malformed := []string{
			"",
			"   \t\r\n ",
			"null",
			"  null\n",
			"{}{}",
			`{"a":1} 0`,
			`{"a":1} true`,
			`{"a":1} nope`,
			`{"a":1,}`,
			`[1,2,]`,
			`{"a":}`,
			`{"a"`,
			`[1,2`,
			`"unclosed`,
			`{1:2}`,
			`{null:1}`,
			`}`,
			`]`,
			`NaN`,
			`Infinity`,
			`undefined`,
			`"\x41"`,
			"{\"a\":\"raw\nnewline\"}",
			`{"a":01}`,
			`{"a":+}`,
		}
		for _, raw := range malformed {
			if err := DecodeStrictJSONFold([]byte(raw), nil, false, false); err == nil {
				t.Fatalf("malformed %q accepted by DecodeStrictJSONFold(fold=false)", raw)
			}
			if err := DecodeStrictJSONFold([]byte(raw), nil, true, true); err == nil {
				t.Fatalf("malformed %q accepted by DecodeStrictJSONFold(fold=true)", raw)
			}
			if _, err := CanonicalJSON([]byte(raw)); err == nil {
				t.Fatalf("malformed %q accepted by CanonicalJSON", raw)
			}
		}
	})
}

func TestFoldJSONKeyRapidProperties(t *testing.T) {
	runes := []rune{
		'a', 'A', 'z', 'Z', 's', 'S', '\u017f', 'k', 'K', '\u212a',
		'0', '_', '-', '\u00c9', '\u00e9', '\u03a3', '\u03c3', '\u03c2',
		'\u0410', '\u0430', '\U00010400', '\U00010428', '\U0001f600',
	}
	drawWord := func(rt *rapid.T, label string) string {
		if rapid.Bool().Draw(rt, label+"_raw_utf8") {
			return rapid.StringN(0, 16, -1).Draw(rt, label+"_utf8")
		}
		n := rapid.IntRange(0, 12).Draw(rt, label+"_len")
		var b strings.Builder
		for i := range n {
			b.WriteRune(rapid.SampledFrom(runes).Draw(rt, fmt.Sprintf("%s_r%d", label, i)))
		}
		return b.String()
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := drawWord(rt, "a")
		fa := foldJSONKey(a)

		// Idempotence and UTF-8 validity.
		if utf8.ValidString(a) && !utf8.ValidString(fa) {
			rt.Fatalf("foldJSONKey produced invalid UTF-8 for %q: %q", a, fa)
		}
		if foldJSONKey(fa) != fa {
			rt.Fatalf("foldJSONKey not idempotent: fold(%q)=%q, fold^2=%q", a, fa, foldJSONKey(fa))
		}

		// Walking SimpleFold on every rune preserves foldJSONKey and EqualFold.
		var foldedMut strings.Builder
		for i, r := range a {
			steps := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("step_%d", i))
			cur := r
			for range steps {
				cur = unicode.SimpleFold(cur)
			}
			foldedMut.WriteRune(cur)
		}
		mut := foldedMut.String()
		if utf8.ValidString(a) {
			if !strings.EqualFold(a, mut) {
				rt.Fatalf("SimpleFold mutation %q not EqualFold to %q", mut, a)
			}
			if foldJSONKey(mut) != fa {
				rt.Fatalf("foldJSONKey mismatch for SimpleFold mutation: fold(%q)=%q != fold(%q)=%q", mut, foldJSONKey(mut), a, fa)
			}
		}

		// Equivalence with strings.EqualFold across arbitrary pairs.
		b := drawWord(rt, "b")
		if utf8.ValidString(a) && utf8.ValidString(b) {
			gotEq := foldJSONKey(a) == foldJSONKey(b)
			wantEq := strings.EqualFold(a, b)
			if gotEq != wantEq {
				rt.Fatalf("foldJSONKey equivalence mismatch for (%q, %q): foldEq=%v EqualFold=%v (fa=%q fb=%q)",
					a, b, gotEq, wantEq, fa, foldJSONKey(b))
			}
		}
	})
}

func TestStrictJSONCanonicalAndDuplicateRapidProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ast := drawJSONAST(rt, 3, false, true)
		rawA := []byte(renderJSONAST(rt, ast, "a"))
		rawB := []byte(renderJSONAST(rt, ast, "b"))

		// Valid unique-key JSON passes strict validation in both fold modes.
		if err := DecodeStrictJSONFold(rawA, nil, false, false); err != nil {
			rt.Fatalf("valid rawA rejected (fold=false): %v\nraw=%s", err, rawA)
		}
		if err := DecodeStrictJSONFold(rawA, nil, true, true); err != nil {
			rt.Fatalf("valid rawA rejected (fold=true): %v\nraw=%s", err, rawA)
		}

		// CanonicalJSON is invariant under key order, whitespace, and string escaping, and is idempotent.
		canonA, err := CanonicalJSON(rawA)
		if err != nil {
			rt.Fatalf("CanonicalJSON(rawA) failed: %v\nraw=%s", err, rawA)
		}
		canonB, err := CanonicalJSON(rawB)
		if err != nil {
			rt.Fatalf("CanonicalJSON(rawB) failed: %v\nraw=%s", err, rawB)
		}
		if !bytes.Equal(canonA, canonB) {
			rt.Fatalf("CanonicalJSON permutation mismatch:\n rawA=%s\n rawB=%s\n canonA=%s\n canonB=%s", rawA, rawB, canonA, canonB)
		}
		canonAgain, err := CanonicalJSON(canonA)
		if err != nil || !bytes.Equal(canonA, canonAgain) {
			rt.Fatalf("CanonicalJSON not idempotent: %s -> %s (%v)", canonA, canonAgain, err)
		}

		// Semantic round-trip preserves exact json.Number tokens, strings, bools, nulls, arrays, and objects.
		decoded, err := decodeUseNumber(canonA)
		if err != nil {
			rt.Fatalf("decodeUseNumber(canonA) failed: %v", err)
		}
		if !reflect.DeepEqual(decoded, ast.toAny()) {
			rt.Fatalf("round-trip semantic mismatch:\n got=%#v\nwant=%#v\ncanon=%s", decoded, ast.toAny(), canonA)
		}

		// Injecting an exact or escaped duplicate key at a random nesting depth is always rejected.
		dupKey := rapid.SampledFrom(strictJSONKeyPool).Draw(rt, "dup_key")
		escMask := rapid.Uint64().Draw(rt, "dup_mask")
		dupVal := renderJSONAST(rt, drawJSONAST(rt, 1, true, true), "dup_val")
		dupObj := fmt.Sprintf(`{%s:%s,%s:%s}`,
			encodeJSONStringWithEscapes(dupKey, 0), dupVal,
			encodeJSONStringWithEscapes(dupKey, escMask), string(canonA))
		switch rapid.IntRange(0, 2).Draw(rt, "dup_wrap") {
		case 1:
			dupObj = fmt.Sprintf(`{"outer":%s}`, dupObj)
		case 2:
			dupObj = fmt.Sprintf(`[{"ok":1},%s]`, dupObj)
		}
		if err := DecodeStrictJSONFold([]byte(dupObj), nil, false, false); err == nil {
			rt.Fatalf("duplicate key accepted (fold=false): %s", dupObj)
		}
		if err := DecodeStrictJSONFold([]byte(dupObj), nil, true, true); err == nil {
			rt.Fatalf("duplicate key accepted (fold=true): %s", dupObj)
		}
		if _, err := CanonicalJSON([]byte(dupObj)); err == nil {
			rt.Fatalf("duplicate key accepted by CanonicalJSON: %s", dupObj)
		}

		// Injecting a Unicode SimpleFold colliding pair (distinct literal keys) is rejected only when foldKeys=true.
		pair := rapid.SampledFrom(strictJSONFoldPairs).Draw(rt, "fold_pair")
		foldMask := rapid.Uint64().Draw(rt, "fold_mask")
		foldObj := fmt.Sprintf(`{%s:%s,%s:%s}`,
			encodeJSONStringWithEscapes(pair[0], 0), dupVal,
			encodeJSONStringWithEscapes(pair[1], foldMask), string(canonA))
		if rapid.Bool().Draw(rt, "fold_nested") {
			foldObj = fmt.Sprintf(`{"wrap":[%s]}`, foldObj)
		}
		if err := DecodeStrictJSONFold([]byte(foldObj), nil, false, true); err == nil {
			rt.Fatalf("fold-colliding keys accepted (fold=true): %s", foldObj)
		}
		if err := DecodeStrictJSONFold([]byte(foldObj), nil, false, false); err != nil {
			rt.Fatalf("distinct-literal fold pair rejected (fold=false): %v\nraw=%s", err, foldObj)
		}
		if _, err := CanonicalJSON([]byte(foldObj)); err != nil {
			rt.Fatalf("distinct-literal fold pair rejected by CanonicalJSON: %v\nraw=%s", err, foldObj)
		}

		// Trailing token after any valid JSON value is always rejected.
		tail := rapid.SampledFrom(strictJSONTrailingTokens).Draw(rt, "tail")
		withTail := append(append([]byte{}, rawA...), ' ')
		withTail = append(withTail, tail...)
		if err := DecodeStrictJSONFold(withTail, nil, false, false); err == nil {
			rt.Fatalf("trailing token %q accepted: %s", tail, withTail)
		}
		if _, err := CanonicalJSON(withTail); err == nil {
			rt.Fatalf("trailing token %q accepted by CanonicalJSON: %s", tail, withTail)
		}
	})
}

func TestStrictJSONArrayOrderSensitivityRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := drawJSONAST(rt, 2, true, true)
		b := drawJSONAST(rt, 2, true, true)
		ca, err := CanonicalJSON([]byte(renderJSONAST(rt, jsonAST{kind: jsonASTArray, elems: []jsonAST{a, b}}, "ab")))
		if err != nil {
			rt.Fatalf("CanonicalJSON([a,b]) err = %v", err)
		}
		cb, err := CanonicalJSON([]byte(renderJSONAST(rt, jsonAST{kind: jsonASTArray, elems: []jsonAST{b, a}}, "ba")))
		if err != nil {
			rt.Fatalf("CanonicalJSON([b,a]) err = %v", err)
		}
		same := reflect.DeepEqual(a.toAny(), b.toAny())
		if same && !bytes.Equal(ca, cb) {
			rt.Fatalf("equal elements yielded different canonical arrays: %s vs %s", ca, cb)
		}
		if !same && bytes.Equal(ca, cb) {
			rt.Fatalf("distinct array order collapsed to identical canonical bytes: %s", ca)
		}
	})
}

func TestStrictJSONDepthAndMalformedRapidProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pattern := rapid.IntRange(0, 2).Draw(rt, "pattern")
		under := rapid.IntRange(1, maxStrictJSONDepth).Draw(rt, "depth_under")
		over := maxStrictJSONDepth + rapid.IntRange(1, 16).Draw(rt, "depth_over")

		okRaw := buildNestedContainers(under, pattern)
		if err := DecodeStrictJSON(okRaw, nil, true); err != nil {
			rt.Fatalf("depth %d (pattern %d) rejected: %v", under, pattern, err)
		}
		if _, err := CanonicalJSON(okRaw); err != nil {
			rt.Fatalf("depth %d (pattern %d) CanonicalJSON rejected: %v", under, pattern, err)
		}

		badRaw := buildNestedContainers(over, pattern)
		if err := DecodeStrictJSON(badRaw, nil, true); err == nil || !strings.Contains(err.Error(), "depth") {
			rt.Fatalf("depth %d (pattern %d) err = %v, want depth error", over, pattern, err)
		}
		if _, err := CanonicalJSON(badRaw); err == nil || !strings.Contains(err.Error(), "depth") {
			rt.Fatalf("depth %d (pattern %d) CanonicalJSON err = %v, want depth error", over, pattern, err)
		}

		// Arbitrary byte slices must never panic and must satisfy soundness invariants.
		rawBytes := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(rt, "raw_bytes")
		errFold := DecodeStrictJSONFold(rawBytes, nil, false, true)
		errExact := DecodeStrictJSONFold(rawBytes, nil, false, false)
		canon, errCanon := CanonicalJSON(rawBytes)

		if errFold == nil && errExact != nil {
			rt.Fatalf("fold=true accepted bytes that fold=false rejected: %q (%v)", rawBytes, errExact)
		}
		if errCanon == nil {
			if errExact != nil {
				rt.Fatalf("CanonicalJSON accepted bytes that validateStrictJSON rejected: %q (%v)", rawBytes, errExact)
			}
			if !json.Valid(canon) {
				rt.Fatalf("CanonicalJSON returned invalid JSON: %q", canon)
			}
			if bytes.Equal(bytes.TrimSpace(rawBytes), []byte("null")) {
				rt.Fatalf("CanonicalJSON accepted top-level null: %q", rawBytes)
			}
			canon2, err := CanonicalJSON(canon)
			if err != nil || !bytes.Equal(canon, canon2) {
				rt.Fatalf("CanonicalJSON not idempotent on arbitrary bytes: %q -> %q (%v)", canon, canon2, err)
			}
		}

		// Truncated container prefix is always rejected.
		ast := jsonAST{
			kind: jsonASTObject,
			fields: []jsonASTField{
				{key: "a", val: drawJSONAST(rt, 1, true, true)},
				{key: "b", val: drawJSONAST(rt, 1, true, true)},
			},
		}
		validObj := []byte(renderJSONAST(rt, ast, "trunc"))
		trimmed := bytes.TrimSpace(validObj)
		if len(trimmed) > 1 {
			cut := rapid.IntRange(1, len(trimmed)-1).Draw(rt, "cut")
			prefix := trimmed[:cut]
			if err := DecodeStrictJSONFold(prefix, nil, false, false); err == nil {
				rt.Fatalf("truncated object prefix accepted: %q", prefix)
			}
			if _, err := CanonicalJSON(prefix); err == nil {
				rt.Fatalf("truncated object prefix accepted by CanonicalJSON: %q", prefix)
			}
		}
	})
}

func TestDecodeStrictJSONStructUnknownAndFoldRapidProperties(t *testing.T) {
	type target struct {
		AccountID   string          `json:"account_id"`
		UID         uint32          `json:"uid"`
		UIDValidity uint32          `json:"uid_validity,omitempty"`
		Seen        *bool           `json:"seen,omitempty"`
		Raw         json.RawMessage `json:"raw,omitempty"`
	}

	rapid.Check(t, func(rt *rapid.T) {
		acc := rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "acc")
		uid := rapid.Uint32Range(1, 1_000_000).Draw(rt, "uid")
		validity := rapid.Uint32Range(0, 1_000_000).Draw(rt, "validity")
		seen := rapid.Bool().Draw(rt, "seen")
		rawInner := drawJSONAST(rt, 1, false, true)
		rawInnerBytes, err := CanonicalJSON([]byte(renderJSONAST(rt, rawInner, "inner")))
		if err != nil {
			rt.Fatalf("inner canonical failed: %v", err)
		}

		fields := []struct {
			k string
			v string
		}{
			{"account_id", encodeJSONStringWithEscapes(acc, rapid.Uint64().Draw(rt, "acc_mask"))},
			{"uid", strconv.FormatUint(uint64(uid), 10)},
			{"uid_validity", strconv.FormatUint(uint64(validity), 10)},
			{"seen", strconv.FormatBool(seen)},
			{"raw", string(rawInnerBytes)},
		}
		// Shuffle field order.
		for i := len(fields) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("fswap_%d", i))
			fields[i], fields[j] = fields[j], fields[i]
		}
		var parts []string
		for i, f := range fields {
			kmask := rapid.Uint64().Draw(rt, fmt.Sprintf("km_%d", i))
			parts = append(parts, encodeJSONStringWithEscapes(f.k, kmask)+":"+f.v)
		}
		validRaw := []byte("{" + strings.Join(parts, ",") + "}")

		var got target
		if err := DecodeStrictJSON(validRaw, &got, true); err != nil {
			rt.Fatalf("valid struct payload rejected: %v\nraw=%s", err, validRaw)
		}
		if got.AccountID != acc || got.UID != uid || got.UIDValidity != validity || got.Seen == nil || *got.Seen != seen {
			rt.Fatalf("decoded struct mismatch: got=%+v want acc=%q uid=%d validity=%d seen=%v", got, acc, uid, validity, seen)
		}

		// Adding an unknown field fails when disallowUnknown=true, succeeds when disallowUnknown=false.
		unknownKey := "extra_" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "unk")
		unkParts := append(append([]string(nil), parts...), encodeJSONStringWithEscapes(unknownKey, 0)+":1")
		withUnknown := []byte("{" + strings.Join(unkParts, ",") + "}")
		var dstStrict target
		if err := DecodeStrictJSONFold(withUnknown, &dstStrict, true, true); err == nil {
			rt.Fatalf("unknown field %q accepted with disallowUnknown=true", unknownKey)
		}
		var dstLoose target
		if err := DecodeStrictJSONFold(withUnknown, &dstLoose, false, true); err != nil {
			rt.Fatalf("unknown field %q rejected with disallowUnknown=false: %v", unknownKey, err)
		}
		if dstLoose.AccountID != acc || dstLoose.UID != uid {
			rt.Fatalf("loose decode mismatch: %+v", dstLoose)
		}

		// Adding a SimpleFold-colliding variant of a known field fails whenever foldKeys=true.
		foldKey := rapid.SampledFrom([]string{"UID", "Seen", "\u017feen", "Account_ID"}).Draw(rt, "fold_known")
		foldVal := "1"
		if foldKey == "Seen" || foldKey == "\u017feen" {
			foldVal = "false"
		} else if foldKey == "Account_ID" {
			foldVal = `"other"`
		}
		foldParts := append(append([]string(nil), parts...), encodeJSONStringWithEscapes(foldKey, rapid.Uint64().Draw(rt, "fk_mask"))+":"+foldVal)
		withFold := []byte("{" + strings.Join(foldParts, ",") + "}")
		var dstFold target
		if err := DecodeStrictJSONFold(withFold, &dstFold, false, true); err == nil {
			rt.Fatalf("fold-colliding field %q accepted with foldKeys=true", foldKey)
		}
	})
}
