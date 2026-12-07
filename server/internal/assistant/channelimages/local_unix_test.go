//go:build unix

package channelimages

import (
	"path/filepath"
	"syscall"
	"testing"
)

// A FIFO named like a picture is not opened for reading, which would wait for a writer.
func TestReadRefusesAFIFO(t *testing.T) {
	home, dir := assistantDir(t)
	fifo := filepath.Join(dir, "pipe.png")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	if _, err := NewRoot(dir, home).Read(fifo, checked(t), noFit(t)); err == nil {
		t.Fatal("a FIFO was read")
	}
}
