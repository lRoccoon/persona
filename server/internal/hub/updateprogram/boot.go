package updateprogram

import (
	"os"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// MaxStarts is how many times a newly installed build may start before the watchdog rolls it back.
const MaxStarts = 3

// bootDeps are the root-owned effects the startup recovery decision may take. Text localizes a hub-selfupdate key.
type bootDeps struct {
	Dir                      string
	Build                    int64
	Text                     func(name string, args ...i18n.Args) string
	Logf                     func(string, ...any)
	Rollback                 func(update.Pending, string) error
	RecoverInterrupted       func(update.Pending) (bool, error)
	FinishPreCutoverRollback func(update.Pending) error
	RestorePrograms          func(update.Pending) error
	MarkRolledBack           func(update.Pending, string)
	MustConfirm              func()
	SetControlledBoot        func(*update.Pending)
}

// BootDeps is the installation state and root effects for BootRecovery.
type BootDeps = bootDeps

// BootRecovery runs once, first thing when the hub starts, before config or database work. It says whether this
// process has an update of its own to confirm. Recovery failures stop startup before config/database work.
func BootRecovery(d BootDeps) (bool, error) {
	store := InstallState(d.Dir)
	status, err := store.Inspect()
	if err != nil {
		return false, err
	}
	phase := status.Phase()
	// Restore a watchdog-claimed pending.json.watch before the Committed branch: a power loss can leave the claim
	// behind after Committed, and that branch needs pending.json to resume confirmation.
	if err := update.Unclaim(update.PendingPath(d.Dir)); err != nil {
		d.Logf("update: put back the watchdog's claim on the pending marker: %v", err)
	}
	if phase == installupgrade.Committed() {
		if p, ok := CommittedHubCandidate(d.Dir, status); ok && p.ToBuild == d.Build {
			d.MustConfirm()
			return true, nil // the committed candidate resumes at confirmation
		}
		return false, installupgrade.ErrInstallState
	}
	adoption, adopting := LoadAdoption(d.Dir)
	if adopting && adoption.InstallComplete && adoption.ToBuild == d.Build {
		id, _ := installupgrade.ParseAttemptID(adoption.ControlledAttempt)
		switch {
		case status.Resolved(id), adoption.ControlledAttempt == "" && phase == installupgrade.NoAttempt():
			return false, nil
		default:
			return false, installupgrade.ErrInstallState
		}
	}
	switch phase {
	case installupgrade.NoAttempt(), installupgrade.Prepared(), installupgrade.Quiesced(), installupgrade.RollingBack():
	default:
		return false, installupgrade.ErrInstallState
	}
	var p update.Pending
	ok, err := update.Load(update.PendingPath(d.Dir), &p)
	if !status.Intent().Cutover().Empty() {
		if err != nil || !ok || !MatchesCutoverCandidate(status, p) {
			return false, installupgrade.ErrInstallState
		}
		if d.Build == p.FromBuild {
			return false, d.FinishPreCutoverRollback(p)
		}
		if d.Build != p.ToBuild {
			return false, installupgrade.ErrInstallState
		}
		if phase == installupgrade.RollingBack() || !p.ControlledReady {
			return true, d.Rollback(p, d.Text("reason_went_back"))
		}
		d.SetControlledBoot(&p)
	} else if handled, reconcileErr := installupgrade.ReconcileNoAttemptPending(status, d.Dir, p, err, d.Build); handled {
		// Retired pre-commit rollback (strict evidence) or the historical unpublished reserve.
		return false, reconcileErr
	}
	if phase != installupgrade.NoAttempt() || p.ControlledAttempt != "" {
		if err != nil || !ok || !MatchesAttempt(status, p) || p.ToBuild != d.Build {
			return false, installupgrade.ErrInstallState
		}
		if phase == installupgrade.RollingBack() {
			return true, d.Rollback(p, d.Text("reason_went_back"))
		}
	}
	if err != nil {
		return false, nil
	}
	if !ok {
		// The adoption journal is durable before the first replacement. A
		// crash before pending.json must restore the whole transaction too.
		if adopting && adoption.RecoveryReady && !adoption.InstallComplete &&
			(d.Build == adoption.FromBuild || d.Build == adoption.ToBuild) {
			if adoption.ControlledAttempt != "" && phase == installupgrade.NoAttempt() && d.Build == adoption.FromBuild {
				// An unpublished intent or a completed pre-commit rollback left only its adoption record.
				update.ClearDevelopmentAdoption(d.Dir, adoption)
				return false, nil
			}
			return d.RecoverInterrupted(adoption)
		}
		return false, nil
	}
	if p.Development == nil && p.ControlledAttempt == "" && p.RecoveryReady && !p.InstallComplete &&
		(d.Build == p.FromBuild || d.Build == p.ToBuild) {
		return d.RecoverInterrupted(p)
	}
	if p.ToBuild != d.Build {
		if d.Build == p.FromBuild {
			if p.RecoveryReady || p.Development != nil {
				if err := d.RestorePrograms(p); err != nil {
					d.Logf("update: restore failed, recovery retained: %v", err)
					return false, err
				}
				update.ClearDevelopmentAdoption(d.Dir, p)
			}
			d.MarkRolledBack(p, d.Text("reason_went_back"))
		} else {
			_ = os.Remove(update.PendingPath(d.Dir)) // replaced by a build deployed straight from master: not a failure
		}
		return false, nil
	}
	d.MustConfirm()
	// A fully installed marker written by an older Hub also gains the confirmation receipt upon claiming it.
	p.InstallComplete = true
	p.Starts++
	if err := update.Save(update.PendingPath(d.Dir), p); err != nil {
		// Without the count on disk every restart reads the same Starts, so a build that keeps crashing would never
		// reach MaxStarts: go back to the version that ran before while this process still can.
		d.Logf("update: save start count: %v", err)
		if err := d.Rollback(p, d.Text("reason_marker_unsaved")); err != nil {
			return false, err
		}
		return true, nil
	}
	if p.Starts > MaxStarts {
		if err := d.Rollback(p, d.Text("reason_no_start", i18n.Args{"count": p.Starts - 1})); err != nil {
			return false, err
		}
	}
	return true, nil
}
