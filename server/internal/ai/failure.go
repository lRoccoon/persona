package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// FailureKind is a direct-call failure whose remedy differs from an ordinary rejected request.
type FailureKind uint8

const (
	FailureOther FailureKind = iota
	// FailureModelUnavailable means the selected model does not exist or is not available to this key.
	FailureModelUnavailable
	// FailureContextTooLong means the input exceeds the model's context, not its output-token budget.
	FailureContextTooLong
	// FailureImageInputUnsupported means the selected model or gateway rejected inline image input.
	FailureImageInputUnsupported
)

// ErrImageInputUnsupported is returned when a non-vision path (such as launcher CLI model.run) cannot carry images.
var ErrImageInputUnsupported = errors.New("ai: the selected model does not support image input")

// FailureKindOf reports a typed upstream failure. Pauses, refusals and unclassified errors are FailureOther.
func FailureKindOf(err error) FailureKind {
	var classified interface{ failureKind() FailureKind }
	if errors.As(err, &classified) {
		return classified.failureKind()
	}
	return FailureOther
}

// LogReason is err as a log line may carry it. An error that holds a failed HTTP answer is `ai: HTTP <status>`,
// followed by the gateway's error code (or, without a usable one, its error type) only when that is a short
// identifier: never the response body or the error's message, which can echo the request (#18514). Any other error
// is its own text.
func LogReason(err error) string {
	if err == nil {
		return ""
	}
	var h *httpError
	if !errors.As(err, &h) {
		return err.Error()
	}
	text := fmt.Sprintf("ai: HTTP %d", h.status)
	label := errorIdentifier(h.code)
	if label == "" {
		label = errorIdentifier(h.errorType)
	}
	if label != "" {
		text += " " + label
	}
	return text
}

const gatewayErrorMessageMaxRunes = 120

var (
	gatewayBearerSecret = lazyre.New(`(?i)\bbearer\s+\S+`)
	gatewayKeySecret    = lazyre.New(`(?i)\b(x-api-key|x-goog-api-key|api[_-]?key|authorization)\s*([:=])\s*\S+`)
	gatewaySKSecret     = lazyre.New(`\bsk-[A-Za-z0-9._-]{6,}`)
	gatewayURLSecret    = lazyre.New(`://[^/\s:@]+:[^/\s@]+@`)
)

// GatewayErrorMessage returns a sanitized, single-line summary (at most 120 runes) of the structured JSON
// error.message field from a failed HTTP answer. Non-JSON response bodies and errors without a structured
// JSON envelope return "" so raw provider bodies never leak (#18514). API keys and custom header values are
// already redacted in newHTTPError/redactError; common credential patterns are additionally scrubbed here.
func GatewayErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var h *httpError
	if !errors.As(err, &h) || !h.envelope {
		return ""
	}
	msg := sanitizeGatewayMessage(h.message)
	if msg == "" {
		return ""
	}
	if r := []rune(msg); len(r) > gatewayErrorMessageMaxRunes {
		return string(r[:gatewayErrorMessageMaxRunes-1]) + "…"
	}
	return msg
}

func sanitizeGatewayMessage(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if s == "" {
		return ""
	}
	s = gatewayBearerSecret.ReplaceAllString(s, "Bearer ***")
	s = gatewayKeySecret.ReplaceAllString(s, "$1$2***")
	s = gatewaySKSecret.ReplaceAllString(s, "***")
	s = gatewayURLSecret.ReplaceAllString(s, "://***@")
	return strings.TrimSpace(s)
}

// HTTPStatus is the HTTP status of the gateway answer err failed on: a failed HTTP answer, or a Messages error event
// after a 200 that carries one. 0 when err holds neither (a deadline, a dropped connection, a reply's own problem).
func HTTPStatus(err error) int {
	var h *httpError
	if errors.As(err, &h) {
		return h.status
	}
	var f *streamFailure
	if errors.As(err, &f) {
		return f.status
	}
	return 0
}

// errorIdentifier is s when it reads as a machine identifier (ASCII letters, digits, '_', '.' or '-', at most 64
// characters), else "": a gateway may put free text in its error code.
func errorIdentifier(s string) string {
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-') {
			return ""
		}
	}
	return s
}

// IsModelUnavailable tells a missing or key-inaccessible model from a missing endpoint or an invalid key.
func IsModelUnavailable(err error) bool { return FailureKindOf(err) == FailureModelUnavailable }

// IsContextTooLong tells an over-context input from an ordinary invalid request or a truncated reply.
func IsContextTooLong(err error) bool { return FailureKindOf(err) == FailureContextTooLong }

// IsImageInputUnsupported reports whether err indicates the model or gateway does not support image input.
func IsImageInputUnsupported(err error) bool {
	return errors.Is(err, ErrImageInputUnsupported) || FailureKindOf(err) == FailureImageInputUnsupported
}

// FailureKindFor classifies a gateway's HTTP error body for callers such as connection probes. An explicit,
// recognized error.code wins over type and wording. Anthropic's native not_found_error is used only for its specific
// missing-model shape; other unknown codes retain the established wording fallback.
func FailureKindFor(status int, raw []byte) FailureKind {
	code, message, typ, _ := gatewayErrorDetailsWithType(raw)
	return failureKindFor(status, code, message, typ)
}

// kindedError adds a classification without changing an existing error's text or unwrap chain.
type kindedError struct {
	error
	kind FailureKind
}

func (e *kindedError) Unwrap() error            { return e.error }
func (e *kindedError) failureKind() FailureKind { return e.kind }

func withFailureKind(err error, kind FailureKind) error {
	if err == nil || kind == FailureOther {
		return err
	}
	return &kindedError{error: err, kind: kind}
}

// streamFailureError keeps a stream error's text and limit behavior while adding typed model/context semantics.
// The stream itself has no error status, so wording fallback uses bad-request semantics.
func streamFailureError(event, code, msg string) error {
	if limit := streamLimitFor(event, code, msg); limit != nil {
		return limit
	}
	return withFailureKind(fmt.Errorf("ai: %s: %s", event, msg), failureKindFor(http.StatusBadRequest, code, msg, ""))
}

var (
	modelFailureWords       = lazyre.New(`(?i)model[^\n]{0,80}(not.{0,4}(found|exist)|does not exist|invalid|unknown|unsupported)|model_not_found|invalid model|unknown model|knows no model`)
	modelAccessFailureWords = lazyre.New(`(?i)model(?: [a-z0-9_.:/-]+)? is (?:unavailable|not available) to this (?:api )?key`)
	modelOverloadWords      = lazyre.New(`(?i)model service (?:is )?unavailable`)
	// contextFailureWords recognizes the phrase-shaped input context-overflow wordings (#24951), aligned with
	// assistantwire.ContextTooLongErrorText: Claude Code's "prompt is too long" (and input/request/message), the
	// machine code context_length_exceeded, the classic "maximum context/prompt length" and "context window/length
	// exceeded" sentences, and the older "prompt|input|request|message exceeds ... context length/window" shape.
	contextFailureWords = lazyre.New(`(?i)prompt is too long|(?:prompt|input|request|message) is too long|maximum (?:context|prompt) length|context.{0,20}(?:length|window).{0,40}(?:exceed|too)|(?:prompt|input|request|message).{0,20}exceeds?.{0,40}context.{0,20}(?:length|window)|context_length_exceeded`)
	// contextNumericOverflowWords matches the numeric gateway form "prompt length <N> exceeds max length <M>",
	// generalized over prompt/input/request/message and max length/tokens with flexible whitespace and
	// punctuation. Its subject-to-length separator admits only whitespace and punctuation, so "command too long"
	// and "line too long" do not match.
	contextNumericOverflowWords = lazyre.New(`(?i)(?:prompt|input|request|message)[^a-z0-9\n]{0,30}?length[^0-9\n]{0,20}?\d[\d,]*[^a-z\n]{0,30}?exceeds?[^a-z\n]{0,30}?max(?:imum)?[^a-z\n]{0,12}?(?:length|tokens?)[^0-9\n]{0,12}?\d[\d,]*`)
	// contextOutputTokenWords marks an error about the model's OUTPUT budget (the max_tokens parameter or a
	// maximum output token/length ceiling). Such text is not an input context overflow even when the numeric
	// shape resembles the gateway form, so it vetoes only the numeric branch (mirroring assistantwire).
	contextOutputTokenWords = lazyre.New(`(?i)max_tokens|max-completion-tokens|maximum output|max output|output token|output length|completion token`)
	// contextOutputBudgetParamWords is the narrow, parameter-first output-budget refusal priority mirrored from
	// assistantwire.outputBudgetParamRe: the max_tokens/max_completion_tokens parameter is explicitly rejected as too
	// large/illegal or over its ceiling (the vLLM "'max_tokens' or 'max_completion_tokens' is too large" shape),
	// even when the same text also says "maximum context length". The bounded clause gap keeps the input-ceiling
	// shape "input length N exceeds max tokens M" (spaced ceiling noun, not the parameter name) and incidental
	// max_tokens mentions in a separate clause classified as input overflow.
	contextOutputBudgetParamWords = lazyre.New(`(?i)(?:max[-_]?completion[-_]?tokens?|max[-_]?tokens?)[^.\n]{0,160}?(?:too\s+(?:large|big|high|long)|invalid|illegal|not\s+valid|out\s+of\s+range|must\s+be\s+(?:<=?|at\s+most|no\s+more\s+than)|exceeds?\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|greater\s+than\s+(?:the\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|above\s+(?:the\s+)?(?:model'?s\s+)?(?:maximum|max|allowed|permitted|limit|ceiling|supported)|is\s+(?:too\s+)?(?:large|big|high|long|invalid|illegal))`)
	// contextOutputCompletionSplitWords matches the output-budget-only accounting "(16 in the messages, 8192 in
	// the completion)" where the completion share alone crosses the context ceiling and the input share is small.
	contextOutputCompletionSplitWords = lazyre.New(`(?i)\(\s*\d[\d,]*\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?\d[\d,]*\s+in\s+the\s+completion\s*\)`)
	// contextMaxLengthCeilingWords extracts the context ceiling from a vLLM-style "maximum context length is
	// <N> tokens" sentence, for the numeric size check on the split shape (three-end parity with assistantwire).
	contextMaxLengthCeilingWords = lazyre.New(`(?i)maximum\s+context\s+length\s+(?:is|of)\s+([0-9][0-9,]*)\s+tokens?`)
	// contextCompletionSplitCountsWords captures the (input/messages share, completion share) counts of the split.
	contextCompletionSplitCountsWords = lazyre.New(`(?i)\(\s*([0-9][0-9,]*)\s+in\s+the\s+(?:messages?|input)[^()]{0,80}?([0-9][0-9,]*)\s+in\s+the\s+completion\s*\)`)
	imageUnsupportedWords             = lazyre.New(`(?i)(?:does not|doesn't|cannot|can't|not) (?:support|accept|process|read|handle).{0,32}(?:image|vision|multimodal|image_url|input_image)|(?:image|images|image_url|input_image|vision|multimodal)(?: input| inputs| content| parts?| blocks?)? (?:is|are) not supported|unsupported (?:content|media|part|modality) type[^\n]{0,32}image|image_input_unsupported|no endpoints found that support image input`)
)

// parseGatewayCount parses a decimal count that may carry thousands separators.
func parseGatewayCount(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.ReplaceAll(s, ",", ""), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// splitInputExceedsCeiling reports whether the split accounting's input share is itself larger than the context
// ceiling named in the same message (vLLM's "maximum context length is 4096 tokens … (8192 in the messages, 16 in
// the completion)"): the input already overflows the window, so the split is not an output-budget exclusion and
// the message classifies as FailureContextTooLong. When the input share fits the ceiling the split veto stands
// (the output/completion budget caused the refusal). False when either number is absent or unparseable, preserving
// the established veto for a bare split shape.
func splitInputExceedsCeiling(message string) bool {
	ceiling := contextMaxLengthCeilingWords.Regexp().FindStringSubmatch(message)
	split := contextCompletionSplitCountsWords.Regexp().FindStringSubmatch(message)
	if ceiling == nil || split == nil {
		return false
	}
	maxTokens, okMax := parseGatewayCount(ceiling[1])
	inputTokens, okInput := parseGatewayCount(split[1])
	return okMax && okInput && inputTokens > maxTokens
}

// contextOutputBudgetRejected reports whether the text's explicit refusal is the output budget (an oversized or
// illegal max_tokens/max_completion_tokens parameter, or a completion share that alone exceeds the context ceiling
// with the input share broken out as small), mirroring assistantwire.outputBudgetRejectionText. It runs before the
// phrase branch so vLLM's mixed "maximum context length … max_tokens too large" sentences are not misclassified as
// an input overflow. The split shape additionally compares the broken-out input count with the named ceiling: an
// input share above the ceiling is a genuine input overflow and suppresses the split veto (#24951).
func contextOutputBudgetRejected(message string) bool {
	if contextOutputBudgetParamWords.MatchString(message) {
		return true
	}
	if !contextOutputCompletionSplitWords.MatchString(message) {
		return false
	}
	return !splitInputExceedsCeiling(message)
}

// contextTooLongMessage classifies a gateway error message as an input context overflow, keeping the ai package
// self-contained while matching the assistantwire classifier's positive/negative split: an explicit output-budget
// refusal wins first; phrase forms match directly; the numeric length-ceiling form matches only when the text is
// not about output-token limits.
func contextTooLongMessage(message string) bool {
	if contextOutputBudgetRejected(message) {
		return false
	}
	if contextFailureWords.MatchString(message) {
		return true
	}
	return contextNumericOverflowWords.MatchString(message) && !contextOutputTokenWords.MatchString(message)
}

// failureKindForCode reads recognized non-limit codes. recognized is false for an unknown code, whose established
// type or wording behavior must continue. An unsupported endpoint is recognized but deliberately has FailureOther.
func failureKindForCode(code string) (kind FailureKind, recognized bool) {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "model_not_found":
		return FailureModelUnavailable, true
	case "context_length_exceeded":
		return FailureContextTooLong, true
	case "image_input_unsupported":
		return FailureImageInputUnsupported, true
	case "unsupported_endpoint":
		return FailureOther, true
	default:
		return FailureOther, false
	}
}

// HasRecognizedErrorCode reports whether raw's explicit machine code already determines the outcome: a limit or a
// recognized model/context/endpoint failure. Such a response must not trigger a modified compatibility request.
func HasRecognizedErrorCode(raw []byte) bool {
	code, _ := gatewayErrorDetails(raw)
	if _, recognized := failureKindForCode(code); recognized {
		return true
	}
	_, limited := limitReasonForCode(code, "")
	return limited
}

func failureKindFor(status int, code, message, typ string) FailureKind {
	// Codes are machine semantics; a type such as not_found_error is not a general substitute for one.
	if kind, recognized := failureKindForCode(code); recognized {
		return kind
	}
	// Anthropic's native missing-model response is distinct from an endpoint 404. Its message starts with "model:".
	if status == http.StatusNotFound && typ == "not_found_error" && strings.HasPrefix(message, "model:") {
		return FailureModelUnavailable
	}
	if status != http.StatusBadRequest && status != http.StatusNotFound && status != http.StatusUnprocessableEntity {
		return FailureOther
	}
	if imageUnsupportedWords.MatchString(message) {
		return FailureImageInputUnsupported
	}
	if status == http.StatusUnprocessableEntity {
		return FailureOther
	}
	if modelFailureWords.MatchString(message) || modelAccessFailureWords.MatchString(message) && !modelOverloadWords.MatchString(message) {
		return FailureModelUnavailable
	}
	if contextTooLongMessage(message) {
		return FailureContextTooLong
	}
	return FailureOther
}

type errorEnvelope struct {
	Type    json.RawMessage `json:"type"`
	Code    json.RawMessage `json:"code"`
	Message json.RawMessage `json:"message"`
	Error   json.RawMessage `json:"error"`
}

// decodeErrorString reads one envelope field without letting a malformed sibling discard the rest of the envelope.
func decodeErrorString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// decodeErrorCode accepts both the string and numeric error codes used by compatible gateways. json.Number avoids a
// float conversion, so an integer code keeps its exact decimal representation.
func decodeErrorCode(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var code string
	if json.Unmarshal(raw, &code) == nil {
		return strings.TrimSpace(code)
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

// gatewayErrorDetails reads OpenAI- and Anthropic-shaped envelopes. error.code is more specific than a top-level
// code; either may carry the message. Non-JSON bodies remain available to the established wording fallback.
func gatewayErrorDetails(raw []byte) (code, message string) {
	code, message, _, _ = gatewayErrorDetailsWithType(raw)
	return code, message
}

// gatewayErrorDetailsWithType also retains the most specific envelope type and whether raw was a JSON envelope.
// The latter keeps plain-text log fallback distinct from an envelope that happens to carry only a message.
func gatewayErrorDetailsWithType(raw []byte) (code, message, typ string, envelope bool) {
	var body errorEnvelope
	if json.Unmarshal(raw, &body) != nil {
		return "", string(raw), "", false
	}
	code, message, typ, envelope = decodeErrorCode(body.Code), decodeErrorString(body.Message), decodeErrorString(body.Type), true
	if typ == "error" { // the outer Messages envelope marker, not the nested error's type
		typ = ""
	}
	var errorText string
	if json.Unmarshal(body.Error, &errorText) == nil && errorText != "" {
		message = errorText
	}
	// Some envelopes put the actual error one level deeper, under error.error. Keep the same bounded three levels.
	current := body.Error
	for depth := 0; depth < 2 && len(current) > 0; depth++ {
		var nested errorEnvelope
		if json.Unmarshal(current, &nested) != nil {
			break
		}
		if nestedType := decodeErrorString(nested.Type); nestedType != "" {
			typ = nestedType
		}
		if c := decodeErrorCode(nested.Code); c != "" {
			code = c
		}
		if nestedMessage := decodeErrorString(nested.Message); nestedMessage != "" {
			message = nestedMessage
		}
		if nestedErrorText := decodeErrorString(nested.Error); nestedErrorText != "" {
			message = nestedErrorText
		}
		current = nested.Error
	}
	return code, message, typ, envelope
}
