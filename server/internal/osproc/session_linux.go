//go:build linux

package osproc

import (
	"os"
	"strconv"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// sessionGroups are the process groups of the processes /proc lists in session sid (fields 5 and 6 of their stat),
// each once. None when /proc cannot be read.
func sessionGroups(sid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	var groups []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		f, err := procinfo.Stat(pid)
		if err != nil || len(f) < 4 {
			continue
		}
		session, err1 := strconv.Atoi(f[3])
		group, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || session != sid || seen[group] {
			continue
		}
		seen[group] = true
		groups = append(groups, group)
	}
	return groups
}
