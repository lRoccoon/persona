package kbtools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
)

func republishToolHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newHost(t)
	h.e.Store.RecordSourceEvents = func() bool { return true }
	if err := h.e.Store.PutProject(&kb.Project{Slug: "atlas", Name: "Atlas", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.e.Store.Dir, kb.KindProject, "atlas")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"),
		[]byte("Atlas engineering notes.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestKBUpdateRepublishSummaryOwnerOnly(t *testing.T) {
	h := republishToolHost(t)
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	out, err := New(h).Tool(ctx, "kb_update",
		[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`))
	if err != nil || !strings.Contains(out, "receipt") {
		t.Fatalf("republish: out=%q err=%v", out, err)
	}
	_, head, err := h.e.Store.SourceEventHead()
	if err != nil || head != 1 {
		t.Fatalf("head=%d err=%v", head, err)
	}

	// Idempotent retry keeps one receipt and does not rewrite or lock.
	if _, err := New(h).Tool(ctx, "kb_update",
		[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`)); err != nil {
		t.Fatal(err)
	}
	_, head, _ = h.e.Store.SourceEventHead()
	if head != 1 {
		t.Fatalf("retry appended receipt: head=%d", head)
	}
	p, ok, err := h.e.Store.ProjectStrict("atlas")
	if err != nil || !ok {
		t.Fatal(err)
	}
	for _, f := range p.LockedFields {
		if f == "summary" {
			t.Fatal("republish locked summary")
		}
	}
	if got := h.e.Store.Summary(kb.KindProject, "atlas"); got != "Atlas engineering notes.\n" {
		t.Fatalf("summary changed: %q", got)
	}
}

func TestKBUpdateRepublishSummaryRejectsCompanionFields(t *testing.T) {
	h := republishToolHost(t)
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	_, err := New(h).Tool(ctx, "kb_update", []byte(
		`{"kind":"projects","id":"atlas","republish_summary":true,"refresh":true}`))
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("err=%v", err)
	}
	_, head, _ := h.e.Store.SourceEventHead()
	if head != 0 {
		t.Fatalf("companion update published: head=%d", head)
	}
}

func TestKBUpdateRepublishSummaryBlocksPrivacyText(t *testing.T) {
	h := republishToolHost(t)
	dir := filepath.Join(h.e.Store.Dir, kb.KindProject, "atlas")
	if err := os.WriteFile(filepath.Join(dir, "summary.md"),
		[]byte("Contact 13800138000 for the ticket.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	_, err := New(h).Tool(ctx, "kb_update",
		[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`))
	if err == nil || !strings.Contains(err.Error(), "privacy") {
		t.Fatalf("privacy err=%v", err)
	}
	_, head, _ := h.e.Store.SourceEventHead()
	if head != 0 {
		t.Fatalf("blocked summary published: head=%d", head)
	}
}

func TestKBUpdateRepublishSummaryReportsEmptyAndDisabled(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		h := republishToolHost(t)
		dir := filepath.Join(h.e.Store.Dir, kb.KindProject, "atlas")
		if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte("  \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
		out, err := New(h).Tool(ctx, "kb_update",
			[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`))
		if err != nil || !strings.Contains(out, "No summary text") {
			t.Fatalf("out=%q err=%v", out, err)
		}
		_, head, _ := h.e.Store.SourceEventHead()
		if head != 0 {
			t.Fatalf("empty published head=%d", head)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		h := republishToolHost(t)
		h.e.Store.RecordSourceEvents = func() bool { return false }
		ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
		out, err := New(h).Tool(ctx, "kb_update",
			[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`))
		if err != nil || !strings.Contains(out, "nothing was published") {
			t.Fatalf("out=%q err=%v", out, err)
		}
		_, head, _ := h.e.Store.SourceEventHead()
		if head != 0 {
			t.Fatalf("disabled published head=%d", head)
		}
	})
	t.Run("existing receipt", func(t *testing.T) {
		h := republishToolHost(t)
		ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
		args := []byte(`{"kind":"projects","id":"atlas","republish_summary":true}`)
		if _, err := New(h).Tool(ctx, "kb_update", args); err != nil {
			t.Fatal(err)
		}
		out, err := New(h).Tool(ctx, "kb_update", args)
		if err != nil || !strings.Contains(out, "already published") {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})
}

func TestKBUpdateRepublishSummaryRejectsNonOwner(t *testing.T) {
	h := republishToolHost(t)
	h.outward = true
	ctx := kbrel.WithCaller(t.Context(), kbrel.Caller{Known: true})
	_, err := New(h).Tool(ctx, "kb_update",
		[]byte(`{"kind":"projects","id":"atlas","republish_summary":true}`))
	if err == nil {
		t.Fatal("non-owner call was accepted")
	}
	_, head, _ := h.e.Store.SourceEventHead()
	if head != 0 {
		t.Fatalf("non-owner published: head=%d", head)
	}
}
