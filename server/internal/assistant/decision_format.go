package assistant

import (
	"cmp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
)

// The decision text helpers live in decisionformat (#25309); the root keeps its names for them.
const (
	decisionHeadlineMaxRunes        = decisionformat.HeadlineMaxRunes
	decisionEvidenceMaxRunes        = decisionformat.EvidenceMaxRunes
	decisionCardOptionsMaxRunes     = decisionformat.CardOptionsMaxRunes
	decisionCardRecommendMaxRunes   = decisionformat.CardRecommendMaxRunes
	decisionCardMetaMaxRunes        = decisionformat.CardMetaMaxRunes
	decisionCardVerdictPrefixMargin = decisionformat.CardVerdictPrefixMargin
	decisionOptionMinLeadsRunes     = decisionformat.OptionMinLeadsRunes
	decisionCardFirstScreenMaxRunes = decisionformat.CardFirstScreenMaxRunes
)

var (
	splitDecisionText     = decisionformat.Split
	clipWordSafe          = decisionformat.ClipWordSafe
	appendDecisionDetail  = decisionformat.AppendDetail
	clipMultilineWordSafe = decisionformat.ClipMultilineWordSafe
	clipMultilineRaw      = decisionformat.ClipMultilineRaw
	closeOpenMarkdown     = decisionformat.CloseOpenMarkdown
	cleanDecisionText     = decisionformat.Clean
	isTokenRune           = decisionformat.IsTokenRune
)

// decisionHeadlineAndDetail resolves a decision ask's concise first-screen headline (<= 120 runes) and
// collapsible detail text for both new (Headline + EvidenceDetail) and legacy (Reason-only) records.
func decisionHeadlineAndDetail(a *acceptAsk) (headline, detail string) {
	if a == nil {
		return "", ""
	}
	if strings.TrimSpace(a.Headline) != "" {
		head, overflow := splitDecisionText(a.Headline, decisionHeadlineMaxRunes)
		return head, appendDecisionDetail(overflow, a.EvidenceDetail)
	}
	head, overflow := splitDecisionText(a.Reason, decisionHeadlineMaxRunes)
	return head, appendDecisionDetail(overflow, a.EvidenceDetail)
}

// decisionFullQuestion returns the full question text for API/Web/mobile clients and supervisor signals
// without losing explicit evidence_detail or duplicating headline/reason overflow.
func decisionFullQuestion(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	reason := strings.TrimSpace(a.Reason)
	headline := strings.TrimSpace(a.Headline)
	var out []string
	switch {
	case headline != "" && reason != "" && reason != headline:
		prefix := strings.TrimSpace(strings.TrimSuffix(headline, "…"))
		if prefix != "" && strings.Contains(oneLine(reason), prefix) {
			out = append(out, reason)
		} else {
			out = append(out, headline, reason)
		}
	default:
		if base := cmp.Or(reason, headline); base != "" {
			out = append(out, base)
		}
	}
	detail := strings.TrimSpace(a.EvidenceDetail)
	if detail == "" {
		return strings.Join(out, "\n\n")
	}
	paras := strings.Split(detail, "\n\n")
	start := 0
	if len(out) > 0 && headline != "" && out[0] == headline && strings.HasSuffix(headline, "…") && len(paras) > 0 {
		first := strings.TrimSpace(paras[0])
		prefix := strings.TrimSpace(strings.TrimSuffix(headline, "…"))
		if prefix != "" && strings.Contains(first, prefix) && utf8.RuneCountInString(first) >= utf8.RuneCountInString(prefix) {
			out[0] = first
			start = 1
		}
	}
	isCovered := func(p string) bool {
		for _, existing := range out {
			if p == existing || strings.Contains(existing, p) {
				return true
			}
			if strings.HasSuffix(p, "…") {
				trimmed := strings.TrimSpace(strings.TrimSuffix(p, "…"))
				if utf8.RuneCountInString(trimmed) >= 12 && strings.Contains(existing, trimmed) {
					return true
				}
			}
		}
		return false
	}
	for _, raw := range paras[start:] {
		p := strings.TrimSpace(raw)
		if p == "" || isCovered(p) {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "\n\n")
}

func fullOptionLeadsToSlice(options []DecisionOption, full []string, idx int) string {
	if idx >= 0 && idx < len(full) && full[idx] != "" {
		return full[idx]
	}
	if idx >= 0 && idx < len(options) {
		return options[idx].LeadsTo
	}
	return ""
}

func fullOptionLeadsTo(a *acceptAsk, idx int) string {
	if a == nil {
		return ""
	}
	return fullOptionLeadsToSlice(a.Options, a.OptionLeadsFull, idx)
}

func hasOptionLeadsOverflow(a *acceptAsk) bool {
	if a == nil {
		return false
	}
	for _, f := range a.OptionLeadsFull {
		if f != "" {
			return true
		}
	}
	return false
}

func fullDecisionOptions(a *acceptAsk) []DecisionOption {
	if a == nil || len(a.Options) == 0 {
		return nil
	}
	if !hasOptionLeadsOverflow(a) {
		return a.Options
	}
	out := make([]DecisionOption, len(a.Options))
	for i, o := range a.Options {
		o.LeadsTo = fullOptionLeadsTo(a, i)
		out[i] = o
	}
	return out
}

func fullCostOfWaiting(a *acceptAsk) string {
	if a == nil {
		return ""
	}
	return cmp.Or(a.CostOfWaitingFull, a.CostOfWaiting)
}
