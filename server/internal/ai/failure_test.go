package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestFailureKindForSyntheticEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   FailureKind
	}{
		{"nested OpenAI model code beats wording", 400, `{"error":{"code":"model_not_found","message":"request rejected"}}`, FailureModelUnavailable},
		{"top-level Anthropic context code", 400, `{"type":"error","code":"context_length_exceeded","message":"request rejected"}`, FailureContextTooLong},
		{"nested Anthropic model code", 404, `{"type":"error","error":{"type":"not_found_error","code":"model_not_found","message":"request rejected"}}`, FailureModelUnavailable},
		{"native Anthropic missing model", 404, `{"type":"error","error":{"type":"not_found_error","message":"model: example-model"}}`, FailureModelUnavailable},
		{"native model prefix needs not-found type", 404, `{"error":{"type":"invalid_request_error","message":"model: example-model"}}`, FailureOther},
		{"native endpoint 404 stays endpoint-only", 404, `{"error":{"type":"not_found_error","message":"unknown endpoint"}}`, FailureOther},
		{"native model prefix needs 404", 400, `{"error":{"type":"not_found_error","message":"model: example-model"}}`, FailureOther},
		{"numeric code retains native type and message", 404, `{"type":"error","error":{"type":"not_found_error","code":40401,"message":"model: example-model"}}`, FailureModelUnavailable},
		{"malformed code retains native type and message", 404, `{"type":"error","error":{"type":"not_found_error","code":{"bad":true},"message":"model: example-model"}}`, FailureModelUnavailable},
		{"deeper nested error", 400, `{"error":{"error":{"code":"context_length_exceeded","message":"request rejected"}}}`, FailureContextTooLong},
		{"nested string context error", 400, `{"error":{"error":"prompt is too long"}}`, FailureContextTooLong},
		{"nested string missing-model error", 404, `{"error":{"error":"unknown model example-model"}}`, FailureModelUnavailable},
		{"explicit code beyond ordinary statuses", 500, `{"error":{"code":"model_not_found"}}`, FailureModelUnavailable},
		{"unknown code keeps model wording fallback", 404, `{"error":{"code":"future_code","message":"The model example-model does not exist"}}`, FailureModelUnavailable},
		{"unknown code keeps context wording fallback", 400, `{"error":{"code":"future_code","message":"prompt is too long: synthetic input"}}`, FailureContextTooLong},
		{"unknown code generic message", 400, `{"error":{"code":"future_code","message":"request rejected"}}`, FailureOther},
		{"unsupported endpoint code beats model wording", 404, `{"error":{"code":"unsupported_endpoint","message":"model example-model does not exist on this endpoint"}}`, FailureOther},
		{"plain missing endpoint", 404, `404 page not found`, FailureOther},
		{"string error wording", 404, `{"error":"unknown model example-model"}`, FailureModelUnavailable},
		{"model wording", 404, `{"error":{"type":"not_found_error","message":"example-gateway knows no model example-model"}}`, FailureModelUnavailable},
		{"selected model unavailable to this API key", 404, `{"error":{"message":"The selected model is unavailable to this API key"}}`, FailureModelUnavailable},
		{"model not available to this key", 404, `{"error":{"message":"model is not available to this API key"}}`, FailureModelUnavailable},
		{"upstream service unavailable is not a missing model", 404, `{"error":{"type":"api_error","message":"upstream model service unavailable"}}`, FailureOther},
		{"selected model unavailable to this key", 404, `{"error":{"message":"The selected model is unavailable to this key"}}`, FailureModelUnavailable},
		{"model id unavailable to this API key", 404, `{"error":{"message":"model example-model is unavailable to this API key"}}`, FailureModelUnavailable},
		{"model id not available to this key", 404, `{"error":{"message":"model example-model is not available to this key"}}`, FailureModelUnavailable},
		{"overloaded model service to this key is not a missing model", 404, `{"error":{"type":"api_error","message":"model service is unavailable to this key"}}`, FailureOther},
		{"model service unavailable is not key inaccessibility", 404, `{"error":{"type":"api_error","message":"model service is unavailable"}}`, FailureOther},
		{"context wording", 400, `{"error":{"message":"input exceeds the model context window"}}`, FailureContextTooLong},
		{"context code alone", 400, `{"error":{"code":"context_length_exceeded"}}`, FailureContextTooLong},
		{"unrelated status keeps wording behavior", 500, `{"error":{"message":"prompt is too long"}}`, FailureOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FailureKindFor(tc.status, []byte(tc.body)); got != tc.want {
				t.Fatalf("FailureKindFor() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGatewayErrorDetailsDecodeFieldsIndependently(t *testing.T) {
	for _, tc := range []struct {
		name, body, code, message, typ string
	}{
		{"top-level numeric code", `{"type":"not_found_error","code":40401,"message":"model: example-model"}`, "40401", "model: example-model", "not_found_error"},
		{"nested numeric code", `{"type":"error","code":1000,"message":"outer","error":{"type":"not_found_error","code":40402,"message":"model: example-model"}}`, "40402", "model: example-model", "not_found_error"},
		{"nested string error preserves code and type", `{"code":40000,"message":"outer","error":{"type":"invalid_request_error","code":40001,"error":"prompt is too long"}}`, "40001", "prompt is too long", "invalid_request_error"},
		{"malformed code", `{"error":{"type":"not_found_error","code":{"bad":true},"message":"model: example-model"}}`, "", "model: example-model", "not_found_error"},
		{"malformed nested message", `{"message":"outer exact","error":{"type":"api_error","code":50001,"message":42}}`, "50001", "outer exact", "api_error"},
		{"malformed nested type", `{"code":40001,"message":"outer exact","error":{"type":42,"code":40002,"message":"nested exact"}}`, "40002", "nested exact", ""},
		{"scalar nested error", `{"type":"not_found_error","code":40403,"message":"model: example-model","error":17}`, "40403", "model: example-model", "not_found_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, message, typ, envelope := gatewayErrorDetailsWithType([]byte(tc.body))
			if !envelope || code != tc.code || message != tc.message || typ != tc.typ {
				t.Fatalf("details = (%q, %q, %q, %v), want (%q, %q, %q, true)", code, message, typ, envelope, tc.code, tc.message, tc.typ)
			}
		})
	}
}

// #24951: the context-overflow classifier (contextTooLongMessage, aligned with assistantwire) recognizes the
// gateway's numeric "prompt length <N> exceeds max length <M>" forms alongside the established wordings, and
// stays negative on command/line length, output-token limits and plain 400 text without a context marker. The
// exact production fixture numbers are used verbatim.
func TestContextFailureWordsOverflowForms(t *testing.T) {
	const gatewayOverflow = "prompt length 1202961 exceeds max length 1040384"
	positives := []string{
		"prompt is too long",
		"Prompt is too long",
		"Prompt is too long · automatic compaction failed: no assistant message in summarization response",
		gatewayOverflow,
		"API Error: 400 " + gatewayOverflow,
		"input length 100 exceeds max tokens 50",
		"request length: 12,029,610 exceeds maximum length: 1,040,384",
		"message_length=999 exceeds max_length=888",
		"context_length_exceeded",
		`{"error":{"code":"context_length_exceeded","message":"request rejected"}}`,
		"maximum context length is 200000 tokens",
		"Maximum Prompt Length exceeded",
		"context window exceeded",
		"the context window is exceeded by this request",
		"input is too long",
		"API Error: 400 This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens.",
		"input exceeds the model context window",
		// Alignment with assistantwire: the older exceeds-context branch names prompt as a subject too.
		"prompt exceeds the model context length",
		"prompt exceeds context window",
		// A phrase-shaped input overflow stays positive when max_tokens is only an incidental note.
		"maximum context length reached for this request; max_tokens is configured as the output budget",
		// vLLM split accounting where the INPUT share itself exceeds the named ceiling (the numbers are swapped
		// against the output-budget sample): the input is already over the window, so the split veto must not fire.
		`This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion).`,
		`This model's maximum context length is 4,096 tokens. However, you requested 8,208 tokens (8,192 in the messages, 16 in the completion).`,
	}
	for _, text := range positives {
		if !contextTooLongMessage(text) {
			t.Errorf("contextTooLongMessage did not match overflow text %q", text)
		}
	}
	negatives := []string{
		"",
		"ordinary prose: the build passes",
		"command too long",
		"the command too long error came from the shell wrapper",
		"line too long",
		"this line too long warning is from the linter",
		"API Error: 400 Bad Request",
		`{"error":{"message":"invalid request"}}`,
		"API Error: 400 max_tokens: 1000000 exceeds the maximum output token limit of 64000",
		"The max_tokens parameter (8192) is greater than the maximum output tokens (4096) supported by this model",
		"maximum output token limit exceeded: requested 16384, limit 8192",
		"Output length 9000 exceeds max output length 8192",
		"Error: completion tokens 9000 exceed the completion token limit 8192",
		"max_completion_tokens=99999 is above the model's maximum output of 32768 tokens",
		// vLLM output-budget rejections that also phrase "maximum context length": the output priority wins.
		`'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens`,
		`This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).`,
		// Split accounting with the input share INSIDE the ceiling: the refusal is the output/completion budget,
		// even though the total requested tokens exceed the context window (numeric size comparison, #24951).
		`This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).`,
		`This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).`,
		`This model's maximum context length is 4096 tokens. However, you requested 4096 tokens (4096 in the messages, 0 in the completion).`,
		"API Error: 429 rate limit exceeded",
		"API Error: 401 invalid API key",
		"Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit.",
		"I fixed the prompt length issue by shortening the system prompt in our docs",
	}
	for _, text := range negatives {
		if contextTooLongMessage(text) {
			t.Errorf("contextTooLongMessage matched non-overflow text %q", text)
		}
	}

	// The split matchers keep their roles: phrase forms (including the prompt-subject old shape) live in
	// contextFailureWords; the numeric form lives in contextNumericOverflowWords and is vetoed by output wording.
	if !contextFailureWords.MatchString("prompt exceeds the model context length") {
		t.Error("the phrase matcher lost the prompt-subject exceeds-context branch")
	}
	if !contextNumericOverflowWords.MatchString(gatewayOverflow) {
		t.Error("the numeric matcher did not match the production fixture")
	}
	if !contextOutputTokenWords.MatchString("max_tokens exceeds the maximum output token limit") {
		t.Error("the output-token guard did not match its wording")
	}
}

// The same forms classify through FailureKindFor as a typed context-too-long failure on a 400 answer, including a
// plain-text gateway body; the negative shapes stay FailureOther.
func TestFailureKindForContextOverflowGatewayForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want FailureKind
	}{
		{"exact numeric gateway fixture as plain text", "prompt length 1202961 exceeds max length 1040384", FailureContextTooLong},
		{"numeric gateway fixture in an error envelope", `{"error":{"code":"invalid_request","message":"prompt length 1202961 exceeds max length 1040384"}}`, FailureContextTooLong},
		{"input numeric max tokens", `{"error":{"message":"input length 500000 exceeds max tokens 200000"}}`, FailureContextTooLong},
		{"prompt subject exceeds context length", `{"error":{"message":"prompt exceeds the model context length"}}`, FailureContextTooLong},
		{"bare prompt too long envelope", `{"error":{"message":"Prompt is too long"}}`, FailureContextTooLong},
		{"command too long plain text", "command too long", FailureOther},
		{"line too long plain text", "line too long", FailureOther},
		{"output max tokens envelope", `{"error":{"message":"max_tokens 1000000 exceeds the maximum output token limit of 64000"}}`, FailureOther},
		{"vllm max_tokens too large with context phrase", `{"error":{"message":"'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens"}}`, FailureOther},
		{"vllm completion split over context", `{"error":{"message":"This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion)."}}`, FailureOther},
		{"vllm split with input share above ceiling is input overflow", `{"error":{"message":"This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."}}`, FailureContextTooLong},
		{"vllm split with small input and large completion is output budget", `{"error":{"message":"This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion)."}}`, FailureOther},
		{"vllm split with input at the ceiling and large completion is output budget", `{"error":{"message":"This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion)."}}`, FailureOther},
		{"plain 400 text", "400 Bad Request", FailureOther},
		{"image limit stays its own class", `{"error":{"message":"Request too large (max 32MB)"}}`, FailureOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FailureKindFor(http.StatusBadRequest, []byte(tc.body)); got != tc.want {
				t.Fatalf("FailureKindFor(400, %q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

func TestFailureKindOfUnwraps(t *testing.T) {
	base := errors.New("synthetic upstream failure")
	err := withFailureKind(fmt.Errorf("outer: %w", base), FailureModelUnavailable)
	if !IsModelUnavailable(fmt.Errorf("call: %w", err)) || IsContextTooLong(err) {
		t.Fatalf("classification lost through wrapping: %v", err)
	}
	if !errors.Is(err, base) || err.Error() != "outer: synthetic upstream failure" {
		t.Fatalf("error identity or text changed: %v", err)
	}
	if FailureKindOf(nil) != FailureOther || FailureKindOf(base) != FailureOther {
		t.Fatal("unclassified error acquired a kind")
	}
}

func TestHTTPStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"failed HTTP answer", fmt.Errorf("call: %w", &httpError{status: 429, code: "rate_limit_error"}), 429},
		{"Messages error event after a 200", &streamFailure{status: 529, kind: "overloaded_error", msg: "overloaded"}, 529},
		{"no answer", fmt.Errorf("post: %w", context.DeadlineExceeded), 0},
		{"a reply's own problem", ErrTruncated, 0},
		{"none", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HTTPStatus(tc.err); got != tc.want {
				t.Fatalf("HTTPStatus = %d, want %d", got, tc.want)
			}
		})
	}
}
