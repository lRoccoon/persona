package memoryapp

import "testing"

func TestResolveHandoffProjectPrecedence(t *testing.T) {
	allowed := map[string]bool{"leader-ok": true}
	validate := func(slug string) bool { return allowed[slug] }
	cases := []struct {
		name                string
		explicit, dir, lead string
		want                string
	}{
		{"task project wins", "task-p", "dir-p", "leader-p", "task-p"},
		{"directory wins over leader", "", "dir-p", "leader-ok", "dir-p"},
		{"leader inherited when dir empty", "", "", "leader-ok", "leader-ok"},
		{"unvalidated leader rejected", "", "", "leader-bad", ""},
		{"nothing resolved", "", "", "", ""},
		{"blank explicit falls through", "  ", "dir-p", "leader-ok", "dir-p"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveHandoffProject(tc.explicit, tc.dir, tc.lead, validate); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHandoffTodoProjectAllowed(t *testing.T) {
	cases := []struct {
		todo, task string
		want       bool
	}{
		{"", "inherited-slug", true},
		{"task-p", "task-p", true},
		{"task-p", "other", false},
	}
	for _, tc := range cases {
		if got := HandoffTodoProjectAllowed(tc.todo, tc.task); got != tc.want {
			t.Fatalf("todo=%q task=%q got %v want %v", tc.todo, tc.task, got, tc.want)
		}
	}
}
