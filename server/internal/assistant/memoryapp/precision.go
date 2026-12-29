package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Ticket numbers are identifiers, not fuzzy terms. Compare complete digit runs
// so neither a truncated prefix nor a different last digit can match.
var recallNumber = lazyre.New(`[0-9]{5,}`)

func (e Entry) evidenceText() string {
	// Source coordinates are structured fields, never part of the searched text:
	// an internal ref prefix polluted term scoring and leaked ids into prompts.
	return e.record.Text
}

// inferredMarker marks a synthesized observation for the model without naming
// its internal source coordinates. It is model-facing data, not user UI copy.
const inferredMarker = "[Inferred summary, not a verbatim quote] "

// PromptText is the entry text as it reaches a model prompt. Inferred records
// carry a short content-kind marker; SourceRefs remain available structurally
// for authorization and the UI, never embedded in the text.
func (e Entry) PromptText(lang string) string {
	text := e.Guarded(lang)
	if e.record.Observation {
		text = inferredMarker + text
	}
	return text
}

// HasFactAnchor checks for a non-filler term in an already corroborated turn.
func HasFactAnchor(query string) bool { return len(sceneTerms(query)) > 0 }

// HasFactSubject rules out filler and one incidental keyword.
func HasFactSubject(query string) bool { return len(sceneTerms(query)) >= relevantTerms }

// LocalFacts preserves search order. Only complete identifiers can
// supplement a completed engine read, including an empty result.
func LocalFacts(query string, local []Entry, completed bool) []Entry {
	ids := recallNumber.FindAllString(query, -1)
	if !completed && len(ids) == 0 {
		return local
	}
	return slices.DeleteFunc(local, func(e Entry) bool { return !matchesRecallNumber(ids, e.evidenceText()) })
}

func matchesRecallNumber(ids []string, text string) bool {
	if len(ids) == 0 {
		return false
	}
	found := recallNumber.FindAllString(text, -1)
	return slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(found, id) })
}

// OrderMainFacts keeps every engine result in the engine's order, then the
// local records. Only repeated text is dropped: how much comes back is the
// memory extension's decision.
func OrderMainFacts(engine, local []Entry) []Entry {
	seen := map[string]bool{}
	var out []Entry
	for _, e := range slices.Concat(engine, local) {
		if key := factKey(e); !seen[key] {
			seen[key] = true
			out = append(out, e)
		}
	}
	return out
}

func factKey(e Entry) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(e.evidenceText()), " ")), ".!?。！？") // i18n-ignore: sentence punctuation cutset, not copy
}
