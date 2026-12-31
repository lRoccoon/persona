//go:build !windows

package codexstart

import "runtime"

// CheckCommandLine refuses an argument that Linux would not take (CheckLinuxArgs). POSIX exec carries argv as a native
// array, and the other systems have no limit for one of its strings.
func CheckCommandLine(argv []string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	return CheckLinuxArgs(argv)
}
