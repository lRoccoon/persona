package kb

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStoreCrosswalkPeers(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.CrosswalkPeers("lark-f1"); err != nil || got != nil {
		t.Fatalf("missing file returned (%v, %v), want (nil, nil)", got, err)
	}

	walkPath := filepath.Join(st.Dir, KindChat, crosswalkFile)
	if err := os.MkdirAll(filepath.Dir(walkPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walkPath, []byte(`{"larksync-oc_a":"lark-f1","larksync-oc_b":"lark-f1","larksync-oc_c":"lark-f2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := st.CrosswalkPeers("larksync-oc_a"); err != nil || !slices.Equal(got, []string{"lark-f1"}) {
		t.Fatalf("forward peer = (%v, %v), want ([lark-f1], nil)", got, err)
	}
	if got, err := st.CrosswalkPeers("lark-f1"); err != nil || !slices.Equal(got, []string{"larksync-oc_a", "larksync-oc_b"}) {
		t.Fatalf("reverse peers = (%v, %v), want ([larksync-oc_a larksync-oc_b], nil)", got, err)
	}
	if got, err := st.CrosswalkPeers("lark-unknown"); err != nil || len(got) != 0 {
		t.Fatalf("unknown chat returned (%v, %v), want (empty, nil)", got, err)
	}

	// Corrupt JSON must return an error so callers can fail closed.
	if err := os.WriteFile(walkPath, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := st.CrosswalkPeers("lark-f1"); err == nil || got != nil {
		t.Fatalf("corrupt file returned (%v, %v), want (nil, error)", got, err)
	}

	// Oversized file (> 4 MiB) must return an error.
	oversized := `{"larksync-oc_a":"` + strings.Repeat("a", crosswalkMaxBytes+10) + `"}`
	if err := os.WriteFile(walkPath, []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := st.CrosswalkPeers("lark-f1"); err == nil || got != nil {
		t.Fatalf("oversized file returned (%v, %v), want (nil, error)", got, err)
	}

	// Symlink must be rejected via os.Lstat.
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"larksync-oc_a":"lark-f1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(walkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, walkPath); err != nil {
		t.Fatal(err)
	}
	if got, err := st.CrosswalkPeers("lark-f1"); err == nil || got != nil {
		t.Fatalf("symlink crosswalk returned (%v, %v), want (nil, error)", got, err)
	}
}

func TestStoreDayFileSizes(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	chatID := "lark-f1"
	day := "2026-12-01"
	if d, r, err := st.DayFileSizes(chatID, day); err != nil || d != 0 || r != 0 {
		t.Fatalf("missing files = (%d, %d, %v), want (0, 0, nil)", d, r, err)
	}
	msgPath := st.path(KindChat, chatID, "messages", day+".md")
	recPath := st.path(KindChat, chatID, ingestReceipts)
	if err := os.MkdirAll(filepath.Dir(msgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msgPath, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, []byte(`{"ids":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, r, err := st.DayFileSizes(chatID, day)
	if err != nil || d != 11 || r != 10 {
		t.Fatalf("regular sizes = (%d, %d, %v), want (11, 10, nil)", d, r, err)
	}
	log := `{"gen":0,"entries":{"ids":{"new":"2026-12-01T00:00:00Z"}}}` + "\n"
	if err := os.WriteFile(st.path(KindChat, chatID, ingestReceiptLog), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, r, err := st.DayFileSizes(chatID, day); err != nil || d != 11 || r != 10+int64(len(log)) {
		t.Fatalf("sizes with receipt delta = (%d, %d, %v), want (11, %d, nil)", d, r, err, 10+len(log))
	}
	// Symlink day file is rejected.
	if err := os.Remove(msgPath); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(t.TempDir(), "ext.md")
	if err := os.WriteFile(ext, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ext, msgPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.DayFileSizes(chatID, day); err == nil {
		t.Fatalf("symlink day file must return error")
	}
	// Path traversal / invalid chatID and day inputs must fail closed.
	for _, tc := range []struct {
		name   string
		chatID string
		day    string
	}{
		{"day_traversal", chatID, "../../secret"},
		{"day_invalid_date", chatID, "2026-02-30"},
		{"day_short_format", chatID, "2026-1-2"},
		{"chatid_dots", "...", day},
		{"chatid_dotdot", "..", day},
		{"chatid_underscores", "___", day},
	} {
		if _, _, err := st.DayFileSizes(tc.chatID, tc.day); err == nil {
			t.Errorf("%s: DayFileSizes(%q, %q) returned nil error, want error", tc.name, tc.chatID, tc.day)
		}
	}
}
