package assistantwire

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// AuthErrorWords are the words of a model service that refused a request because of sign-in, the key, billing, the
// certificate or the model picked: an error the user must fix, never worth a "Continue". The hub's agent triage
// counts them among its user errors (assistant/agents_work_turns.go userErrorWords); a turn whose whole answer is one
// of them failed (ErrorOnlyText, #4669). Lower case: matched against lower-cased text.
var AuthErrorWords = []string{"failed to authenticate", "oauth token has expired", "invalid api key", "not logged in", "please run /login",
	"issue with the selected model", "permission_error", "authentication_error", "credit balance", "billing",
	"ssl certificate", "self-signed certificate", "certificate verif"}

// upstreamErrorWords are a gateway's words for an upstream it could not reach. Only an answer that is nothing but
// them counts (ErrorOnlyText): a reply may talk about upstreams.
var upstreamErrorWords = []string{"no eligible upstream", "upstream connect error", "upstream request timeout"}

// errorOnlyMax is the longest answer ErrorOnlyText takes for an error line: Claude Code's own error lines are one
// short line ("Invalid API key · Fix external API key"); a longer answer is a reply that may mention one.
const errorOnlyMax = 300

// ErrorOnlyText: answer, the whole of what a turn said, is only a model-service error line (an auth error, a
// gateway's upstream error, an API error as Claude Code writes it), not a reply: the turn failed even when the
// runtime did not flag it (#4669). One short line only.
func ErrorOnlyText(answer string) bool {
	t := strings.TrimSpace(answer)
	if t == "" || strings.Contains(t, "\n") || utf8.RuneCountInString(t) > errorOnlyMax {
		return false
	}
	if CutOff(t) {
		return true
	}
	return AuthErrorText(t) || containsAny(strings.ToLower(t), upstreamErrorWords)
}

// AuthErrorText: text has one of AuthErrorWords.
func AuthErrorText(text string) bool {
	return containsAny(strings.ToLower(text), AuthErrorWords)
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// toolSearchWords name Claude Code's tool search in an endpoint's refusal (#10365): its ToolSearch tool, the
// defer_loading flag of a deferred tool, the tool_reference blocks that load one, the tool_search_* tool types. Lower
// case: matched against lower-cased text.
var toolSearchWords = []string{"toolsearch is not supported", "defer_loading", "tool_reference", "tool_search", "tool search"}

// badRequest is an HTTP 400 in an error's words. Compiled on first use (see usageLimitLine).
var badRequest = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\b400\b`) })

// ToolSearchRefused: text, the words of a turn that failed, is an endpoint refusing Claude Code's tool search (#10365):
// a 400, or a gateway's "not representable", that names it, as "API Error: 400 request is not representable on this
// edge: ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference)" or "400
// tools.3.defer_loading: Extra inputs are not permitted". Only a failed turn's words: a reply may talk about tool search.
// The node resends such a turn once with every tool loaded; the hub gives what is left its own code.
func ToolSearchRefused(text string) bool {
	t := strings.ToLower(text)
	if !strings.Contains(t, "not representable") && !badRequest().MatchString(t) {
		return false
	}
	return containsAny(t, toolSearchWords)
}

// ImageLimitErrorWords name model API failures caused by accumulated pictures in a conversation exceeding the API's
// request size, count or multi-image dimension limits (#13045): a gateway's 32 MB limit ("Request too large"), an image
// Claude Code stripped ("could not be processed and was removed"), or Anthropic's "many-image requests" dimension limit.
// Lower case: matched against lower-cased text of a failed turn.
var ImageLimitErrorWords = []string{
	"request too large",
	"request_too_large",
	"could not be processed and was removed",
	"many-image requests",
}

// ImageLimitErrorText reports whether a failed turn's error text describes an image-limit failure (#13045).
func ImageLimitErrorText(text string) bool {
	return containsAny(strings.ToLower(text), ImageLimitErrorWords)
}

// contextTooLongPhraseRe matches the established wordings of an input context overflow: Claude Code's own
// "Prompt is too long" line (also with the "· automatic compaction failed" suffix), the machine code
// context_length_exceeded, the provider's "maximum context/prompt length" sentences, "context window/length
// exceeded" and the older "input exceeds the model context window" shape. Matched against lower-cased text.
var contextTooLongPhraseRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:prompt|input|request|message) is too long|context_length_exceeded|maximum (?:context|prompt) length|context.{0,20}(?:length|window).{0,40}(?:exceed|too)|(?:prompt|input|request|message).{0,20}exceeds?.{0,40}context.{0,20}(?:length|window)`)
})

// contextLengthExceedsMaxRe matches a gateway's numeric overflow sentence, generalized from the observed
// "prompt length 1202961 exceeds max length 1040384": the named input side (prompt/input/request/message), its
// length count, the exceed verb and the gateway's max length/tokens ceiling. Only whitespace and punctuation may
// sit between the subject and "length" (so an output error that merely mentions a message is not matched), and
// numbers may carry thousands separators. Matched against lower-cased text.
var contextLengthExceedsMaxRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:prompt|input|request|message)[^a-z0-9\n]{0,30}?length[^0-9\n]{0,20}?\d[\d,]*[^a-z\n]{0,30}?exceeds?[^a-z\n]{0,30}?max(?:imum)?[^a-z\n]{0,12}?(?:length|tokens?)[^0-9\n]{0,12}?\d[\d,]*`)
})

// outputTokenLimitRe marks an error about the model's OUTPUT budget (the max_tokens parameter or a maximum output
// token/length ceiling). Such a message is not an input context overflow even when its sentence shape resembles the
// numeric gateway form, so it vetoes that branch.
var outputTokenLimitRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`max_tokens|max-completion-tokens|maximum output|max output|output token|output length|completion token`)
})

// outputBudgetParamRe matches an explicit refusal of the OUTPUT-budget parameter itself: the error names the
// max_tokens / max_completion_tokens parameter (underscore or hyphen spelling) and, within one clause and a bounded
// linear span, says that parameter is too large/illegal or exceeds the allowed ceiling. The parameter-first order
// and the bounded gap keep the pattern from firing on the input-ceiling shape "input length N exceeds max tokens M"
// (which uses the spaced ceiling noun "max tokens", not the parameter name) or on a genuine input-overflow message
// that merely mentions max_tokens in a separate clause. Observed vLLM shapes:
//
//	"'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 …"
//	"The max_tokens parameter (8192) is greater than the maximum output tokens (4096) …"
var outputBudgetParamRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:max[-_]?completion[-_]?tokens?|max[-_]?tokens?)[^.\n]{0,160}?(?:too\s+(?:large|big|high|long)|invalid|illegal|not\s+valid|out\s+of\s+range|must\s+be\s+(?:<=?|at\s+most|no\s+more\s+than)|exceeds?\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|greater\s+than\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|above\s+(?:the\s+)?(?:model'?s\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|is\s+(?:too\s+)?(?:large|big|high|long|invalid|illegal))`)
})

// outputCompletionSplitRe matches the output-budget-only accounting shape where the completion/output share alone
// crosses the context ceiling while the input side is explicitly small:
// "you requested 8208 tokens (16 in the messages, 8192 in the completion)".
var outputCompletionSplitRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\(\s*\d[\d,]*\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?\d[\d,]*\s+in\s+the\s+completion\s*\)`)
})

// contextMaxLengthCeilingRe extracts the context ceiling named by a vLLM-style sentence
// "This model's maximum context length is 4096 tokens." Matched against lower-cased text.
var contextMaxLengthCeilingRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`maximum\s+context\s+length\s+(?:is|of)\s+([0-9][0-9,]*)\s+tokens?`)
})

// completionSplitCountsRe captures the two counts of the split accounting shape: group 1 is the input/messages
// share and group 2 the completion share.
var completionSplitCountsRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\(\s*([0-9][0-9,]*)\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?([0-9][0-9,]*)\s+in\s+the\s+completion\s*\)`)
})

// parseNonNegativeCount parses a decimal count that may carry thousands separators.
func parseNonNegativeCount(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.ReplaceAll(s, ",", ""), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// splitInputExceedsCeiling reports whether the split accounting's INPUT share is itself larger than the context
// ceiling named in the same text (vLLM's "maximum context length is 4096 tokens … (8192 in the messages, 16 in
// the completion)"). In that shape the input already overflows the window, so the split is not an output-budget
// exclusion and the text must classify as context_too_long. When the input share fits the ceiling (the ordinary
// output-budget shape, e.g. "(16 in the messages, 8192 in the completion)" with max 4096, or
// "(3000 in the messages, 2000 in the completion)"), the split veto stands. False when either number is absent
// or unparseable, which keeps the established veto for a bare split shape without a ceiling sentence.
func splitInputExceedsCeiling(t string) bool {
	ceilingMatch := contextMaxLengthCeilingRe().FindStringSubmatch(t)
	splitMatch := completionSplitCountsRe().FindStringSubmatch(t)
	if ceilingMatch == nil || splitMatch == nil {
		return false
	}
	maxTokens, okMax := parseNonNegativeCount(ceilingMatch[1])
	inputTokens, okInput := parseNonNegativeCount(splitMatch[1])
	return okMax && okInput && inputTokens > maxTokens
}

// outputBudgetRejectionText reports whether text's explicit refusal is the model's OUTPUT budget rather than an
// input context overflow: the max_tokens/max_completion_tokens parameter is rejected as too large or illegal, or
// the request's completion share alone exceeds the context ceiling with the input share broken out as small. Such
// text can also contain the phrase "maximum context length", but classifying it as context_too_long would make the
// transcript healer prune the user's history for an output-parameter mistake (#24951). The check is narrow and
// runs before the phrase branch; a genuine input-overflow text that only mentions max_tokens incidentally does
// not match. The split shape gets a numeric size check: when the broken-out input share is above the named ceiling
// the input itself is the overflow and the split veto is suppressed (three-end parity with ai and web).
func outputBudgetRejectionText(t string) bool {
	if outputBudgetParamRe().MatchString(t) {
		return true
	}
	if !outputCompletionSplitRe().MatchString(t) {
		return false
	}
	return !splitInputExceedsCeiling(t)
}

// contextTooLongCanonicalLineRe is the anchored whole-line matcher for Claude Code's own one-line context-overflow
// markers: the bare "Prompt is too long" line (case-insensitive, surrounding whitespace trimmed by the caller and
// one optional trailing period) and the canonical "Prompt is too long · automatic compaction failed" line, either
// bare or followed by a concrete reason after ":" / " - " / " (". It is anchored to the whole line so a normal
// reply that merely discusses the phrase ("Prompt is too long means your request exceeds the model window.") stays
// ordinary prose instead of becoming a turn error (#24951).
var contextTooLongCanonicalLineRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^prompt is too long(?:\s*·\s*automatic compaction failed(?:(?::\s*| - |\s*\()\S[^\r\n]*)?)?\.?$`)
})

// ContextTooLongCanonicalLine reports whether text is exactly the canonical whole-line "Prompt is too long"
// marker, including the "· automatic compaction failed" form with an optional reason suffix. Unlike the historical
// APIErrorMarkers prefix entry this is anchored and case-insensitive, so an ordinary explanation sentence that
// starts with the same words is not an error line.
func ContextTooLongCanonicalLine(text string) bool {
	return contextTooLongCanonicalLineRe().MatchString(strings.TrimSpace(text))
}

// ContextTooLongErrorText reports whether a failed turn's error text says the conversation's INPUT exceeds the
// model or gateway context limit (#24951): "Prompt is too long", the gateway's numeric
// "prompt length <N> exceeds max length <M>" forms for prompt/input/request/message, context_length_exceeded,
// "maximum context/prompt length" and "context window ... exceeded". It is nil/empty-safe and case-insensitive.
// It stays false for ordinary prose, "command too long" / "line too long", plain HTTP 400 text without a
// context-length marker, and output-side max_tokens / maximum output token limit errors (including vLLM messages
// whose "maximum context length" sentence is caused by an oversized max_tokens/completion budget). The node and the
// hub use it for the same user-error, no-auto-retry classification as ImageLimitErrorText.
func ContextTooLongErrorText(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	if outputBudgetRejectionText(t) {
		return false
	}
	if contextTooLongPhraseRe().MatchString(t) {
		return true
	}
	return contextLengthExceedsMaxRe().MatchString(t) && !outputTokenLimitRe().MatchString(t)
}
