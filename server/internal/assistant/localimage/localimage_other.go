//go:build !unix

package localimage

import "os"

// openRootFile opens rel strictly inside root on non-Unix platforms.
func openRootFile(root *os.Root, rel string) (*os.File, error) {
	return root.Open(rel)
}
