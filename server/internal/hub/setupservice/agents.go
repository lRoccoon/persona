package setupservice

import (
	"os"
	"path/filepath"
)

// HasAgents reports whether this machine should be registered as a local machine during hub setup:
// false only when PERSONA_LOCAL_NODE=0, otherwise true when herdr or claude is present on PATH or
// in the standard fallback directories (regardless of whether setup runs inside a container).
func HasAgents(getenv func(string) string, lookPath func(string) (string, error), home string, extraDirs []string) bool {
	if getenv != nil && getenv("PERSONA_LOCAL_NODE") == "0" {
		return false
	}
	return HasProgram("herdr", lookPath, home, extraDirs) || HasProgram("claude", lookPath, home, extraDirs)
}

// HasProgram checks PATH (via lookPath) and the fallback directories the node searches (install.sh's has_herdr).
// When dirs is nil, the default fallback directories are checked.
func HasProgram(name string, lookPath func(string) (string, error), home string, dirs []string) bool {
	if lookPath != nil {
		if _, err := lookPath(name); err == nil {
			return true
		}
	}
	if dirs == nil {
		dirs = []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), "/opt/homebrew/bin", "/usr/local/bin"}
	}
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, name)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}
