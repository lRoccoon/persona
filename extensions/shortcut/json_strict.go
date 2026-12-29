package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode"
)

const maxJSONDepth = 64

type strictJSONOptions struct {
	allowUnknown    bool
	exactStructKeys bool
	mapTopLevel     bool
}

// foldKey maps each rune to the smallest code point in its unicode.SimpleFold
// equivalence orbit so any two keys that encoding/json considers equivalent
// (including ASCII case, U+017F long s, and U+212A Kelvin sign) collide.
func foldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

func decodeStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("expected JSON object")
	}
	if err := inspectStrictJSONObject(trimmed, out, opts); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if !opts.allowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func inspectStrictJSONObject(raw []byte, out any, opts strictJSONOptions) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("expected JSON object")
	}

	var exactAllowed map[string]struct{}
	var foldedAllowed map[string]string
	var elemExact map[string]struct{}
	var elemFolded map[string]string
	if opts.exactStructKeys {
		if opts.mapTopLevel {
			elemExact, elemFolded = structFieldTagSets(mapValueType(out))
		} else {
			exactAllowed, foldedAllowed = structFieldTagSets(structTypeOf(out))
		}
	}

	if err := walkStrictObject(dec, 1, opts.mapTopLevel, opts.allowUnknown, exactAllowed, foldedAllowed, elemExact, elemFolded); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}

func walkStrictObject(
	dec *json.Decoder,
	depth int,
	isMapLevel bool,
	allowUnknown bool,
	exactAllowed map[string]struct{},
	foldedAllowed map[string]string,
	childExact map[string]struct{},
	childFolded map[string]string,
) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	seenExact := make(map[string]struct{})
	seenFolded := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("expected object field name")
		}
		if _, dup := seenExact[key]; dup {
			return fmt.Errorf("duplicate JSON key %q", key)
		}
		seenExact[key] = struct{}{}
		if !isMapLevel {
			folded := foldKey(key)
			if _, dup := seenFolded[folded]; dup {
				return fmt.Errorf("case-conflicting JSON key %q", key)
			}
			seenFolded[folded] = struct{}{}
			if exactAllowed != nil {
				if _, exact := exactAllowed[key]; !exact {
					if canonical, matchesFolded := foldedAllowed[folded]; matchesFolded {
						return fmt.Errorf("JSON field %q must match exact key %q", key, canonical)
					}
					if !allowUnknown {
						return fmt.Errorf("unknown JSON field %q", key)
					}
				}
			}
		}
		if err := walkStrictValue(dec, depth+1, isMapLevel, allowUnknown, childExact, childFolded); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if endTok != json.Delim('}') {
		return errors.New("expected closing brace")
	}
	return nil
}

func walkStrictValue(
	dec *json.Decoder,
	depth int,
	parentWasMap bool,
	allowUnknown bool,
	exactAllowed map[string]struct{},
	foldedAllowed map[string]string,
) error {
	if depth > maxJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		if parentWasMap {
			return errors.New("expected JSON object entry")
		}
		return nil
	}
	switch delim {
	case '{':
		if parentWasMap {
			return walkStrictObject(dec, depth, false, allowUnknown, exactAllowed, foldedAllowed, nil, nil)
		}
		return walkStrictObject(dec, depth, false, true, nil, nil, nil, nil)
	case '[':
		if parentWasMap {
			return errors.New("expected JSON object entry")
		}
		for dec.More() {
			if err := walkStrictValue(dec, depth+1, false, true, nil, nil); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return err
		}
		if endTok != json.Delim(']') {
			return errors.New("expected closing bracket")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func structTypeOf(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

func mapValueType(v any) reflect.Type {
	if v == nil {
		return nil
	}
	t := reflect.TypeOf(v)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Map {
		return nil
	}
	elem := t.Elem()
	for elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	if elem.Kind() != reflect.Struct {
		return nil
	}
	return elem
}

func structFieldTagSets(t reflect.Type) (map[string]struct{}, map[string]string) {
	if t == nil {
		return nil, nil
	}
	exact := make(map[string]struct{}, t.NumField())
	folded := make(map[string]string, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag, ok := f.Tag.Lookup("json"); ok {
			if tag == "-" {
				continue
			}
			head, _, _ := strings.Cut(tag, ",")
			if head != "" {
				name = head
			}
		}
		exact[name] = struct{}{}
		folded[foldKey(name)] = name
	}
	return exact, folded
}

func hexVal(b byte) (uint64, bool) {
	switch {
	case b >= '0' && b <= '9':
		return uint64(b - '0'), true
	case b >= 'a' && b <= 'f':
		return uint64(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return uint64(b-'A') + 10, true
	default:
		return 0, false
	}
}

// hasUnpairedSurrogateEscape reports whether raw JSON bytes contain a lone
// UTF-16 surrogate escape (for example \ud800) that encoding/json would
// silently replace with U+FFFD.
func hasUnpairedSurrogateEscape(raw []byte) bool {
	parse := func(i int) (uint64, bool) {
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0, false
		}
		var v uint64
		for j := i + 2; j < i+6; j++ {
			h, ok := hexVal(raw[j])
			if !ok {
				return 0, false
			}
			v = v<<4 | h
		}
		return v, true
	}
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			i++
			continue
		}
		if i+1 >= len(raw) {
			return false
		}
		if raw[i+1] != 'u' {
			i += 2
			continue
		}
		v, ok := parse(i)
		if !ok {
			return false
		}
		if v >= 0xD800 && v <= 0xDBFF {
			next, ok := parse(i + 6)
			if ok && next >= 0xDC00 && next <= 0xDFFF {
				i += 12
				continue
			}
			return true
		}
		if v >= 0xDC00 && v <= 0xDFFF {
			return true
		}
		i += 6
	}
	return false
}

// strictOptString records whether a JSON string field was present and rejects
// null, non-string values and unpaired surrogate escapes instead of silently
// decoding a zero value.
type strictOptString struct {
	set bool
	val string
}

func (s *strictOptString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return errors.New("must be a string")
	}
	if hasUnpairedSurrogateEscape(trimmed) {
		return errors.New("must be valid UTF-8")
	}
	var v string
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return errors.New("must be a string")
	}
	s.set, s.val = true, v
	return nil
}

// strictOptInt records whether a JSON integer field was present and rejects
// null, fractional numbers, exponents and non-numbers.
type strictOptInt struct {
	set bool
	val int
}

func (o *strictOptInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
		return errors.New("must be an integer")
	}
	for i, b := range trimmed {
		if i == 0 && b == '-' {
			continue
		}
		if b < '0' || b > '9' {
			return errors.New("must be an integer")
		}
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil || int64(int(n)) != n {
		return errors.New("must be an integer")
	}
	o.set, o.val = true, int(n)
	return nil
}
