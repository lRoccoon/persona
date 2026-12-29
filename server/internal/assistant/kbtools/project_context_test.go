package kbtools

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type workspaceReader struct{ calls int }

func (r *workspaceReader) WorkspacePublications(context.Context) ([]kbwire.WorkspacePublication, error) {
	r.calls++
	ws, err := kbwire.ParseWorkspaceID("walk")
	if err != nil {
		return nil, err
	}
	proj, err := kbwire.ParseProjectID("park")
	if err != nil {
		return nil, err
	}
	b := kbwire.WorkspaceBinding{WorkspaceID: ws, ProjectID: proj, BindingRevision: 1}
	return []kbwire.WorkspacePublication{{Binding: b, Published: b, Authorized: true, Brief: "Trail plans"}}, nil
}

func TestWorkspaceKBGetCaller(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "park", kb.UserUpdate{Update: kb.Update{Log: "Park"}}); err != nil {
		t.Fatal(err)
	}
	reader := &workspaceReader{}
	c := NewWithSync(h, reader)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	read := func(ctx context.Context, section string, want bool) {
		t.Helper()
		out, err := c.Tool(ctx, "kb_get", []byte(`{"kind":"projects","id":"park","section":"`+section+`"}`))
		if err != nil || strings.Contains(out, "Trail plans") != want {
			t.Fatalf("read: %v %s", err, out)
		}
	}
	read(ctx, "", true)
	read(ctx, "compact", true)
	for _, section := range []string{"summary", "meta", "log", "messages", "memory"} {
		read(ctx, section, false)
	}
	for _, denied := range []context.Context{
		t.Context(), WithMemoryPersonal(ctx, false), requestrole.WithNotOwner(ctx, true),
		kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Guest: true}),
		kbrel.WithCaller(ctx, kbrel.Caller{Known: true, Space: "other"}),
		WithScope(ctx, NewScope([]string{"park"}, nil, nil)),
	} {
		read(denied, "", false)
		read(denied, "compact", false)
	}
	h.outward = true
	read(ctx, "", false)
	read(ctx, "compact", false)
	if reader.calls != 2 {
		t.Fatalf("provider called %d times", reader.calls)
	}
}
