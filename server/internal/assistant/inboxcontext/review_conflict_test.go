package inboxcontext

import "testing"

func TestReviewConflictPublishable(t *testing.T) {
	cases := []struct {
		name              string
		own, conflicts    bool
		state, head, base string
		want              bool
	}{
		{"own open conflict", true, true, "open", "head", "base", true},
		{"not own", false, true, "open", "head", "base", false},
		{"closed", true, true, "closed", "head", "base", false},
		{"no conflict", true, false, "open", "head", "base", false},
		{"missing head", true, true, "open", "", "base", false},
		{"missing base", true, true, "open", "head", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReviewConflictPublishable(tc.own, tc.state, tc.conflicts, tc.head, tc.base)
			if got != tc.want {
				t.Fatalf("ReviewConflictPublishable(%v, %q, %v, %q, %q) = %v, want %v",
					tc.own, tc.state, tc.conflicts, tc.head, tc.base, got, tc.want)
			}
		})
	}
}
