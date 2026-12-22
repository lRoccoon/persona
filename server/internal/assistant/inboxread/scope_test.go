package inboxread

import (
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestScopeMatcher(t *testing.T) {
	m := NewScopeMatcher([]modapi.InboxScopeChannel{
		{Source: "github"},
		{Source: "lark", ID: "oc_one"},
	})
	cases := []struct {
		source, channel string
		want            bool
	}{
		{"github", "", true},
		{"github", "repo", true},
		{"lark", "oc_one", true},
		{"lark", "oc_two", false},
		{"lark", "", false},
		{"other", "oc_one", false},
		{"mail", "", false},
	}
	for _, tc := range cases {
		if got := m.Matches(tc.source, tc.channel); got != tc.want {
			t.Errorf("Matches(%q, %q) = %v, want %v", tc.source, tc.channel, got, tc.want)
		}
	}
	if (ScopeMatcher{}).Matches("lark", "oc_one") {
		t.Error("an empty scope matched an item")
	}
}
