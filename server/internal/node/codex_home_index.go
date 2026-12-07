package node

import (
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// A discovered home can be on an offline mount or waiting for a folder permission.
// The OS may leave its open pending indefinitely. Keep one scan per home and bound
// the number of blocked filesystem workers across connections.
var codexHomeScanSlots = make(chan struct{}, 16)

// Stuck title reads cannot consume the slots used to verify home availability.
var codexTitleWarmSlots = make(chan struct{}, cap(codexHomeScanSlots))

const (
	codexHomeScanWait = 100 * time.Millisecond
	codexHomeListWait = 300 * time.Millisecond
)

// Give a slow scan of a large home time to finish while lists use the last completed rollout snapshot.
// A filesystem block still makes the home unavailable within seconds (#21661).
const rolloutRefreshGrace = 15 * time.Second

const (
	codexHomeCacheBusy         = "rollout_cache_busy"
	codexHomeNoRolloutSnapshot = "no_rollout_snapshot"
	codexHomeRefreshPastGrace  = "refresh_past_grace"
	codexHomeNoIndexSnapshot   = "no_home_snapshot"
	codexHomeSnapshotFailed    = "snapshot_failed"
	codexHomeSnapshotAbsent    = "snapshot_absent"
	codexHomeSnapshotExpired   = "snapshot_expired"
	codexHomeProbeRunning      = "probe_running"
	codexHomeStall             = "scan_or_probe_stalled"
	codexHomeListBudgetSpent   = "list_budget_exhausted"
	codexHomeWorkerSlotsBusy   = "worker_slots_busy"
	codexHomeError             = "home_error"
	codexHomeAbsent            = "home_absent"
)

// Keep the runs and lock hold time observed by the rejecting check for the eventual log.
type codexHomeFailure struct {
	reason  string
	scan    *codexHomeRun
	probe   *codexHomeRun
	refresh *rolloutRefresh
	holder  string
	held    time.Duration
}

type codexHomeRun struct {
	done    chan struct{}
	started time.Time
	ok      bool
	absent  bool
}

type codexHomeScan struct {
	run    *codexHomeRun
	fresh  time.Time
	ok     bool
	absent bool
	misses int
}

type codexHomeIndex struct {
	mu           sync.Mutex
	homes        map[string]*codexHomeScan
	probes       map[string]*codexHomeRun
	scanWait     time.Duration // 0 uses codexHomeScanWait
	listWait     time.Duration // 0 uses codexHomeListWait
	refreshGrace time.Duration // 0 uses rolloutRefreshGrace
	logf         func(string, ...any)
}

func (i *codexHomeIndex) listBudget() time.Duration {
	if i == nil {
		return codexHomeListWait
	}
	i.mu.Lock()
	d := i.listWait
	i.mu.Unlock()
	if d > 0 {
		return d
	}
	return codexHomeListWait
}

func (n *Node) codexHomeListBudget() time.Duration {
	if n == nil || n.codices == nil {
		return codexHomeListWait
	}
	return n.codices.index.listBudget()
}

func (n *Node) codexAbsentBackoff(home string, misses int) time.Duration {
	// Recheck the default home quickly (e.g. before first Codex use); back off
	// remembered non-default absent homes so vanished temporary directories do not
	// churn scan slots every second.
	if sameDir(home, n.codexHome()) || misses <= 1 {
		return time.Second
	}
	switch misses {
	case 2:
		return 5 * time.Second
	case 3:
		return 15 * time.Second
	default:
		return 60 * time.Second
	}
}

// indexCodexHome registers both the rollouts and the App's sidebar threads (including
// threads without a rollout). Neither file source can hold up a different home.
func (n *Node) indexCodexHome(home string, deadline time.Time) bool {
	ok, _ := n.codexHomeStatus(home, deadline)
	return ok
}

// codexHomeStatus indexes home within deadline and reports whether it completed cleanly
// and whether the directory was absent (os.ErrNotExist).
func (n *Node) codexHomeStatus(home string, deadline time.Time) (ok, absent bool) {
	ok, absent, _ = n.codexHomeStatusWithFailure(home, deadline)
	return ok, absent
}

func (n *Node) codexHomeStatusWithFailure(home string, deadline time.Time) (ok, absent bool, failure codexHomeFailure) {
	if n == nil || n.codices == nil {
		return true, false, codexHomeFailure{}
	}
	return n.codices.index.scan(home, deadline, func(run *codexHomeRun, misses int) (time.Duration, bool, bool) {
		st, err := os.Stat(home)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return n.codexAbsentBackoff(home, misses+1), true, true
			}
			// Propagate permission, mount, or I/O failures as unavailable without caching a fresh failure.
			return 0, false, false
		}
		if !st.IsDir() {
			return 0, false, false
		}
		n.registerRollouts(home, run)
		n.registerCodexAppThreads(home, nil)
		return time.Second, true, false
	}, func() <-chan struct{} {
		return rolloutCacheFor(home).titles.warm(home)
	})
}

// warm starts at most one title read per home without queueing behind a title reader.
// Only the first attempt supplies a completion channel for the initial title lookup.
func (c *threadTitleCache) warm(home string) <-chan struct{} {
	if !c.mu.TryLock() {
		return nil
	}
	select {
	case codexTitleWarmSlots <- struct{}{}:
	default:
		c.mu.Unlock()
		return nil
	}
	var first chan struct{}
	if c.published.Load() == nil {
		first = make(chan struct{})
	}
	go func() {
		c.reloadLocked(home)
		c.mu.Unlock()
		<-codexTitleWarmSlots
		if first != nil {
			close(first)
		}
	}()
	return first
}

// codexHomeReadable reports whether home completed bounded indexing and exists on disk.
// Callers that open files or directories inside discovered Codex homes use this guard so a
// folder waiting on OS permission or an offline mount cannot stall RPCs or background sweeps.
func (n *Node) codexHomeReadable(home string, deadline time.Time) bool {
	ok, absent := n.codexHomeStatus(home, deadline)
	return ok && !absent
}

// A list can use a previously verified home while a rollout refresh or home scan is within the grace period.
// A confirmed absent home is a completed check (ok=true, absent=true). A live pane can still use its app-server.
// App DB reads and other index work still go through the bounded home worker.
func (n *Node) codexListHomeStatus(home string, deadline time.Time, pass *codexListPass) (ok, absent bool, failure codexHomeFailure) {
	if pass == nil || n == nil || n.codices == nil {
		return n.codexHomeStatusWithFailure(home, deadline)
	}
	if pass.homeUnavailable(home) {
		return false, false, codexHomeFailure{}
	}
	if pass.rolloutSnapshots[home] != nil {
		return true, false, codexHomeFailure{}
	}
	c := rolloutCacheFor(home)
	useRefresh := func(refresh *rolloutRefresh) codexHomeFailure {
		holder, held := c.lockHolder()
		refreshFailure := pass.useRolloutRefresh(home, refresh)
		if refreshFailure.reason != "" {
			refreshFailure.holder, refreshFailure.held = holder, held
		}
		return refreshFailure
	}
	if refresh := c.refresh.Load(); refresh != nil {
		// A fresh index timestamp cannot clear a rollout refresh that has itself stalled.
		failure = useRefresh(refresh)
		return failure.reason == "", false, failure
	}
	ok, absent, failure = n.codexHomeStatusWithFailure(home, deadline)
	if ok {
		return ok, absent, failure
	}
	// The bounded call can start a rollout refresh itself and return while it is still running.
	if refresh := c.refresh.Load(); refresh != nil {
		failure = useRefresh(refresh)
		return failure.reason == "", absent, failure
	}
	if failure.scan == nil {
		return false, absent, failure
	}
	if !c.tryLock("codexListHomeStatus") {
		failure.holder, failure.held = c.lockHolder()
		return false, absent, failure
	}
	snapshot, titles := c.completed, c.titles.published.Load()
	c.unlock()
	if snapshot == nil || !n.codices.index.canUseRolloutSnapshotForScan(home, failure.scan) {
		return false, absent, failure
	}
	pass.pinRolloutSnapshot(home, snapshot, titles)
	return true, false, codexHomeFailure{}
}

// scan reports a run only when its wait timed out. The worker preserves the last completed
// result in s.ok and s.absent until it publishes the new result and clears s.run.
func (i *codexHomeIndex) canUseRolloutSnapshotForScan(home string, run *codexHomeRun) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	return i.hasVerifiedRolloutHomeLocked(home, s) && s.run == run &&
		time.Since(run.started) < i.refreshGraceLocked()
}

func (i *codexHomeIndex) canUseRolloutSnapshotForBusyCache(home string, held time.Duration) bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	grace := i.refreshGraceLocked()
	// Brief cache contention cannot mask a home index run that has already exceeded its own grace.
	return i.hasVerifiedRolloutHomeLocked(home, s) && held < grace &&
		(s.run == nil || time.Since(s.run.started) < grace)
}

func (i *codexHomeIndex) hasVerifiedRolloutHomeLocked(home string, s *codexHomeScan) bool {
	return s != nil && s.ok && !s.absent && i.probes[home] == nil
}

func (i *codexHomeIndex) refreshGraceLocked() time.Duration {
	if i.refreshGrace > 0 {
		return i.refreshGrace
	}
	return rolloutRefreshGrace
}

func (i *codexHomeIndex) rolloutSnapshotFailure(home string, refresh *rolloutRefresh) codexHomeFailure {
	failure := codexHomeFailure{refresh: refresh}
	if i == nil {
		failure.reason = codexHomeNoIndexSnapshot
		return failure
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	now := time.Now()
	s := i.homes[home]
	failure.probe = i.probes[home]
	if s != nil {
		failure.scan = s.run
	}
	switch {
	case now.Sub(refresh.started) >= i.refreshGraceLocked():
		failure.reason = codexHomeRefreshPastGrace
	case s == nil:
		failure.reason = codexHomeNoIndexSnapshot
	case !s.ok:
		failure.reason = codexHomeSnapshotFailed
	case s.absent:
		failure.reason = codexHomeSnapshotAbsent
	case failure.probe != nil:
		failure.reason = codexHomeProbeRunning
	case s.run == nil:
		if !now.Before(s.fresh) {
			failure.reason = codexHomeSnapshotExpired
		}
	// The index doing this rollout work can use its snapshot even after the caller's scan wait is over.
	case s.run != refresh.indexRun && now.Sub(s.run.started) >= i.scanBudgetLocked():
		failure.reason = codexHomeStall
	}
	return failure
}

func (i *codexHomeIndex) logUnavailable(home string, failure codexHomeFailure) {
	if i == nil || i.logf == nil || failure.reason == "" {
		return
	}
	c := rolloutCacheFor(home)
	c.unavailableLog.Lock()
	now := time.Now()
	if now.Sub(c.unavailableLog.last) < time.Minute {
		c.unavailableLog.suppressed++
		c.unavailableLog.Unlock()
		return
	}
	suppressed := c.unavailableLog.suppressed
	c.unavailableLog.last, c.unavailableLog.suppressed = now, 0
	c.unavailableLog.Unlock()

	i.mu.Lock()
	if s := i.homes[home]; failure.scan == nil && s != nil {
		failure.scan = s.run
	}
	if failure.probe == nil {
		failure.probe = i.probes[home]
	}
	i.mu.Unlock()
	// The cache's data mutex may be held by the very I/O we are reporting.
	var rows int
	if snapshot := c.published.Load(); snapshot != nil {
		rows = len(snapshot.rollouts)
	}
	if failure.refresh == nil {
		failure.refresh = c.refresh.Load()
	}
	var refreshMS int64
	if refresh := failure.refresh; refresh != nil {
		refreshMS = max(0, now.Sub(refresh.started).Milliseconds())
		if failure.scan == nil {
			failure.scan = refresh.indexRun
		}
		rows = 0
		if refresh.previous != nil {
			rows = len(refresh.previous.rollouts)
		}
	}
	var scanMS, probeMS int64
	if failure.scan != nil {
		scanMS = max(0, now.Sub(failure.scan.started).Milliseconds())
	}
	if failure.probe != nil {
		probeMS = max(0, now.Sub(failure.probe.started).Milliseconds())
	}
	i.logf("codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=%d holder=%s held_ms=%d",
		home, failure.reason, rows, scanMS, probeMS, refreshMS, suppressed, firstNonEmpty(failure.holder, "-"), failure.held.Milliseconds())
}

// codexHomeStalled reports whether home already has a scan or probe that overran its wait
// budget and has not completed yet.
func (n *Node) codexHomeStalled(home string) bool {
	if n == nil || n.codices == nil || home == "" {
		return false
	}
	return n.codices.index.stalled(home)
}

// codexHomeKnownAbsent reports whether a fresh bounded scan already confirmed home does not exist.
func (n *Node) codexHomeKnownAbsent(home string) bool {
	if n == nil || n.codices == nil || home == "" {
		return false
	}
	i := &n.codices.index
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	return s != nil && s.ok && s.absent && time.Now().Before(s.fresh)
}

// codexHomeOf returns the registered home for id, falling back to the node's default Codex home.
func (n *Node) codexHomeOf(id string) string {
	if src, ok := n.codexSource(id); ok && src.home != "" {
		return src.home
	}
	return n.codexHome()
}

// A live pane is decorated before the history rows, sometimes between host refreshes.
// Do not re-enter a filesystem read that is stalled or held by an unverified reader.
// A usable rollout snapshot defers pane decoration while keeping history available.
func (n *Node) liveCodexHomeReady(id string, deadline time.Time, pass *codexListPass) bool {
	src, ok := n.codexSource(id)
	if !ok {
		// A pane can already have its own transcript before its home is in
		// the Codex registry. The normal transcript lookup revalidates that
		// path; it needs no inferred home or new public identity here.
		n.mu.Lock()
		path := n.paths[id]
		n.mu.Unlock()
		return path != ""
	}
	if pass.homeUnavailable(src.home) || pass != nil && pass.rolloutSnapshots[src.home] != nil {
		return false
	}
	c := rolloutCacheFor(src.home)
	if !c.tryLock("liveCodexHomeReady.freshness") {
		c.useRolloutSnapshotOnContention(src.home, pass)
		return false
	}
	fresh := src.path != "" && time.Since(c.at) < rolloutScanInterval
	c.unlock()
	if fresh {
		return true // the pane lookup just read this home; unrelated history work cannot take its slot
	}
	if ok, _, failure := n.codexListHomeStatus(src.home, deadline, pass); !ok {
		pass.markHomeUnavailable(src.home, failure)
		return false
	}
	if pass != nil && pass.rolloutSnapshots[src.home] != nil {
		return false
	}
	if !c.tryLock("liveCodexHomeReady.recheck") {
		c.useRolloutSnapshotOnContention(src.home, pass)
		return false
	}
	c.unlock()
	return true
}

// firstMessageRollouts reads the completed index. A start polls until its first
// message appears, so it can pass a busy home and check again on the next look.
func (n *Node) firstMessageRollouts(home string, deadline time.Time) []codexRollout {
	if n.codices == nil {
		return rollouts(home)
	}
	c := rolloutCacheFor(home)
	if !c.tryLock("firstMessageRollouts.freshness") {
		return nil
	}
	if c.completed != nil && time.Since(c.at) < rolloutScanInterval {
		list := c.completed.rollouts
		c.unlock()
		return list
	}
	c.unlock()
	// The rollout cache may have been invalidated since the last catalog check.
	// Reusing an older, incomplete list could turn two candidate threads into one.
	i := &n.codices.index
	i.mu.Lock()
	if s := i.homes[home]; s != nil && s.run == nil {
		s.fresh = time.Time{}
	}
	i.mu.Unlock()
	if !n.indexCodexHome(home, deadline) {
		return nil
	}
	if !c.tryLock("firstMessageRollouts.recheck") {
		return nil
	}
	defer c.unlock()
	if c.completed == nil {
		return nil
	}
	return c.completed.rollouts
}

// available waits only for the first short look. Once a scan overruns its budget,
// later lists pass it immediately. A completed scan is used by the next list.
func (i *codexHomeIndex) available(home string, deadline time.Time, scan func() (time.Duration, bool)) bool {
	ok, _, _ := i.scan(home, deadline, func(*codexHomeRun, int) (time.Duration, bool, bool) {
		freshFor, ok := scan()
		return freshFor, ok, false
	}, nil)
	return ok
}

func (i *codexHomeIndex) scan(home string, deadline time.Time, fn func(*codexHomeRun, int) (time.Duration, bool, bool), warmTitles func() <-chan struct{}) (ok, absent bool, failure codexHomeFailure) {
	i.mu.Lock()
	if i.homes == nil {
		i.homes = make(map[string]*codexHomeScan)
	}
	s := i.homes[home]
	if s == nil {
		s = &codexHomeScan{}
		i.homes[home] = s
	}
	now := time.Now()
	scanWait := i.scanBudgetLocked()
	if p := i.probes[home]; p != nil {
		reason := codexHomeProbeRunning
		if now.Sub(p.started) >= scanWait {
			reason = codexHomeStall
		}
		i.mu.Unlock()
		return false, false, codexHomeFailure{reason: reason, probe: p}
	}
	if now.Before(s.fresh) {
		ok, absent := s.ok, s.absent
		i.mu.Unlock()
		return ok, absent, codexCompletedHomeFailure(ok)
	}
	var firstTitles <-chan struct{}
	if s.run == nil {
		select {
		case codexHomeScanSlots <- struct{}{}:
		default:
			i.mu.Unlock()
			return false, false, codexHomeFailure{reason: codexHomeWorkerSlotsBusy}
		}
		prevMisses := s.misses
		run := &codexHomeRun{done: make(chan struct{}), started: now}
		s.run = run
		go func() {
			defer func() { <-codexHomeScanSlots }()
			freshFor, ok, absent := fn(run, prevMisses)
			if ok && !absent && warmTitles != nil {
				firstTitles = warmTitles()
			}
			run.ok = ok
			run.absent = absent
			i.mu.Lock()
			if ok && freshFor > 0 {
				if absent {
					s.misses = prevMisses + 1
				} else {
					s.misses = 0
				}
				s.fresh = time.Now().Add(freshFor)
			} else {
				// Never cache failed scans as fresh: a transient error must recover on the next bounded scan.
				s.fresh = time.Time{}
				s.misses = 0
			}
			s.ok = ok
			s.absent = absent
			if s.run == run {
				s.run = nil
			}
			close(run.done)
			i.mu.Unlock()
		}()
	}
	run := s.run
	i.mu.Unlock()
	if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) {
		return false, false, codexHomeFailure{reason: codexHomeWaitFailure(run, deadline, scanWait), scan: run}
	}
	// The caller that started a cold scan can see its initial title within the same
	// budget. This wait never changes the verified home result.
	if firstTitles != nil {
		waitCodexScanWithin(firstTitles, run.started, deadline, scanWait)
	}
	return run.ok, run.absent, codexCompletedHomeFailure(run.ok)
}

func codexCompletedHomeFailure(ok bool) codexHomeFailure {
	if !ok {
		return codexHomeFailure{reason: codexHomeError}
	}
	return codexHomeFailure{}
}

func codexHomeWaitFailure(run *codexHomeRun, deadline time.Time, scanWait time.Duration) string {
	if deadline.Before(run.started.Add(scanWait)) {
		return codexHomeListBudgetSpent
	}
	return codexHomeStall
}

func (i *codexHomeIndex) scanBudgetLocked() time.Duration {
	if i.scanWait > 0 {
		return i.scanWait
	}
	return codexHomeScanWait
}

func (i *codexHomeIndex) stalled(home string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	scanWait := i.scanBudgetLocked()
	now := time.Now()
	if s := i.homes[home]; s != nil && s.run != nil && now.Sub(s.run.started) >= scanWait {
		return true
	}
	if p := i.probes[home]; p != nil && now.Sub(p.started) >= scanWait {
		return true
	}
	return false
}

// probe runs one read-only filesystem probe for home inside the shared bounded worker pool
// without mutating the Codex thread registry. If a previous scan or probe for home is already
// blocked, probe returns immediately so callers never accumulate stuck workers per home.
func (i *codexHomeIndex) probe(home string, deadline time.Time, fn func() []string) ([]string, bool) {
	out, failure := i.probeWithFailure(home, deadline, fn)
	return out, failure.reason == ""
}

func (i *codexHomeIndex) probeWithFailure(home string, deadline time.Time, fn func() []string) ([]string, codexHomeFailure) {
	i.mu.Lock()
	scanWait := i.scanBudgetLocked()
	if s := i.homes[home]; s != nil && s.run != nil {
		run := s.run
		i.mu.Unlock()
		if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) {
			return nil, codexHomeFailure{reason: codexHomeWaitFailure(run, deadline, scanWait), scan: run}
		}
		if !run.ok {
			return nil, codexHomeFailure{reason: codexHomeError}
		}
		i.mu.Lock()
	}
	if i.probes == nil {
		i.probes = make(map[string]*codexHomeRun)
	}
	if p := i.probes[home]; p != nil {
		reason := codexHomeProbeRunning
		if time.Since(p.started) >= scanWait {
			reason = codexHomeStall
		}
		i.mu.Unlock()
		return nil, codexHomeFailure{reason: reason, probe: p}
	}
	select {
	case codexHomeScanSlots <- struct{}{}:
	default:
		i.mu.Unlock()
		return nil, codexHomeFailure{reason: codexHomeWorkerSlotsBusy}
	}
	run := &codexHomeRun{done: make(chan struct{}), started: time.Now()}
	i.probes[home] = run
	i.mu.Unlock()
	var out []string
	go func() {
		defer func() { <-codexHomeScanSlots }()
		out = fn()
		i.mu.Lock()
		if i.probes[home] == run {
			delete(i.probes, home)
		}
		close(run.done)
		i.mu.Unlock()
	}()
	if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) {
		return nil, codexHomeFailure{reason: codexHomeWaitFailure(run, deadline, scanWait), probe: run}
	}
	return out, codexHomeFailure{}
}

func waitCodexScan(done <-chan struct{}, started, deadline time.Time) bool {
	return waitCodexScanWithin(done, started, deadline, codexHomeScanWait)
}

func waitCodexScanWithin(done <-chan struct{}, started, deadline time.Time, scanWait time.Duration) bool {
	now := time.Now()
	wait := min(scanWait-now.Sub(started), deadline.Sub(now))
	if wait <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// A home which is slow to scan retains the identity and context the node last confirmed.
// Historical display data stays separate from current ownership and operation authority.
func (n *Node) unavailableCodexRow(s proto.Session) proto.Session {
	row := proto.Session{
		SessionID: s.SessionID, Agent: s.Agent, AgentName: s.AgentName, AgentSurface: s.AgentSurface,
		Title: s.Title, Cwd: s.Cwd, WorkspaceCwd: s.WorkspaceCwd, RepoRoot: s.RepoRoot, Worktree: s.Worktree,
		Branch: s.Branch, Model: s.Model, Effort: s.Effort, UpdatedAt: s.UpdatedAt, Rev: s.Rev,
		ContextTokens: s.ContextTokens, ContextWindow: s.ContextWindow,
		// A scan gap is not consumption; keep the last confirmed native queue for reloads.
		Queued: s.Queued, QueuedRelayed: s.QueuedRelayed,
		SourceKind: s.SourceKind, SourceInstanceID: s.SourceInstanceID, SourceThreadID: s.SourceThreadID,
		ParentThreadID: s.ParentThreadID, ParentSessionID: s.ParentSessionID, RootSessionID: s.RootSessionID,
		IsSubagent: s.IsSubagent, Status: proto.StatusUnknown, Capabilities: &proto.SessionCapabilities{},
	}
	// A history gap does not remove a live native pane. Only a healthy row for the
	// same pane can retain its controls; a failed revalidation removes that evidence.
	if agent, live := n.agent(s.SessionID); live && agent.Agent == "codex" && s.PaneID != "" && s.PaneID == agent.PaneID {
		kind := host.ParsePane(agent.PaneID).Kind
		if kind == host.Herdr || kind == host.HerdrCore {
			row.PaneID, row.TabID, row.WorkspaceID = agent.PaneID, agent.TabID, agent.WorkspaceID
			row.Status = s.Status
			if agent.AgentStatus != "" {
				row.Status = agent.AgentStatus
			}
			row.Capabilities = nativeCodexPaneCapabilities()
		}
	}
	// History I/O and a live turn are separate sources. A unique connected owner
	// still knows the current turn even when its rollout directory cannot be read.
	// Operation authority comes from that owner, never from the cached capabilities.
	if owner, thread, err := n.codexOwner(s.SessionID); err == nil {
		row.SourceKind, row.SourceInstanceID, row.Status, row.Attached = "codex_app_server", owner.spec.ID, thread.status, thread.joined
		row.Capabilities = &proto.SessionCapabilities{Read: true,
			Send: thread.parent == "", Attach: thread.parent == "",
			Approve: thread.joined, Interrupt: thread.turn != "" && thread.parent == ""}
		if agent, pane := n.agent(s.SessionID); thread.parent == "" && (!pane || agent.Agent != "codex" || thread.joined) {
			row.Capabilities.Model = proto.Bool(true)
		}
		if thread.title != "" {
			row.Title = thread.title
		}
		if thread.cwd != "" {
			row.Cwd = thread.cwd
		}
		if thread.model != "" {
			row.Model = thread.model
		}
		if thread.effort != "" {
			row.Effort = thread.effort
		}
		row.ParentThreadID = firstNonEmpty(thread.parent, row.ParentThreadID)
	}
	// Preserve explicit queue denials without restoring cached operation authority.
	// A missing flag enables legacy client defaults; current owner flags take precedence.
	if s.Capabilities != nil {
		if row.Capabilities.QueueEdit == nil && s.Capabilities.QueueEdit != nil && !*s.Capabilities.QueueEdit {
			row.Capabilities.QueueEdit = s.Capabilities.QueueEdit
		}
		if row.Capabilities.QueueSendNow == nil && s.Capabilities.QueueSendNow != nil && !*s.Capabilities.QueueSendNow {
			row.Capabilities.QueueSendNow = s.Capabilities.QueueSendNow
		}
	}
	return row
}
