package record

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxReplyPolicyMergedContentVersionIsUnambiguous(t *testing.T) {
	// The old merged encoding appended source/truncation fields directly after Context. This ordinary Context is exactly
	// the byte sequence produced for the truncated item below, so the two different authorization states collided.
	suffix := "\x00sources\x001\x001\x00a\x00truncated\x00true"
	ordinary := &InboxItem{Source: "a", Last: "1", Context: "x" + suffix}
	truncated := &InboxItem{Source: "a", Last: "1", Context: "x", ReplyContextTruncated: true}
	if ReplyPolicyContentVersion(ordinary) == ReplyPolicyContentVersion(truncated) {
		t.Fatal("ordinary and truncated content share an authorization version through ambiguous concatenation")
	}
}

func TestInboxReplyPolicyServerCategoryMappingAndFailClosed(t *testing.T) {
	if got := len(OwnerOnlyReplyPolicyCategories()); got != 4 {
		t.Fatalf("expected 4 owner-only categories, got %d", got)
	}
	if got := len(BotReplyPolicyCategories()); got != 5 {
		t.Fatalf("expected 5 bot categories, got %d", got)
	}

	spec := CompileReplyPolicy(assistantwire.InboxReplyPolicyConfig{Enabled: true, Revision: "v1"})
	if !spec.Enabled() || !strings.HasPrefix(spec.Revision(), "v1@") {
		t.Fatalf("unexpected compiled policy: %+v", spec)
	}

	if cat, route, err := spec.Resolve(ReplyCategoryRoutineReply); err != nil || cat != ReplyCategoryRoutineReply || route != assistantwire.ReplyRouteOwnerDraft {
		t.Fatalf("routine_reply resolution failed: cat=%q route=%q err=%v", cat, route, err)
	}
	for _, cat := range OwnerOnlyReplyPolicyCategories() {
		if _, route, err := spec.Resolve(cat); err != nil || route != assistantwire.ReplyRouteOwnerOnly {
			t.Fatalf("owner-only category %q resolved to route=%q err=%v", cat, route, err)
		}
	}
	for _, cat := range BotReplyPolicyCategories() {
		if _, route, err := spec.Resolve(cat); err != nil || route != assistantwire.ReplyRouteBot {
			t.Fatalf("bot category %q resolved to route=%q err=%v", cat, route, err)
		}
	}
	if _, route, err := spec.Resolve(ReplyCategoryNoReply); err != nil || route != assistantwire.ReplyRouteNoReply {
		t.Fatalf("no_reply resolution failed: route=%q err=%v", route, err)
	}
	for _, unknown := range []string{"", "   ", "unknown_category", assistantwire.ReplyRouteOwnerDraft} {
		if _, route, err := spec.Resolve(unknown); err == nil || route != "" {
			t.Fatalf("unknown category %q must fail closed: route=%q err=%v", unknown, route, err)
		}
	}

	invalidRouteSpec := CompileReplyPolicy(assistantwire.InboxReplyPolicyConfig{
		Enabled:    true,
		Categories: map[string]string{"custom_cat": "auto_send"},
	})
	if _, route, err := invalidRouteSpec.Resolve("custom_cat"); err == nil || route != "" {
		t.Fatalf("invalid route must fail closed: route=%q err=%v", route, err)
	}

	ambiguousSpec := CompileReplyPolicy(assistantwire.InboxReplyPolicyConfig{
		Enabled: true,
		Categories: map[string]string{
			"Routine": assistantwire.ReplyRouteOwnerDraft,
			"routine": assistantwire.ReplyRouteOwnerOnly,
		},
	})
	if _, route, err := ambiguousSpec.Resolve("routine"); err == nil || route != "" {
		t.Fatalf("conflicting normalized category keys must fail closed: route=%q err=%v", route, err)
	}

	spec2 := CompileReplyPolicy(assistantwire.InboxReplyPolicyConfig{Enabled: true, Revision: "v2"})
	if spec.Revision() == spec2.Revision() {
		t.Fatalf("different revisions must produce different effective revisions: %q", spec.Revision())
	}
	specEdited := CompileReplyPolicy(assistantwire.InboxReplyPolicyConfig{
		Enabled:    true,
		Revision:   "v1",
		Categories: map[string]string{ReplyCategoryRoutineReply: assistantwire.ReplyRouteOwnerOnly},
	})
	if spec.Revision() == specEdited.Revision() {
		t.Fatalf("editing categories must change effective revision even with same explicit revision: %q", spec.Revision())
	}
}
