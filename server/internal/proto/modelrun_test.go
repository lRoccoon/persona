package proto

import "testing"

// A run's whole answer that is the CLI's error output is no answer (#18444, #22224): the kind says what went wrong and
// the words are the service's. Text that only mentions such a line after other content, or holds one inside JSON, is
// still an answer.
func TestCLIErrorKind(t *testing.T) {
	const thirdParty = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s."
	for _, c := range []struct{ text, kind, words string }{
		{"⚠ " + thirdParty, CLIErrorQuota, thirdParty},
		{"\n⚠️ " + thirdParty + "\n", CLIErrorQuota, thirdParty},
		{"⚠️ RESOURCE_EXHAUSTED (code 429): " + thirdParty, CLIErrorQuota, thirdParty},
		{"RESOURCE_EXHAUSTED (code 429): " + thirdParty, CLIErrorQuota, thirdParty},
		{"⚠ RESOURCE_EXHAUSTED (code 429): " + thirdParty, CLIErrorQuota, thirdParty},
		{"⚠ Individual quota reached. Resets in 5h.", CLIErrorQuota, "Individual quota reached. Resets in 5h."},
		{"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h.", CLIErrorQuota, "Individual quota reached. Resets in 118h."},
		{"\n⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 30h.\n", CLIErrorQuota, "Individual quota reached. Resets in 30h."},
		{"⚠ FAILED_PRECONDITION (code 400): The quota for this project is used up.", CLIErrorQuota, "The quota for this project is used up."},
		{"⚠ UNAVAILABLE (code 429): Slow down.", CLIErrorQuota, "Slow down."},
		{"⚠ UNAUTHENTICATED (code 401): Please sign in.", CLIErrorSignedOut, "Please sign in."},
		{"⚠ INTERNAL (code 500): Something went wrong.", CLIErrorOther, "Something went wrong."},
		// Multi-line ⚠ errors and ⚠ errors without (code NNN).
		{"⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached.\nResets in 118h.", CLIErrorQuota, "Individual quota reached.\nResets in 118h."},
		{"⚠ RESOURCE_EXHAUSTED: Individual quota reached.", CLIErrorQuota, "Individual quota reached."},
		{"⚠ UNAUTHENTICATED: Session expired.\nPlease sign in again.", CLIErrorSignedOut, "Session expired.\nPlease sign in again."},
		{"⚠ INTERNAL: Service temporarily unavailable.\nPlease retry.", CLIErrorOther, "Service temporarily unavailable.\nPlease retry."},
		{"⚠ Error: upstream connection reset", CLIErrorOther, "upstream connection reset"},
		{"⚠ API error: quota exceeded for this model", CLIErrorQuota, "quota exceeded for this model"},
		{"⚠ API error: unauthenticated (401)", CLIErrorSignedOut, "unauthenticated (401)"},
		// Known agy stream-interrupted and execution-terminated sentinel strings.
		{"API error: The stream was interrupted", CLIErrorOther, "API error: The stream was interrupted"},
		{"API error: The stream was interrupted. Please continue.", CLIErrorOther, "API error: The stream was interrupted. Please continue."},
		{"⚠ API error: The stream was interrupted.\nPlease continue from where you left off.", CLIErrorOther, "API error: The stream was interrupted.\nPlease continue from where you left off."},
		{"The stream was interrupted. Please continue.", CLIErrorOther, "The stream was interrupted. Please continue."},
		{"Agent execution terminated due to error", CLIErrorOther, "Agent execution terminated due to error"},
		{"Agent execution terminated due to error.", CLIErrorOther, "Agent execution terminated due to error."},
		{"⚠ Agent execution terminated due to error: backend closed", CLIErrorOther, "Agent execution terminated due to error: backend closed"},
		// Normal answers and prose that must not match.
		{"", "", ""},
		{"OK", "", ""},
		{"Here is the answer about quota planning.", "", ""},
		{thirdParty, "", ""},
		{"The CLI printed:\n⚠ " + thirdParty, "", ""},
		{`{"message":"⚠ Third-party quota reached."}`, "", ""},
		{"⚠ Third-party quota reached.\nHere is how I handled the error.", "", ""},
		{"⚠ Individual quota reached a new high today.", "", ""},
		{`{"texts":["⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached."]}`, "", ""},
		{"Done.\n⚠ RESOURCE_EXHAUSTED (code 429): Slow down.", "", ""},
		{"⚠ Careful: this deletes files.", "", ""},
		{"⚠ failed (code 400): x", "", ""},
		{"The stream was interrupted while reading disk, so I retried.", "", ""},
		{"The log says Agent execution terminated due to error yesterday.", "", ""},
	} {
		if kind, words := CLIErrorKind(c.text); kind != c.kind || words != c.words {
			t.Errorf("%q: %q %q, want %q %q", c.text, kind, words, c.kind, c.words)
		}
	}
}

// A check that passed with the CLI's error line as its answer is the failure the line names; a real answer and a
// check that already failed stay as they are.
func TestLauncherCheckFailsOnCLIError(t *testing.T) {
	const line = "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h."
	c := LauncherCheck{OK: true, Agent: "agy", Model: "m", Answer: line, Millis: 204}
	c.FailOnCLIError()
	if c.OK || c.Error != line || c.Answer != "" || c.Agent != "agy" || c.Model != "m" || c.Millis != 204 {
		t.Fatalf("a quota line passed the check: %+v", c)
	}
	ok := LauncherCheck{OK: true, Answer: "OK"}
	ok.FailOnCLIError()
	if !ok.OK || ok.Answer != "OK" || ok.Error != "" {
		t.Fatalf("an answer failed the check: %+v", ok)
	}
	failed := LauncherCheck{Error: "connect refused", Answer: line}
	failed.FailOnCLIError()
	if failed.OK || failed.Error != "connect refused" || failed.Answer != line {
		t.Fatalf("a failed check changed: %+v", failed)
	}
}
