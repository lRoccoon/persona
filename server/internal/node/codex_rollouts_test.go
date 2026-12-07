package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// rolloutID reads the same id as rolloutIDRe, for any name.
func TestRolloutID(t *testing.T) {
	for _, p := range []string{
		"/h/.codex/sessions/2026/01/02/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl",
		"/h/.codex/archived_sessions/rollout-2026-01-02T03-04-05-0199A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B.jsonl",
		`C:\Users\u\.codex\sessions\2026\01\02\rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl`,
		"0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl",
		"x0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl",
		"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555.jsonl",
		"rollout-time-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b_11111111-2222-3333-4444-555555555555_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl",
		"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl.tmp",
		"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5.jsonl",
		"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5g.jsonl",
		"/h/rollout-2026-01-02T03-04-05-0199a1b2_c3d4-7e5f-8a9b-0c1d2e3f4a5b.jsonl",
		"/h/rollout-2026-01-02T03-04-05-0199a1b2-c3d4-7e5f-8a9b0-c1d2e3f4a5b.jsonl",
		"/h/rollout-2026-01-02T03-04-05-plain.jsonl",
		".jsonl",
		"",
	} {
		want := ""
		if m := rolloutIDRe.FindStringSubmatch(p); m != nil {
			want = m[1]
		}
		if got := rolloutID(p); got != want {
			t.Errorf("rolloutID(%q) = %q, want %q", p, got, want)
		}
	}
}

// A rollout listed before its first line is written (Codex 0.167 creates it empty and writes session_meta some
// milliseconds later) gets its directory once the line is there: what an empty or half-written line said is not kept.
func TestRolloutsMetaAfterTheFileIsWritten(t *testing.T) {
	codex := filepath.Join(t.TempDir(), ".codex")
	const id = "d1111111-1111-1111-1111-111111111111"
	now := time.Now()
	dir := filepath.Join(codex, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	whole := []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n")
	for _, part := range [][]byte{nil, whole[:len(whole)/2]} {
		if err := os.WriteFile(p, part, 0o644); err != nil {
			t.Fatal(err)
		}
		expireRollouts(codex, true)
		if got := rollouts(codex); len(got) != 1 || got[0].cwd != "" {
			t.Fatalf("%d bytes written: %+v", len(part), got)
		}
		if m := metaOf(codex, p); m.cwd != "" {
			t.Fatalf("%d bytes written: metaOf %+v", len(part), m)
		}
	}
	if err := os.WriteFile(p, whole, 0o644); err != nil {
		t.Fatal(err)
	}
	expireRollouts(codex, true)
	if got := rollouts(codex); len(got) != 1 || got[0].cwd != "/w" {
		t.Fatalf("written: %+v", got)
	}
	if m := metaOf(codex, p); m.cwd != "/w" {
		t.Fatalf("written: metaOf %+v", m)
	}
}

func rolloutMetaCount(home string) int {
	c := rolloutCacheFor(home)
	c.lock("test-count-rollout-metas")
	defer c.unlock()
	return len(c.metas)
}

// The session_meta cache keeps only rollouts still on disk: once the older days are listed again, deleted threads
// (recent, or older ones resumed lately) leave it, while a rollout outside the window read on demand stays.
func TestRolloutsMetasPruned(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, ".codex")
	now := time.Now()
	older := now.AddDate(0, 0, -40)
	const (
		recentKept    = "a1111111-1111-1111-1111-111111111111"
		recentGone    = "a2222222-2222-2222-2222-222222222222"
		resumedKept   = "b1111111-1111-1111-1111-111111111111"
		resumedGone   = "b2222222-2222-2222-2222-222222222222"
		outsideWindow = "c1111111-1111-1111-1111-111111111111"
	)
	writeRollout(t, home, recentKept, "/w", now, now)
	writeRollout(t, home, recentGone, "/w", now, now)
	writeRollout(t, home, resumedKept, "/w", older, now)
	writeRollout(t, home, resumedGone, "/w", older, now)
	writeRollout(t, home, outsideWindow, "/w", older.AddDate(0, 0, -1), older)

	if got := len(rollouts(codex)); got != 4 {
		t.Fatalf("rollouts in the window: %d, want 4", got)
	}
	p := rolloutPath(codex, outsideWindow)
	if p == "" || metaOf(codex, p).cwd != "/w" {
		t.Fatalf("rollout outside the window: %q", p)
	}
	if got := rolloutMetaCount(codex); got != 5 {
		t.Fatalf("metas before: %d, want 5", got)
	}

	for _, id := range []string{recentGone, resumedGone} {
		if err := os.Remove(rolloutPath(codex, id)); err != nil {
			t.Fatal(err)
		}
	}
	expireRollouts(codex, true)
	got := rollouts(codex)
	if len(got) != 2 || got[0].id == got[1].id {
		t.Fatalf("rollouts after deleting two: %+v", got)
	}
	for _, r := range got {
		if r.id != recentKept && r.id != resumedKept {
			t.Fatalf("unexpected rollout %q", r.id)
		}
	}
	// The two kept rollouts and the one outside the window, still on disk.
	if n := rolloutMetaCount(codex); n != 3 {
		t.Fatalf("metas after the older days are listed again: %d, want 3", n)
	}
}

func TestCodexRolloutCompressedMetadataAndStart(t *testing.T) {
	const id = "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	for _, dir := range []string{"sessions/2026/01/02", "archived_sessions"} {
		t.Run(dir, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, dir, "rollout-time-"+id+"_11111111-2222-3333-4444-555555555555.jsonl.zst")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			encoder, err := zstd.NewWriter(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer encoder.Close()
			data := `{"timestamp":"2026-01-02T03:04:05Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n" +
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"text":"hello"}]}}}` + "\n"
			if err := os.WriteFile(path, encoder.EncodeAll([]byte(data), nil), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".tmp", []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if rolloutID(path) != id || !rolloutIDRe.MatchString(path) || rolloutID(path+".tmp") != "" {
				t.Fatal("compressed rollout identity")
			}
			if got := rolloutPath(home, id); got != path {
				t.Fatalf("path = %q, want %q", got, path)
			}
			if meta, whole := readRolloutMeta(path); !whole || meta.cwd != "/w" || meta.threadID != id {
				t.Fatalf("metadata = %+v, whole = %v", meta, whole)
			}
			if began, first := codexThreadStart(path); !began.Equal(old) || first != "hello" {
				t.Fatalf("start = %v, %q", began, first)
			}
		})
	}
}
