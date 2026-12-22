package updateprogram

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// viewInput is the locked updater snapshot BuildStatusView projects. It uses exported fields on an unexported type
// so the root passes one value without adding an application-package exported record.
type viewInput struct {
	Lang        i18n.Lang
	Version     string
	Build       update.Build
	SelfUpdates bool
	Source      Source
	Settings    Settings
	Confirmed   bool

	State, Progress, Error string
	Busy                   []BusyItem
	Attempt                bool
	Cancelling             bool
	LastCheck              time.Time
	NewestImage            string
	Process                ProcessView
	Layers                 func() *assistantwire.RedactedUpdateLayers

	DevelopmentProgress *update.DevelopmentProgress
	DevelopmentStarted  time.Time
	BackupConfig        func() update.DevelopmentBackupConfig
	ConfigPresent       bool
	ConfigDir           string

	Release        *update.Published
	Blocked        error
	Upgrade        *proto.HubUpgradeStatus
	UpgradeBridge  *string
	UpgradeProblem string
	NodesEnabled   bool

	DevelopmentAvailable func() bool
	BetaSource           func() (Source, error)
	ConfirmClientCompat  func() string

	// Lazy Hub-bound explanations keep the original call order: they run only for the branch that displays them.
	DevelopmentWhy        func() string
	DevelopmentQuiesceErr func(update.DevelopmentBackupConfig) error
	WhyNot                func() string
	Text                  func(name string, args ...i18n.Args) string
}

// ViewInput is the snapshot needed to project the Hub update status.
type ViewInput = viewInput

// BuildStatusView projects GET /api/v1/hub/update from a locked snapshot. It performs no I/O and takes no update
// lock; the root gathers Hub process, layer and roster state before calling it.
func BuildStatusView(in ViewInput) StatusView {
	selfUpdates, source := in.SelfUpdates, in.Source
	v := StatusView{SupportsPreview: true, Version: in.Version, Build: in.Build.Number, Channel: in.Build.Channel, CanUpdate: selfUpdates,
		CanCancel: in.Attempt, Cancelling: in.Cancelling,
		State: in.State, Progress: in.Progress, Busy: in.Busy, Error: in.Error,
		Auto:       in.Settings.auto() && selfUpdates,
		AutoNotice: selfUpdates && !in.Settings.AutoNoticeSeen, HideUpdateNotice: in.Settings.HideUpdateNotice, Confirmed: in.Confirmed,
		AutoUpdateNodes: in.NodesEnabled, UpdateURL: source.URL, UpdateFrom: source.From, UpdateProxy: ProxyShown(source.Proxy),
		Process: in.Process}
	if p := in.DevelopmentProgress; p != nil && p.Phase == in.State {
		progress := *p
		progress.ElapsedSeconds = max(progress.ElapsedSeconds, int64(time.Since(in.DevelopmentStarted)/time.Second))
		v.DevelopmentProgress = &progress
	}
	v.Source = "release"
	v.Layers = in.Layers()
	v.Backup = in.Settings.DevelopmentBackup
	dv := &DevelopmentView{Configured: in.DevelopmentAvailable(), Branch: "main", CurrentCommit: in.Build.Commit,
		CurrentUpdatedAt: CurrentUpdatedAt(in.Settings.History, in.Version, in.Build.Number)}
	if !dv.Configured {
		dv.Why = in.DevelopmentWhy()
	}
	backupConfig := in.BackupConfig()
	dv.BackupDirectory, dv.BackupRetain = backupConfig.Directory, backupConfig.Retain
	dv.BuiltinQuiesce = backupConfig.Builtin && in.DevelopmentQuiesceErr(backupConfig) == nil
	if in.ConfigPresent {
		dv.BackupDefaultDirectory = backup.RecommendedDevelopmentBackupDir(in.ConfigDir)
		dv.BackupDirectoryIsDefault = backup.SamePath(backupConfig.Directory, dv.BackupDefaultDirectory)
	}
	v.Development = dv
	developmentLocked := in.Settings.Source == "web-dev"
	if developmentLocked {
		v.Source, v.CanUpdate, v.Auto, v.AutoNotice = "web-dev", in.DevelopmentAvailable(), in.Settings.DevelopmentAuto, false
	} else {
		v.Source = in.Settings.Source
		if in.Settings.Source == update.ChannelBeta {
			selected, err := in.BetaSource()
			if err == nil {
				v.UpdateURL = selected.URL
			} else {
				v.UpdateURL, v.UpdateFrom, v.CanUpdate, v.Auto = "", "", false, false
			}
		}
	}
	if v.Busy == nil {
		v.Busy = []BusyItem{}
	}
	if !v.CanUpdate && developmentLocked {
		v.Why = in.DevelopmentWhy()
		if v.Why == "" {
			v.Why = in.Text("err_development_config")
		}
	} else if !v.CanUpdate {
		v.Why = in.WhyNot()
	}
	if !in.LastCheck.IsZero() {
		t := in.LastCheck
		v.LastCheck = &t
	}
	if r := in.Release; r != nil {
		v.Latest = &LatestView{Version: r.Manifest.Version, Build: r.Manifest.Build,
			Notes: installupgrade.ProjectReleaseNotesForHub(r.Manifest.Notes, in.Version, in.UpgradeBridge != nil),
			Newer: in.Build.Newer(r.Manifest.Build), Bad: slices.Contains(in.Settings.Bad, r.Manifest.Build)}
		if r.Development != nil {
			v.Latest.Commit, v.Latest.Branch = r.Development.Commit, r.Development.Branch
			v.Latest.UpdatedAt = r.Development.UpdatedAt
			v.Latest.BackupID = r.Development.BackupID
			v.Latest.Newer = CandidateNewer(r, in.Build)
			if v.Latest.Newer && r.Source == "" {
				v.Latest.Notes = in.Text("compatibility_after_build")
			}
			v.Latest.Bad = v.Latest.Bad || slices.Contains(in.Settings.DevelopmentBad, r.Development.Commit)
			if r.Manifest.Ancestors != "" {
				v.Latest.Held = in.Build.Hold(r.Manifest)
			}
		} else if released := r.Manifest.Released; !released.IsZero() {
			v.Latest.Released = &released
		}
		// A deliberately selected saved program version is not evidence that
		// the development Git source stopped publishing releases.
		v.SourceBehind = r.Development == nil && in.Build.Behind(r.Manifest)
		if r.Development == nil && v.Latest.Newer && selfUpdates {
			v.Latest.Held = in.Build.Hold(r.Manifest)
			if v.Latest.Held == "" && in.Blocked != nil {
				v.Latest.Held = i18n.Localize(in.Blocked, in.Lang)
			}
		}
	}
	if in.Build.Channel == update.Docker {
		if im, err := DockerImage(in.Build.Image); err == nil {
			v.Image = &ImageView{Name: im.Name(), Tag: im.Tag, Pinned: im.Pinned()}
		}
		if in.NewestImage != "" {
			v.Latest = &LatestView{Version: in.NewestImage, Newer: update.NewerVersion(in.NewestImage, in.Version)}
		}
	}
	v.Upgrade = in.Upgrade
	if v.CanUpdate {
		v.ConfirmClientCompat = in.ConfirmClientCompat()
	}
	v.State = ControlledUpdateState(v.State, v.Upgrade)
	if v.Upgrade != nil && v.Upgrade.Attempt == nil && v.Upgrade.Risk == proto.HubUpgradeRiskHardBlock {
		v.Error = in.Text("upgrade_checks_blocked")
		if in.UpgradeBridge != nil {
			v.BridgeVersion = in.UpgradeBridge
			v.Error = i18n.Localize(installupgrade.BridgeMessage(*in.UpgradeBridge), in.Lang)
		} else if in.UpgradeProblem != "" {
			v.Error = in.Text(in.UpgradeProblem)
		}
		v.CanUpdate, v.Why = false, v.Error
	}
	if v.Upgrade != nil && v.Upgrade.Attempt != nil && v.Upgrade.Attempt.Phase == proto.HubUpgradePhaseRecoveryBlocked {
		v.Error = in.Text("broadcast_recovery")
		v.CanUpdate, v.Why = false, v.Error
	}
	return v
}

func (s settings) auto() bool { return s.Auto == nil || *s.Auto }

// DockerImage is the image this Docker hub runs: the compose file's PERSONA_IMAGE, else the one it was built as.
func DockerImage(buildImage string) (update.Image, error) {
	s := identity.Getenv("PERSONA_IMAGE")
	if s == "" {
		s = buildImage
	}
	if s == "" {
		return update.Image{}, i18n.Err("hub-selfupdate.err_no_image")
	}
	return update.ParseImage(s)
}
