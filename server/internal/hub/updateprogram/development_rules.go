package updateprogram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
)

// DevelopmentBackupRetainDefault is how many verified snapshots are kept when the operator did not choose a number.
const DevelopmentBackupRetainDefault = 3

// HasOtherLocalManagers reports whether the runtime has any local manager besides the built-in assistant
// (managers/<id>/manager.json), which webdev.py inventories alongside the hub and built-in manager.
func HasOtherLocalManagers(home string) (bool, error) {
	if home == "" {
		return false, nil
	}
	managersDir := filepath.Join(home, "managers")
	entries, err := os.ReadDir(managersDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	for _, entry := range entries {
		if entry.Name() == assistantwire.AssistantID {
			continue
		}
		// Match webdev.py's managers/*/manager.json inventory: ignore stray non-directory files
		// (e.g. .DS_Store) while still checking directories and symlinks that may resolve to a manager directory.
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		_, err := os.Lstat(filepath.Join(managersDir, entry.Name(), "manager.json"))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return true, err
		}
	}
	return false, nil
}

// DevelopmentQuiesceError validates the snapshot quiesce configuration. checkOther asks whether another local
// manager shares the runtime; home is the runtime directory inventoried for one.
func DevelopmentQuiesceError(bc update.DevelopmentBackupConfig, checkOther bool, home string) error {
	if !bc.Coordinated() {
		if bc.RequiresExternalQuiesce() && len(bc.Quiesce) == 0 && len(bc.Resume) == 0 {
			return i18n.Err("hub-selfupdate.err_development_external_quiesce")
		}
		return i18n.Err("hub-selfupdate.err_development_config")
	}
	if !bc.ExternalQuiesce() && checkOther {
		if other, err := HasOtherLocalManagers(home); err != nil || other {
			return i18n.Err("hub-selfupdate.err_development_external_quiesce")
		}
	}
	return nil
}

// DevelopmentAvailabilityError applies the build channel/platform and topology gates before a snapshot is prepared.
// The quiesce and topology probes run only at the same point as the original ordered checks.
func DevelopmentAvailabilityError(cfgPresent bool, channel, goos string, quiesce, topology func() error) error {
	if !cfgPresent {
		return i18n.Err("hub-selfupdate.err_development_config")
	}
	if channel == update.Docker {
		return i18n.Err("hub-selfupdate.err_development_docker")
	}
	if goos != "linux" && goos != "darwin" {
		return i18n.Err("hub-selfupdate.err_development_platform")
	}
	if err := quiesce(); err != nil {
		return err
	}
	return topology()
}

// ResolveDevelopmentBackupConfig is the snapshot configuration in effect: the folder chosen in the Web UI (which may
// be the recommended one an operator chose over hub.json's), else hub.json's, else the recommended one under the
// runtime's update/ directory; the chosen retention, else three. Builtin says the hub itself pauses the writers.
func ResolveDevelopmentBackupConfig(c update.DevelopmentBackupConfig, dir string, configPresent bool, directoryChoice *string, retain int) update.DevelopmentBackupConfig {
	if directoryChoice != nil {
		c.Directory = *directoryChoice
	} else if c.Directory == "" && configPresent {
		c.Directory = backup.RecommendedDevelopmentBackupDir(dir)
	}
	if retain > 0 {
		c.Retain = retain
	}
	if c.Retain <= 0 {
		c.Retain = DevelopmentBackupRetainDefault
	}
	c.Builtin = !c.ExternalQuiesce()
	return c
}

// CurrentUpdatedAt is the installation time recorded by confirmation, never inferred from a build or Git date.
func CurrentUpdatedAt(history []HistoryRecord, version string, build int64) string {
	for i := len(history) - 1; i >= 0; i-- {
		r := history[i]
		if r.Result == "updated" && r.ToVersion == version && r.ToBuild == build && !r.Ended.IsZero() {
			return r.Ended.Format(time.RFC3339)
		}
	}
	return ""
}

// CandidateNewer reports whether r would change this build. A development backup is always manually selectable.
func CandidateNewer(r *update.Published, build update.Build) bool {
	if r == nil {
		return false
	}
	if r.Development != nil {
		return r.Development.BackupID == "" && r.Development.Commit != build.Commit
	}
	return build.Newer(r.Manifest.Build)
}

// WaitDevelopmentQuiesced checks the databases the snapshot dumps with the backup command's own Quiesced rules,
// after giving the manager's connections a moment to close. Only this hub's pool sessions count as its own.
func WaitDevelopmentQuiesced(ctx context.Context, dir, databaseURL string, hubPIDs func() []int32) error {
	if databaseURL == "" {
		return errors.New("the hub has no database connection to verify")
	}
	// The same targets webdev.py's inventory dumps: a built-in manager whose tables are still in the hub database
	// needs only that one checked, and one that moved to its own is checked separately.
	hubTarget, managerTarget, shared, err := backup.DiscoverDevelopment(backup.Options{Home: dir, DatabaseURL: databaseURL})
	if err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := backup.QuiescedExcept(ctx, hubTarget, hubTarget.Database, hubPIDs()...)
		if err == nil && !shared {
			err = backup.QuiescedDatabase(ctx, managerTarget, managerTarget.Database, true)
		}
		if err == nil {
			return nil
		}
		if !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// DevelopmentPhaseError names the failed helper phase and, when known, its localized step.
func DevelopmentPhaseError(operation, step string) error {
	if step == "" {
		return i18n.Err("hub-selfupdate.err_development_phase", i18n.Args{"phase": operation})
	}
	return i18n.Err("hub-selfupdate.err_development_step", i18n.Args{
		"phase": operation, "step": i18n.Err("hub-selfupdate.development_step_" + step),
	})
}

// WhyNotKey explains why this hub cannot update itself.
func WhyNotKey(build update.Build, version string, sourceErr func() error, privateOnly bool) (string, i18n.Args) {
	switch build.Channel {
	case update.Docker:
		return "docker", nil
	case update.Release:
		if err := sourceErr(); err != nil {
			return "bad_source", i18n.Args{"error": err.Error()}
		}
		if privateOnly {
			return "private_no_source", nil
		}
		return "no_source", nil
	}
	return "dev", i18n.Args{"version": version}
}

// MarkRolledBack records the rollback marker once and removes the pending marker. A marker write failure is logged;
// history and bad-build selection then miss this rollback, but recovery still proceeds.
func MarkRolledBack(dir string, p update.Pending, reason string, logf func(string, ...any)) {
	path := update.RolledBackPath(dir)
	if _, err := os.Stat(path); err != nil {
		if err := update.Save(path, update.RolledBack{FromVersion: p.FromVersion, ToVersion: p.ToVersion, ToBuild: p.ToBuild,
			Started: p.Started, At: time.Now(), Reason: reason, Auto: p.Auto, Development: p.Development, Backup: p.Backup}); err != nil {
			logf("update: save rollback marker (history and bad builds miss it): %v", err)
		}
	}
	if err := os.Remove(update.PendingPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		logf("update: remove pending marker: %v", err)
	}
}
