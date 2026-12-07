package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ContextViewMost is the maximum size in bytes of evidence attached to an Assistant question.
const ContextViewMost = 32 << 10

var errContextViewActions = errors.New("actions: put choices and inputs in the question, outside context_view")

// ContextViewJSON is a manager-validated, read-only View attached as evidence to an Assistant question.
type ContextViewJSON json.RawMessage

// MarshalJSON writes the JSON as it is (null when empty).
func (v ContextViewJSON) MarshalJSON() ([]byte, error) { return json.RawMessage(v).MarshalJSON() }

// UnmarshalJSON keeps a copy of the JSON as it is.
func (v *ContextViewJSON) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(v).UnmarshalJSON(data)
}

// ParseContextView validates a read-only View and returns its trimmed JSON for delivery and persistence.
func ParseContextView(raw []byte) (*View, ContextViewJSON, error) {
	if len(raw) > ContextViewMost {
		return nil, nil, fmt.Errorf("view: at most %d bytes", ContextViewMost)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil, errors.New("view: use an object with sections and a plain-text fallback")
	}
	v, err := ParseAssistantView(raw)
	if err != nil {
		return nil, nil, err
	}
	if err := CheckContextView(v); err != nil {
		return nil, nil, err
	}
	if err := checkContextViewJSON(raw); err != nil {
		return nil, nil, err
	}
	return v, trimmed, nil
}

// CheckContextView holds a View to the static display subset for Assistant questions.
func CheckContextView(v *View) error {
	if v == nil {
		return errors.New("view: use an object with sections and a plain-text fallback")
	}
	if strings.TrimSpace(v.Fallback) == "" || utf8.RuneCountInString(v.Fallback) > StringMost {
		return fmt.Errorf("fallback: include a plain-text summary of 1 to %d characters", StringMost)
	}
	if len(v.Pages) > 0 {
		return errors.New("pages: put evidence in the question's sections")
	}
	if len(Actions(v)) > 0 {
		return errContextViewActions
	}
	if v.Model != nil {
		return errors.New("model: use literal display values in context_view")
	}
	if v.State != "" || v.RefreshAfter != 0 || v.Review != nil || v.NeedsLook {
		return errors.New("view: omit state, refresh_after, review, and needs_look in context_view")
	}
	for i, section := range v.Sections {
		for j, item := range section.Items {
			switch item.Type {
			case ComponentText, ComponentMetric, ComponentProgress, ComponentRow, ComponentChart,
				ComponentStatGrid, ComponentMarkdown, ComponentTable, ComponentEmpty, ComponentLoading,
				ComponentHeader, ComponentBreadcrumb, ComponentCode, ComponentImage, ComponentGrid,
				ComponentCarousel, ComponentGraph, ComponentCellStrip, ComponentMatrixGrid, ComponentDiagram,
				ComponentFormula:
			default:
				return fmt.Errorf("sections[%d].items[%d]: %q is unavailable in context_view; use a display component", i, j, item.Type)
			}
		}
	}
	// Bindings also occur in raw bindable values inside cells, diagram nodes, and formula terms.
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("view: %w", err)
	}
	return checkContextViewJSON(raw)
}

// Both the original JSON and the decoded View must describe one static view. Reject ambiguous keys before the
// original bytes reach clients whose JSON decoders may match field names differently from Go.
func checkContextViewJSON(raw []byte) error {
	if err := CheckJSONBStringEncoding(raw); err != nil {
		return fmt.Errorf("view: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return checkContextViewValue(decoder, true)
}

// CheckJSONBStringEncoding enforces PostgreSQL JSONB's UTF-8, paired surrogate, and no-NUL rules.
// The caller must first verify that raw is syntactically valid JSON.
func CheckJSONBStringEncoding(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("use valid UTF-8 text")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		unit, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case unit == 0:
			return errors.New("remove NUL characters")
		case unit >= 0xDC00 && unit <= 0xDFFF:
			return errors.New("use paired UTF-16 escapes")
		case unit >= 0xD800 && unit <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return errors.New("use paired UTF-16 escapes")
			}
			next, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if next < 0xDC00 || next > 0xDFFF {
				return errors.New("use paired UTF-16 escapes")
			}
			i += 6
		}
	}
	return nil
}

func checkContextViewValue(decoder *json.Decoder, root bool) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if number, ok := token.(json.Number); ok {
		return checkContextViewNumber(number)
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			folded := strings.Map(foldContextViewKey, name)
			if seen[folded] {
				return fmt.Errorf("view: repeated field %q", name)
			}
			seen[folded] = true
			if folded == "ACTION" || folded == "ACTIONS" {
				return errContextViewActions
			}
			if folded == "$EXPR" {
				return errors.New("$expr: use literal display values in context_view")
			}
			if folded == "MODEL" {
				return errors.New("model: use literal display values in context_view")
			}
			if root && folded == "TYPE" {
				return errors.New("view: put components in sections[].items in context_view")
			}
			if err := checkContextViewValue(decoder, false); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if err := checkContextViewValue(decoder, false); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

// JSONB stores the literal decimal scale, including trailing fractional zeros and any exponent shift. Go's
// float64 schema validation may round very small numbers to zero even when their scale cannot be stored.
func checkContextViewNumber(number json.Number) error {
	mantissa := number.String()
	var exponent int64
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		var err error
		exponent, err = strconv.ParseInt(mantissa[i+1:], 10, 32)
		if err != nil || exponent >= 1<<30 {
			return errors.New("view: numeric exponent out of supported range")
		}
		mantissa = mantissa[:i]
	}
	_, fraction, _ := strings.Cut(mantissa, ".")
	const numericScaleMost = 16383
	if int64(len(fraction))-exponent > numericScaleMost {
		return fmt.Errorf("view: numeric scale exceeds %d decimal places", numericScaleMost)
	}
	return nil
}

func foldContextViewKey(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}

// ContextViewFallback returns the bounded text fallback, or an empty string if it is missing or unreadable. The input
// may come from storage, whose JSON encoding can use more bytes than the originally validated view.
func ContextViewFallback(raw ContextViewJSON) string {
	if len(raw) == 0 || checkAssistantJSONDepth(raw) != nil {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	text, _ := assistantFallbackText(fields["fallback"])
	return strings.TrimSpace(text)
}

// ContextViewPolicyText extracts decoded text and data for sensitivity checks, including evidence inside nested
// rows, chart series, diagrams, and formulas. The stored representation may exceed the admission byte limit.
// Malformed JSON contributes no text.
func ContextViewPolicyText(raw ContextViewJSON) string {
	if !json.Valid(raw) || checkAssistantJSONDepth(raw) != nil {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]any
	if decoder.Decode(&fields) != nil {
		return ""
	}
	var out []string
	for _, name := range []string{"title", "fallback"} {
		out = appendContextViewPolicyText(out, fields[name])
		delete(fields, name)
	}
	return strings.Join(appendContextViewPolicyText(out, fields), "\n")
}

func appendContextViewPolicyText(out []string, value any) []string {
	switch item := value.(type) {
	case string:
		if text := strings.TrimSpace(item); text != "" {
			out = append(out, text)
		}
	case json.Number:
		out = append(out, item.String())
	case []any:
		for _, child := range item {
			out = appendContextViewPolicyText(out, child)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(item)) {
			out = appendContextViewPolicyText(out, item[key])
		}
	}
	return out
}
