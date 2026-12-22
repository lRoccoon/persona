package updateprogram

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/update"
)

// StagedDir is where the update to build downloads its files: the hub's binary, the node binaries in nodes/ and the
// programs in programs/ (docs/operations/hub-update.md "Updating").
func StagedDir(dir string, build int64) string {
	return filepath.Join(dir, strconv.FormatInt(build, 10))
}

// RemoveDownloads removes an update's downloads once nothing reads them any more: after the update failed, was
// confirmed (its node binaries are in NodeBinaryDir by then) or went back. Each one is tens to hundreds of MB.
func RemoveDownloads(staged string, logf func(string, ...any)) {
	if err := os.RemoveAll(staged); err != nil {
		logf("update: remove the downloads in %s: %v", staged, err)
	}
}

// PruneDownloads removes the downloads of every update but the one to build keep (0: none) when the hub starts: one
// that went back through the watchdog or the edge (both start the old build, which never knew of it), one a stop
// cut short, and those an older build left. Only <build>/ directories go; the markers and logs beside them stay.
func PruneDownloads(dir string, keep int64, remove func(string), logf func(string, ...any)) {
	// A failed or interrupted adoption still owns its staged programs/Nodes.
	// An unreadable journal has unknown effects, so leave all staging intact.
	var adoption update.Pending
	adopting, err := update.Load(update.DevelopmentAdoptionPath(dir), &adoption)
	if err != nil || adopting && adoption.ToBuild <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logf("update: list the downloads: %v", err)
		}
		return
	}
	for _, e := range entries {
		build, err := strconv.ParseInt(e.Name(), 10, 64)
		if !e.IsDir() || err != nil || build <= 0 || build == keep || adopting && build == adoption.ToBuild || strconv.FormatInt(build, 10) != e.Name() {
			continue
		}
		remove(filepath.Join(dir, e.Name()))
	}
}

// RecoveryPrograms returns the target Hub binary and every release program present beside it for a development
// backup's executable inventory.
func RecoveryPrograms(target string) (map[string]string, error) {
	programs := map[string]string{"personad": target}
	for _, name := range update.ProgramNames {
		path := filepath.Join(filepath.Dir(target), name)
		if _, err := os.Stat(path); err == nil {
			programs[name] = path
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return programs, nil
}

// AdoptionUnresolved reports whether a development adoption journal exists.
// RemoveDevelopmentBuild removes only the checkout built by this exact invocation, after the existing installer has
// copied its artifacts. The owned helper directory is not a Git checkout supplied by a user.
func RemoveDevelopmentBuild(dir string, r *update.Published) {
	if r.Source == "" {
		return
	}
	parsed, err := url.Parse(r.Source)
	if err != nil || parsed.Scheme != "file" {
		return
	}
	root := filepath.Dir(parsed.Path)
	if filepath.Dir(root) == filepath.Join(dir, "development") && (strings.HasPrefix(filepath.Base(root), "build-") || strings.HasPrefix(filepath.Base(root), "prepare_backup-")) {
		_ = os.RemoveAll(root)
	}
}
