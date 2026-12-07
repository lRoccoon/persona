//go:build unix

package localimage

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO named like a picture is refused without being opened for reading, which would wait for a writer.
func TestReadRefusesAFIFO(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe.png"), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan string, 1)
	go func() {
		_, _, code, _ := Read(root, "pipe.png")
		done <- code
	}()
	select {
	case code := <-done:
		if code != "invalid_path" {
			t.Fatalf("a FIFO: %q", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read waited on a FIFO")
	}
}
