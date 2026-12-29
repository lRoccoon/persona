package node

import (
	"os"
	"path/filepath"
	"sync"
)

// The macOS privacy attribution the node process itself runs under is probed once per process here; the program
// owner (localext/program) encodes it into each extension program's environment through its Builtins.Privacy.

// nodePrivacy is the once-per-process macOS privacy attribution of the node.
type nodePrivacy struct {
	via     string // launchedVia(os.Getenv): "ssh", "launchd" or ""
	program string // fullDiskAccessProgram: the program to name in a Full Disk Access guide
}

// nodePrivacyValues computes the attribution once per process: the start way from the environment, the node's own
// executable with symlinks resolved (the update target), the home directory, and the TCC program for the launchd
// label (XPC_SERVICE_NAME). The same inputs the node doctor's preflight uses (preflight.go).
var nodePrivacyValues = sync.OnceValue(func() nodePrivacy {
	via := launchedVia(os.Getenv)
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	home, _ := os.UserHomeDir()
	return nodePrivacy{
		via:     via,
		program: fullDiskAccessProgram(via, home, os.Getenv("XPC_SERVICE_NAME"), exe),
	}
})
