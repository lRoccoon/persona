//go:build darwin

package osproc

import "golang.org/x/sys/unix"

// sessionGroups are the process groups of the processes in session sid, each once: the kernel's list of every process
// (kern.proc.all; it has no by-session filter under a name) narrowed with getsid. None when the list cannot be read.
func sessionGroups(sid int) []int {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	var groups []int
	for _, p := range procs {
		pid := int(p.Proc.P_pid)
		if s, err := unix.Getsid(pid); err != nil || s != sid {
			continue
		}
		if group := int(p.Eproc.Pgid); !seen[group] {
			seen[group] = true
			groups = append(groups, group)
		}
	}
	return groups
}
