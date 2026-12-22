package hub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// loop checks for releases (a minute after starting, then every hour) and installs one when updating itself is
// on and the release is newer and not a build that went back. Each check first brings the Android app the phones
// update from to the release's (syncAndroid): before, so an install's restart does not cut its download short.
func (u *updater) loop(ctx context.Context) {
	wait := updateFirstCheck
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = updateCheckEvery
		// One scheduler serves both channels. A channel selected after startup is
		// picked up here too; development updates never fetch mobile artifacts.
		if !u.selectedDevelopment() {
			if !u.h.selfUpdates() && u.h.build.Channel != update.Docker {
				continue
			}
			u.syncAndroid(ctx)
		}
		if job, start, _ := u.reserveCheck(ctx, updateCheckOptions{autoAfter: true}); start {
			u.finishCheck(ctx, job, ctx)
		}
	}
}

// wantsAuto: on, newer, not a bad build, its code contains this one's (Build.Hold), it leaves no program a service
// runs as it was (unreplaced), not already installing or confirming.
func (u *updater) wantsAuto() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.release
	if r != nil && r.Development != nil && r.Development.BackupID != "" {
		return false // Applying a backup is always an explicit manual operation.
	}
	hold := ""
	if r != nil && (r.Development == nil || r.Manifest.Ancestors != "") {
		hold = u.h.build.Hold(r.Manifest)
	}
	return (u.loaded || u.h.store == nil) && u.autoLocked() && !u.updateActiveLocked() && !u.adoptionUnresolved() && u.candidateNewer(r) &&
		!slices.Contains(u.settings.Bad, r.Manifest.Build) && (r.Development == nil || !slices.Contains(u.settings.DevelopmentBad, r.Development.Commit)) && hold == "" && u.blocked == nil && !u.candidateBlockedLocked(r)
}

// noteHeld writes into the history, once per release, that a newer release was not installed by itself because its
// code may not contain this hub's (Build.Hold): the app shows it as available, with the reason, and the user can
// still install it. Or because it would leave a program a service runs as it was (unreplaced): installing it by hand
// is refused for the same reason.
func (u *updater) noteHeld(ctx context.Context) {
	if err := u.load(ctx); err != nil {
		return
	}
	u.mu.Lock()
	r := u.release
	if !u.autoLocked() || u.updateActiveLocked() || u.adoptionUnresolved() || !u.candidateNewer(r) || slices.Contains(u.settings.Bad, r.Manifest.Build) ||
		(r.Development != nil && (r.Manifest.Ancestors == "" || slices.Contains(u.settings.DevelopmentBad, r.Development.Commit))) {
		u.mu.Unlock()
		return
	}
	if u.candidateRiskLocked(r) == proto.HubUpgradeRiskClientCompatWarning {
		challenge := u.clientConfirmation
		notify := challenge != nil && (u.lastClientNotice == nil || !maps.Equal(u.lastClientNotice, challenge.impact))
		if notify {
			u.lastClientNotice = challenge.impact
		}
		u.mu.Unlock()
		if notify {
			lang := u.h.userLang()
			u.notify(su(lang, "push_clients_title"), su(lang, "push_clients_body"))
		}
		return
	}
	why := u.h.build.Hold(r.Manifest)
	if why == "" && u.blocked != nil {
		why = i18n.Localize(u.blocked, u.h.userLang())
	}
	for _, h := range u.settings.History {
		if h.Result == "held" && h.ToBuild == r.Manifest.Build {
			why = ""
		}
	}
	u.mu.Unlock()
	if why == "" {
		return
	}
	u.h.logf("update: %s is newer but not installed by itself: %s", r.Manifest.Version, why)
	now := time.Now()
	record := updateRecord{FromVersion: u.h.version, ToVersion: r.Manifest.Version, ToBuild: r.Manifest.Build,
		Started: now, Ended: now, Result: "held", Reason: why, Auto: true}
	if r.Development != nil {
		record.Source, record.Commit = "web-dev", r.Development.Commit
	}
	u.record(ctx, record)
}

// check reads the release now (a Docker hub: its image's tags).
func (u *updater) check(ctx context.Context) (*update.Published, error) {
	return u.checkMode(ctx, false)
}

func (u *updater) checkMode(ctx context.Context, preview bool) (*update.Published, error) {
	job, start, err := u.reserveCheck(ctx, updateCheckOptions{preview: preview})
	if err != nil {
		return nil, err
	}
	if start {
		u.finishCheck(ctx, job, ctx)
	}
	if job == nil {
		u.mu.Lock()
		defer u.mu.Unlock()
		return u.release, nil
	}
	if err := job.wait(ctx); err != nil {
		return nil, err
	}
	return job.candidate, nil
}

func (u *updater) performCheck(ctx context.Context, preview, dev bool) (*update.Published, error) {
	if dev {
		if !preview {
			u.setCheckState("checking", "")
		}
		r, err := u.checkDevelopment(ctx)
		if err != nil {
			u.setCheckState("failed", i18n.Localize(err, u.h.userLang()))
			return nil, err
		}
		if u.candidateNewer(r) {
			u.setCheckState("available", "")
		} else {
			u.setCheckState("idle", "")
		}
		return r, nil
	}
	if u.h.build.Channel == update.Docker {
		return nil, u.checkImage(ctx)
	}
	target, sourceErr := u.releaseTarget()
	src := target.source
	source := src.url
	if sourceErr != nil {
		u.setCheckState("failed", sourceErr.Error())
		return nil, sourceErr
	}
	if source == "" {
		return nil, errNotRelease
	}
	u.setCheckState("checking", "")
	cctx, cancel := context.WithTimeout(ctx, updateRequestLimit)
	r, err := update.CheckChannel(cctx, u.client, source, target.channel, u.h.build.Edition)
	cancel()
	if err == nil && target.beta {
		// A pointer only names the newest prerelease; download its immutable
		// tag, never the pointer's own placeholder binaries.
		pinned := update.BetaReleaseBase(source, r.Manifest)
		if pinned == "" {
			err = errInvalidBetaVersion
		} else {
			r.Source = pinned
		}
	}
	var blocked error
	var preflight preflightResult
	if err == nil {
		blocked = u.unreplaced(r.Manifest)
		u.mu.Lock()
		active := u.updateActiveLocked()
		u.mu.Unlock()
		if !active && u.h.build.Newer(r.Manifest.Build) {
			u.setCheckStage(ctx, updateprogram.Preflight(), r.Manifest.Version)
			preflight = u.candidatePreflight(ctx, r, "")
		}
		if err := u.admitUpdate(); err != nil {
			u.setCheckState("idle", "")
			return nil, err
		}
	}
	u.mu.Lock()
	u.lastCheck = time.Now()
	if err == nil {
		u.release, u.releaseRead, u.blocked = r, u.lastCheck, blocked
		if !u.updateActiveLocked() {
			u.setPreflightLocked(r, preflight)
		}
	}
	u.mu.Unlock()
	if err != nil {
		u.setCheckState("idle", su(u.h.userLang(), "check_failed", i18n.Args{"error": i18n.Localize(err, u.h.userLang())}))
		return nil, err
	}
	u.noteBehind(src, r.Manifest)
	if u.h.build.Newer(r.Manifest.Build) {
		u.setCheckState("available", "")
	} else {
		u.setCheckState("idle", "")
	}
	return r, nil
}

// noteBehind logs that the update source looks stopped (Build.Behind, #8108): its newest release is older than the one
// this hub's code contains, so every check finds nothing newer and the phones no newer Android app. Once per source and
// release, not at every hourly check; again when either changes. The app shows it too (updateView.SourceBehind).
func (u *updater) noteBehind(src updateSource, m *update.Manifest) {
	note := ""
	if u.h.build.Behind(m) {
		note = fmt.Sprintf("%s %d", src.url, m.Build)
	}
	u.mu.Lock()
	again := note == u.behindNote
	u.behindNote = note
	u.mu.Unlock()
	if note == "" || again {
		return
	}
	from := "built in"
	if src.from == updateFromConfig {
		from = "hub.json update.url"
	}
	u.h.logf("update: the update source %s (%s) has nothing newer than %s (build %d), older than this hub's %s: it looks stopped, "+
		"so neither this hub nor its phones get updates from it; hub.json update.url sets another (docs/operations/hub-update.md \"Update source\")",
		src.url, from, m.Version, m.Build, u.h.version)
}

// syncAndroid keeps apps/android, which the phones update from (androidapp.go), at the Android app the release
// carries (docs/operations/hub-update.md "The Android app"): nothing without an update source, or for a release without
// one. It logs an APK it took, and a failure once, until what it finds changes (not every hour).
func (u *updater) syncAndroid(ctx context.Context) {
	target, sourceErr := u.releaseTarget()
	source := target.source.url
	if sourceErr != nil {
		u.mu.Lock()
		if u.developmentLocked() || u.betaLocked() != target.beta {
			u.mu.Unlock()
			return
		}
		note := "update: beta source: " + sourceErr.Error()
		again := note == u.androidNote
		u.androidNote = note
		u.mu.Unlock()
		if !again {
			u.h.logf("%s", note)
		}
		return
	}
	if source == "" || u.h.cfg == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, androidSyncLimit)
	defer cancel()
	result, r, err := update.SyncAndroid(cctx, u.client, source, filepath.Join(u.h.cfg.dir, "apps", "android", target.cacheDir))
	note := ""
	switch {
	case err != nil && r != nil:
		note = fmt.Sprintf("update: the Android app %q (version code %d) in the release is not offered to the phones: %v", r.VersionName, r.VersionCode, err)
	case err != nil:
		note = fmt.Sprintf("update: the release's Android app: %v", err)
	case result == update.AndroidUpdated:
		note = fmt.Sprintf("update: the phones are offered the release's Android app %q (version code %d)", r.VersionName, r.VersionCode)
	}
	u.mu.Lock()
	if u.developmentLocked() || u.betaLocked() != target.beta {
		u.mu.Unlock()
		return
	}
	again := note == u.androidNote
	u.androidNote = note
	u.mu.Unlock()
	if note != "" && !again {
		u.h.logf("%s", note)
	}
}

// updateActiveLocked includes the new process, where boot clears confirmed before confirm starts and running is false.
// Called with u.mu held.
func (u *updater) updateActiveLocked() bool {
	return u.running || !u.confirmed || u.state == "confirming"
}

// setCheckState leaves an install's state, progress and error alone, but still broadcasts refreshed metadata.
// Check under the same lock as the write, both before and after the request: an install can start while it is in flight.
func (u *updater) setCheckState(state, errText string) {
	u.mu.Lock()
	if !u.updateActiveLocked() {
		u.setLocked(state, "", errText)
	}
	u.mu.Unlock()
	u.broadcastStatus()
}

// freshRelease reads latest.json again for an install script when the release the hub has is older than
// releaseFreshFor: the script checks the download (the newest one on the site) against its sha256s, so sums from
// before the last release would fail every install until the next check. Bounded by releaseRefreshLimit and tried at
// most once every releaseRefreshEvery across requests; when it fails the release the hub had stays. Nothing for a
// Docker hub or a build with nowhere to look.
func (u *updater) freshRelease(ctx context.Context) {
	if u == nil || u.h.build.Channel == update.Docker {
		return
	}
	if err := u.load(ctx); err != nil || u.selectedDevelopment() {
		return
	}
	u.refreshing.Lock()
	defer u.refreshing.Unlock()
	now := time.Now()
	u.mu.Lock()
	if u.developmentLocked() {
		u.mu.Unlock()
		return
	}
	target, sourceErr := u.releaseTargetLocked()
	if sourceErr != nil || target.source.url == "" {
		u.mu.Unlock()
		if sourceErr != nil {
			u.h.logf("update: beta source: %v", sourceErr)
		}
		return
	}
	stale := now.Sub(u.releaseRead) >= releaseFreshFor && now.Sub(u.refreshTried) >= releaseRefreshEvery
	if stale {
		u.refreshTried = now
	}
	u.mu.Unlock()
	if !stale {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, releaseRefreshLimit)
	defer cancel()
	r, err := update.CheckChannel(cctx, u.client, target.source.url, target.channel, u.h.build.Edition)
	if err == nil && target.beta {
		r.Source = update.BetaReleaseBase(target.source.url, r.Manifest)
		if r.Source == "" {
			err = errInvalidBetaVersion
		}
	}
	if err != nil {
		u.h.logf("update: reading the release for an install script: %v (keeping the one read before)", err)
		return
	}
	blocked := u.unreplaced(r.Manifest)
	u.mu.Lock()
	// An install-script request does not reserve the selected channel. Its
	// release response must not replace a different channel chosen meanwhile.
	if u.developmentLocked() || u.betaLocked() != target.beta {
		u.mu.Unlock()
		return
	}
	u.lastCheck = time.Now()
	u.carryPreflightLocked(r)
	u.release, u.releaseRead, u.blocked = r, u.lastCheck, blocked
	available := !u.updateActiveLocked() && u.state == "idle" && u.h.build.Newer(r.Manifest.Build)
	if available {
		u.setLocked("available", "", "")
	}
	u.mu.Unlock()
	u.noteBehind(target.source, r.Manifest)
	if available {
		u.broadcastStatus()
	}
}

// dockerImage is the image this Docker hub runs: the compose file's PERSONA_IMAGE, else the one it was built as.
// checkImage asks the registry for the newest release of the image this Docker hub runs (docs/operations/hub-update.md "Docker").
// A private image needs PERSONA_REGISTRY_TOKEN (a read token) in the container's environment.
func (u *updater) checkImage(ctx context.Context) error {
	im, err := updateprogram.DockerImage(u.h.build.Image)
	if err != nil {
		u.set("idle", "", i18n.Localize(err, u.h.userLang()))
		return err
	}
	u.setState("checking")
	cctx, cancel := context.WithTimeout(ctx, updateRequestLimit)
	defer cancel()
	newest, err := update.LatestVersion(cctx, u.client, im, identity.Getenv("PERSONA_REGISTRY_TOKEN"))
	u.mu.Lock()
	u.lastCheck = time.Now()
	if err == nil {
		u.newestImage = newest
	}
	u.mu.Unlock()
	switch {
	case errors.Is(err, update.ErrPrivate):
		u.set("idle", "", su(u.h.userLang(), "image_private", i18n.Args{"error": err.Error()}))
	case err != nil:
		u.set("idle", "", su(u.h.userLang(), "image_failed", i18n.Args{"error": err.Error()}))
	case update.NewerVersion(newest, u.h.version):
		u.set("available", "", "")
	default:
		u.set("idle", "", "")
	}
	return err
}

var (
	errUpgradePreflight       = updateprogram.ErrUpgradePreflight
	updatePreflightLimit      = updateprogram.PreflightLimit
	migrationContractFindings = updateprogram.MigrationContractFindings
)

type (
	preflightResult    = updateprogram.PreflightResult
	clientImpact       = updateprogram.ClientImpact
	clientConfirmation = clientConfirmationState
	upgradeRequester   = updateprogram.Requester
)

// clientConfirmationState is the root-owned confirmation token book. It mirrors the package's impact set alias.
type clientConfirmationState struct {
	impact  map[clientImpact]struct{}
	token   string
	expires time.Time
}

// newPreflightResult builds a check-only result for the root white-box/E2E tests that drive setPreflightLocked.
func upgradeRequestedBy(ctx context.Context) upgradeRequester {
	c := requestClientOf(ctx)
	version, build, _ := strings.Cut(c.Version, "+")
	if c.Build > 0 {
		build = strconv.Itoa(c.Build)
	}
	return updateprogram.NewRequester(principalOf(ctx).ID, assistantwire.ClientApp{
		Platform: clientAppPlatform(c.Platform), Version: versionToken(version), Build: versionToken(build),
		ClientProtocol: c.ClientProtocol, MinHubProtocol: c.MinHubProtocol,
	})
}

func (u *updater) candidateRiskLocked(r *update.Published) proto.HubUpgradeRisk {
	if r != nil && r == u.upgradeFor && u.upgradeStatus != nil {
		return u.upgradeStatus.Risk
	}
	return ""
}

func (u *updater) candidateBlockedLocked(r *update.Published) bool {
	return u.candidateRiskLocked(r) != ""
}

func (u *updater) confirmationTokenLocked() string {
	confirmation := u.clientConfirmation
	if confirmation == nil || u.updateActiveLocked() || u.candidateRiskLocked(u.release) != proto.HubUpgradeRiskClientCompatWarning {
		return ""
	}
	if confirmation.token == "" || !time.Now().Before(confirmation.expires) {
		confirmation.token = randomHex(16)
		confirmation.expires = time.Now().Add(15 * time.Minute)
	}
	return confirmation.token
}

func (u *updater) setPreflightLocked(r *update.Published, result preflightResult) proto.HubUpgradeRisk {
	old := u.upgradeStatus
	if old != nil && old.Attempt != nil {
		return proto.HubUpgradeRiskHardBlock
	}
	var id proto.HubUpgradeCandidateID
	same := updateprogram.SameCandidate(u.upgradeFor, r)
	if len(result.Checks()) != 0 || len(result.Clients()) != 0 {
		if old != nil && same {
			id = old.CandidateID
		}
		if id == "" {
			id = proto.HubUpgradeCandidateID(installupgrade.NewCandidateID().String())
		}
	} else if old == nil || old.CandidateID == "" {
		return ""
	} else {
		r = nil
	}
	u.upgradeFor, u.upgradeProblem, u.upgradeBridge = r, result.Problem(), result.Bridge()
	u.setUpgradeStatusLocked(id, result.Checks(), nil)
	if u.upgradeStatus.Risk == proto.HubUpgradeRiskClientCompatWarning &&
		(!same || u.clientConfirmation == nil || !maps.Equal(u.clientConfirmation.impact, result.Impact())) {
		u.clientConfirmation = &clientConfirmationState{impact: result.Impact()}
	}
	u.upgradeStatus.AffectedClients = slices.Clone(result.Clients())
	for _, app := range result.Clients() {
		if app.PreviouslyIncompatible {
			u.upgradeStatus.PreviouslyIncompatibleCount++
		} else {
			u.upgradeStatus.NewlyIncompatibleCount++
		}
	}
	return u.upgradeStatus.Risk
}

func (u *updater) carryPreflightLocked(r *update.Published) {
	if u.upgradeFor == nil {
		return
	}
	if updateprogram.SameCandidate(u.upgradeFor, r) {
		u.upgradeFor = r
	} else {
		u.setPreflightLocked(r, preflightResult{})
	}
}

func (u *updater) candidatePreflight(ctx context.Context, r *update.Published, bin string) (result preflightResult) {
	// Fast no-work path for an undeclared release with no live Hub pool or declared floors: the package performs
	// no work and the root must not build the dependency port (the zero-updater allocation test holds this to zero).
	m := r.Manifest
	if u.h == nil && len(m.HubPreflight) == 0 && m.MinAppBuild <= 0 && m.MinClientProtocol <= 0 {
		return preflightResult{}
	}
	deps := updateprogram.PreflightDeps{
		Now:           time.Now,
		Target:        u.target,
		Self:          u.self,
		Client:        u.client,
		SetCheckStage: u.setCheckStage,
		Topology:      u.breakingTopology,
		Requesters:    u.preflightRequesters,
		UpdateActive:  u.updateActiveLocked,
	}
	if u.h != nil {
		deps.Logf = u.h.logf
		deps.Config = databaseConfig(u.h.cfg)
		deps.ActiveHub = activeHubPool(u.h)
		deps.Inventory = u.h
		deps.InstallSource = func(m *update.Manifest) (string, error) {
			source, err := u.installSource(m)
			return source.url, err
		}
	}
	return updateprogram.CandidatePreflight(ctx, r, bin, deps)
}

func activeHubPool(h *Hub) *db.DB {
	if h == nil {
		return nil
	}
	activeHub, _ := h.store.(*db.DB)
	return activeHub
}

func (u *updater) preflightRequesters(ctx context.Context) []upgradeRequester {
	requests := []upgradeRequester{upgradeRequestedBy(ctx)}
	u.mu.Lock()
	job, _ := ctx.Value(updateCheckKey{}).(*updateCheckRun)
	if job != nil {
		requests = slices.Clone(job.requesters)
	}
	if u.nowBy != (upgradeRequester{}) && !slices.Contains(requests, u.nowBy) {
		requests = append(requests, u.nowBy)
	}
	u.mu.Unlock()
	return requests
}

func (h *Hub) upgradeDeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	if h.store == nil {
		return nil, nil
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	devices := make([]updateprogram.DeviceToken, 0, len(tokens))
	for _, token := range tokens {
		devices = append(devices, updateprogram.DeviceToken{ID: token.ID, Name: token.Name, RevokedAt: token.RevokedAt, ExpiresAt: token.ExpiresAt})
	}
	return updateprogram.UpgradeDeviceNames(ctx, devices, now), nil
}

// Snapshot implements updateprogram.ClientInventory.
func (h *Hub) Snapshot(ctx context.Context, now time.Time) (map[string]assistantwire.ClientApp, bool) {
	return h.clientAppSnapshot(ctx, now)
}

// DeviceNames implements updateprogram.ClientInventory.
func (h *Hub) DeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	return h.upgradeDeviceNames(ctx, now)
}

// IsRevoked implements updateprogram.ClientInventory.
func (h *Hub) IsRevoked(id string) bool { return h.isDeviceRevoked(id) }

// LiveClients implements updateprogram.ClientInventory.
func (h *Hub) LiveClients() []updateprogram.LiveClient {
	h.mu.Lock()
	out := make([]updateprogram.LiveClient, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull || c.role == roleAnswer {
			c.mu.Lock()
			meta := c.meta
			c.mu.Unlock()
			app, _ := clientAppOf(meta)
			out = append(out, updateprogram.LiveClient{
				ID: c.device, Role: c.role, Platform: meta.Platform,
				Protocol: max(0, meta.ClientProtocol), MinHubProtocol: max(0, meta.MinHubProtocol), App: app,
			})
		}
	}
	h.mu.Unlock()
	return out
}

func databaseConfig(cfg *Config) *updateprogram.DatabaseConfig {
	if cfg == nil {
		return nil
	}
	return &updateprogram.DatabaseConfig{
		Dir:                    cfg.dir,
		DatabaseURL:            cfg.DatabaseURL,
		AssistantExternal:      cfg.Assistant.External,
		AssistantStartsBuiltin: cfg.Assistant.StartsBuiltin(),
		AssistantServiceBound:  cfg.Assistant.ServiceBound(),
	}
}

const (
	checkRecentFor = 15 * time.Second
	checkReadFor   = 2 * time.Minute
	checkReadKeep  = 32
)

type updateCheckID struct{ value string }

func (id updateCheckID) MarshalText() ([]byte, error) { return []byte(id.value), nil }

type updateCheckProgress struct {
	ID      updateCheckID       `json:"check_id"`
	Stage   updateprogram.Stage `json:"check_stage"`
	Version string              `json:"candidate_version,omitempty"`
}

type updateCheckKey struct{}

type updateCheckRun struct {
	done       chan struct{}
	generation uint64
	preview    bool
	dev        bool
	auto       bool
	requester  upgradeRequester
	// Mutated under updater.mu until done closes.
	progress   updateCheckProgress
	requesters []upgradeRequester
	http       bool
	applyAuto  bool
	finishedAt time.Time
	candidate  *update.Published
	err        error
	reusable   bool
	views      map[i18n.Lang]updateView
}

type updateCheckOptions struct {
	preview, fromHTTP, async, autoAfter bool
}

// Reserve the selected source until its manifest and candidate have been checked.
func (u *updater) reserveCheck(ctx context.Context, options updateCheckOptions) (*updateCheckRun, bool, error) {
	if err := u.admitUpdate(); err != nil {
		return nil, false, err
	}
	if err := u.load(ctx); err != nil {
		return nil, false, err
	}
	requester := upgradeRequestedBy(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now()
	job := u.checkRun
	if job != nil && job.finishedAt.IsZero() {
		job.http = job.http || options.fromHTTP
		job.applyAuto = job.applyAuto || options.autoAfter
		if requester != (upgradeRequester{}) && !slices.Contains(job.requesters, requester) {
			job.requesters = append(job.requesters, requester)
		}
	} else {
		if u.checking || (u.developmentLocked() && u.updateActiveLocked()) {
			return nil, false, nil
		}
		if options.async && job != nil && job.reusable && job.generation == u.opGen && job.candidate == u.release &&
			job.preview == options.preview && job.requester == requester && job.auto == u.autoLocked() &&
			!u.updateActiveLocked() && now.Sub(job.finishedAt) < checkRecentFor {
			return job, false, nil
		}
		u.checking = true
		u.opGen++
		job = &updateCheckRun{
			done: make(chan struct{}), generation: u.opGen, preview: options.preview, dev: u.developmentLocked(),
			auto: u.autoLocked(), requester: requester, http: options.fromHTTP, applyAuto: options.autoAfter,
			progress:   updateCheckProgress{ID: updateCheckID{randomHex(16)}, Stage: updateprogram.Resolving()},
			requesters: []upgradeRequester{requester},
		}
		u.checkRun = job
		if options.async {
			u.retainCheckLocked(job, now)
		}
		return job, true, nil
	}
	if options.async {
		u.retainCheckLocked(job, now)
	}
	return job, false, nil
}

func (u *updater) retainCheckLocked(job *updateCheckRun, now time.Time) {
	u.checkReads = slices.DeleteFunc(u.checkReads, func(other *updateCheckRun) bool {
		return !other.finishedAt.IsZero() && now.Sub(other.finishedAt) >= checkReadFor
	})
	if !slices.Contains(u.checkReads, job) {
		u.checkReads = append(u.checkReads, job)
		if len(u.checkReads) > checkReadKeep {
			clear(u.checkReads[:1])
			u.checkReads = u.checkReads[1:]
		}
	}
}

func (u *updater) findCheckLocked(id updateCheckID, now time.Time) *updateCheckRun {
	for _, job := range u.checkReads {
		if job.progress.ID == id && (job.finishedAt.IsZero() || now.Sub(job.finishedAt) < checkReadFor) {
			return job
		}
	}
	return nil
}

func (u *updater) setCheckStage(ctx context.Context, stage updateprogram.Stage, version string) {
	if job, _ := ctx.Value(updateCheckKey{}).(*updateCheckRun); job != nil {
		u.mu.Lock()
		job.progress.Stage, job.progress.Version = stage, version
		u.mu.Unlock()
	}
}

func (u *updater) finishHTTPCheck(ctx context.Context, job *updateCheckRun) {
	ctx, cancel := updateprogram.BackgroundCheckContext(ctx, u.h.deployCtx)
	defer cancel()
	u.finishCheck(ctx, job, u.h.deployCtx)
}

func (u *updater) finishCheck(ctx context.Context, job *updateCheckRun, automationCtx context.Context) {
	if !job.preview {
		u.recordRolledBack(ctx)
	}
	r, err := u.performCheck(context.WithValue(ctx, updateCheckKey{}, job), job.preview, job.dev)
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	job.candidate, job.err = r, err
	job.finishedAt = time.Now()
	job.reusable = job.http && err == nil && r != nil && r == u.release && !u.candidateBlockedLocked(r) && u.blocked == nil
	if job.http {
		job.views = make(map[i18n.Lang]updateView, 3)
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			job.views[lang] = u.viewLocked(lang, managers, nodes)
		}
	}
	auto := job.applyAuto && (err == nil || errors.Is(err, errNotRelease))
	u.checking = false
	u.mu.Unlock()
	if auto {
		if job.preview {
			u.recordRolledBack(ctx)
		}
		if automationCtx == nil {
			automationCtx = context.WithoutCancel(ctx)
		}
		u.afterCheck(automationCtx)
	}
	close(job.done)
}

func (u *updater) afterCheck(ctx context.Context) {
	if u.wantsAuto() {
		go u.install(ctx, true)
	} else {
		u.noteHeld(ctx)
	}
}

func (job *updateCheckRun) wait(ctx context.Context) error {
	select {
	case <-job.done:
		return job.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *updater) writeAsyncCheck(w http.ResponseWriter, r *http.Request, job *updateCheckRun, brief bool) {
	w.Header().Set("Cache-Control", "no-store")
	if brief && !updateprogram.WaitForReply(r.Context(), job.done) {
		return
	}
	lang := u.h.requestLang(r)
	u.mu.Lock()
	progress := job.progress
	done := !job.finishedAt.IsZero()
	err := job.err
	view, ok := job.views[lang]
	if !ok {
		view, ok = job.views[i18n.Fallback]
	}
	u.mu.Unlock()
	if !done {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		writeJSON(w, progress)
		return
	}
	if ok {
		u.writeCheckResult(w, r, err, &view)
	} else {
		u.writeCheckResult(w, r, err, nil)
	}
}

func (u *updater) writeCheckResult(w http.ResponseWriter, r *http.Request, err error, view *updateView) {
	if err != nil && !errors.Is(err, errNotRelease) {
		if errors.Is(err, errUpgradeRecovery) {
			if view == nil {
				u.writeUpdateConflict(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			writeJSON(w, view)
			return
		}
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if view == nil {
		current := u.viewIn(u.h.requestLang(r))
		view = &current
	}
	writeJSON(w, view)
}

// layerInputs gathers what the status layers merge: the online managers' switch objects and the computers' deploy
// states. It takes the roster's and the machine list's own locks, so no update lock may be held when it is called.
func (h *Hub) layerInputs() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) {
	var managers []updatelayers.ManagerInput
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		managers = append(managers, updatelayers.NewManagerInput(p.ID, p.Name, true, p.Switch))
	}
	var nodes []updatelayers.NodeInput
	for _, m := range h.machineList() {
		nodes = append(nodes, updatelayers.NewNodeInput(m.ID, m.Name, m.DeployPhase, m.LegacyRunners))
	}
	return managers, nodes
}

// layersLocked merges the layers now and keeps the hub's epoch and revision: the revision moves only when the status
// changes. u.mu is held; managers and nodes are what layerInputs gathered before the lock was taken.
func (u *updater) layersLocked(now time.Time, managers []updatelayers.ManagerInput, nodes []updatelayers.NodeInput) assistantwire.UpdateLayers {
	var to assistantwire.SwitchVersion
	if r := u.release; r != nil && r.Manifest != nil {
		to = assistantwire.SwitchVersion{Version: r.Manifest.Version, Build: r.Manifest.Build}
	}
	var busy []assistantwire.SwitchRef
	for _, b := range u.busy {
		busy = append(busy, assistantwire.SwitchRef{Kind: assistantwire.SwitchRefConversation, ID: assistantwire.SwitchRefID(b.SessionID), Title: b.Title})
	}
	hub := updatelayers.NewHubInput(u.state, assistantwire.SwitchVersion{Version: u.h.version, Build: u.h.build.Number}, to, busy, nil)
	l := updatelayers.Build(now, "", 0, to, hub, managers, nodes)
	u.layerSince.Stamp(l.Items, now)
	first := u.layerEpoch == ""
	if first {
		u.layerEpoch, u.layerRev = randomHex(16), 1
	}
	l.Epoch = u.layerEpoch
	if !first && !updatelayers.Equal(l, u.lastLayers) {
		u.layerRev++
	}
	l.Revision = u.layerRev
	u.lastLayers = l
	return l
}

// layerSummary is the layers' result at this moment, kept with a history record. It takes the update lock itself.
func (u *updater) layerSummary(now time.Time) []assistantwire.UpdateLayerSummary {
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	defer u.mu.Unlock()
	return updatelayers.Summarize(u.layersLocked(now, managers, nodes))
}

// layerDetail is one item of the layers with its titles and refs: the authorized detail. It takes the update lock itself.
func (u *updater) layerDetail(id string) (assistantwire.UpdateLayer, bool) {
	managers, nodes := u.h.layerInputs()
	u.mu.Lock()
	defer u.mu.Unlock()
	return updatelayers.Find(u.layersLocked(time.Now(), managers, nodes), id)
}

func (u *updater) breakingTopology(ctx context.Context, plan installupgrade.CutoverPlan, split bool) string {
	deps := updateprogram.TopologyDeps{
		Target:      u.target,
		Services:    u.services,
		InstallRoot: u.dir,
	}
	if u.h.slot != nil {
		deps.EdgeStatus = func() (hubedge.Msg, error) { return hubedge.Status(ControlPath()) }
	}
	if u.h.cfg != nil {
		deps.DatabaseURL = u.h.cfg.DatabaseURL
		deps.ConfigDir = u.h.cfg.dir
		deps.Assistant = updateprogram.AssistantTopologyConfig{
			External:      u.h.cfg.Assistant.External,
			StartsBuiltin: u.h.cfg.Assistant.StartsBuiltin(),
			ServiceBound:  u.h.cfg.Assistant.ServiceBound(),
		}
	}
	return updateprogram.BreakingTopology(ctx, plan, split, deps)
}

func controlledDatabaseTarget(cfg *Config, part string) (backup.Target, error) {
	return updateprogram.ControlledDatabaseTarget(cfg.DatabaseURL, cfg.dir, updateprogram.AssistantTopologyConfig{
		External:      cfg.Assistant.External,
		StartsBuiltin: cfg.Assistant.StartsBuiltin(),
		ServiceBound:  cfg.Assistant.ServiceBound(),
	}, part)
}
