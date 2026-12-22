package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// The hub updating itself to the publisher's release (docs/operations/hub-update.md"Updating"): check the manifest every hour, download and verify, wait until the assistant and every agent are idle, swap the binary (keeping the old
// one), restart into the new one, and count it a success only once the machines that were connected are back;
// otherwise go back to the old binary, by the new process itself or by the old one's watchdog. A build that went
// back is not tried again automatically. Then the nodes follow, through deploy.go.

const (
	updateCheckEvery    = time.Hour // docs/operations/hub-update.md "Checking for updates" (hourly since 2026-11-07)
	updateFirstCheck    = time.Minute
	updateConfirmIn     = 2 * time.Minute
	updateWatchFor      = 3 * time.Minute
	updateMaxStarts     = updateprogram.MaxStarts
	updateIdleEvery     = 30 * time.Second
	updateManualIdle    = 2 * time.Hour
	updateHistoryKeep   = 50
	updateSettingsKey   = "hub_update"
	updateRequestLimit  = 30 * time.Second
	updateDownloadLimit = 10 * time.Minute
	// androidSyncLimit bounds reading android.json and downloading the APK it names (about 20 MB) at each check.
	androidSyncLimit = 10 * time.Minute

	// An install script (GET /i/<code>, managers_install.go) carries the release's sha256s: when the hub last read
	// latest.json longer than releaseFreshFor ago it reads it again first, waiting at most releaseRefreshLimit, and
	// tries that at most once every releaseRefreshEvery whatever the requests. Fresh for no longer than that: someone
	// whose download failed its checksum right after a release gets the new sums by asking again a minute later.
	releaseRefreshEvery = time.Minute
	releaseFreshFor     = releaseRefreshEvery
	releaseRefreshLimit = 5 * time.Second
)

var (
	errNoUpdate    = i18n.Err("hub-selfupdate.err_no_update")
	errNotRelease  = i18n.Err("hub-selfupdate.err_not_release")
	errUpdateBusy  = i18n.Err("hub-selfupdate.err_busy")
	errUpdateAgain = i18n.Err("hub-selfupdate.err_auto_off")
)

type updateRecord = updateprogram.HistoryRecord
type updateSettings updateprogram.Settings

func (s updateSettings) auto() bool { return s.Auto == nil || *s.Auto }

// The busy codes say why a busy[] item blocks the restart. The set is closed (docs/assistant/manager-handover.md §11, the
// hub layer's rows of the blocker codes); a client shows an unknown code as "other".
const (
	busyConversationTurn     = "conversation_turn"      // a conversation is working on a turn
	busyConversationNeedsYou = "conversation_needs_you" // a conversation waits for the owner
	busyMachineRedeploying   = "machine_redeploying"    // a machine is being redeployed
)

// busyItem is something the restart would interrupt. It is an alias of the updateprogram wire shape so the
// broadcast allowlist projection and the HTTP view share one JSON contract.
type busyItem = updateprogram.BusyItem

type updater struct {
	h      *Hub
	dir    string
	client *http.Client
	// Hooks the tests replace: run another binary in this process, start the watchdog, find the running binary,
	// alert the phones.
	exec func(path string) error
	// handover asks the edge to switch to target, the update to build (a slot only, else nil); nil once this slot is
	// released, else why the new one did not come up.
	handover func(ctx context.Context, target string, build int64) error
	// edgeConfirmed tells the edge the update this slot is the result of is confirmed (a slot only, else nil).
	edgeConfirmed func()
	edgeRefresh   func(context.Context, string) error
	startWatch    func(prev, pendingPath string) error
	target        func() (string, error)
	// self is the binary this hub runs as (runningBinary): persona-hub goes on as the persona-hub the update
	// swapped, personad as personad (runAs).
	self func() (string, error)
	// services finds what runs a program beside personad: a release that would leave one a service runs as it was is
	// not installed (unreplaced).
	services   serviceFinder
	notify     func(title, body string)
	confirmIn  time.Duration
	idleEvery  time.Duration
	manualIdle time.Duration

	mu       sync.Mutex
	settings updateSettings
	loaded   bool
	state    string // idle | checking | available | downloading | waiting_idle | restarting | confirming | updated | rolled_back | failed
	progress string
	errText  string
	release  *update.Published
	// layerSince, layerEpoch, layerRev and lastLayers: the status layers (manager-handover.md §11), when each item took
	// its state, the epoch and revision they are reported at, and the last snapshot (selfupdate_layers.go).
	layerSince  updatelayers.Since
	layerEpoch  string
	layerRev    int
	lastLayers  assistantwire.UpdateLayers
	blocked     error  // why release cannot be installed here (unreplaced), as of when it was read; nil when it can
	newestImage string // a Docker hub: the newest release tag of its image
	lastCheck   time.Time
	busy        []busyItem
	attempt     *developmentAttempt // guarded by mu; nil once adoption wins
	running     bool
	checking    bool
	checkRun    *updateCheckRun
	checkReads  []*updateCheckRun // recent asynchronous results, guarded by mu
	opGen       uint64            // bumped whenever an update or check starts, preventing busy-check ABA races
	now         bool              // the user confirmed "Update now": stop waiting for idle
	nowBy       upgradeRequester
	confirmed   bool // no update to confirm, or this process confirmed it

	developmentProgress *update.DevelopmentProgress // protected by mu, like the phase
	developmentStarted  time.Time
	upgradeStatus       *proto.HubUpgradeStatus // immutable snapshot, protected by mu
	upgradeFor          *update.Published       // the selection the checks belong to
	upgradeBridge       *string                 // nil for ordinary checks, empty for a bridge without a verified version
	upgradeProblem      string                  // localized key for a declared check that could not run
	clientConfirmation  *clientConfirmation
	lastClientNotice    map[clientImpact]struct{}
	controlledBoot      *update.Pending // set by boot before loading config or opening the database
	cutoverShutdown     atomic.Pointer[update.Pending]
	requestCutoverStop  context.CancelFunc

	// refreshing is held by the one request reading latest.json for an install script (freshRelease); refreshTried
	// is when one last did. releaseRead is when release was read: a read that worked (lastCheck is when the hub last
	// tried, which the app shows).
	refreshing   sync.Mutex
	refreshTried time.Time
	releaseRead  time.Time

	// androidNote is what syncAndroid last logged: the same failure is not logged again every hour.
	androidNote string
	devRun      func(context.Context, *update.DevelopmentConfig, string, string, map[string]any, any, func(), func(update.DevelopmentProgress)) error
	// behindNote is the update source and release noteBehind last logged as behind: once per pair, not every hour.
	behindNote string
	// testAfterBackupRecoveryCheck runs in tests right after UnrecoveredSnapshot
	// and before re-acquiring u.mu in PUT /api/v1/hub/update/settings.
	testAfterBackupRecoveryCheck func()
}

func newUpdater(h *Hub) *updater {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Private publishers may atomically deliver verified releases over SSH.
	// A file source uses the same manifest, checksum and ancestry checks as HTTPS.
	transport.RegisterProtocol("file", http.NewFileTransport(http.Dir("/")))
	u := &updater{h: h, dir: update.Dir(), client: &http.Client{Timeout: updateDownloadLimit, Transport: transport},
		devRun: update.DevelopmentRequest,
		exec: func(path string) error {
			// The sockets systemd passed go on to the new binary (listen.go): it could not listen otherwise.
			// The hub's arguments; `hub …` when it runs as persona-hub and path is personad (update.TargetArgs).
			return execKeepingListeners(path, append([]string{path}, update.TargetArgs(os.Args, path)...), os.Environ())
		},
		startWatch: updateprogram.StartWatchdog, target: ServerBinary, self: runningBinary, services: systemServices(), confirmIn: updateConfirmIn, idleEvery: updateIdleEvery,
		manualIdle: updateManualIdle, state: "idle", confirmed: true,
		notify: func(title, body string) {
			h.push.send(map[string]any{"aps": map[string]any{
				"alert": map[string]any{"title": title, "body": body}, "sound": "default", "thread-id": "hub_update",
			}}, "hub_update", nil)
		}}
	// hub.json's update.proxy, for this client alone (selfupdate_source.go).
	transport.Proxy = u.proxyFor
	if h.slot != nil {
		u.exec = u.slotExec
		h.slot.SetIdle(u.canHandoverIdle)
		h.slot.SetReleaseCheck(func() error { return h.verifyIdleRoster(true) })
		u.handover = func(ctx context.Context, target string, build int64) error {
			return hubedge.RunChildHandoverSwitch(ctx, h.slot, target, build, !u.forceRequested(), h.cfg != nil && h.cfg.Assistant.StartsBuiltin(),
				func() bool { return h.bus.handover.IsHolding(busAssistant) },
				func(cctx context.Context, method string, params, out any) error {
					return h.callBusAsIs(cctx, busAssistant, method, params, out)
				},
				func() {
					h.dropProbationConn(busAssistant, "handover abort fallback")
					_ = h.bus.handover.Abort(busAssistant, 0)
				}, h.logf)
		}
		u.edgeConfirmed = h.slot.Confirmed
		u.edgeRefresh = func(ctx context.Context, control string) error {
			return h.slot.RefreshEdge(ctx, control, func(ctx context.Context) bool {
				ok, err := UpgradeCheck(ctx, io.Discard, false)
				return err == nil && ok
			})
		}
	}
	return u
}

func (u *updater) forceRequested() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running && u.now
}

// canHandoverIdle answers the edge's last-moment idle recheck before releasing this slot for an update.
func (u *updater) canHandoverIdle() error {
	if u.forceRequested() {
		return nil
	}
	return updateprogram.BusyRefusal(u.h.updateBusy())
}

// slotExec is how a slot (the edge started it, hub_edge.go) runs the binary at path instead of exec'ing it: once it
// serves, the edge switches to path (rollback: it stops this one); before that (boot) it exits and the edge starts it
// again at once on the binary now at its path.
func (u *updater) slotExec(path string) error {
	if !u.h.slot.Serving() {
		u.h.logf("update: starting again on %s", path)
		os.Exit(hubedge.RespawnCode)
	}
	if !u.h.bus.childProbation.Confirmed() {
		if gen, takeback, ok := hubedge.InheritedChildHandoverSpec(); ok && !takeback {
			return u.h.slot.SwitchRollbackHandover(context.Background(), path, "", 0, gen)
		}
	}
	return u.h.slot.Switch(context.Background(), path, "", hubedge.KindRollback, 0)
}

func runningBinary() (string, error) { return updateprogram.RunningBinary() }

// ServerBinary is the program that is the whole server: this one, unless it is persona-hub, which runs the hub
// alone: then the personad beside it (docs/server/server.md "Programs"). The update's target goes by it (personad is
// the release's main download; persona-hub is swapped as a program and the hub goes on as it: runAs), and so does
// setup's service binary. What the hub runs goes by the program it runs as: the built-in manager it starts is
// persona-manager beside persona-hub (managerBinary).
func ServerBinary() (string, error) { return updateprogram.ResolveServerBinary() }

// serverBinaryOf is ServerBinary for the running binary p. The personad beside persona-hub is resolved through
// symlinks, as the running binary is: an update replaces the file, never a link to it (an install under the former
// name keeps personad as a link to that file).
func serverBinaryOf(p string) (string, error) { return updateprogram.ServerBinaryOf(p) }

// isProgram says whether the binary at p is the program name (on Windows name.exe).
func isProgram(p, name string) bool { return updateprogram.IsProgram(p, name) }

// runAs is Pending.Run for an update that swapped programs beside personad: the persona-hub among them when the hub
// runs as that persona-hub, so it goes on as the hub's own program; "" otherwise (it goes on as personad, the target).
// A release without persona-hub leaves it on personad, the same build, rather than on a persona-hub the update did
// not replace.
// startWatchdog runs `<old binary> update-watch <pending>` in its own session, its output in update/watch.log.
// boot runs once, first thing when the hub starts, before the config or the database: a new version that keeps
// dying (in a service manager's restart loop) goes back after updateMaxStarts starts; an old version that finds a
// marker for an update it is not (the watchdog or a person put it back) clears it for recording. A marker a watchdog
// claimed and then died with (update.Unclaim) counts as the marker. It says whether this process has an update of its
// own to confirm. Recovery failures stop startup before config/database work.
func (u *updater) boot() (bool, error) {
	return updateprogram.BootRecovery(updateprogram.BootDeps{
		Dir: u.dir, Build: u.h.build.Number,
		Text: func(name string, args ...i18n.Args) string { return su(u.h.userLang(), name, args...) },
		Logf: u.h.logf, Rollback: u.rollback, RecoverInterrupted: u.recoverInterruptedInstall,
		FinishPreCutoverRollback: u.finishPreCutoverRollback, RestorePrograms: u.restorePrograms,
		MarkRolledBack:    u.markRolledBack,
		MustConfirm:       func() { u.confirmed = false },
		SetControlledBoot: func(p *update.Pending) { u.controlledBoot = p },
	})
}

// BootRecoveryForTest runs the real startup recovery against a disposable update home; subpackage tests cannot
// reach the unexported boot and updater. Production startup uses the same method.
func BootRecoveryForTest(dir string, build int64) (bool, error) {
	return (&updater{h: &Hub{build: update.Build{Number: build}, logger: log.New(io.Discard, "", 0)}, dir: dir}).boot()
}

func (u *updater) recoverInterruptedInstall(p update.Pending) (bool, error) {
	reason := su(u.h.userLang(), "reason_went_back")
	if u.h.build.Number == p.ToBuild {
		if err := u.rollback(p, reason); err != nil {
			return false, err
		}
		return true, nil // exec normally does not return
	}
	if err := u.restorePrograms(p); err != nil {
		u.h.logf("update: interrupted installation recovery retained: %v", err)
		return false, err
	}
	u.markRolledBack(p, reason)
	update.ClearDevelopmentAdoption(u.dir, p)
	if !u.adoptionUnresolved() {
		u.removeDownloads(u.stagedDir(p.ToBuild))
	}
	return false, nil
}

// start loads the settings, records an update that went back, confirms one under way, removes the downloads nothing
// reads any more, and checks for releases.
func (u *updater) start(ctx context.Context) {
	loadErr := u.load(ctx)
	u.recordRolledBack(ctx)
	p, ok := updateprogram.LoadAdoption(u.dir)
	finish := u.finishConfirmation
	if status, err := installState(u.dir).Inspect(); err == nil && status.Phase() == installupgrade.Committed() {
		p, ok = updateprogram.CommittedHubCandidate(u.dir, status)
		finish = u.confirm
		if ok && p.ToBuild == u.h.build.Number && u.controlledBoot == nil {
			u.controlledProgress(status.CandidateID(), status.AttemptID(), proto.HubUpgradePhaseConfirming, nil)
		}
	} else if !ok || !p.InstallComplete {
		p = update.Pending{}
		ok, _ = update.Load(update.PendingPath(u.dir), &p)
		finish = u.confirm
	}
	if ok && p.ToBuild == u.h.build.Number {
		u.pruneDownloads(p.ToBuild)
		go finish(ctx, p)
	} else {
		u.pruneDownloads(0)
		if !ok && u.edgeRefresh != nil && u.h.slot != nil && u.h.slot.Serving() && (loadErr != nil || u.hasRefreshProof()) {
			go u.refreshEdgeWhenIdle(ctx, true)
		}
	}
	go u.loop(ctx)
}

func (u *updater) load(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.loadLocked(ctx)
}

// loadLocked publishes settings only after a complete read, so a failed read can be retried.
func (u *updater) loadLocked(ctx context.Context) error {
	if u.loaded {
		return nil
	}
	if u.h.store != nil {
		var settings updateSettings
		if _, err := u.h.store.Setting(ctx, updateSettingsKey, &settings); err != nil {
			u.h.logf("update: settings: %v", err)
			return err
		}
		u.settings = settings
	}
	u.loaded = true
	return nil
}

// saveLocked writes the settings (called with u.mu held after a successful load).
func (u *updater) saveLocked(ctx context.Context) error {
	if err := u.loadLocked(ctx); err != nil {
		return err
	}
	if len(u.settings.History) > updateHistoryKeep {
		u.settings.History = u.settings.History[len(u.settings.History)-updateHistoryKeep:]
	}
	if u.h.store != nil {
		if err := u.h.store.PutSetting(ctx, updateSettingsKey, u.settings); err != nil {
			u.h.logf("update: save settings: %v", err)
			u.loaded = false // The next attempt must start from the persisted settings.
			return err
		}
	}
	return nil
}

func (u *updater) record(ctx context.Context, r updateRecord) error {
	if r.Layers == nil {
		r.Layers = u.layerSummary(time.Now())
	}
	var proof string
	if r.Result == "updated" && r.Reason == "" && u.h.slot != nil && u.edgeRefresh != nil && u.self != nil {
		if binary, err := u.self(); err == nil {
			proof = updateprogram.EdgeRefreshProof(u.h.build, r.Started, binary)
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.recordWithProofLocked(ctx, r, proof)
}

func (u *updater) recordLocked(ctx context.Context, r updateRecord) error {
	return u.recordWithProofLocked(ctx, r, "")
}

func (u *updater) recordWithProofLocked(ctx context.Context, r updateRecord, proof string) error {
	if err := u.loadLocked(ctx); err != nil {
		return err
	}
	(*updateprogram.Settings)(&u.settings).Record(r, proof)
	return u.saveLocked(ctx)
}

func (u *updater) markRolledBack(p update.Pending, reason string) {
	updateprogram.MarkRolledBack(u.dir, p, reason, u.h.logf)
}

// recordRolledBack puts an update that went back into the history and the bad builds, once the database is there.
func (u *updater) recordRolledBack(ctx context.Context) {
	var rb update.RolledBack
	if ok, err := update.Load(update.RolledBackPath(u.dir), &rb); err != nil || !ok {
		return
	}
	// Do not report a rollback while the build that failed to roll back is still the one serving; the old build
	// records it when it actually runs.
	if rb.ToBuild != 0 && rb.ToBuild == u.h.build.Number {
		return
	}
	if err := u.record(ctx, updateRecord{FromVersion: rb.FromVersion, ToVersion: rb.ToVersion, ToBuild: rb.ToBuild, Started: rb.Started,
		Ended: rb.At, Result: "rolled_back", Reason: rb.Reason, Auto: rb.Auto, Source: update.Pending{Development: rb.Development}.HistorySource(), Commit: update.Pending{Development: rb.Development}.HistoryCommit(), Backup: rb.Backup}); err != nil {
		return // Keep the marker until the history and bad-build list have been saved.
	}
	l := u.h.userLang()
	why := su(l, "rolled_back", i18n.Args{"to": rb.ToVersion, "from": u.h.version, "reason": rb.Reason})
	u.set("rolled_back", "", why)
	_ = os.Remove(update.RolledBackPath(u.dir))
	u.notify(su(l, "push_failed_title"), su(l, "push_failed_body", i18n.Args{"why": why}))
	u.h.logf("update: %s went back to %s: %s", rb.ToVersion, u.h.version, rb.Reason)
}

// confirm checks that the database answers. Ordinary updates also wait for the previously connected Nodes.
// A controlled cutover starts confirmation once the local Hub listens and waits for its own Manager to be ready.
func (u *updater) confirm(ctx context.Context, p update.Pending) {
	u.set("confirming", "", "")
	controlled := p.ControlledAttempt != ""
	deadline := time.Now().Add(u.confirmIn)
	childGen, childDeadline := hubedge.ChildConfirmDeadline(controlled, u.h.slot != nil, u.h.cfg != nil && u.h.cfg.Assistant.StartsBuiltin(), time.Now())
	childConfirmed := childDeadline.IsZero()
	for ctx.Err() == nil {
		dbOK := u.h.store == nil
		if !dbOK {
			var x updateSettings
			_, err := u.h.store.Setting(ctx, updateSettingsKey, &x)
			dbOK = err == nil
		}
		if !childConfirmed {
			var why string
			if childConfirmed, why = u.h.bus.childProbation.EvaluateConfirmStep(time.Now(), childGen, childDeadline, dbOK, u.h.busConnOf(busAssistant) != nil, u.h.bus.handover.IsHolding(busAssistant)); why != "" {
				if err := u.rollback(p, why); err != nil {
					u.settleFailedRollback(ctx, p, why, err)
				}
				return
			}
		}
		var missing []string
		var ready bool
		if controlled {
			ready = u.h.builtinManagerReady(p.ToVersion)
		} else {
			missing = u.offline(p.Online)
			ready = len(missing) == 0 && childConfirmed
		}
		if dbOK && ready {
			break
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			if controlled {
				u.h.logf("update: still waiting to confirm committed build %d (database ready: %t, built-in manager ready: %t)", p.ToBuild, dbOK, ready)
				deadline = time.Time{}
			} else {
				l := u.h.userLang()
				why := su(l, "reason_no_database")
				if dbOK {
					why = su(l, "reason_machines_missing", i18n.Args{"machines": strings.Join(missing, su(l, "list_sep"))})
				}
				if err := u.rollback(p, why); err != nil {
					u.settleFailedRollback(ctx, p, why, err)
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-u.h.bus.childProbation.WakeIf(!childConfirmed):
		case <-time.After(2 * time.Second):
		}
	}
	if ctx.Err() != nil {
		return
	}
	if controlled {
		if missing := u.offline(p.Online); len(missing) > 0 {
			u.h.logf("update: %d previously connected Nodes still offline during controlled confirmation", len(missing))
		}
	}
	resolve, err := u.confirmControlled(p)
	if err != nil {
		_ = u.admitUpdate()
		u.h.logf("update: controlled confirmation requires local recovery: %v", err)
		return
	}
	if controlled || p.Development != nil {
		receipt, claimed := updateprogram.LoadAdoption(u.dir)
		if !claimed || !receipt.InstallComplete || receipt.ToBuild != p.ToBuild || receipt.ControlledAttempt != p.ControlledAttempt {
			err = update.ClaimConfirmation(u.dir)
		}
	} else {
		err = os.Remove(update.PendingPath(u.dir))
	}
	if err != nil {
		// The watchdog claimed the marker at its deadline and is putting the old version back (update.Watch):
		// recording this update as done would contradict the rollback the old version records.
		u.h.logf("update: %s -> %s: cannot claim confirmation: %v", p.FromVersion, p.ToVersion, err)
		if resolve != nil {
			u.clearControlledProgress()
			_ = u.admitUpdate()
		}
		return
	}
	if resolve != nil {
		if err := resolve(); err != nil {
			_ = u.admitUpdate()
			u.h.logf("update: finish controlled confirmation: %v", err)
			return
		}
		u.clearControlledProgress()
	}
	u.finishConfirmation(ctx, p)
}

// finishConfirmation can run again after boot. The adoption receipt stays until publication,
// history and Web cleanup have finished.
func (u *updater) finishConfirmation(ctx context.Context, p update.Pending) {
	if u.edgeConfirmed != nil {
		u.edgeConfirmed()
	}
	nodeErr := u.updateNodes(p)
	// A co-located resident can have an old executable inode even when its
	// relay returned during confirmation. It drains on a main-process HUP.
	// This call stays one signal. If the ack is dropped, the hub slot asks again.
	if nodeErr == nil && u.nodesEnabled() {
		if err := syncLocalNode(ctx, identity.HomeDir(), u.services, &update.Manifest{Version: p.ToVersion, Build: p.ToBuild}); err != nil {
			u.h.logf("update: local node reload: %v", err)
		}
	}
	if p.Development != nil {
		nodeErr = errors.Join(nodeErr, u.publishDevelopmentPackages(p))
	}
	u.mu.Lock()
	u.confirmed = true
	u.mu.Unlock()
	why := ""
	if nodeErr != nil {
		why = su(u.h.userLang(), "err_computer_packages")
		u.h.logf("update: Hub confirmed, computer packages retained for recovery: %v", nodeErr)
	}
	err := u.record(ctx, updateRecord{FromVersion: p.FromVersion, ToVersion: p.ToVersion, ToBuild: p.ToBuild, Started: p.Started,
		Ended: time.Now(), Result: "updated", Reason: why, Auto: p.Auto, Source: p.HistorySource(), Commit: p.HistoryCommit(), Backup: p.Backup})
	if err != nil && (p.Development != nil || p.ControlledAttempt != "") {
		u.h.logf("update: confirmation cleanup retained: %v", err)
		return
	}
	if p.WebPrev != "" && filepath.Dir(p.WebPrev) == filepath.Join(u.dir, "development") && strings.HasPrefix(filepath.Base(p.WebPrev), "web-previous-") {
		if err := os.RemoveAll(p.WebPrev); err != nil {
			u.h.logf("update: confirmation Web cleanup: %v", err)
			return
		}
	}
	update.ClearAdoption(u.dir, p)
	u.pruneStaleDeployedCommits(p)
	u.set("updated", "", why)
	u.h.logf("update: %s -> %s confirmed", p.FromVersion, p.ToVersion)
	if p.Auto { // one the user started is watched in the app
		l := u.h.userLang()
		u.notify(su(l, "push_updated_title", i18n.Args{"version": p.ToVersion}), su(l, "push_updated_body"))
	}
	if p.Development != nil || u.nodesEnabled() || u.publishedBuild() != nil {
		u.h.queueDevicesConfig(nodeErr == nil && u.nodesEnabled())
	}
	if nodeErr == nil {
		u.removeDownloads(u.stagedDir(p.ToBuild))
	} // retain failed package preparation for recovery
	if u.edgeRefresh != nil {
		go u.refreshEdgeWhenIdle(ctx, false)
	}
}

func (u *updater) hasRefreshProof() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.loaded && u.settings.EdgeRefreshProof != ""
}

// reserveEdgeRefresh takes the same exclusion as a release check. No disk,
// socket or native work runs under the updater lock.
func (u *updater) reserveEdgeRefresh() (updateprogram.Confirmation, func(), bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.updateActiveLocked() || u.checking {
		return updateprogram.Confirmation{}, nil, false
	}
	u.checking = true
	u.opGen++
	release := func() {
		u.mu.Lock()
		u.checking = false
		u.mu.Unlock()
	}
	var c updateprogram.Confirmation
	if u.loaded {
		c = (*updateprogram.Settings)(&u.settings).Confirmation(u.h.build)
	}
	return c, release, true
}

func (u *updater) refreshEdgeWhenIdle(ctx context.Context, resume bool) {
	var slot string
	if u.h.slot != nil {
		slot = u.h.slot.Name
	}
	attempt := updateprogram.RefreshAttempt(ctx, resume, u.dir, ControlPath(), slot, u.h.build, u.self, u.canHandoverIdle, u.edgeConfirmed, u.edgeRefresh)
	if err := updateprogram.WaitForRefresh(ctx, u.idleEvery, resume, u.load, u.reserveEdgeRefresh, attempt); err != nil && ctx.Err() == nil {
		u.h.logf("update: edge refresh: %v", err)
	}
}

// pruneStaleDeployedCommits drops deployed-commits.txt manifests left over from an earlier direct deploy whose head
// no longer matches the newly confirmed Hub build, so deploy checks fall back cleanly instead of keeping stale files.
func (u *updater) pruneStaleDeployedCommits(p update.Pending) {
	updateprogram.PruneDeployedCommits(u.h.cfg.dir, u.dir, u.h.version, u.h.build.Commit, p.Target, u.h.logf)
}

// offline lists which of ids are not connected.
func (u *updater) offline(ids []string) []string {
	var out []string
	for _, id := range ids {
		m := u.h.localMachine(id)
		if m == nil {
			continue // gone from the config: nothing to wait for
		}
		m.mu.Lock()
		on := m.online
		m.mu.Unlock()
		if !on {
			out = append(out, id)
		}
	}
	return out
}

// rollback restores the complete transaction before recording success or
// deleting recovery material. It returns only when restoring or exec fails.
func (u *updater) rollback(p update.Pending, reason string) error {
	u.h.logf("update: going back to %s: %s", p.FromVersion, reason)
	if err := u.restorePrograms(p); err != nil {
		u.h.logf("update: restore %s: %v", p.Prev, err)
		return err
	}
	u.markRolledBack(p, reason)
	// Keep development recovery evidence until the restored executable runs.
	// A successful exec never returns; the old build clears the journal at boot.
	if p.Development == nil && !u.adoptionUnresolved() {
		u.removeDownloads(u.stagedDir(p.ToBuild))
	}
	// The old build reads only the hub.push_sent setting, and an exec skips the stop that writes it (push_grading.go).
	if err := u.h.push.mirrorSent(context.Background()); err != nil {
		u.h.logf("update: delivered pushes for %s: %v", p.FromVersion, err)
	}
	if err := u.exec(p.RunPath()); err != nil {
		u.h.logf("update: run %s: %v", p.RunPath(), err)
		return err
	}
	update.ClearDevelopmentAdoption(u.dir, p)
	if !u.adoptionUnresolved() {
		u.removeDownloads(u.stagedDir(p.ToBuild))
	}
	return nil
}

// settleFailedRollback finishes an update whose rollback could not start so the serving build keeps serving, the
// state settles to failed instead of staying confirming forever, and the owner is told.
func (u *updater) settleFailedRollback(ctx context.Context, p update.Pending, reason string, rollbackErr error) {
	if u.edgeConfirmed != nil {
		u.edgeConfirmed()
	}
	l := u.h.userLang()
	msg := su(l, "rollback_failed", i18n.Args{
		"to":     p.ToVersion,
		"from":   p.FromVersion,
		"reason": reason,
		"error":  rollbackErr.Error(),
	})
	_ = u.record(ctx, updateRecord{
		FromVersion: p.FromVersion, ToVersion: p.ToVersion, ToBuild: p.ToBuild,
		Started: p.Started, Ended: time.Now(), Result: "failed", Reason: msg,
		Auto: p.Auto, Source: p.HistorySource(), Commit: p.HistoryCommit(), Backup: p.Backup,
	})
	u.mu.Lock()
	u.confirmed = true
	u.setLocked("failed", "", msg)
	u.mu.Unlock()
	u.broadcastStatus()
	u.notify(su(l, "push_failed_title"), msg)
	u.h.logf("update: %s -> %s rollback failed (%v); staying on %s", p.FromVersion, p.ToVersion, rollbackErr, p.ToVersion)
}

// updateNodes publishes the confirmed build's packages where Redeploy and standalone Managers can find them. The builds of
// version from that carry no version file go aside first, whether node updates are on or off: only the release's own
// builds may pass for the hub's version (#1825; a platform the release does not carry, #12958).
func (u *updater) updateNodes(p update.Pending) error {
	return updateprogram.PublishConfirmedNodes(p, identity.NodeBinaryDir(), u.h.version, u.h.build, u.nodesEnabled, u.h.logf)
}

// whyNot is why this hub cannot update itself (begin's error); whyNotReason is the reason alone (the view's why_not).
func (u *updater) whyNot() error {
	key, args := u.whyNotKey()
	return i18n.Err("hub-selfupdate.not_release_"+key, args)
}

func (u *updater) whyNotReason(l i18n.Lang) string {
	key, args := u.whyNotKey()
	return su(l, "why_"+key, args)
}

func (u *updater) whyNotKey() (string, i18n.Args) {
	privateOnly := u.h.cfg != nil && u.h.cfg.Security.PrivateNetworkOnly
	return updateprogram.WhyNotKey(u.h.build, u.h.version, func() error { return u.h.updateSource().urlErr }, privateOnly)
}

// su is a hub-selfupdate text in l.
func su(l i18n.Lang, name string, args ...i18n.Args) string {
	return i18n.T(l, "hub-selfupdate."+name, args...)
}

func (u *updater) setState(state string) { u.set(state, "", "") }

func (u *updater) isConfirmed() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.confirmed
}

// set changes the state the apps see and tells them.
func (u *updater) set(state, progress, errText string) {
	u.mu.Lock()
	u.setLocked(state, progress, errText)
	u.mu.Unlock()
	u.broadcastStatus()
}

func (u *updater) broadcastStatus() {
	u.h.broadcast(newHubUpdateEvent(u.view()))
}

func (u *updater) setLocked(state, progress, errText string) {
	u.state, u.progress = state, progress
	u.developmentProgress, u.developmentStarted = nil, time.Time{}
	if errText != "" || state != "rolled_back" {
		u.errText = errText
	}
}

// updateView is GET /api/v1/hub/update. It is an alias of the updateprogram wire shape so the broadcast
// allowlist projection and the HTTP DTO share one JSON contract.
type updateView = updateprogram.StatusView

type latestView = updateprogram.LatestView

func (u *updater) view() updateView { return u.viewIn(u.h.userLang()) }

// viewIn is the view with its texts for people in l.
func (u *updater) viewIn(l i18n.Lang) updateView {
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.viewLocked(l, managers, nodes)
}

func (u *updater) viewLocked(l i18n.Lang, managers []updatelayers.ManagerInput, nodes []updatelayers.NodeInput) updateView {
	in := updateprogram.ViewInput{
		Lang: l, Version: u.h.version, Build: u.h.build, SelfUpdates: u.h.selfUpdates(), Source: u.h.updateSource().program(),
		Settings: updateprogram.Settings(u.settings), Confirmed: u.confirmed,
		State: u.state, Progress: u.progress, Error: u.errText, Busy: u.busy,
		Attempt: u.attempt != nil, Cancelling: u.attempt != nil && u.attempt.cancelling,
		LastCheck: u.lastCheck, NewestImage: u.newestImage, NodesEnabled: u.nodesEnabledLocked(), Process: u.h.process(time.Now()),
		DevelopmentProgress: u.developmentProgress, DevelopmentStarted: u.developmentStarted,
		BackupConfig: u.developmentBackupConfigLocked, ConfigPresent: u.h.cfg != nil, ConfigDir: configDir(u.h.cfg),
		Release: u.release, Blocked: u.blocked, Upgrade: u.upgradeStatus, UpgradeBridge: u.upgradeBridge,
		UpgradeProblem: u.upgradeProblem,
		Layers: func() *assistantwire.RedactedUpdateLayers {
			rl := updatelayers.Redact(u.layersLocked(time.Now(), managers, nodes))
			return &rl
		},
		DevelopmentAvailable:  u.developmentAvailable,
		DevelopmentWhy:        func() string { return u.developmentUnavailableWhy(l) },
		DevelopmentQuiesceErr: u.developmentQuiesceError,
		WhyNot:                func() string { return u.whyNotReason(l) },
		BetaSource: func() (updateprogram.Source, error) {
			s, err := u.releaseSourceLocked()
			return s.program(), err
		},
		ConfirmClientCompat: u.confirmationTokenLocked,
		Text:                func(name string, args ...i18n.Args) string { return su(l, name, args...) },
	}
	return updateprogram.BuildStatusView(in)
}

// imageView is the image a Docker hub runs, for the app's instructions: a pinned tag has to be changed in .env.
type imageView = updateprogram.ImageView

var errUpgradeRecovery = updateprogram.ErrUpgradeRecovery

func (client requestClient) incompatibility(minAppBuild, minClientProtocol int) (string, error) {
	return updateprogram.ClientIncompatibility(minAppBuild, minClientProtocol, updateprogram.BuildInfo{
		Platform: client.Platform, Build: client.Build,
		ClientProtocol: client.ClientProtocol, MinHubProtocol: client.MinHubProtocol,
	})
}

func installState(dir string) installupgrade.InstallState { return updateprogram.InstallState(dir) }

func matchesAttempt(status installupgrade.InstallStatus, p update.Pending) bool {
	return updateprogram.MatchesAttempt(status, p)
}

func admitEdgeStart(dir, binary string, build int64) (controlled bool, err error) {
	return updateprogram.AdmitEdgeStart(dir, binary, build)
}

func admitEdgeSwitch(ctx context.Context, dir string, m hubedge.Msg) error {
	return updateprogram.AdmitEdgeSwitch(ctx, dir, m)
}

func claimEdgeRollback(dir string, build int64, controlled bool) error {
	return updateprogram.ClaimEdgeRollback(dir, build, controlled)
}

// AdmitDirectSwitch protects an operator using a new CLI against an Edge started by an older build.
func AdmitDirectSwitch(ctx context.Context, binary string, allowClientIncompat bool) error {
	return updateprogram.AdmitDirectSwitch(ctx, binary, allowClientIncompat)
}

// admitUpdate is shared by scheduled, HTTP and final switch admission. Recovery details on disk are private. Only
// the phase and opaque IDs go into the update status.
func (u *updater) admitUpdate() error {
	status, err := installState(u.dir).Inspect()
	u.mu.Lock()
	old := u.upgradeStatus
	blocked := err != nil || status.Phase() != installupgrade.NoAttempt()
	var changed bool
	if blocked {
		attempt := &proto.HubUpgradeAttempt{Phase: proto.HubUpgradePhaseRecoveryBlocked, ID: proto.HubUpgradeAttemptID(status.AttemptID().String())}
		candidate := proto.HubUpgradeCandidateID(status.CandidateID().String())
		inFlight := err == nil && old != nil && old.Attempt != nil && old.Attempt.ID == attempt.ID &&
			((u.running && (status.Phase() == installupgrade.Prepared() || status.Phase() == installupgrade.Quiesced())) ||
				(old.Attempt.Phase == proto.HubUpgradePhaseConfirming && status.Phase() == installupgrade.Committed()))
		if inFlight {
			u.mu.Unlock()
			return errUpdateBusy
		}
		changed = old == nil || old.Attempt == nil || old.Attempt.Phase != attempt.Phase || old.Attempt.ID != attempt.ID || old.CandidateID != candidate
		if changed {
			u.setUpgradeStatusLocked(candidate, nil, attempt)
		}
	} else if old != nil && old.Attempt != nil && old.Attempt.Phase == proto.HubUpgradePhaseRecoveryBlocked {
		u.setUpgradeStatusLocked("", nil, nil)
		changed = true
	}
	u.mu.Unlock()
	if changed {
		u.broadcastStatus()
	}
	if blocked {
		return errUpgradeRecovery
	}
	return nil
}

func (u *updater) confirmControlled(p update.Pending) (func() error, error) {
	store := installState(u.dir)
	status, err := store.Inspect()
	if err != nil {
		return nil, err
	}
	if p.ControlledAttempt == "" && status.Phase() == installupgrade.NoAttempt() {
		return nil, nil
	}
	if status.Phase() != installupgrade.Committed() || !updateprogram.MatchesCutoverCandidate(status, p) || p.ToBuild != u.h.build.Number {
		return nil, installupgrade.ErrInstallState
	}
	return func() error { return store.Resolve(status.AttemptID()) }, nil
}

func (u *updater) restorePrograms(p update.Pending) error {
	err := installState(u.dir).RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
	if errors.Is(err, installupgrade.ErrInstallState) {
		if p.ControlledReady {
			u.clearControlledProgress()
		}
		_ = u.admitUpdate()
	}
	return err
}

// A development attempt owns the interruptible work from reservation through
// staging and the idle wait. The snapshot and handover retain the parent context.
type developmentAttempt struct {
	ctx        context.Context
	cancel     context.CancelFunc
	cancelling bool
}

func (u *updater) reserveDevelopmentLocked(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	u.attempt = &developmentAttempt{ctx: ctx, cancel: cancel}
}

func (u *updater) finishDevelopmentLocked() {
	if u.attempt != nil {
		u.attempt.cancel()
		u.attempt = nil
	}
}

func (u *updater) requestCancel() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.attempt == nil {
		return i18n.Err("hub-selfupdate.err_cannot_cancel")
	}
	u.attempt.cancelling = true
	u.attempt.cancel()
	return nil
}

// Claim the adoption boundary under the same lock as cancel. From here onward
// the installer owns recovery even while the adoption journal is being created.
func (u *updater) claimDevelopmentAdoption() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.attempt != nil && u.attempt.cancelling {
		return context.Canceled
	}
	u.finishDevelopmentLocked()
	u.setLocked("restarting", "", "")
	return nil
}

func (u *updater) recordCancelledLocked(ctx context.Context, record updateRecord) {
	record.Result, record.Reason, record.Ended = "cancelled", "", time.Now()
	if err := u.recordLocked(ctx, record); err != nil {
		u.setLocked("failed", "", su(u.h.userLang(), "err_cancel_history"))
		return
	}
	u.setLocked("idle", "", "")
}

// setUpgradeStatusLocked publishes a snapshot from the installer for the current candidate or recovery. The caller
// holds u.mu and has checked that its source and operation are current. An empty snapshot clears the candidate
// while retaining the ordering cursor. It has no effect before the first report.
func (u *updater) setUpgradeStatusLocked(candidate proto.HubUpgradeCandidateID, checks []proto.HubUpgradeCheck, attempt *proto.HubUpgradeAttempt) {
	if u.upgradeStatus == nil && candidate == "" && attempt == nil {
		return
	}
	var epoch proto.HubUpgradeEpoch
	revision := 1
	if previous := u.upgradeStatus; previous != nil {
		epoch, revision = previous.Epoch, previous.Revision+1
	} else {
		epoch = proto.HubUpgradeEpoch(randomHex(16))
	}
	u.upgradeStatus = updateprogram.PublicUpgradeStatus(&proto.HubUpgradeStatus{
		Epoch: epoch, Revision: revision, CandidateID: candidate, Checks: checks, Attempt: attempt,
		Risk: installupgrade.DecideHubUpgrade(checks, attempt),
	})
	if u.upgradeStatus.Risk != proto.HubUpgradeRiskClientCompatWarning {
		u.clientConfirmation = nil
	}
}

// publicUpdateView is the broadcast allowlist projection. The root DTO is an alias of the package shape.
type updateBroadcastEnvelope = updateprogram.BroadcastEnvelope

// redactUpdateEnvelope projects a raw hub_update envelope for broadcast/replay. An envelope without an update fails,
// so the caller drops it (or restarts the replay) instead of sending a made-up idle status.
func redactUpdateEnvelope(e updateBroadcastEnvelope, lang i18n.Lang) ([]byte, error) {
	var view updateView
	if err := json.Unmarshal(e.Update, &view); err != nil {
		return nil, err
	}
	projected := newHubUpdateEvent(updateprogram.PublicUpdateView(view, lang))
	projected.Redacted = true
	return json.Marshal(projected)
}

// UpgradeCheck reports whether this executable can start against the installation's current databases. It reads
// the journal, configuration and ledgers without using any startup or installer entry point.
func UpgradeCheck(ctx context.Context, out io.Writer, allowClientIncompat bool) (bool, error) {
	return updateprogram.CheckUpgrade(ctx, out, allowClientIncompat, decodeHubJSON)
}

// decodeHubJSON decodes hub.json into the whole Config, as the hub's start does: the upgrade check refuses what it would.
func decodeHubJSON(raw []byte) error {
	return json.Unmarshal(raw, new(Config))
}
