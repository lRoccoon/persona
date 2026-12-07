package assistantwire

import "testing"

// #24951: ContextTooLongErrorText recognizes every established and gateway numeric form of an input context
// overflow, is nil/empty-safe and case-insensitive, and stays negative on command/line length, ordinary prose,
// plain HTTP 400 text and output-side token-limit errors.
func TestContextTooLongErrorText(t *testing.T) {
	const gatewayOverflow = "prompt length 1202961 exceeds max length 1040384"
	for _, tc := range []struct {
		name string
		text string
		want bool
	}{
		{"empty", "", false},
		{"whitespace only", "   \n\t ", false},
		{"nil-like empty", "", false},

		// Claude Code's own line, in every casing and with its compaction suffix.
		{"prompt is too long lowercase", "prompt is too long", true},
		{"Prompt is too long capitalized", "Prompt is too long", true},
		{"PROMPT IS TOO LONG uppercase", "PROMPT IS TOO LONG", true},
		{"with automatic compaction suffix", "Prompt is too long · automatic compaction failed: no assistant message in summarization response", true},
		{"prefixed by API Error", "API Error: 400 Prompt is too long", true},
		{"input is too long", "input is too long", true},
		{"request is too long", "Request is too long for this gateway", true},
		{"message is too long", "message is too long", true},

		// The observed gateway numeric form and its generalized siblings.
		{"exact production numeric fixture", gatewayOverflow, true},
		{"numeric fixture after API Error prefix", "API Error: 400 " + gatewayOverflow, true},
		{"input length max tokens", "input length 500000 exceeds max tokens 200000", true},
		{"request length with punctuation and thousands", "request length: 12,029,610 exceeds maximum length: 1,040,384", true},
		{"message length underscore keys", "message_length=999 exceeds max_length=888", true},
		{"prompt length flexible spacing", "prompt  length  1202961  exceeds  max  length  1040384", true},
		{"small numeric counts", "prompt length 100 exceeds max length 50", true},

		// Machine code and provider sentences.
		{"context_length_exceeded code", "context_length_exceeded", true},
		{"code inside an envelope", `{"error":{"code":"context_length_exceeded","message":"request rejected"}}`, true},
		{"maximum context length", "maximum context length", true},
		{"maximum context length is tokens", "This model's maximum context length is 200000 tokens.", true},
		{"maximum prompt length", "maximum prompt length reached", true},
		{"Maximum Prompt Length casing", "Maximum Prompt Length Exceeded", true},
		{"context window exceeded", "context window exceeded", true},
		{"context window is exceeded", "the context window is exceeded by this request", true},
		{"context length exceeded wording", "context length exceeded: 200001 > 200000", true},
		{"input exceeds model context window", "API Error: 400 input exceeds the model context window of this model", true},
		{"prompt exceeds model context length", "prompt exceeds the model context length", true},

		// Negatives: unrelated "too long" phrases.
		{"command too long", "command too long", false},
		{"command too long in prose", "the command too long failure came from the shell wrapper", false},
		{"line too long", "line too long", false},
		{"line too long linter prose", "this line too long warning is from the linter", false},
		{"ordinary prose", "The build passes and the tests are green.", false},
		{"prose about shortening a prompt", "I fixed the prompt length issue by shortening the system prompt in our docs.", false},
		{"plain HTTP 400", "API Error: 400 Bad Request", false},
		{"plain invalid request envelope", `{"error":{"message":"invalid request"}}`, false},
		{"rate limited 429", "API Error: 429 Too Many Requests", false},
		{"auth failure", "API Error: 401 Invalid API key", false},

		// Negatives: output-side token budgets, not input context.
		{"max_tokens parameter over output limit", "API Error: 400 max_tokens: 1000000 exceeds the maximum output token limit of 64000", false},
		{"max_tokens greater than maximum output tokens", "The max_tokens parameter (8192) is greater than the maximum output tokens (4096) supported by this model", false},
		{"maximum output token limit sentence", "maximum output token limit exceeded: requested 16384, limit 8192", false},
		{"output length exceeds max output length", "Output length 9000 exceeds max output length 8192", false},
		{"completion token limit", "Error: completion tokens 9000 exceed the completion token limit 8192", false},
		{"max_completion_tokens rejection", "max_completion_tokens=99999 is above the model's maximum output of 32768 tokens", false},

		// vLLM output-budget rejections that also contain the phrase "maximum context length": the explicit
		// output-parameter / completion-split priority runs before the phrase branch (#24951).
		{"vllm max_tokens parameter too large", `'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens`, false},
		{"vllm completion share alone exceeds context", `This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).`, false},
		{"vllm split input inside ceiling but completion over", `This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).`, false},
		{"vllm split input 3000 completion 2000 over total", `This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).`, false},
		{"vllm split input at ceiling with zero completion", `This model's maximum context length is 4096 tokens. However, you requested 4096 tokens (4096 in the messages, 0 in the completion).`, false},

		// The swapped vLLM accounting: the broken-out INPUT share (8192) is itself above the named ceiling
		// (4096), so the input really overflows and the split veto must be suppressed by the numeric comparison.
		{"vllm split input share above ceiling", `This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion).`, true},
		{"vllm split input above ceiling with thousands separators", `This model's maximum context length is 4,096 tokens. However, you requested 8,208 tokens (8,192 in the messages, 16 in the completion).`, true},

		// A genuine phrase-shaped input overflow stays positive when max_tokens is mentioned only incidentally
		// and the parameter itself is not rejected.
		{"phrase overflow with incidental max_tokens note", "maximum context length reached for this request; max_tokens is configured as the output budget", true},

		// The image-limit family stays a different classifier's job and must not be claimed here.
		{"image request too large", "Request too large (max 32MB). Accumulated images and attachments pushed the request over the limit.", false},
		{"image removed", "API Error: an image in the conversation could not be processed and was removed.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContextTooLongErrorText(tc.text); got != tc.want {
				t.Errorf("ContextTooLongErrorText(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

// The bare "Prompt is too long" line is recognized by CutOff through the anchored, case-insensitive canonical
// matcher ContextTooLongCanonicalLine (with the optional trailing period and the "· automatic compaction failed"
// suffix plus its reason separators). The broad APIErrorMarkers prefix entry was removed: a normal one-line English
// reply that starts with the words while explaining the error must stay an answer, not a turn error (#24951).
func TestContextTooLongCutOffCanonicalLine(t *testing.T) {
	positive := []string{
		"Prompt is too long",
		"prompt is too long",
		"PROMPT IS TOO LONG",
		"  Prompt is too long  ",
		"\tprompt is too long\n",
		"Prompt is too long.",
		"prompt is too long.",
		"Prompt is too long · automatic compaction failed",
		"prompt is too long · automatic compaction failed",
		"PROMPT IS TOO LONG · AUTOMATIC COMPACTION FAILED",
		"Prompt is too long · automatic compaction failed: no assistant message in summarization response",
		"Prompt is too long · automatic compaction failed - the summarization response had no assistant message",
		"Prompt is too long · automatic compaction failed (no assistant message in summarization response)",
	}
	for _, text := range positive {
		if !ContextTooLongCanonicalLine(text) {
			t.Errorf("ContextTooLongCanonicalLine(%q) = false, want true", text)
		}
		if !CutOff(text) {
			t.Errorf("CutOff(%q) = false, want true", text)
		}
		if !ErrorOnlyText(text) {
			t.Errorf("ErrorOnlyText(%q) = false, want true", text)
		}
	}

	negative := []string{
		// The exact ordinary explanation sentence from the #24951 final tuning must never be a turn error.
		"Prompt is too long means your request exceeds the model window.",
		"I saw a \"Prompt is too long\" error and compacted the chat.",
		"The docs explain what a Prompt is too long failure means.",
		"Prompt is too long because the conversation grew beyond the window.",
		"She asked why the log said Prompt is too long · automatic compaction failed after the retry.",
		"We discussed the line \"Prompt is too long · automatic compaction failed\" in the postmortem.",
		"The user typed: Prompt is too long, please shorten the history.",
		"Prompt is too long\nsecond line of a real reply",
		"",
	}
	for _, text := range negative {
		if ContextTooLongCanonicalLine(text) {
			t.Errorf("ContextTooLongCanonicalLine(%q) = true, want false", text)
		}
		if CutOff(text) {
			t.Errorf("CutOff(%q) = true, want false", text)
		}
		if ErrorOnlyText(text) {
			t.Errorf("ErrorOnlyText(%q) = true, want false", text)
		}
	}

	// The bare phrase must no longer be a broad prefix marker in APIErrorMarkers; the strict matcher owns it.
	for _, marker := range APIErrorMarkers {
		if marker == "Prompt is too long" {
			t.Fatal("APIErrorMarkers still carries the broad bare Prompt is too long prefix")
		}
	}

	// The case-insensitive content classifier still recognizes the lower-case line for the turn-error code chain.
	if !ContextTooLongErrorText("prompt is too long") {
		t.Error("the case-insensitive classifier must still recognize the lower-case line")
	}
	// The numeric gateway form is not an APIErrorMarkers prefix, but the hub's turnErrorCode calls
	// ContextTooLongErrorText directly and the node prune triggers on it from the synthetic record.
	if !ContextTooLongErrorText("prompt length 1202961 exceeds max length 1040384") {
		t.Error("the numeric gateway form must classify as context too long")
	}
}
