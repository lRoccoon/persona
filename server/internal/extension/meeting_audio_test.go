package extension

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMeetingAudioPointAndPermission(t *testing.T) {
	httpManifest := func(contributes map[string]any, granted bool) []byte {
		return with(t, func(m map[string]any) {
			m["runtime"] = map[string]any{"command": "bin/x", "http": true}
			m["activation_events"] = []any{"on_http"}
			m["contributes"] = contributes
			if granted {
				m["permissions"] = map[string]any{"meeting_audio": true}
			}
		})
	}

	m, err := Parse(httpManifest(map[string]any{
		"meeting_audio": []any{map[string]any{"id": "lark", "name": "Meeting audio", "kinds": []any{"lark"}}},
	}, true))
	if err != nil {
		t.Fatalf("Parse valid meeting_audio manifest: %v", err)
	}
	if got := m.Items("meeting_audio"); strings.Join(got, ",") != "lark" {
		t.Fatalf("Items = %v, want [lark]", got)
	}
	items := m.MeetingAudio()
	if len(items) != 1 || items[0].ID != "lark" || !slices.Equal(items[0].Kinds, []string{"lark"}) {
		t.Fatalf("MeetingAudio = %+v", items)
	}
	if p := Points["meeting_audio"]; p.Version != 1 || !p.NeedsHTTP || p.NeedsRPC || p.Namespace != "meeting_audio" {
		t.Fatalf("point = %+v", p)
	}
	if PointVersions()["meeting_audio"] != 1 {
		t.Fatal("PointVersions missing meeting_audio")
	}

	// Requires permissions.meeting_audio.
	if _, err := Parse(httpManifest(map[string]any{
		"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{"lark"}}},
	}, false)); err == nil || !strings.Contains(err.Error(), "permissions.meeting_audio") {
		t.Fatalf("missing permission error = %v", err)
	}

	// Requires HTTP runtime.
	if _, err := Parse(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{"lark"}}}}
		m["permissions"] = map[string]any{"meeting_audio": true}
	})); err == nil || !strings.Contains(err.Error(), "meeting_audio") {
		t.Fatalf("missing http error = %v", err)
	}

	// Rejects malformed items.
	for name, contributes := range map[string]map[string]any{
		"empty list":      {"meeting_audio": []any{}},
		"not a list":      {"meeting_audio": map[string]any{"id": "lark", "kinds": []any{"lark"}}},
		"bad id":          {"meeting_audio": []any{map[string]any{"id": "Bad ID", "kinds": []any{"lark"}}}},
		"missing kinds":   {"meeting_audio": []any{map[string]any{"id": "lark"}}},
		"empty kinds":     {"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{}}}},
		"duplicate kinds": {"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{"lark", "lark"}}}},
		"bad kind":        {"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{"Bad Kind"}}}},
		"extra field":     {"meeting_audio": []any{map[string]any{"id": "lark", "kinds": []any{"lark"}, "extra": true}}},
	} {
		if _, err := Parse(httpManifest(contributes, true)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	// Permission disclosure, upgrade diff, Covers, and consent digest.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		lines := ExplainIn(lang, m)
		found := false
		for _, line := range lines {
			if line.Key == "meeting_audio" && line.Title != "" && line.Detail != "" {
				found = true
			}
		}
		if !found {
			t.Errorf("ExplainIn(%s) missing meeting_audio permission line: %+v", lang, lines)
		}
	}
	base, err := Parse(with(t, func(raw map[string]any) {
		raw["runtime"] = map[string]any{"command": "bin/x", "http": true}
		raw["activation_events"] = []any{"on_startup"}
		raw["contributes"] = map[string]any{"api": []any{map[string]any{"id": "a", "prefix": "a"}}}
	}))
	if err != nil {
		t.Fatalf("Parse base: %v", err)
	}
	if base.Permissions.Covers(m.Permissions) {
		t.Fatal("base permissions must not cover meeting_audio")
	}
	if !m.Permissions.Covers(m.Permissions) {
		t.Fatal("meeting_audio permissions must cover themselves")
	}
	added := AddedIn(i18n.En, base, m)
	if !slices.ContainsFunc(added, func(l PermissionLine) bool { return l.Key == "meeting_audio" }) {
		t.Fatalf("AddedIn missing meeting_audio: %+v", added)
	}
	if Digest(base) == Digest(m) {
		t.Fatal("Digest must change when permissions.meeting_audio is added")
	}
}
