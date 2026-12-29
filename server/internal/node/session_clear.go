package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sessionClearLaunch struct {
	id, launcher, engine, cwd, mode, effort, agyConversation string
	agyCleared                                               []string
	execution                                                modelExecution
	previous                                                 sessionState
	title                                                    string
}

type sessionClearKey struct{}

func clearingSession(ctx context.Context) *sessionClearLaunch {
	p, _ := ctx.Value(sessionClearKey{}).(*sessionClearLaunch)
	return p
}

func clearUnsupported(reason string) error {
	return refusal(proto.CodeClearUnsupported, reason, nil)
}

// clearSession replaces an idle terminal conversation in its own pane. The previous transcript stays available
// under its original identity. Once the quit starts, the restart and recovery have their own deadline.
func (n *Node) clearSession(ctx context.Context, id, title string) (devicewire.SessionClearResult, error) {
	result := devicewire.SessionClearResult{}
	if id == "" {
		return result, clearUnsupported("a terminal Agent session is required")
	}
	if route, ok := sessionRouteFrom(ctx); ok && route.Kind != proto.SessionRouteTerminal {
		return result, clearUnsupported("this session does not use a terminal that Persona can restart")
	}
	ctx, cancel := context.WithTimeout(ctx, switchProbeWait)
	defer cancel()
	if err := n.state.loaded(ctx); err != nil {
		return result, err
	}
	if n.isVisitorSession(id) {
		return result, clearUnsupported("visitor sessions cannot be cleared")
	}
	if n.restarting(id) {
		return result, refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return result, err
	}
	defer unlock()
	a, h, ref, err := n.switchTerminalSession(ctx, id, true, clearUnsupported)
	if err != nil {
		return result, err
	}
	engine := agentEngine(a)
	if err := n.checkClearIdle(ctx, id, a, h); err != nil {
		return result, err
	}
	plan, err := n.planSessionClear(ctx, id, title, engine, a)
	if err != nil {
		return result, err
	}
	if engine == "codex" {
		// Reading the screen here does not dismiss a pager or a pending question.
		s, err := n.codexScreen(ctx, a.PaneID)
		if err != nil {
			return result, unreadBoxRefusal()
		}
		if s.View != screen.CodexComposer {
			return result, refusal(screen.DialogOpen, "the Codex composer is not available", nil)
		}
		if s.Draft != "" {
			return result, refusal(screen.InputDraft, codexDraftMessage(s.Draft), nil)
		}
	} else if err := n.checkPaneFor(ctx, a.PaneID, engine, sendOpts{readBox: true}); err != nil {
		return result, err
	}
	if engine == agyAgent {
		shown, err := n.readPane(ctx, a.PaneID, "visible", 60)
		if err != nil {
			return result, unreadBoxRefusal()
		}
		shownMode := agyPanePermissionMode(shown)
		if agyHasDraft(shown) && shownMode == "" {
			return result, refusal(screen.InputDraft, "the Antigravity composer has an unsent draft", nil)
		}
		if shownMode == proto.ModePlan {
			plan.mode = shownMode
		}
	}
	if err := n.checkClearIdle(ctx, id, a, h); err != nil {
		return result, err
	}
	row := proto.Session{SessionID: id, Agent: engine, Launcher: plan.launcher, Cwd: plan.cwd, PaneID: a.PaneID,
		TabID: a.TabID, WorkspaceID: a.WorkspaceID, Status: proto.StatusIdle, Starting: true, UpdatedAt: time.Now().UTC()}
	if !n.switches().begin(id, row) {
		return result, refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	defer func() {
		if serving := n.switches().end(id); serving != nil && serving != n {
			serving.notifySessionsSoon()
		}
		n.notifySessionsSoon()
	}()
	n.notifySessionsSoon()

	work, stop := context.WithTimeout(context.WithoutCancel(ctx), switchBudget)
	defer stop()
	newID, err := n.restartClearedSession(work, plan, a, h, ref)
	if err != nil {
		return result, err
	}
	return devicewire.SessionClearResult{OK: true, SessionID: wireids.SessionID(newID), PreviousSessionID: wireids.SessionID(id)}, nil
}

func (n *Node) checkClearIdle(ctx context.Context, id string, a host.Agent, h host.Host) error {
	if err := n.refreshHosts(ctx, h); err != nil {
		return clearUnsupported("could not verify the current terminal Agent")
	}
	current, live := n.agent(id)
	if !live || current.PaneID != a.PaneID || agentEngine(current) != agentEngine(a) || len(n.alsoOpenIn(id)) != 0 {
		return clearUnsupported("the Agent does not have a unique live terminal")
	}
	if n.restarting(id) || n.clearSessionBusy(id, current) {
		return refusal(proto.CodeClearBusy, "the Agent must be idle before clearing its context", nil)
	}
	return nil
}

func (n *Node) clearSessionBusy(id string, current host.Agent) bool {
	if current.AgentStatus != proto.StatusIdle && current.AgentStatus != proto.StatusDone ||
		n.workSent.recent(current.PaneID, time.Now()) {
		return true
	}
	switch agentEngine(current) {
	case "claude":
		return n.backgroundWork(id) != "" || n.cx.hasOutsideAsk(id)
	case "codex":
		_, t, err := n.codexOwner(id)
		return err == nil && t.turn != "" || n.cx.hasApproval(id) || n.cx.hasBlockingAsk(id, n.codexPath(id))
	}
	return false
}

func (n *Node) planSessionClear(ctx context.Context, id, title, engine string, a host.Agent) (*sessionClearLaunch, error) {
	launcher, known := n.engineOwnLauncher(id, engine)
	if !known || n.offLauncher(id) {
		return nil, refusal(proto.CodeSwitchLauncherMissing, "the Agent's current launcher could not be resolved", nil)
	}
	prev, _ := n.state.get(id)
	p := &sessionClearLaunch{id: id, launcher: launcher, engine: engine, previous: prev, title: cmp.Or(title, prev.InheritedTitle)}
	p.execution = n.ranExecution(id, prev)
	p.execution.TaskInstructions = prev.TaskInstructions
	switch engine {
	case "claude":
		p.cwd = n.switchCwd(id, a)
		r := n.resumeWith(id, sendOpts{})
		p.mode, p.effort = r.mode, cmp.Or(r.effort, prev.ModelEffort)
		p.execution.ConfigDir = r.execution.ConfigDir
		_, _, err := n.checkSwitchLauncher(ctx, id, launcher, p.execution.Model)
		if p.execution.ConfigDir != "" {
			if pinErr := n.checkPinnedClaudeProfile(ctx, launcher, p.execution.ConfigDir); pinErr != nil {
				return nil, refusal(proto.CodeSwitchConfigDir, pinErr.Error(), nil)
			}
			var coded *rpc.Error
			if errors.As(err, &coded) && coded.Code == proto.CodeSwitchConfigDir {
				err = n.checkSwitchConfigDir(id, launcher, p.execution.ConfigDir, true)
			}
		}
		if err != nil {
			return nil, asSwitchError(err, clearUnsupported)
		}
		if err := validModes(p.mode, p.effort); err != nil {
			return nil, clearUnsupported(err.Error())
		}
		if m := n.metaOf(id); m.titleManual && title == "" {
			p.title = m.title
		}
	case "codex":
		p.cwd = cmp.Or(prev.Cwd, n.codexCwd(id), a.ForegroundCwd, a.Cwd)
		p.mode = n.codexPermissionMode(id)
		p.execution.Effort = prev.ModelEffort
		if !isCodexWaitID(id) {
			codexPath := n.codexPath(id)
			if codexPath == "" {
				return nil, clearUnsupported("the original Codex thread could not be located for recovery")
			}
			n.forgetMeta(codexPath)
			m := n.metaOf(id)
			rolloutModel := m.model
			if m.speed.Model != "" && !m.speed.At.Before(m.modelAt) {
				rolloutModel = m.speed.Model
			}
			if rolloutModel != "" {
				p.execution.Model = rolloutModel
			}
			if m.effort != "" {
				p.execution.Effort = m.effort
			}
			if p.mode == "" && m.mode == "never" && m.sandbox == "danger-full-access" {
				p.mode = proto.ModeBypass
			}
			if c, t, err := n.codexOwner(id); err == nil {
				// Clearing starts a new thread, so carry forward the next turn's settings.
				pendingModel, pendingEffort := n.pendingCodexSettings(id, c, t, nil).Values()
				p.execution.Model = cmp.Or(pendingModel, t.model, p.execution.Model)
				p.execution.Effort = cmp.Or(pendingEffort, t.effort, p.execution.Effort)
				if levels := c.efforts(p.execution.Model); len(levels) == 0 || (p.execution.Effort != "" && !slices.Contains(levels, p.execution.Effort)) {
					p.execution.Effort = ""
				}
			} else if p.execution.Model != "" {
				if entry, listed := codexModelEffortsIn(codexHomeOf(codexPath), p.execution.Model); listed {
					if len(entry.levels) == 0 || (p.execution.Effort != "" && !slices.Contains(entry.levels, p.execution.Effort)) {
						p.execution.Effort = ""
					}
				}
			}
			if p.execution.Model != prev.Model {
				p.execution.Fingerprint = ""
			}
			if title == "" && m.titleManual {
				p.title = m.title
			}
		}
		if err := n.checkEngineLauncher(ctx, launcher, engine, p.execution.Model); err != nil {
			return nil, asSwitchError(err, clearUnsupported)
		}
		if argv, _ := n.codexLauncher(ctx, launcher); !isCodexWaitID(id) {
			if _, err := n.codexReadonlyArgs(launcher, argv, p.mode); err != nil {
				return nil, clearUnsupported(err.Error())
			}
		}
	case agyAgent:
		p.cwd = n.agyCwd(id, a)
		n.mu.Lock()
		modes := n.modes[id]
		n.mu.Unlock()
		p.mode = cmp.Or(modes.Mode, prev.AppMode, proto.ModeDefault)
		if p.mode == "auto" && n.agyAutoModeUnavailable(launcher) {
			return nil, clearUnsupported("the launcher cannot restart Antigravity in its current permission mode")
		}
		p.agyConversation = n.agyConversation(id, a.PaneID)
		if p.agyConversation == "" {
			return nil, clearUnsupported("the original Antigravity conversation could not be identified for recovery")
		}
		p.agyCleared = []string{p.agyConversation}
		if raw := panebind.ReportedConversation(a); raw != "" && raw != p.agyConversation {
			p.agyCleared = append(p.agyCleared, raw)
		}
		if p.execution.Model == "" {
			p.execution.Model = n.agyTranscriptModel(id, a.PaneID)
		}
		p.execution.Effort = n.clearAgyEffort(launcher, p.execution.Model, prev.ModelEffort, modes)
		if err := n.checkEngineLauncher(ctx, launcher, engine, ""); err != nil {
			return nil, asSwitchError(err, clearUnsupported)
		}
		if _, err := n.agyPaneStartModel(ctx, launcher, p.execution.Model, p.execution.Effort); err != nil {
			return nil, clearUnsupported(err.Error())
		}
	}
	if !filepath.IsAbs(p.cwd) || !dirExists(p.cwd) {
		return nil, clearUnsupported("the Agent's working directory could not be located")
	}
	return p, nil
}

func (n *Node) clearAgyEffort(launcher, model, prevEffort string, modes sessionModes) string {
	if proto.IsOrchestratorModelID(model) {
		return ""
	}
	if e := agyModelEffort(model); e != "" {
		return e
	}
	effort := prevEffort
	if modes.Effort != "" && (modes.agyEffortModel == "" || model == "" || agySameModel(model, modes.agyEffortModel)) {
		effort = modes.Effort
	} else if modes.Model != nil {
		// setAgyPaneModes always reconciles effort on a model switch; an empty modes.Effort means none applies.
		effort = ""
	}
	if model != "" && effort != "" {
		if entry, found := n.agyCatalogFor(launcher, model); found && (len(entry.efforts) == 0 || !slices.Contains(entry.efforts, effort)) {
			return ""
		}
	}
	return effort
}

func (n *Node) restartClearedSession(ctx context.Context, p *sessionClearLaunch, a host.Agent, h host.Host, ref host.PaneRef) (string, error) {
	stillIdle := func() error {
		if current, ok := n.agent(p.id); ok && current.PaneID == a.PaneID && n.clearSessionBusy(p.id, current) {
			return refusal(proto.CodeClearBusy, "the Agent became busy before it could exit", nil)
		}
		return nil
	}
	if quit, err := n.quitAgentRounds(ctx, p.id, a.PaneID, h, stillIdle); err != nil || !quit {
		var coded *rpc.Error
		if errors.As(err, &coded) && coded.Code == proto.CodeClearBusy {
			return "", err
		}
		return "", refusal(proto.CodeClearNotStopped, fmt.Sprintf("the Agent did not quit: %v", err), nil)
	}
	shells, dir, err := n.shellAfterQuit(ctx, p.id, p.engine, a, h, ref)
	if err != nil {
		return "", refusal(proto.CodeClearFailedStopped, err.Error(), nil)
	}
	// A pane can outlive its process's cached identity. Drop the binding only after confirming that the shell is back.
	n.mu.Lock()
	if p.engine == agyAgent {
		known := append(slices.Clone(p.agyCleared), p.agyConversation, panebind.ReportedConversation(a))
		p.agyCleared = n.panes.ClearAgyPane(n.paneGrants(), a.PaneID, p.id, known...)
		delete(n.agyShown, p.id)
	} else {
		n.panes.ClearPane(n.paneGrants(), a.PaneID, p.id)
	}
	mark := n.personaTabLocked(n.panes.View(), a)
	n.mu.Unlock()
	// The cleared conversation restarts with a fresh session id; drop the old
	// session's in-memory fold "Always" grants with it (fold_grants.go).
	n.foldGrants.ClearSession(p.id)

	start, cancel := switchStartCtx(context.WithValue(ctx, sessionClearKey{}, p), a, h, ref, shells, dir, p.cwd)
	var freshID string
	if p.engine == "claude" {
		freshID = newUUID()
	}
	var fresh *proto.Session
	var startErr error
	if p.engine == agyAgent {
		launch, err := n.launcherFor(h.Kind())
		if err == nil {
			fresh, err = n.startWorkAgent(start, launch, p.cwd, p.launcher, p.engine, p.execution.Model,
				p.execution.Effort, p.mode, "", a.WorkspaceID, "")
		}
		startErr = err
	} else {
		fresh, startErr = n.startOnce(start, p.cwd, p.launcher, "", "", a.WorkspaceID, p.mode, p.effort, "", freshID, p.engine, p.execution)
	}
	cancel()
	if startErr == nil && (fresh == nil || fresh.PaneID != a.PaneID || (fresh.SessionID == p.id) != (p.engine == agyAgent)) {
		startErr = fmt.Errorf("the fresh session did not bind to the expected terminal")
	}
	if startErr != nil {
		if freshID != "" {
			n.state.setPane(freshID, "")
		}
		shells, dir, err = n.clearPaneFor(ctx, p.id, p.engine, a, h, ref)
		if err == nil {
			err = n.restoreClearedSession(ctx, p, a, h, ref, shells, dir)
		}
		n.logf("session %s: clear start failed: %v; recovery: %v", p.id, startErr, err)
		if err != nil {
			if p.engine == agyAgent {
				n.panes.UnclearAgy(a.PaneID, p.agyCleared...)
			}
			return "", refusal(proto.CodeClearFailedStopped, fmt.Sprintf("the fresh start failed (%v), and the previous session could not resume (%v)", startErr, err), nil)
		}
		return "", refusal(proto.CodeClearFailed, "the fresh start failed and the previous session resumed in its terminal", nil)
	}
	if fresh.SessionID != p.id {
		n.state.setPane(p.id, "")
		if p.engine == "codex" {
			n.forgetCodexJoin(p.id)
			n.setCodexPending(p.id, nil)
		}
		n.carryTodo(ctx, h, ref, a)
		if launch, ok := h.(host.Launcher); ok && mark == p.id {
			n.markPersonaTab(ctx, launch, ref, fresh.SessionID)
		}
	} else {
		n.state.update(p.id, func(st *sessionState) bool {
			st.AutomaticCompacts, st.Compaction, st.IdleCompaction = nil, nil, nil
			st.AgyIdleUncompactable, st.AgyIdleCompacted = nil, nil
			return true
		})
		n.mu.Lock()
		delete(n.modes, p.id)
		n.mu.Unlock()
		if p.engine == agyAgent && p.execution.Effort != "" {
			st, _ := n.state.get(p.id)
			n.noteAgySwitch(p.id, "", "", cmp.Or(st.Model, p.execution.Model), p.execution.Effort, true)
		}
	}
	n.switches().setPending(p.id, nil)
	return fresh.SessionID, nil
}

func (n *Node) restoreClearedSession(ctx context.Context, p *sessionClearLaunch, a host.Agent, h host.Host, ref host.PaneRef, shells []string, dir string) error {
	ctx, cancel := switchStartCtx(ctx, a, h, ref, shells, dir, p.cwd)
	defer cancel()
	switch p.engine {
	case "codex":
		if isCodexWaitID(p.id) {
			// An empty Codex without a native thread has nothing to resume. Recreate its empty waiting row.
			ctx = context.WithValue(ctx, clearRestoreWaitKey{}, p.id)
			_, err := n.startOnce(ctx, p.cwd, p.launcher, "", "", a.WorkspaceID, p.mode, "", "", "", p.engine, p.execution)
			return err
		}
		launch, argv, err := n.codexResumeArgv(ctx, p.launcher, p.mode, p.cwd, p.execution)
		if err != nil {
			return err
		}
		argv = codexTaskArgs(argv, codexKeptTaskInstructions(p.previous))
		st := p.previous
		st.Cwd = p.cwd
		return n.resumeCodex(ctx, launch, p.id, st, argv, "", a.WorkspaceID, "")
	case agyAgent:
		n.panes.UnclearAgy(a.PaneID, p.agyCleared...) // rollback deliberately resumes the conversation that was excluded
		launch, err := n.launcherFor(h.Kind())
		if err != nil {
			return err
		}
		_, err = n.startWorkAgentWithResume(ctx, launch, p.cwd, p.launcher, agyAgent, p.execution.Model,
			p.execution.Effort, p.mode, "", a.WorkspaceID, "", p.agyConversation)
		n.state.putBack(p.id, p.previous, p.previous.Launcher != "")
		return err
	default:
		_, err := n.startOnce(ctx, p.cwd, p.launcher, "", p.id, a.WorkspaceID, p.mode, p.effort, "", "", p.engine, p.execution)
		n.state.putBack(p.id, p.previous, p.previous.Launcher != "")
		return err
	}
}

type clearRestoreWaitKey struct{}
