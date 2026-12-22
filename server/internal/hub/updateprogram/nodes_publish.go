package updateprogram

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/update"
)

// PublishConfirmedNodes publishes the confirmed build's packages where Redeploy and standalone Managers can find
// them. The builds of version from that carry no version file go aside first, whether node updates are on or off:
// only the release's own builds may pass for the hub's version (#1825; a platform the release does not carry, #12958).
func PublishConfirmedNodes(p update.Pending, dir, version string, build update.Build, enabled func() bool, logf func(string, ...any)) error {
	staged, from := p.Nodes, p.FromVersion
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logf("update: inspect node binary directory: %v", err)
		return err
	}
	// A release publisher owns this pointer and both immutable release trees.
	// Only it may activate packages after the hub is confirmed healthy.
	managed := info != nil && info.Mode()&os.ModeSymlink != 0
	dev := p.Development != nil
	if dev && managed {
		return errors.New("development package directory changed to a managed pointer")
	}
	if !enabled() && !dev {
		if !managed && from != "" && from != version {
			if moved, _ := SetAsideOldNodes(dir); len(moved) > 0 {
				logf("update: node builds of %s set aside (node updates are off, Redeploy fetches %s): %s",
					from, version, strings.Join(moved, ", "))
			}
		}
		return nil
	}
	if dev && from != "" && from != version && p.Development.BackupID != "" {
		// A saved version may cover fewer platforms. Keep other usable
		// packages, explicitly labelled with their pre-rollback version.
		if err := LabelUnstagedNodes(dir, staged, from); err != nil {
			return err
		}
	}
	if staged != "" && !managed {
		build.Version = version
		if err := update.PublishPackages(staged, dir, build, p.HubPreflight); err != nil {
			return err
		}
	}
	if !managed && from != "" && from != version && (!dev || p.Development.BackupID == "") {
		// Canonical replacements are already labelled. Set aside unlabelled
		// packages for platforms this build did not supply.
		if _, err := SetAsideOldNodes(dir); err != nil {
			return err
		}
	}
	return nil
}

// PruneDeployedCommits removes deployment commit manifests left by builds this installation has replaced. configDir
// is the runtime directory; when empty the update directory's parent is used as before.
func PruneDeployedCommits(configDir, updateDir, version, commit, target string, logf func(string, ...any)) {
	head := update.DeployedHead(version, commit)
	if head == "" {
		return
	}
	dir := configDir
	if dir == "" {
		dir = filepath.Dir(updateDir)
	}
	paths := update.DeployedCommitPaths(dir)
	if target != "" {
		targetManifest := filepath.Join(filepath.Dir(target), update.DeployedCommitsName)
		if !contains(paths, targetManifest) {
			paths = append(paths, targetManifest)
		}
	}
	removed, err := update.PruneStaleDeployedCommits(paths, head)
	short := head
	if len(short) > 12 {
		short = short[:12]
	}
	for _, path := range removed {
		logf("update: removed stale %s (running %s)", path, short)
	}
	if err != nil {
		logf("update: prune stale %s: %v", update.DeployedCommitsName, err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
