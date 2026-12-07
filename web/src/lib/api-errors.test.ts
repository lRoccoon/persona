// @vitest-environment jsdom
// Unit tests for #24951: context_too_long recognition mirroring images_too_large (#13045). The hub sends the wire
// code `context_too_long`; older hubs may only forward the gateway's raw text, so the matcher covers both the code and
// the established gateway wordings while leaving output-token and unrelated 400 text alone.
import { afterEach, describe, expect, it } from "vitest";
import {
  CONTEXT_TOO_LONG_CODE,
  compactResendKind,
  contextTooLongError,
  isBareContextTooLongLine,
  outputBudgetRejection,
  parseAPIError,
  parseRetryAPIError,
  retryable,
} from "./api-errors";
import { initI18n, t } from "../i18n";

// The exact numeric gateway string from the #24951 report.
const NUMERIC_GATEWAY = "prompt length 1202961 exceeds max length 1040384";

// Parity table for the web port of the hub's assistantwire.ContextTooLongErrorText classifier, plus the
// web-only recognition of the `context_too_long` wire code literal. Every row was cross-checked against the Go
// regexes in server/internal/assistantwire/turn_failure.go.
const POSITIVE_TEXTS = [
  // Claude Code's own line, every casing and with its compaction suffix / API prefix.
  "prompt is too long",
  "Prompt is too long",
  "PROMPT IS TOO LONG",
  "Prompt is too long · automatic compaction failed: no assistant message in summarization response",
  "API Error: 400 Prompt is too long",
  "input is too long",
  "Request is too long for this gateway",
  "message is too long",
  // The observed numeric fixture and its generalized siblings.
  NUMERIC_GATEWAY,
  `API Error: 400 ${NUMERIC_GATEWAY}`,
  "input length 500000 exceeds max tokens 200000",
  "input length 900001 exceeds maximum length 800000",
  "request length 1200000 exceeds max tokens 1040384",
  "message length 500000 exceeds maximum tokens 200000",
  "prompt  length  1202961  exceeds  max  length  1040384",
  "prompt length 100 exceeds max length 50",
  // Punctuation/colon with thousands separators, underscore field names with '=', comparator form.
  "request length: 12,029,610 exceeds maximum length: 1,040,384",
  "message_length=999 exceeds max_length=888",
  "context length exceeded: 200001 > 200000",
  // Machine code and provider sentences, including the verb-first window shape.
  "context_length_exceeded",
  '{"error":{"code":"context_length_exceeded","message":"request rejected"}}',
  "maximum context length",
  "This model's maximum context length is 200000 tokens.",
  "maximum prompt length reached",
  "Maximum Prompt Length Exceeded",
  "context window exceeded",
  "the context window is exceeded by this request",
  "This model's context window of 200000 tokens has been exceeded",
  "API Error: 400 input exceeds the model context window of this model",
  // The web matcher also normalizes the hub wire code when it appears in error text (fixCode).
  "context_too_long",
  'API Error: 400 {"error":{"code":"context_too_long","message":"..."}}',
];

const NEGATIVE_TEXTS = [
  // Unrelated "too long" phrases.
  "command too long",
  "the command too long failure came from the shell wrapper",
  "line too long",
  "this line too long warning is from the linter",
  "The build passes and the tests are green.",
  "I fixed the prompt length issue by shortening the system prompt in our docs.",
  "I fixed the prompt length warning by trimming the file",
  // Generic HTTP / unrelated envelopes.
  "API Error: 400 Bad Request",
  '{"error":{"message":"invalid request"}}',
  "API Error: 429 Too Many Requests",
  "API Error: 401 Invalid API key",
  'API Error: 400 {"error":{"message":"Invalid parameter: temperature"}}',
  // Output-side token budgets: the numeric branch is vetoed by the whole-text output marker.
  "API Error: 400 max_tokens: 1000000 exceeds the maximum output token limit of 64000",
  "The max_tokens parameter (8192) is greater than the maximum output tokens (4096) supported by this model",
  "maximum output token limit exceeded: requested 16384, limit 8192",
  "Output length 9000 exceeds max output length 8192",
  "Error: completion tokens 9000 exceed the completion token limit 8192",
  "max_completion_tokens=99999 is above the model's maximum output of 32768 tokens",
  "API Error: 400 max_tokens 12000 exceeds maximum output tokens 8192",
  "This model's maximum output tokens is 8192; the requested max_tokens was 12000",
  "output length 12000 exceeds max tokens 8192",
  // Mixed parity probes: the web decision must equal the server classifier's.
  // A: the input-subject clause has no in-bounds digits; the numeric clause is output-side ("output length").
  "the request length limit is fine; output length 9000 exceeds max tokens 8192",
  // B: the input numeric shape matches, but the whole text carries the `max_tokens` output veto.
  "message length 100000 exceeds max length 50000; max_tokens output limit 64000",
  // vLLM output-budget rejections that also contain the phrase "maximum context length": the explicit
  // output-parameter / completion-split priority must win over the phrase branch (three-end parity, #24951).
  "'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens",
  "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).",
  // Split accounting with the input share inside the ceiling: the completion/output budget caused the refusal.
  "This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).",
  "This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).",
  "This model's maximum context length is 4096 tokens. However, you requested 4096 tokens (4096 in the messages, 0 in the completion).",
  // The image-limit family stays the image classifier's job.
  "Request too large (max 32MB). Accumulated images and attachments pushed the request over the limit.",
  "API Error: an image in the conversation could not be processed and was removed.",
  // The strict bounded spans do not cross a newline between the subject and "length" (server parity).
  "prompt\nlength 1202961\nexceeds max length 1040384",
];

// The swapped vLLM accounting: the broken-out INPUT share is above the named ceiling, so the input itself is
// over the window and the split veto must be suppressed by the numeric size comparison (three-end parity, #24951).
const VLLM_INPUT_OVERFLOW_TEXTS = [
  "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion).",
  "This model's maximum context length is 4,096 tokens. However, you requested 8,208 tokens (8,192 in the messages, 16 in the completion).",
];

afterEach(async () => {
  await initI18n("zh-Hans");
});

describe("contextTooLongError matcher (#24951, server parity)", () => {
  it.each(POSITIVE_TEXTS)("recognizes the context-too-long wording: %j", (text) => {
    expect(contextTooLongError(text)).toBe(true);
  });

  it.each(NEGATIVE_TEXTS)("does not misclassify unrelated, output-side or mixed text: %j", (text) => {
    expect(contextTooLongError(text)).toBe(false);
  });

  it("matches the exact numeric gateway string with its digits and a trailing newline", () => {
    expect(contextTooLongError(NUMERIC_GATEWAY)).toBe(true);
    expect(contextTooLongError(`${NUMERIC_GATEWAY}\n`)).toBe(true);
  });

  it("accepts punctuation and separator variants explicitly", () => {
    expect(contextTooLongError("request length: 12,029,610 exceeds maximum length: 1,040,384")).toBe(true);
    expect(contextTooLongError("message_length=999 exceeds max_length=888")).toBe(true);
    expect(contextTooLongError("context length exceeded: 200001 > 200000")).toBe(true);
    expect(contextTooLongError("input exceeds the model context window")).toBe(true);
  });

  it("applies the output-token veto to the numeric branch but keeps the phrase branch", () => {
    // Mixed probe B: numeric input shape + whole-text max_tokens veto -> false (matches assistantwire).
    expect(contextTooLongError("message length 100000 exceeds max length 50000; max_tokens output limit 64000")).toBe(false);
    // A phrase match with only an incidental max_tokens note is not vetoed by the narrow parameter priority.
    expect(contextTooLongError("maximum context length reached; max_tokens output limit 64000")).toBe(true);
  });

  it("gives explicit output-budget refusals priority over the phrase branch (vLLM parity)", () => {
    const vllmParam =
      "'max_tokens' or 'max_completion_tokens' is too large: 8192. This model's maximum context length is 4096 tokens and your request has 16 input tokens";
    const vllmSplit =
      "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).";
    expect(contextTooLongError(vllmParam)).toBe(false);
    expect(contextTooLongError(vllmSplit)).toBe(false);
    // The same samples through the retry/raw normalization stay non-context errors.
    const viaRetry = parseRetryAPIError(vllmParam);
    expect(viaRetry).not.toBeNull();
    expect(viaRetry!.code).toBeUndefined();
    // A genuine input numeric overflow that names the spaced ceiling "max tokens" stays positive: the narrow
    // parameter-first pattern must not mistake the ceiling noun for the max_tokens parameter rejection.
    expect(contextTooLongError("input length 500000 exceeds max tokens 200000")).toBe(true);
  });

  it("compares the split counts with the vLLM ceiling: an input share above the ceiling is input overflow", () => {
    for (const text of VLLM_INPUT_OVERFLOW_TEXTS) {
      expect(outputBudgetRejection(text)).toBe(false);
      expect(contextTooLongError(text)).toBe(true);
      // Claude Code carries gateway sentences behind its "API Error:" answer prefix; the session turn-error path
      // normalizes a raw line through parseRetryAPIError. Both wire the classifier to the context code.
      const info = parseAPIError(`API Error: ${text}`);
      expect(info).not.toBeNull();
      expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
      expect(info!.transient).toBe(false);
      expect(parseRetryAPIError(text)?.code).toBe(CONTEXT_TOO_LONG_CODE);
    }
    // The symmetric output-budget shapes keep the exclusion when the input share fits the ceiling.
    for (const text of [
      "This model's maximum context length is 4096 tokens. However, you requested 5100 tokens (100 in the messages, 5000 in the completion).",
      "This model's maximum context length is 4096 tokens. However, you requested 5000 tokens (3000 in the messages, 2000 in the completion).",
      "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (16 in the messages, 8192 in the completion).",
    ]) {
      expect(outputBudgetRejection(text)).toBe(true);
      expect(contextTooLongError(text)).toBe(false);
    }
  });

  it("treats missing or empty text as not a context error", () => {
    expect(contextTooLongError()).toBe(false);
    expect(contextTooLongError(null)).toBe(false);
    expect(contextTooLongError(undefined)).toBe(false);
    expect(contextTooLongError("")).toBe(false);
    expect(contextTooLongError("   ")).toBe(false);
  });
});

describe("compactResendKind", () => {
  it("names context_too_long from either the line code or the session code", () => {
    expect(compactResendKind(CONTEXT_TOO_LONG_CODE, undefined)).toBe(CONTEXT_TOO_LONG_CODE);
    expect(compactResendKind(undefined, CONTEXT_TOO_LONG_CODE)).toBe(CONTEXT_TOO_LONG_CODE);
    expect(compactResendKind("context_too_long", "images_too_large")).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("keeps images_too_large and returns null for other codes", () => {
    expect(compactResendKind("images_too_large", undefined)).toBe("images_too_large");
    expect(compactResendKind(undefined, "images_too_large")).toBe("images_too_large");
    expect(compactResendKind("auth_failed", "bad_request")).toBeNull();
    expect(compactResendKind(undefined, undefined)).toBeNull();
  });
});

describe("context_too_long wiring through parseAPIError", () => {
  it("maps the coded wire string and raw gateway text to CONTEXT_TOO_LONG_CODE and marks it non-retryable", () => {
    const coded = parseAPIError("API Error: context_too_long");
    expect(coded).not.toBeNull();
    expect(coded!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(coded!.transient).toBe(false);
    expect(retryable(coded!)).toBe(false);

    const numeric = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`);
    expect(numeric).not.toBeNull();
    expect(numeric!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(numeric!.transient).toBe(false);
    expect(retryable(numeric!)).toBe(false);
    expect(numeric!.raw).toBe(`API Error: ${NUMERIC_GATEWAY}`);

    // An older hub's bare raw text reaches the same normalization through the retry/session-turn path.
    const bare = parseRetryAPIError(NUMERIC_GATEWAY);
    expect(bare).not.toBeNull();
    expect(bare!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(bare!.transient).toBe(false);
    expect(bare!.raw).toBe(NUMERIC_GATEWAY);
  });

  it("explains the failure with the localized zh-Hans title (the suite's catalog)", () => {
    const info = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`)!;
    expect(info.reason).toBe(t("lib-api-errors.context_too_long"));
    expect(info.reason).toBe("这个对话已经超出模型的上下文长度上限。");
    expect(t("lib-api-errors.context_too_long_hint")).toBe("Persona 可以压缩较早的消息，然后重新发送你刚才的消息。");
  });

  it("returns the English title and hint under the en catalog", async () => {
    await initI18n("en");
    const info = parseAPIError(`API Error: ${NUMERIC_GATEWAY}`)!;
    expect(info.reason).toBe("This conversation has grown beyond the model's context limit.");
    expect(t("lib-api-errors.context_too_long_hint")).toBe("Persona can compact the earlier messages and resend your last message.");
  });

  it("keeps the images_too_large classification and copy unchanged", () => {
    const info = parseAPIError("API Error: Request too large (max 32MB). Accumulated images pushed the request over the limit.")!;
    expect(info.code).toBe("images_too_large");
    expect(info.reason).toBe(t("lib-api-errors.images_too_large"));
    expect(contextTooLongError("Request too large (max 32MB)")).toBe(false);
  });
});

describe("bare canonical Prompt is too long lines (#24951)", () => {
  it.each([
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
  ])("parses the whole canonical line %j as context_too_long and marks it non-retryable", (text) => {
    const info = parseAPIError(text);
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(info!.transient).toBe(false);
    expect(retryable(info!)).toBe(false);
    expect(info!.reason).toBe(t("lib-api-errors.context_too_long"));
    expect(isBareContextTooLongLine(text)).toBe(true);
  });

  it("accepts the bare line through the retry/turn normalization too", () => {
    const info = parseRetryAPIError("Prompt is too long · automatic compaction failed");
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("parses the historical full compaction-failed suffix as a context error on its own line", () => {
    const full =
      "Prompt is too long · automatic compaction failed: no assistant message in summarization response";
    const info = parseAPIError(full);
    expect(info).not.toBeNull();
    expect(info!.code).toBe(CONTEXT_TOO_LONG_CODE);
    expect(info!.raw).toBe(full);
    expect(parseRetryAPIError(full)?.code).toBe(CONTEXT_TOO_LONG_CODE);
  });

  it("does not turn ordinary sentences discussing the phrase into an error card", () => {
    const prose = [
      // The exact explanation sentence from the #24951 final tuning must stay a normal reply.
      "Prompt is too long means your request exceeds the model window.",
      'I saw a "Prompt is too long" error and compacted the chat.',
      "The docs explain what a Prompt is too long failure means.",
      "Prompt is too long because the conversation grew beyond the window.",
      "She asked why the log said Prompt is too long · automatic compaction failed after the retry.",
      "We discussed the line \"Prompt is too long · automatic compaction failed\" in the postmortem.",
      "The user typed: Prompt is too long, please shorten the history.",
      "Prompt is too long\nsecond line of a real reply",
    ];
    for (const text of prose) {
      expect(parseAPIError(text)).toBeNull();
      expect(isBareContextTooLongLine(text)).toBe(false);
    }
  });
});
