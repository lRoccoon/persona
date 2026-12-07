//go:build !windows && !linux && !darwin

package osproc

// sessionGroups: this system's sessions are not listed here, so StopSession reaches the leader's group alone.
func sessionGroups(int) []int { return nil }
