package kbtools

import (
	"cmp"
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
)

func TestResolveHandoffProjectForWorker(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, slug := range []string{"orchard", "todo-project", "secret-project"} {
		dirs := []string(nil)
		if slug == "orchard" {
			dirs = []string{"server:/code/orchard"}
		}
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "p", Dirs: dirs}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.e.ApplyUser(kb.KindProject, "secret-project", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, task, todo, leader, dir string
		want                          string
	}{
		{"leader inherited", "", "", "orchard", "", "orchard"},
		{"sensitive leader skipped", "", "", "secret-project", "", ""},
		{"todo project wins", "task-p", "todo-project", "orchard", "", "todo-project"},
		{"task project wins", "task-p", "", "orchard", "", "task-p"},
		{"directory match", "", "", "orchard", "/code/orchard", "orchard"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, required := ResolveHandoffProject(ctx, h, cmp.Or(tc.todo, tc.task), "server", tc.dir, func(context.Context) string { return tc.leader })
			if got != tc.want || required != (tc.leader != "" && tc.task == "" && tc.todo == "" && tc.dir == "") {
				t.Fatalf("got %q (inherited %t), want %q", got, required, tc.want)
			}
		})
	}
}
