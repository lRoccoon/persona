//go:build windows

package node

// claudeSessionPidOwned on Windows matches only the tracked process leader pid: Claude launches with
// CREATE_NEW_PROCESS_GROUP and the sessions/<pid>.json record is written by the launched Claude process itself;
// process-tree ownership for stopping is handled by taskkill /T in osproc.StopGroup.
func claudeSessionPidOwned(pid int, leaders map[int]struct{}) bool {
	_, ok := leaders[pid]
	return ok
}
