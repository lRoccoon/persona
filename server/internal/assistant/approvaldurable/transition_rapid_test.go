package approvaldurable

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The rapid group locks the transition invariants the Stage 2 move preserved.
// It is intentionally all in-memory and clock-driven: no real sleeps, no Service,
// no database. Each property is stated as an independent hard invariant rather
// than a copy of the implementation.

// TestRapidMirrorKnownReadNeverMirrored is the core mirror security invariant:
// a tool classified as a known read can never be projected as a write mirror,
// independent of every allowlist/flag combination.
func TestRapidMirrorKnownReadNeverMirrored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringN(0, 16, 16).Draw(t, "name")
		if rapid.Bool().Draw(t, "biasKnownRead") {
			name = rapid.SampledFrom([]string{
				"Read", "Glob", "Grep", "WebFetch", "WebSearch",
				"inbox_suggest", "kb_get", "kb_graph", "kb_list", "kb_search",
				"mail_read", "mail_mailboxes", "mail_search", "lark_chats", "lark_messages",
				"a2a_get", "a2a_read", "todo_decisions",
			}).Draw(t, "knownReadName")
		}
		inbox := rapidBoolMap(t, []string{"Read", "mail_read", "custom_read"})
		phone := rapidBoolMap(t, []string{"Read", "phone_read"})
		custom := rapidStringSlice(t, []string{"Bash", "Write", "custom_write"})
		hasCustom := rapid.Bool().Draw(t, "hasCustom")
		extKnown := rapid.Bool().Draw(t, "extKnown")
		extReadOnly := rapid.Bool().Draw(t, "extReadOnly")
		ix := proto.Interaction{
			ToolName:       rapid.SampledFrom([]string{"Bash", "Read", "WebFetch", "Write", ""}).Draw(t, "tool"),
			WriteOperation: rapid.Bool().Draw(t, "writeOp"),
			AlwaysKeys:     []string{rapid.SampledFrom([]string{"lark:x", "other", ""}).Draw(t, "always")},
		}

		knownRead := MirrorKnownReadTool(name, inbox, phone)
		allowed := MirrorToolAllowed(name, ix, inbox, phone, custom, hasCustom, extKnown, extReadOnly)
		if knownRead && allowed {
			t.Fatalf("known read tool %q was mirrored as a write (ix=%+v custom=%v hasCustom=%v ext=%v/%v)",
				name, ix, custom, hasCustom, extKnown, extReadOnly)
		}
		// The decision is a pure function: repeating it must be stable.
		if again := MirrorToolAllowed(name, ix, inbox, phone, custom, hasCustom, extKnown, extReadOnly); again != allowed {
			t.Fatalf("mirror decision for %q is nondeterministic", name)
		}
	})
}

func rapidBoolMap(t *rapid.T, keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		if rapid.Bool().Draw(t, "include") {
			m[k] = rapid.Bool().Draw(t, "value")
		}
	}
	return m
}

func rapidStringSlice(t *rapid.T, pool []string) []string {
	n := rapid.IntRange(0, 4).Draw(t, "nCustom")
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, rapid.SampledFrom(pool).Draw(t, "custom"))
	}
	return out
}
