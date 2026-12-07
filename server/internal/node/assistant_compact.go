package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The user compacting an assistant conversation (docs/assistant/assistant.md "Manual compaction"): /compact to claude, the way an idle
// one is compacted (compactIdle), or thread/compact/start to Codex. Where it is at goes in the session state
// (session.compaction): the apps show it, and one that a node restart cut off is not left running.

const assistantCompactTimeout = 10 * time.Minute

// takeWarmOverflowHeal atomically claims p for the warm overflow heal after the (potentially slow) whole-transcript
// scan. The entry checks read busy/compacting/taskCount once before the scan; while the JSONL is scanned the output
// reader can advance a queued message, start a turn or add a background task. Under n.mu and p.mu it re-verifies
// that p is still the conversation's registered live process and that workingLocked is false (no turn, background
// task, compaction, or delivered message Claude has not finished with), then removes it from the process map with
// the same atomic removal as takeAssistantLocked. It returns false with p left registered and running when the
// process was replaced/exited or gained work during the scan; the caller then skips the kill and keeps the ordinary
// in-place compaction path, so a message already delivered to the process is never lost to a strong kill (#24951
// review).
func (n *Node) takeWarmOverflowHeal(id string, p *assistantProc) (*assistantProc, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if n.procs[id] != p || !p.alive() || p.workingLocked() {
		return nil, false
	}
	return n.takeAssistantLocked(id), true
}

// assistantCompact starts compacting conversation id, resuming its process when it is not running; with onlyRunning
// (the hub compacting a meeting's room, #8253) it refuses not_running instead: a process that exited since the hub saw it
// running is never started only to be compacted.
func (n *Node) assistantCompact(ctx context.Context, id string, onlyRunning bool, origin ...string) (compactErr error) {
	if n.runtimeAssistant(id) {
		return n.assistantCompactRuntime(ctx, id, onlyRunning)
	}
	if !validID(id) {
		return errors.New("invalid session id")
	}
	if saved, ok := n.state.get(id); ok && proto.IsExternalLauncher(saved.Launcher) {
		var finish func()
		ctx, finish = n.beginExternalStartup(ctx, id)
		defer finish()
	}
	defer n.assistantLife.lock(id)() // not while a send or a restore has this conversation's process (model_restore.go)
	// As in assistantSend, a start after pruning the only, refused turn counts as starting only while it can still come up.
	drop := func() {}
	defer func() {
		if compactErr != nil {
			drop()
		}
	}()
	n.mu.Lock()
	p := n.procs[id]
	n.mu.Unlock()
	if err := n.checkLiveAssistantDir(p); err != nil {
		return err
	}
	if p.cacheWarmTripped() {
		if !n.recycleTrippedCacheWarm(p) {
			return cacheWarmBusy(ctx)
		}
		p = nil
	}
	// warmOverflowHealed marks that the warm process was intentionally stopped to heal a trailing context-overflow
	// transcript; the cold-start branch below must run even when the caller asked only for a running process
	// (only_running, the hub's meeting-room compaction, #8253), because the process WAS running and is gone by design.
	warmOverflowHealed := false
	if p != nil && p.alive() {
		p.mu.Lock()
		busy, compacting := p.busy, p.compacting
		taskCount := len(p.tasks)
		agentKind := p.agent
		p.mu.Unlock()
		switch {
		case compacting:
			return refusal(assistantwire.CodeConversationCompacting, "正在压缩", nil)
		case busy:
			return refusal("busy", "正在回答，等这一轮结束再压缩", nil)
		}
		// A warm idle Claude process still holds the poisoned context-overflow turn in memory, and the transcript may
		// end on the synthetic overflow entry plus a failed local /compact tail (#24951). Stop that process with the
		// same machinery as the send-path refusal heal, forget its task inventory and snapshot watermark, and fall
		// through to the cold-start branch, which prunes the transcript and starts /compact on clean history. A
		// process with background tasks is left alone (its tasks would go with it); non-Claude agents, a session open
		// in a genuinely external Claude client and clean/other-error transcripts keep the ordinary in-place
		// compaction. The open-elsewhere check excludes this node's own warm process tree, whose sessions/<pid>.json
		// lock would otherwise self-match and silently skip the heal.
		if agentKind == "claude" && taskCount == 0 {
			if _, _, openElsewhere := n.claudeOpenElsewhereExcept(id, warmAssistantOwnedPids(p)...); !openElsewhere &&
				n.transcriptHasTrailingClaudeContextOverflow(id) {
				// The scan above read the whole transcript without p.mu; re-check the process state atomically
				// before the kill so a queued/delivered message or a turn that started during the scan keeps its
				// process. On a failed claim the process stays registered and the ordinary in-place /compact below
				// runs (the same rule as the task-bearing and busy guards).
				held, claimed := n.takeWarmOverflowHeal(id, p)
				if claimed {
					stopAndWait([]*assistantProc{held})
					n.rememberTasks(id, nil)
					n.mu.Lock()
					delete(n.ctxSent, id) // a fresh process takes the whole snapshot
					n.mu.Unlock()
					p = nil
					warmOverflowHealed = true
				} else {
					p.mu.Lock()
					nowCompacting := p.compacting || p.manual
					nowBusy := p.busy
					p.mu.Unlock()
					switch {
					case nowCompacting:
						return refusal(assistantwire.CodeConversationCompacting, "正在压缩", nil)
					case nowBusy:
						return refusal("busy", "正在回答，等这一轮结束再压缩", nil)
					}
					// A background task or a held queued message appeared during the scan: do not kill the
					// process; fall through to compactAssistantProc's in-place /compact.
				}
			}
		}
	}
	if p == nil || !p.alive() {
		if onlyRunning && !warmOverflowHealed {
			return refusal("not_running", "这个对话的进程没有在运行，不为压缩启动它", nil)
		}
		if n.transcriptPath(id) == "" {
			return refusal("gone", "这个对话的记录已经不在了", nil)
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return err
		}
		st, _ := n.state.get(id)
		isGuest, isRoom, _, guestTools, infoCwd := n.guestSessionInfo(id, st.Cwd)
		if isGuest && checkGuestTools(guestTools) != nil {
			if isRoom {
				return errRoomRecord
			}
			return errGuestAgent
		}
		launcher, cwd := st.Launcher, st.Cwd
		if isGuest {
			cwd = cmp.Or(strings.TrimSpace(cwd), strings.TrimSpace(infoCwd))
			if err := n.checkGuestCwd(isRoom, cwd); err != nil {
				return err
			}
		}
		if launcher == "" {
			launcher = cmp.Or(n.conversationAgent(id), "claude")
		}
		var agentKind string
		if !proto.IsExternalLauncher(launcher) {
			var err error
			agentKind, err = n.assistantAgent(ctx, launcher)
			if err != nil {
				return err
			}
			n.cancelAssistantRecovery(id)
			if held := n.takeAssistant(id); held != nil {
				stopAndWait([]*assistantProc{held})
			}
		}
		var err error
		// A guest (a meeting's room too) starts as on any resume: spawnClaude reads its tools and kind from its record
		// (no built-in tools, strict MCP config, project setting sources, its own settings and profile), and
		// spawnAssistant refuses one whose launcher runs another agent by now.
		execution := modelExecution{Source: st.ModelSource, Model: st.Model, Effort: st.ModelEffort, UseEffort: st.ModelFingerprint != "", Fingerprint: st.ModelFingerprint, IsMain: st.IsMain, MainCompactWindow: st.MainCompactWindow, ConfigDir: st.ConfigDir, SupervisionInstructions: st.SupervisionInstructions, SupervisionRole: st.SupervisionRole, Origin: st.Origin, OriginKnown: st.OriginKnown}
		resolved, current, _ := n.assistantModelDecision(ctx, id)
		if current.OriginKnown {
			execution.Origin, execution.OriginKnown = current.Origin, true
		}
		if !isGuest && !execution.OriginKnown {
			// Cold compaction spawns directly rather than passing through assistantSend. Apply the same fail-closed
			// boundary: a successful empty model answer and an older hub are not ordinary-origin attestations.
			return errAssistantOriginUnknown
		}
		if proto.IsExternalLauncher(launcher) {
			if resolved != launcher || current.External == nil {
				return externalRefusal(ctx, "adapter_scope_required")
			}
			// Refresh execution authority, not the conversation's saved profile or unresolved policy.
			execution.Model, execution.Effort = current.Model, current.Effort
			execution.UseEffort, execution.Fingerprint = current.UseEffort, current.Fingerprint
			execution.Runtime, execution.IsMain, execution.External = current.Runtime, current.IsMain, current.External
			execution.MainCompactWindow = n.mainWindowOn(launcher, current.MainCompactWindow)
			if err := n.checkExternalAssistant(ctx, id, launcher, execution, false); err != nil {
				return err
			}
			agentKind, err = n.assistantAgent(ctx, launcher)
			if err != nil {
				return err
			}
			n.cancelAssistantRecovery(id)
			if held := n.takeAssistant(id); held != nil {
				stopAndWait([]*assistantProc{held})
			}
		} else if agentKind == "claude" && !isGuest && current.MainCompactWindow > 0 {
			// An older or unavailable hub leaves the saved window in effect.
			execution.MainCompactWindow = n.mainWindowOn(launcher, current.MainCompactWindow)
		}
		if agentKind == "codex" {
			if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
				return err
			}
		} else if isGuest {
			if err := n.checkGuestCwd(isRoom, cwd); err != nil {
				return err
			}
		} else if cwd == "" {
			cwd = n.assistantFallbackDir()
		}
		if current.SupervisionResolved {
			execution.SupervisionInstructions = current.SupervisionInstructions
		}
		if current.SupervisionRoleResolved {
			execution.SupervisionRole = current.SupervisionRole
		}
		// It starts as a send would: in interactive Claude Code while the setting is on (#10058; tuiWanted leaves guests
		// and plan mode in print mode), so neither the compaction nor the next message runs a process of the other kind.
		execution.Interactive = current.Interactive
		// The manager's current refresh role, read afresh (#12786): a main or lead conversation compacted cold
		// starts with its proxy again (a new, empty one: the compacted prefix is captured anew), anything else
		// without one.
		execution.CacheKeepalive = current.CacheKeepalive
		if proto.IsExternalLauncher(launcher) {
			execution.StartupContext = ctx
		}
		if st.Origin != execution.Origin || st.OriginKnown != execution.OriginKnown {
			// Tool selection reads session state during spawn. Record the explicit decision before the process can start.
			n.state.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd}, func(v *sessionState) bool {
				v.Origin, v.OriginKnown = execution.Origin, execution.OriginKnown
				v.Cwd = cmp.Or(v.Cwd, cwd)
				return true
			})
		}
		// A trailing refused turn is no context the compaction would summarize: it is cut, and a session left with no
		// file by that starts under the id rather than resuming nothing.
		if agentKind == "claude" {
			if pruned, clean := n.healClaudeRefusalTranscript(id); pruned && !clean {
				drop = n.startsBegun.begin(id, n.startWait()) // started again right below: an empty chat meanwhile
			}
			// A trailing context-overflow turn (the synthetic overflow entry plus the failed local /compact tail) is
			// cut next; the two signatures are distinct. With a clean turn left the cold start below runs /compact on
			// the repaired history. If the very first turn overflowed there is no clean history to summarize: settle
			// the compaction as done through the normal completion path and start no Claude process that would only
			// fail with "conversation too short" (#24951). The .overflow.bak backup stays on disk.
			if overflowPruned, overflowClean := n.healClaudeContextOverflowTranscript(id); overflowPruned && !overflowClean {
				n.completeHealedOverflowCompact(id, origin)
				return nil
			}
		}
		if p, err = n.spawnAssistant(id, cwd, launcher, agentKind == "codex" || n.transcriptPath(id) != "", false, execution); err != nil {
			return err
		}
		if st.SupervisionInstructions != execution.SupervisionInstructions || st.SupervisionRole != execution.SupervisionRole {
			n.state.updateOrCreate(id, sessionState{Launcher: launcher, Cwd: cwd}, func(v *sessionState) bool {
				v.SupervisionInstructions = execution.SupervisionInstructions
				v.SupervisionRole = execution.SupervisionRole
				v.Cwd = cmp.Or(v.Cwd, cwd)
				return true
			})
		}
	}
	if proto.IsExternalLauncher(p.launcher) && ctx.Err() != nil {
		return externalAdapterError(ctx, ctx.Err())
	}
	if err := n.checkLiveAssistantDir(p); err != nil {
		return err
	}
	if err := n.compactAssistantProc(ctx, p, time.Now().UTC(), origin...); err != nil {
		return err
	}
	return finishExternalStartup(ctx)
}

// compactAssistantProc starts an in-place compaction while assistantLife is held.
// Both the user's request and idle-aware delivery use the same completion reporting.
func (n *Node) compactAssistantProc(ctx context.Context, p *assistantProc, startedAt time.Time, origin ...string) error {
	id := p.id
	if len(origin) > 0 && origin[0] == "auto" {
		n.beginAutomaticCompact(id)
	}
	n.forgetCacheWarm(id)
	p.mu.Lock()
	p.compacting, p.compacted, p.manual = true, true, true
	p.compactLang, p.compactCanceled = i18n.From(ctx), false
	p.compactionStartedAt = startedAt
	p.lastActive = startedAt
	p.mu.Unlock()
	n.setCompaction(id, p.cwd, &proto.Compaction{State: proto.CompactionRunning, StartedAt: startedAt})
	var err error
	if p.cx != nil {
		err = p.cx.compact(ctx)
	} else {
		line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": n.assistantCompactCommand(id)}})
		err = p.write(line)
	}
	if err != nil {
		p.mu.Lock()
		p.compacting, p.manual = false, false
		p.compactionStartedAt = time.Time{}
		p.mu.Unlock()
		n.compactionEnded(id, "没能开始压缩："+err.Error())
		return err
	}
	n.logger.Printf("assistant %s: compacting in place", short(id))
	return nil
}

// setCompaction records where the user's compaction is at and pushes the session list.
func (n *Node) setCompaction(id, cwd string, c *proto.Compaction) {
	n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
		st.Compaction = c
		st.Cwd = cmp.Or(st.Cwd, cwd)
		return true
	})
	n.notifySessions()
}

// compactDoneSnapshotTTL is how long a fileless settled compaction keeps being published as a session row. The
// Web compact-and-resend waiter times out after five minutes; the window also covers a hub/client reconnect and
// the next list polls. A real process or transcript row for the id supersedes the snapshot immediately.
const compactDoneSnapshotTTL = 30 * time.Minute

// compactDoneSnapshot is a recently settled compaction for an assistant conversation that currently has neither
// a live process nor a transcript file (the first-turn context-overflow heal removed the only JSONL). It carries
// the row identity the list needs; the Compaction=Done record itself is attached from n.state by decorateIn.
type compactDoneSnapshot struct {
	at  time.Time
	cwd string
}

// rememberCompactDoneSnapshot records the fileless done state for id so the next session list publishes a row
// carrying Compaction=Done even though no process or JSONL exists for the conversation.
func (n *Node) rememberCompactDoneSnapshot(id, cwd string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.compactDoneSnapshots == nil {
		n.compactDoneSnapshots = map[string]compactDoneSnapshot{}
	}
	n.compactDoneSnapshots[id] = compactDoneSnapshot{at: time.Now().UTC(), cwd: cwd}
}

// compactDoneSnapshotRows returns the retained, unexpired snapshot rows (not yet decorated). Expired entries are
// dropped. The caller skips ids already covered by a real list row.
func (n *Node) compactDoneSnapshotRows(now time.Time) []proto.Session {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []proto.Session
	for id, snap := range n.compactDoneSnapshots {
		if now.Sub(snap.at) > compactDoneSnapshotTTL {
			delete(n.compactDoneSnapshots, id)
			continue
		}
		out = append(out, proto.Session{
			SessionID: id,
			Agent:     "claude",
			Status:    proto.StatusIdle,
			Cwd:       snap.cwd,
			UpdatedAt: snap.at,
		})
	}
	return out
}

// completeHealedOverflowCompact settles a compaction whose trailing context-overflow turn was the conversation's
// only turn: the overflow prune backed up and removed the poisoned transcript, leaving no clean history for
// /compact to summarize, so spawning Claude would only fail with "Not enough messages to compact". It performs the
// same completion side effects as a successful compact_boundary: forget the context snapshot watermark and
// recovery/fallback caches (contextCompacted), close any automatic-compact bookkeeping when the request was auto,
// and record CompactionDone with a finish timestamp and push the session list. The .overflow.bak backup remains on
// disk as the recoverable copy. Because the conversation now has no process and no JSONL, a short-lived snapshot
// row keeps the Compaction=Done state in the published list so clients waiting for the compaction deterministically
// observe done and can resend the original message (#24951).
func (n *Node) completeHealedOverflowCompact(id string, origin []string) {
	n.contextCompacted(id)
	if len(origin) > 0 && origin[0] == "auto" {
		n.finishAutomaticCompact(id, true)
	}
	now := time.Now().UTC()
	var cwd string
	n.state.update(id, func(st *sessionState) bool {
		started := now
		if st.Compaction != nil && st.Compaction.State == proto.CompactionRunning && !st.Compaction.StartedAt.IsZero() {
			started = st.Compaction.StartedAt // keep the generation's start when a running record existed
		}
		st.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: started, FinishedAt: &now}
		cwd = st.Cwd
		return true
	})
	n.rememberCompactDoneSnapshot(id, cwd)
	n.notifySessions()
	n.logger.Printf("assistant %s: the only turn overflowed context; transcript healed and compaction settled as done", short(id))
}

// compactionEnded ends a running compaction: done with no failure, else failed with it.
func (n *Node) compactionEnded(id, failure string) {
	n.finishAutomaticCompact(id, failure == "")
	ended := false
	n.state.update(id, func(st *sessionState) bool {
		if st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
			return false
		}
		c := *st.Compaction
		now := time.Now().UTC()
		c.FinishedAt = &now
		c.State, c.Error = proto.CompactionDone, ""
		if failure != "" {
			c.State, c.Error = proto.CompactionFailed, failure
		}
		st.Compaction = &c
		ended = true
		return true
	})
	if !ended {
		return
	}
	if failure != "" {
		n.logger.Printf("assistant %s: compaction failed: %s", short(id), failure)
	}
	n.notifySessions()
}

// sweepCompactions fails the compactions whose process is gone: it exited, or the node restarted under them. It also
// ends a running record whose registered process is alive but no longer compacting: an owner send that needed a
// process restart mid-compaction (#21579) stops the compacting process and registers a replacement that carries none
// of the compaction flags or generation, so without this the record stays running forever and the manager keeps the
// conversation's auto-compaction in flight.
//
// A flag-cleared live process is not always an orphan: the stream completion readers clear the compaction flags
// under p.mu and only afterwards call compactionEnded to move the record out of Running, so a sweep tick can land in
// that completion window (#21590 review P2). The process stamps compactionStartedAt with the record's StartedAt
// generation when a compaction starts; the sweep therefore only fails a flag-free live process when its generation
// does not match the running record (a replacement process has the zero generation). A live process that still
// carries compaction flags owns the compaction outright and is left alone.
func (n *Node) sweepCompactions() {
	var lost []string
	n.state.mu.Lock()
	for id, st := range n.state.Sessions {
		if st.Compaction != nil && st.Compaction.State == proto.CompactionRunning {
			lost = append(lost, id)
		}
	}
	n.state.mu.Unlock()
	for _, id := range lost {
		st, ok := n.state.get(id)
		if !ok || st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
			continue // the completion reader finalized it while this sweep was running
		}
		recordStart := st.Compaction.StartedAt
		n.mu.Lock()
		p := n.procs[id]
		n.mu.Unlock()
		switch {
		case p == nil || !p.alive():
			n.compactionEnded(id, "压缩时进程退出了，没有压完")
		case p.compactionInProgress():
			// The process still runs the compaction.
		case p.compactionGenerationMatches(recordStart):
			// Same generation as the record: the completion reader cleared the flags and is about to end the record.
		default:
			n.compactionEnded(id, "压缩进行中进程被重启，压缩没有完成")
		}
	}
}

// compactionInProgress reports whether the process is itself running a compaction: an idle compaction
// (p.compacting), an explicit /compact (p.manual, whose end is reported on the turn result/boundary), or the
// main-chat compaction before an idle release (p.releaseCompaction). Callers need not hold p.mu; the flags are
// read under the lock.
func (p *assistantProc) compactionInProgress() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.compacting || p.manual || p.releaseCompaction
}

// compactionGenerationMatches reports whether the process is the same generation that started the compaction record
// at startedAt. A zero process generation (a replacement process that never ran a compaction) never matches a real
// record start.
func (p *assistantProc) compactionGenerationMatches(startedAt time.Time) bool {
	if startedAt.IsZero() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.compactionStartedAt.IsZero() && p.compactionStartedAt.Equal(startedAt)
}

// claudeCompactionCanceled is the local command source emitted in stream-json by Claude Code 2.1.326 and 2.1.329.
const claudeCompactionCanceled = "<local-command-stdout>Compaction canceled.</local-command-stdout>"

// compactFailure describes a /compact that ended without a boundary.
func compactFailure(lang i18n.Lang, canceled, isError bool, result string, details ...string) string {
	result = strings.TrimSpace(result)
	if result == "" {
		if isError {
			if detail := strings.TrimSpace(strings.Join(details, " ")); detail != "" {
				return snippet(detail)
			}
			return "压缩出错了"
		}
		if canceled {
			return i18n.T(lang, "node-assistant-compact.canceled")
		}
		return "没有压缩：对话太短，或者 Claude Code 没有执行 /compact"
	}
	return snippet(result)
}

// ---- what a new main conversation is told about the old one ----

const (
	handoffSummaryMax = 12000 // characters of the compaction summary
	handoffTurnMax    = 800   // characters of each recent message
	handoffRecentMax  = 6000  // characters of the recent messages together
	handoffTurns      = 12
	handoffPageLimit  = 400
)

// HandoffTurn is one recent message of a conversation handed off: role user or assistant.
type HandoffTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Handoff is what assistant.handoff reads from a conversation: its latest compaction summary ("" when it was never
// compacted) and the messages after it, the newest last.
type Handoff struct {
	Summary string        `json:"summary"`
	Recent  []HandoffTurn `json:"recent"`
}

// assistantHandoff reads what a new main conversation should know of conversation id (docs/assistant/assistant.md
// "New main chat"); without the recent messages of its background rounds when skipBackground
// (assistant.main_handoff_skips_background).
func (n *Node) assistantHandoff(ctx context.Context, id string, skipBackground bool) (Handoff, error) {
	if n.runtimeAssistant(id) {
		return n.assistantHandoffRuntime(ctx, id, skipBackground)
	}
	if !validID(id) {
		return Handoff{}, errors.New("invalid session id")
	}
	path := n.transcriptPath(id)
	if path == "" {
		return Handoff{}, refusal("gone", "这个对话的记录已经不在了", nil)
	}
	r, err := os.Open(path)
	if err != nil {
		return Handoff{}, err
	}
	summary, at := lastCompactSummary(r)
	r.Close()
	f, err := n.file(id)
	if err != nil {
		return Handoff{}, err
	}
	n.refresh(id, f)
	page, _, _ := f.Page(0, handoffPageLimit)
	return Handoff{Summary: clipHandoff(summary, handoffSummaryMax), Recent: recentTurns(page, at, skipBackground)}, nil
}

// lastCompactSummary is the summary of a transcript's last compaction (Claude Code's JSONL or a Codex rollout) and
// its line (1-based; 0 when it was never compacted).
func lastCompactSummary(r io.Reader) (summary string, at int) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for seq := 1; sc.Scan(); seq++ {
		if s, ok := compactSummary(sc.Bytes()); ok {
			summary, at = s, seq
		}
	}
	return summary, at
}

// recentTurns are the text of the user's and the assistant's messages after line `after`, the newest last, within
// handoffTurns messages and handoffRecentMax characters. With skipBackground, the messages of background rounds
// (prompts.BackgroundRounds: supervision, follow-ups, patrols, other conversations' messages, task notices, and the
// replies to them) are left out, so only the owner's own exchanges are carried.
func recentTurns(items []proto.Item, after int, skipBackground bool) []HandoffTurn {
	out := []HandoffTurn{}
	var rounds prompts.BackgroundRounds
	for _, it := range items {
		if background := rounds.In(it); skipBackground && background {
			continue
		}
		if it.Seq <= after || it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
			continue
		}
		text := strings.TrimSpace(compat.StripContextBlocks(it.Text, "", true))
		if text == "" {
			continue
		}
		out = append(out, HandoffTurn{Role: it.Role, Text: clipHandoff(text, handoffTurnMax)})
	}
	if len(out) > handoffTurns {
		out = out[len(out)-handoffTurns:]
	}
	total := 0
	for i := len(out) - 1; i >= 0; i-- { // the newest are kept
		total += len([]rune(out[i].Text))
		if total > handoffRecentMax {
			return out[i+1:]
		}
	}
	return out
}

// compactSummary is the summary a transcript line carries: Claude Code's user line with isCompactSummary, or a
// Codex rollout's compacted line.
func compactSummary(line []byte) (string, bool) {
	var e struct {
		Type             string `json:"type"`
		IsCompactSummary bool   `json:"isCompactSummary"`
		Message          *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Message string `json:"message"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil {
		return "", false
	}
	switch {
	case e.Type == "user" && e.IsCompactSummary && e.Message != nil:
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			return strings.TrimSpace(s), true
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks)
		var b strings.Builder
		for _, bl := range blocks {
			if bl.Type == "text" {
				b.WriteString(bl.Text)
			}
		}
		return strings.TrimSpace(b.String()), true
	case e.Type == "compacted" && strings.TrimSpace(e.Payload.Message) != "":
		return strings.TrimSpace(e.Payload.Message), true
	}
	return "", false
}

func clipHandoff(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// assistantCompactCommand supplies configured instructions for explicit and idle Claude compactions. Automatic
// compaction reads the same instructions from the manager-generated CLAUDE.md.
func (n *Node) assistantCompactCommand(id string) string {
	instructions := n.assistantCompactInstructions(id)
	if instructions == "" {
		return "/compact"
	}
	return "/compact " + instructions
}
func (n *Node) assistantCompactInstructions(id string) string {
	if n.peer != nil {
		if instructions := n.assistantContext(id).CompactInstructions; instructions != "" {
			return instructions
		}
	}
	st, _ := n.state.get(id)
	return st.CompactInstructions
}
