package scheduledrun

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestIsLauncherFallbackErrorText(t *testing.T) {
	cases := []struct {
		name              string
		text              string
		wantFallback      bool
		wantDenied        bool
		wantTransientText string
	}{
		{
			name:              "gateway 502 account auth failure with sign in prompt",
			text:              "API Error: 502 Claude Code: Claude Code could not authenticate this account; sign in again.",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "gateway 502 could not authenticate without sign in",
			text:              "API Error: 502 Claude Code: Claude Code could not authenticate this account",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "not logged in",
			text:              "Not logged in · Please run /login",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "invalid api key",
			text:              "API Error: 401 invalid api key",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "invalid x-api-key",
			text:              "Failed to authenticate. API Error: 401 invalid x-api-key",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "account suspended",
			text:              "API Error: 403 account suspended by provider",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "account disabled",
			text:              "API Error: 403 account disabled",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "token revoked",
			text:              "API Error: 401 token revoked",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "key revoked",
			text:              "API Error: 401 key revoked",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "model not found",
			text:              `API Error: 404 {"error":{"code":"model_not_found","message":"model does not exist"}}`,
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "400 invalid_request wrapping model_not_found",
			text:              `API Error: 400 {"error":{"type":"invalid_request_error","code":"model_not_found","message":"The model foo does not exist"}}`,
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "selected model issue",
			text:              "There's an issue with the selected model (foo). It may not exist.",
			wantFallback:      true,
			wantTransientText: "",
		},
		{
			name:              "context length excluded",
			text:              "prompt is too long: context_length_exceeded",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "inline media budget excluded",
			text:              "mediaresolve: inline media budget exceeded",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "image limit excluded",
			text:              "API Error: 400 image limit reached for this conversation",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "aborted by user excluded",
			text:              "request was aborted by user",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "tool loop excluded",
			text:              "stopped after tool loop detected",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "safeguards excluded",
			text:              "API Error: 500 The model's safeguards flagged this request",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "plain 400 excluded",
			text:              "API Error: 400 invalid_request_error: bad field",
			wantFallback:      false,
			wantDenied:        false,
			wantTransientText: "",
		},
		{
			name:              "plain 413 excluded",
			text:              "API Error: 413 payload too large",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "plain 422 excluded",
			text:              "API Error: 422 unprocessable entity",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "transient 503 excluded",
			text:              "API Error: 503 Service Unavailable",
			wantFallback:      false,
			wantDenied:        false,
			wantTransientText: "5xx",
		},
		{
			name:              "transient 429 excluded",
			text:              "API Error: 429 Too Many Requests",
			wantFallback:      false,
			wantDenied:        false,
			wantTransientText: "429",
		},
		{
			name:              "denied marker overrides auth marker",
			text:              "API Error: 413 payload too large; sign in again",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "context overflow overrides model_not_found",
			text:              "prompt is too long while looking up model_not_found",
			wantFallback:      false,
			wantDenied:        true,
			wantTransientText: "",
		},
		{
			name:              "empty",
			text:              "   ",
			wantFallback:      false,
			wantDenied:        false,
			wantTransientText: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsLauncherFallbackDeniedText(tc.text); got != tc.wantDenied {
				t.Fatalf("IsLauncherFallbackDeniedText(%q) = %v, want %v", tc.text, got, tc.wantDenied)
			}
			if got := IsLauncherFallbackErrorText(tc.text); got != tc.wantFallback {
				t.Fatalf("IsLauncherFallbackErrorText(%q) = %v, want %v", tc.text, got, tc.wantFallback)
			}
			if got := ClassifyTransientErrorText(tc.text); got != tc.wantTransientText {
				t.Fatalf("ClassifyTransientErrorText(%q) = %q, want %q", tc.text, got, tc.wantTransientText)
			}
		})
	}
}

func TestLauncherFallbackErrorTextProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		denied := rapid.SampledFrom(append(append([]string(nil), launcherFallbackDeniedMarkers...), "413", "422")).Draw(t, "denied")
		allowed := rapid.SampledFrom(launcherFallbackMarkers).Draw(t, "allowed")
		prefix := rapid.StringMatching(`[a-zA-Z0-9 :_-]{0,16}`).Draw(t, "prefix")
		suffix := rapid.StringMatching(`[a-zA-Z0-9 :_-]{0,16}`).Draw(t, "suffix")

		mixed := prefix + " " + denied + " " + allowed + " " + suffix
		if !IsLauncherFallbackDeniedText(mixed) {
			t.Fatalf("expected denied marker %q in %q to be denied", denied, mixed)
		}
		if IsLauncherFallbackErrorText(mixed) {
			t.Fatalf("denied marker %q must veto launcher fallback even with allowed marker %q in %q", denied, allowed, mixed)
		}
	})

	rapid.Check(t, func(t *rapid.T) {
		allowed := rapid.SampledFrom(launcherFallbackMarkers).Draw(t, "allowed")
		upper := rapid.Bool().Draw(t, "upper")
		if upper {
			allowed = strings.ToUpper(allowed)
		}
		prefix := rapid.StringMatching(`[a-z]{0,10}`).Draw(t, "prefix")
		suffix := rapid.StringMatching(`[a-z]{0,10}`).Draw(t, "suffix")
		text := prefix + " " + allowed + " " + suffix
		if !IsLauncherFallbackErrorText(text) {
			t.Fatalf("expected launcher fallback match for %q", text)
		}
	})
}
