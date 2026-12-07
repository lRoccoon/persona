//go:build unix

package localimage

import (
	"os"
	"syscall"
)

// openRootFile opens rel inside root with O_NONBLOCK so a FIFO/named pipe or device swapped
// in before post-open f.Stat() can never block the caller.
func openRootFile(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
