package kbtools

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

type scopeRecordingReader struct {
	scopes []extwire.MemoryTimeoutScope
}

func (r *scopeRecordingReader) PrimaryMemoryConfigured() bool { return true }
func (r *scopeRecordingReader) PrimaryMemorySceneReads(_ context.Context, b extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	r.scopes = append(r.scopes, b.TimeoutScope)
	return []extmgr.MemorySourceRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}}
}

func TestMainFactsPassesMainTimeoutScope(t *testing.T) {
	r := &scopeRecordingReader{}
	c := NewWithSync(newHost(t), r)
	c.MainFacts(WithMemoryPersonal(t.Context(), true), "warehouse delivery", nil)
	if len(r.scopes) == 0 || r.scopes[0] != extwire.MemoryTimeoutScopeMain {
		t.Fatalf("MainFacts scopes=%v, want %q", r.scopes, extwire.MemoryTimeoutScopeMain)
	}
}

func TestKBSearchPassesSearchTimeoutScope(t *testing.T) {
	h := newHost(t)
	r := &scopeRecordingReader{}
	c := NewWithSync(h, r)
	ctx := WithMemoryPersonal(kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true}), true)
	c.searchRecall(ctx, h.e, "warehouse", "", true)
	if len(r.scopes) == 0 || r.scopes[0] != extwire.MemoryTimeoutScopeSearch {
		t.Fatalf("searchRecall scopes=%v, want %q", r.scopes, extwire.MemoryTimeoutScopeSearch)
	}
}

func TestHandoffPassesUnspecifiedTimeoutScope(t *testing.T) {
	h := newHost(t)
	r := &scopeRecordingReader{}
	c := NewWithSync(h, r)
	c.PrepareHandoff(t.Context(), "warehouse delivery", "", "", func(context.Context) bool { return true })
	if len(r.scopes) == 0 || r.scopes[0] != extwire.MemoryTimeoutScopeUnspecified {
		t.Fatalf("handoff scopes=%v, want unspecified", r.scopes)
	}
}
