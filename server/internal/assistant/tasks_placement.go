package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const (
	machineFixed    = "fixed"
	machineFlexible = "flexible"
)

// Missing policies on older saved plans are fixed too: inferred intent cannot
// authorize moving work (and its local directory) to a different computer.
func (t *PlanTask) normalizeMachinePolicy() error {
	if t.MachinePolicy == "" {
		t.MachinePolicy = machineFixed
	}
	if t.MachinePolicy != machineFixed && t.MachinePolicy != machineFlexible {
		return fmt.Errorf("unknown machine_policy %q; use fixed or flexible", t.MachinePolicy)
	}
	if t.machineLocalWorkspace() {
		t.MachinePolicy = machineFixed
	}
	return nil
}

// A checkout selected explicitly or already allocated belongs to its computer. An inferred directory can be resolved again.
func (t *PlanTask) machineLocalWorkspace() bool {
	return t.inPane != "" || t.Start != nil && t.Start.State == remedying && t.Start.Pane != "" ||
		t.usesPreparedWorkspace() ||
		t.Workspace != nil && t.Workspace.Mode == workspaceExisting && !t.WorkspaceInferred ||
		t.WorkspaceResolved != nil && (t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused)
}

func (t *PlanTask) canReroute() bool {
	return t.MachinePolicy == machineFlexible && !t.machineLocalWorkspace()
}

func (s *Service) taskRerouteWorkspace(ctx context.Context, task PlanTask, from, alt Device) bool {
	p := placementOf(ctx)
	if key, args, err := s.machineMatchesPlacementConstraintsWith(ctx, task, alt, true); err != nil {
		p.hit(alt.ID, key, args)
		return false
	}
	if task.scratchWorkspace() {
		if !alt.ScratchWorkspace {
			p.hit(alt.ID, "scratch_unsupported", nil)
		}
		return alt.ScratchWorkspace
	}
	if task.Cwd == "" || task.backendWorkspace() {
		return true
	}
	cwd := models.Rehome(task.Cwd, from, alt)
	if strings.HasPrefix(cwd, "~") && alt.Home == "" {
		p.hit(alt.ID, "directory_unknown", nil)
		return false
	}
	cwd = proto.ExpandHome(cwd, alt.Home)
	if assistantWorkspace(alt, cwd) {
		p.hit(alt.ID, "assistant_workspace", nil)
		return false
	}
	return s.taskDirectoryExists(ctx, alt.ID, cwd)
}

// placeTask names t's machine by its id and makes ~ in its directory that machine's home; false: no such machine.
func (s *Service) placeTask(ctx context.Context, t *PlanTask) bool {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return false
	}
	t.Machine = m.ID
	t.Cwd = proto.ExpandHome(t.Cwd, m.Home)
	return true
}

// healthyPlace moves t off a machine where its launcher failed its health check, to one where it works and the directory exists
// (launcher_health_check.go); its why says so. False: it stays.
func (s *Service) healthyPlace(ctx context.Context, t *PlanTask) bool {
	if !t.canReroute() {
		return false
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return false
	}
	launcher := s.models().StartLauncher(ctx, t.Launcher)
	suitable := func(alt Device) bool { return s.taskRerouteWorkspace(ctx, *t, m, alt) }
	var alt Device
	var note string
	var moved bool
	if t.tierChoice != nil && t.tierChoice.QuotaBlocked {
		alt, moved = s.models().HealthyMachine(ctx, launcher, m.ID, func(alt Device) bool {
			return s.models().TaskQuotaCheck(ctx, alt.ID, launcher, t.Model).Available && suitable(alt)
		})
		if moved {
			note = s.models().QuotaMachineDetourNote(ctx, m, alt, t.tierChoice)
			if t.Dispatch != nil {
				t.Dispatch.QuotaNote = note
			}
		}
	} else {
		alt, note, moved = s.models().HealthDetour(ctx, m, launcher, suitable)
	}
	t.noteWhy(note)
	if moved {
		// Keep the machine the task was first placed on across repeated moves; each move refreshes the landing and the
		// health-check reason. Names, not ids, go on the card/receipt (#2271).
		if t.Reroute == nil {
			t.Reroute = &PlanReroute{FromMachine: firstNonEmpty(m.Name, m.ID)}
		}
		reroute := *t.Reroute
		t.Reroute = &reroute
		t.Reroute.ToMachine = firstNonEmpty(alt.Name, alt.ID)
		t.Reroute.Reason = note
		if t.scratchWorkspace() {
			t.Machine, t.Cwd, t.WorkspaceResolved = alt.ID, "", nil
		} else {
			t.Machine, t.Cwd = alt.ID, models.Rehome(t.Cwd, m, alt)
		}
	}
	return moved
}

// noteWhy adds note to t's why (once), in brackets after the assistant's reason: the card shows it.
func (t *PlanTask) noteWhy(note string) {
	if note != "" && !strings.Contains(t.Why, note) {
		t.Why = strings.TrimSpace(t.Why + " (" + note + ")")
	}
}

// fitTaskLauncher holds t's resolved launcher (params, resolveStart's) to what m has (fitLauncher): a default m lacks
// is swapped for one it has, which t then names, without a tier that no longer applies, and its why says so. An
// explicit tier (or a policy preset) whose launcher m lacks is refused there instead, with no swap and no start
// (#12032). It also reports what the resolved launcher runs (startAgent: its agent type, and whether it runs with
// Allow all), using the same launcher list rather than another probe. A read-only task whose launcher has no read-only
// mode is refused here (readonlyLauncherRefusal), when it is planned and again before it starts.
func checkAliasAgent(aliases proto.ModelAliases, agent models.StartAgent) error {
	if len(aliases) > 0 && agent.Agent != "" && agent.Agent != "claude" {
		return fmt.Errorf("model_aliases require a Claude Code terminal launcher")
	}
	return nil
}

func (s *Service) fitTaskLauncher(ctx context.Context, t *PlanTask, m Device, own models.StartPick, params map[string]any) (models.StartAgent, error) {
	str := func(k string) string { v, _ := params[k].(string); return strings.TrimSpace(v) }
	var defs *assistantwire.LaunchDefaultsInput
	if !own.ExplicitLauncher() && str("launcher") != "" {
		defs = &assistantwire.LaunchDefaultsInput{Launcher: str("launcher"), Model: str("model"), Effort: str("effort"), Speed: str("speed"), Capability: str("permission_mode")}
	}
	var agent models.StartAgent
	resolved, _, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: m.ID, Pool: t.Pool, Workdir: cmp.Or(t.Cwd, str("cwd")), Host: cmp.Or(t.Host, str("host")),
			Preset: cmp.Or(own.Tier, t.Tier), Runtime: t.Runtime, Channel: t.Channel, Launcher: own.Launcher,
			Model: own.Model, Effort: own.Effort, Speed: own.Speed, Capability: t.Capability,
			LegacyPermissionMode: own.Permission, ReadonlyWork: t.Readonly, Todo: t.TodoID,
		},
		DraftFn: launchadapt.DraftFromTaskPlan, Target: &m, OutAgent: &agent, SpaceDefaults: defs, TaskDispatch: true,
		SkipModelDefaults: defs != nil || t.LauncherDefaultModel, RequireLauncher: t.Pool != "" || params["require_launcher"] == true,
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil {
		return models.StartAgent{}, err
	}
	cp := resolved
	t.Resolved = &cp
	s.models().ApplyResolvedToParams(ctx, resolved, params)
	if err := checkAliasAgent(t.ModelAliases, agent); err != nil {
		return agent, err
	}
	t.noteWhy(models.FormatLaunchNotices(resolved, s.lang(ctx)))
	t.Launcher, t.Model, t.Effort, t.Speed = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort, resolved.Speed
	return agent, nil
}

// readonlyLaunchersOn are the launchers of m a read-only task can start on, as its picker lists them (plain claude
// when m has Claude Code, its own, hub.json's and the managed ones): Antigravity companion, Claude Code, or Codex,
// ordered agy > Claude > Codex. Only plain claude when the list can't be read and m has Claude Code; none otherwise.
func (s *Service) readonlyLaunchersOn(ctx context.Context, m Device) []string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := s.models().PickerLaunchers(cctx, m.ID)
	if err != nil && m.ClaudeVersion != "" {
		return []string{"claude"}
	}
	var matched []ConfiguredLauncher
	seen := map[string]bool{}
	for _, l := range list {
		if l.Name == "" || seen[l.Name] {
			continue
		}
		if models.ReplacementReadonlyCompatible(l.Name, l.AgentType, l.Source) &&
			(l.AgentType == "claude" || l.AgentType == "codex" || (l.AgentType == "agy" && compat.Source(l.Source) == proto.HostAgy)) {
			seen[l.Name] = true
			matched = append(matched, l)
		}
	}
	models.SortReplacementOrder(matched, func(l ConfiguredLauncher) (string, string) {
		return l.Name, l.AgentType
	})
	names := make([]string, 0, len(matched))
	for _, l := range matched {
		names = append(names, l.Name)
	}
	return names
}

// taskDirectoryExists checks the mapped directory before a flexible task changes machines. Missing, denied or
// unreadable paths (including a node too old to answer fs.stat) keep that machine out of the detour. Concurrent
// identical checks coalesce in-flight, and positive confirmations are reused within the same logical placement
// decision (placementOf(ctx)); separate requests always re-check live so deleted directories are rejected immediately.
func (s *Service) taskDirectoryExists(ctx context.Context, machine, dir string) bool {
	status := s.taskDirectoryStatus(ctx, machine, dir)
	if status == "" {
		return true
	}
	placementOf(ctx).hit(machine, status, nil)
	return false
}

// taskDirectoryStatus returns an empty key for an existing directory, or the placement diagnostic for the probe.
func (s *Service) taskDirectoryStatus(ctx context.Context, machine, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	flightKey := taskDirCacheKey(machine, dir)
	cacheKey := ""
	if pl := placementOf(ctx); pl != nil && pl.ID != "" {
		cacheKey = pl.ID + "\x00" + flightKey
	}
	status, err := s.tasks.dirMeta.dirStatus.getOrFetch(
		ctx,
		s.taskMetaNow,
		flightKey,
		cacheKey,
		5*time.Second,
		func(status string) bool { return status == "" },
		nil,
		func(callCtx context.Context) (string, error) {
			var res struct {
				Stats []struct {
					Path             string `json:"path"`
					Kind             string `json:"kind"`
					MissingConfirmed bool   `json:"missing_confirmed"`
				} `json:"stats"`
			}
			if err := s.call(callCtx, machine, "fs.stat", map[string]any{"paths": []string{dir}}, &res); err != nil {
				return "", err
			}
			if len(res.Stats) == 1 && res.Stats[0].Path == dir {
				stat := res.Stats[0]
				switch {
				case stat.Kind == "dir":
					return "", nil
				case stat.Kind == "file", stat.Kind == "missing" && stat.MissingConfirmed:
					return "directory_missing", nil
				}
			}
			return "directory_unknown", nil
		},
	)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "node_rpc_timeout"
		}
		return "directory_unknown"
	}
	return status
}

// deferredTaskStart is the first input of a Companion session that answered Starting after defer_mcp. It is activated
// through the ordinary idempotent session.send path only after the task role and supervision relationship are linked.
type deferredTaskStart struct {
	text           string
	images         []proto.Image
	clientMsgID    string
	permissionMode string
}

// deferredTaskPrompt folds separate task_instructions and task_attachments into the first prompt sent by deferred
// Companion activation, matching node.startRuntime's immediate fallback order and keeping <attached_images> last.
func deferredTaskPrompt(prompt string, params map[string]any) string {
	instructions, _ := params["task_instructions"].(string)
	attachments, _ := params["task_attachments"].(string)
	return appendDeferredPromptSection(appendDeferredPromptSection(prompt, instructions), attachments)
}

func appendDeferredPromptSection(prompt, section string) string {
	if strings.TrimSpace(section) == "" {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return section
	}
	if i := strings.LastIndex(prompt, "\n\n<attached_images>"); i >= 0 && strings.HasSuffix(strings.TrimSpace(prompt), "</attached_images>") {
		return strings.TrimSpace(prompt[:i]) + "\n\n" + section + prompt[i:]
	}
	return strings.TrimSpace(prompt) + "\n\n" + section
}

// startTaskAgent starts the agent for t on its machine (another when its launcher does not work there: t says which)
// and answers the machine's id and the session's: the machine it reached is the one the agent is linked to (looking it
// up again after the start could find another, or none). A failed start counts against the launcher there.
func (s *Service) startTaskAgent(ctx context.Context, t *PlanTask, retry bool) (mid, sid string, err error) {
	shareDel := t.shareDelegation
	t.shareDelegation = nil
	if t.startAttempt != nil || t.reconnectReplay {
		policy := t.MachinePolicy
		t.MachinePolicy = machineFixed
		if t.startAttempt != nil {
			t.Machine = t.startAttempt.Machine
		}
		defer func() { t.MachinePolicy = policy }()
	}
	p := newPlacement(t.Machine, "enforce")
	if prev := t.Placement; prev != nil && prev.isPending() && (prev.TaskID == "" && t.Reroute != nil || prev.ReasonKey == placementReasonExtension || prev.ReasonKey == placementReasonFallback) {
		// Start on the landing shown on the plan card or chosen by automatic placement, retaining its audit evidence.
		if prev.ID != "" && (prev.ReasonKey == placementReasonExtension || prev.ReasonKey == placementReasonFallback) {
			p.ID = prev.ID
			if !prev.At.IsZero() {
				p.At = prev.At
			}
		}
		p.Requested, p.Target, p.ReasonKey, p.Reason = prev.Requested, firstNonEmpty(prev.Target, t.Machine), prev.ReasonKey, prev.Reason
		p.Candidates = prev.cloneCandidates()
	}
	p.TaskID = t.TodoID
	ctx = context.WithValue(ctx, placementKey{}, p)
	defer func() { s.finishPlanPlacement(ctx, p, t, mid, sid, err) }()
	t.startedAgent = ""
	t.deferredStart = nil
	if err := s.checkClaimedGatewayStart(ctx, *t); err != nil {
		return "", "", err
	}
	if err := s.checkRequestStart(ctx, *t); err != nil {
		return "", "", err
	}
	if err := s.checkTodoStartReadiness(ctx, *t); err != nil {
		return "", "", err
	}
	if (t.HandoffID != "" || t.HandoffOperationID != "") && (t.Permission != "" || t.Readonly) {
		t.preservePermission = true
	}
	t.normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
	settledPermission := t.Permission
	if err := t.normalizeMachinePolicy(); err != nil {
		return "", "", err
	}
	// What the task itself named, kept from its first try in this process. The task as stored never carries what a
	// tier, Model configuration › Agents or a start-defaults policy filled in (storedLaunch, #12618), so a task read
	// back from the store (task_retry, a remedy, a queued start, a retry from the card, a manager restart) names only
	// its own and is resolved again against the current defaults, except that a tier keeps the candidate the task's
	// previous Agent ran on (its Dispatch, below; candidate_keep.go, #14701).
	firstTry := t.callerPick == nil
	if t.callerPick == nil {
		own := t.launchPick()
		if t.CallerPermission != nil && !t.preservePermission {
			own.Permission = *t.CallerPermission // settled Permission is not the caller's choice on a read-back task
		}
		t.callerPick = &own
	}
	caller := *t.callerPick
	// Every later try starts from what the task named: what a policy filled in on an earlier try goes back first,
	// whichever rule fits now (start_defaults.go), so a rule that changed or no longer fits leaves nothing of the earlier one.
	// The first try keeps the raw input for validation.
	if !firstTry {
		if t.startFilled.Any() || !t.startNamed.Launcher {
			t.Launcher, t.Tier = caller.Launcher, caller.Tier
			t.Runtime, t.Channel = "", ""
		}
		if t.startFilled.Any() || !t.startNamed.NoModel {
			t.Model = caller.Model
		}
		if t.startFilled.Any() || !t.startNamed.Effort {
			t.Effort = caller.Effort
		}
		t.Speed = caller.Speed
		t.Permission, t.Ultracode, t.AgyMode = caller.Permission, models.CopyBool(caller.Ultracode), models.CopyString(caller.AgyMode)
		t.Resolved = nil
	}
	t.startFilled, t.startNamed = models.StartFill{}, models.StartNamed{}
	// A self-planning constraint applies only while a policy rule asks for it on this try.
	t.planFirst = false
	params := map[string]any{"model_source": planModelSource(*t), "launcher": t.Launcher, "model": t.Model, "effort": t.Effort, "speed": t.Speed, "tier": t.Tier}
	if len(t.ModelAliases) != 0 {
		params["model_aliases"] = t.ModelAliases
	}
	if t.Host != "" {
		params["host"] = t.Host // before the fit: an engine host's runtime runs its own launchers (#8140)
	}
	// The start-defaults policy: its preset goes in before the start is resolved, as if the task had named that tier;
	// its effort, ultracode and agy_mode after the launcher fit, and the goal (a rule's or the Codex default) after that.
	defaults, facts, withDefaults := s.taskStartDefaults(ctx, t)
	presetNote := ""
	if withDefaults {
		presetNote = s.applyStartPreset(ctx, t, caller, defaults, params)
	}
	if tier, _ := params["tier"].(string); strings.TrimSpace(tier) != "" {
		t.Tier = strings.TrimSpace(tier)
	}
	if t.startFilled.Preset {
		t.Resolved = nil
	}
	var keep *models.TierKeep
	if k := s.taskKeep(ctx, t); k != nil {
		prof, _, _ := s.models().ActiveModelProfile(ctx)
		if models.KeepsTier(prof, params, k.Prev) {
			if strings.TrimSpace(t.Tier) == "" {
				t.Tier = k.Prev.Tier
			}
			keep = k
		}
	}
	own := models.PickOf(params)
	var m Device
	var resolved assistantwire.ResolvedLaunchWire
	var tierPickRes *models.TierPick
	var fit models.StartAgent
	defer func() {
		if err != nil && t.admissionRelease != nil {
			t.admissionRelease()
			t.admissionRelease, t.admissionClaimMachine = nil, ""
		}
	}()
	placedEarly := t.Tier == "" && !t.canReroute() && t.Machine != ""
	if placedEarly {
		if m, err = s.placePlanStart(ctx, t, own, params, retry); err != nil {
			return "", "", err
		}
		resolved, tierPickRes, fit, _, err = s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, keep, &m)
	} else {
		resolved, tierPickRes, fit, _, err = s.resolvePlanTask(ctx, t, launchadapt.DraftFromTaskPlan, keep)
	}
	if err != nil {
		return "", "", err
	}
	s.models().ApplyResolvedToParams(ctx, resolved, params)
	t.Dispatch, t.tierChoice = nil, tierPickRes
	if tierPickRes != nil && !tierPickRes.Bypass {
		if t.startFilled.Preset {
			if tierPickRes.Args == nil {
				tierPickRes.Args = map[string]any{}
			}
			tierPickRes.Args[models.DispatchPresetArg] = true
		}
		t.Dispatch = tierPickRes.Dispatch()
		if keep != nil && keep.Prev.Launcher == t.Dispatch.Launcher && keep.Prev.Model == t.Dispatch.Model {
			t.Dispatch.Failed = keep.Prev.Failed
		}
		defer func() {
			if err != nil && failedStart(err) {
				t.Dispatch.Failed++
			}
			if err == nil && sid != "" {
				row := models.ModelRoutingOf(*tierPickRes, mid)
				row.TodoID, row.PlanID, row.TaskIndex, row.SessionID = t.TodoID, t.planID, t.planIndex, sid
				s.models().RecordModelRouting(ctx, row)
			}
		}()
	}
	if t.defaulted || t.Launcher == "" {
		own.Launcher, t.defaulted = "", true
	}
	t.Launcher, t.Model, t.Effort, t.Speed = cmp.Or(resolved.LegacyLauncher, resolved.Runtime), resolved.EffectiveModel(), resolved.Effort, resolved.Speed
	if notice := models.FormatLaunchNotices(resolved, s.lang(ctx)); notice != "" {
		t.noteWhy(notice)
		if !t.startFilled.Preset && resolved.SwappedLauncher() {
			t.startNamed.Launcher, t.startNamed.NoModel = true, resolved.EffectiveModel() == ""
		}
	}
	if !placedEarly {
		if m, err = s.placePlanStart(ctx, t, own, params, retry); err != nil {
			return "", "", err
		}
	}
	if (t.startAttempt != nil || t.reconnectReplay) && !s.supportsStartIdempotency(m) {
		return "", "", &rpc.Error{Code: proto.CodeNodeOutdated, Message: i18n.T(s.lang(ctx), "assistant-tasks.start_replay_requires_update")}
	}
	if t.reconnectReplay {
		if todo, ok := s.todoNow(t.TodoID); !ok || !todoWaitsForStart(todo, t.Queue.QueuedAt) {
			return "", "", db.ErrTodoCompleted
		}
	}
	rerouted := m.ID != string(resolved.Machine)
	if tierPickRes != nil {
		if rerouted {
			if t.Dispatch != nil && t.Dispatch.QuotaNote == tierPickRes.QuotaNote {
				t.Dispatch.QuotaNote = "" // the estimate belongs to the original computer
			}
		} else if tierPickRes.QuotaBlocked {
			return "", "", errors.New(tierPickRes.QuotaNote)
		}
	}
	if t.Parent != "" && params["host"] == nil && s.taskWorktreeKind(ctx, t) == proto.EngineOrca {
		params["host"] = proto.EngineOrca
	}
	// If placement rerouted to a different computer, re-resolve on m.ID and verify explicit choices did not drift.
	if rerouted {
		if t.Host == "" && resolved.Host == "companion" {
			delete(params, "host") // the new computer must advertise support for this launcher independently
		}
		fit, err = s.fitTaskLauncher(ctx, t, m, own, params)
		if err != nil {
			return "", "", err
		}
		if t.Resolved != nil {
			resolved = *t.Resolved
		}
	}
	// Explicit launchers can bypass a tier, and placement may have changed the
	// machine or the effective model after the tier was judged.
	checkFinalQuota := rerouted
	if tierPickRes != nil {
		checkedModel := cmp.Or(tierPickRes.ResolvedModel, tierPickRes.Tier.Model)
		checkFinalQuota = rerouted || tierPickRes.Tier.Launcher != t.Launcher || checkedModel != t.Model
	}
	if checkFinalQuota && t.Launcher != "" {
		if block := s.models().TaskQuotaBlock(ctx, m.ID, t.Launcher, t.Model); block != nil {
			return "", "", errors.New(block.QuotaNote)
		}
	}
	if err := checkHostLauncher(params, fit); err != nil {
		return "", "", err
	}
	// An agy task that names no host starts on the computer's Antigravity companion where that runs its launcher
	// (start_host.go, #13447); a retry in a pane an earlier try opened, or a prepared backend workspace, stays as it was.
	companion := false
	if t.inPane != "" || t.backendWorkspace() {
		if t.Host == "" && resolved.Host == "companion" {
			delete(params, "host")
		}
	} else if t.Host == "" && resolved.Host == "companion" {
		params["host"], companion = proto.HostAgy, true
	}
	if t.CallerPermission != nil && !t.preservePermission {
		keepSettled := false
		if retry && settledPermission != "" && *t.CallerPermission == "" && t.RetryFromAgent != "" {
			// The failed agent kind is durable evidence; launcher names can change meaning across queued reroutes.
			keepSettled = t.RetryFromAgent == fit.Agent && !t.RetryFromAllowAll
		}
		if keepSettled {
			t.Permission = settledPermission
		} else {
			t.Permission = *t.CallerPermission // a different runtime settles from the caller's value, not an earlier try's mode
			t.normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
		}
	}
	if t.CallerPermission != nil && strings.TrimSpace(*t.CallerPermission) != "" && !t.Readonly {
		// X3/G20: an explicit WRITABLE caller mode survives the allow-all absorption seam. Read-only tasks keep
		// the deliberate readonly-ceiling normalization plus the Claude/Codex Allow-all delivery promotion in the
		// settlement switch below (G19 already refuses prompt-only runtimes such as agy at resolution).
		t.preservePermission = true
	}
	t.Model = resolved.EffectiveModel()
	configuredMode := resolved.ConfiguredLegacyMode()
	delete(params, "permission_mode")
	if !t.preservePermission {
		switch {
		case t.Readonly:
			// Allow all and the first message's constraint, as for Claude Code: agy's ACP plan mode prompts on every
			// Bash call (including read-only inspection commands), stalling autonomous tasks. Codex keeps plan.
			// G19 refuses prompt-only runtimes such as agy at resolution before the start reaches this seam.
			if fit.AllowAll() {
				t.Permission = "bypassPermissions"
			}
		case configuredMode != "" && fit.SupportsPermissionMode(configuredMode):
			if t.Permission == "" {
				t.Permission = configuredMode
			}
		case fit.AllowAllOver(t.Permission):
			t.Permission = "bypassPermissions"
		}
	}
	modes := models.StartTakesModes(fit.Agent)
	if !t.preservePermission && t.CallerPermission != nil && t.Permission == "" && modes {
		t.Permission = s.taskPermission(ctx, t.Machine, nil)
	}
	if !models.StartTakesEffort(fit.Agent) {
		delete(params, "effort")
		t.Effort = ""
	}
	if withDefaults { // only what the task left open, after the fit, which may itself have filled some in
		s.applyStartExtras(ctx, t, caller, facts, defaults, fit.Agent, params, presetNote)
	}
	// The goal: a rule's, else the Codex default for a task with criteria (startGoalSource); the default is not sent
	// where the node is known to refuse it, and its refusal elsewhere is only logged (below).
	defaultGoal := s.applyStartGoal(t, defaults, withDefaults, fit.Agent, defaultGoalRefusedOn(m, params, fit), params)
	if t.MachinePolicy == machineFixed || (t.Tier != "" && !t.startFilled.Preset) {
		// Only an actual terminal start can recheck a repaired terminal shell.
		// An explicit retry keeps that existing recovery path on the fixed target;
		// login-shell checks and authentication gates are not bypassed.
		// A failing record is probed once on the spot first, as a detour does: periodic checks may be off, and a
		// record a fix made stale would otherwise refuse this machine until someone rechecked by hand.
		launcher := s.models().StartLauncher(ctx, t.Launcher)
		r, bad := s.models().LauncherUnusableNow(ctx, m.ID, launcher)
		if bad && r.Kind == models.ErrKindUsageLimit && tierPickRes != nil {
			available, _, _ := s.models().AvailabilityOn(m.ID).Check(ctx, launcher)
			bad = !available
		}
		// The hub's own retry of a passing failure (start_auto_retry.go) is not refused by the timeout record that
		// failure itself just left.
		if bad && !(retry && r.Kind == models.ErrKindNotInTerminal) && !(t.autoRetrying && r.Kind == models.ErrKindTimeout) {
			return "", "", i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{
				"machine": m.ID, "launcher": t.Launcher, "reason": r.Error,
			})
		}
	}
	if _, blocked := s.models().ModelQuotaUnavailable(ctx, m.ID, t.Launcher, t.Model); blocked {
		return "", "", i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": t.Model})
	}
	if err := s.checkRequestStart(ctx, *t); err != nil {
		return "", "", err
	}
	if err := s.admitTaskWorkspace(ctx, t); err != nil {
		return "", "", err
	}
	if t.usesPreparedWorkspace() {
		defer func() {
			if err != nil && !startResultUnknown(err) {
				s.releaseUnusedBackendStart(ctx, t)
			}
		}()
	}
	if t.rememberKind { // "start these directly": the machine and repository that run, now that admission fixed them
		t.rememberKind = false
		s.trustKinds(ctx, []PlanTask{*t})
	}
	if t.grantSchedule != "" { // "let this scheduled task start these": the same kind, the schedule's own (#8045)
		id := t.grantSchedule
		t.grantSchedule = ""
		s.grantScheduleKind(ctx, id, *t)
	}
	effectiveAgyMode := ""
	if t.AgyMode != nil {
		effectiveAgyMode = strings.TrimSpace(*t.AgyMode)
	}
	if facts.Guest || facts.Origin == OriginInbox {
		if effectiveAgyMode != "" {
			s.logf("task %s: agy_mode %q blocked (%s)", t.TodoID, effectiveAgyMode, agyRestrictionLabel(facts.Origin, facts.Guest))
		}
		effectiveAgyMode = ""
	}
	prompt := agentprompt.ApplyAgyMode(fit.Agent, effectiveAgyMode, t.Prompt)
	if t.HandoffID != "" {
		handoff, err := s.getTodoContextHandoff(ctx, t.HandoffID)
		if err != nil {
			return "", "", err
		}
		if handoff == nil || handoff.TodoID != t.TodoID {
			return "", "", errors.New("the saved handoff for this to-do is unavailable")
		}
		if err := checkHandoffBrief(t, *handoff); err != nil {
			return "", "", err
		}
		prompt = agentprompt.WithContext(fit.Agent, prompt, strings.TrimSpace(handoff.Summary))
		if !retry {
			params["op_id"] = handoff.ID
		}
	}
	if t.usesPreparedWorkspace() && len(t.WorkspaceResolved.Repositories) > 0 {
		rows, err := json.Marshal(t.WorkspaceResolved.Repositories)
		if err != nil {
			return "", "", err
		}
		prompt += "\n\n" + prompts.RenderWorkspaceRepositories(string(rows), answerLanguage(s.hello(ctx).Locale))
	}
	slim := t.Role != roleLeader && s.promptWorkerSlimOn(ctx)
	current, ok := s.todoNow(t.TodoID)
	investigation := t.MultiIssueReport || ok && current.Supervision != nil && current.Supervision.Investigation != nil
	var rules []string
	if investigation && !slim {
		rules = append(rules, prompts.RenderTaskInvestigation())
	}
	if strings.TrimSpace(t.Context) != "" {
		prompt += "\n\n" + t.Context
	}
	if t.Continues != "" && !slim {
		prompt += "\n\n" + prompts.RenderTaskContinuation(prompts.TaskContinuation{TodoID: t.Continues, Readonly: t.Readonly})
	}
	if t.Readonly {
		prompt += "\n\n" + prompts.RenderReadonlyTaskConstraint(answerLanguage(s.hello(ctx).Locale))
	}
	if t.planFirst && !slim {
		prompt += "\n\n" + prompts.RenderPlanFirstTaskConstraint()
	}
	language := answerLanguage(s.hello(ctx).Locale)
	var entry prompts.TaskHandoff // none verified: no to-do
	if t.TodoID != "" {
		entry = s.taskEntry(ctx, m.ID, fit)
	}
	entry.Readonly = t.Readonly
	criteria := t.DoneWhen
	if t.Role != roleLeader {
		criteria = workerPromptCriteria(t)
	}
	if slim {
		if len(t.DoneWhen) > 0 {
			prompt += "\n\n" + prompts.RenderSlimTaskDoneWhen(criteria, language)
		}
		entry.Language = language
		rules = append(rules, prompts.RenderSlimTaskHandoff(prompts.SlimTaskHandoff{
			TaskHandoff: entry, HasTodo: t.TodoID != "", UnderLeader: t.Parent != "",
			Continues: t.Continues, Investigation: investigation, PlanFirst: t.planFirst,
		}))
	} else {
		if len(t.DoneWhen) > 0 { // what the supervisor will check (supervise.go)
			prompt += "\n\n" + prompts.RenderTaskDoneWhen(criteria)
		}
		if t.TodoID != "" {
			rules = append(rules, prompts.RenderTaskHandoff(entry))
		}
		switch {
		case t.Role == roleLeader: // the leader uses the same verified entry as the handoff note above
			rules = append(rules, prompts.RenderTaskLeader(prompts.TaskLeader{Terminal: entry.Terminal()}))
		case t.Parent != "":
			rules = append(rules, prompts.RenderTaskWorker())
		}
	}
	// Keep the attachment syntax available even when the task does not explicitly ask for a file (#10511).
	if slim {
		rules = append(rules, slimWorkerTaskFiles(t, language))
	} else {
		rules = append(rules, prompts.RenderTaskFiles(language))
	}
	contract, _ := s.briefOfTodo(t.TodoID)
	if t.Brief != nil {
		contract = *t.Brief
	}
	delivery := !t.Readonly && s.deliveryGateForMode(ctx, contract.CompletionModeNow) == deliveryGateLive
	if delivery {
		rules = append(rules, prompts.RenderTaskDelivery(string(s.lang(ctx))))
	}
	brief := s.closeoutBrief(ctx, m.ID, delivery)
	if brief != "" {
		rules = append(rules, brief)
	}
	// The project background, and the decisions of the todo and its continuation ancestors (a task started again may
	// have some), follow the assignment; they remain user context, never framework policy. Direction notes are prompt
	// context, separate from the main supervision ledger (#10623, #5732). SkipProjectMemory leaves out the project and
	// direction context, including extra workspace repositories; the to-do's own decisions still follow.
	direction := s.taskDirectionOf(ctx, t)
	background := ""
	if !t.SkipProjectMemory {
		background = s.projectHandoffContextForTodo(ctx, m.ID, t.Cwd, direction, s.todoForPlanContext(t))
	}
	var repoPaths []string
	if t.usesPreparedWorkspace() {
		for _, repo := range t.WorkspaceResolved.Repositories {
			if repo.AbsolutePath == t.Cwd {
				continue
			}
			repoPaths = append(repoPaths, repo.AbsolutePath)
			if !t.SkipProjectMemory {
				if info := s.projectHandoffContext(ctx, m.ID, repo.AbsolutePath, direction); info != "" {
					background = strings.TrimSpace(background + "\n\n" + repo.AbsolutePath + "\n" + info)
				}
			}
		}
	}
	if decisions := s.todoHandoffDecisionsContext(ctx, t.TodoID); decisions != "" {
		background = strings.TrimSpace(background + "\n\n" + decisions)
	}
	// The memory entries the task needs (memory_handoff.go, scene 3): general ones its words bear on, sensitive ones
	// only after the owner confirmed a plan whose words carry their categories. The brief notes which went only once
	// this start went through: a failure below, or a fallback to another computer, carried nothing from here.
	if memory, carried := s.handOffMemoryContext(ctx, *t, m.ID); memory != "" {
		background = strings.TrimSpace(background + "\n\n" + memory)
		noteCtx, todoID := context.WithoutCancel(ctx), t.TodoID
		defer func() {
			if err == nil && sid != "" {
				s.noteHandOffMemory(noteCtx, todoID, carried)
			}
		}()
	}
	if background != "" {
		prompt += "\n\n" + background
	}
	if len(rules) > 0 {
		framework := strings.Join(rules, "\n\n")
		if m.TaskInstructions {
			params["task_instructions"] = framework
		} else {
			prompt += "\n\n" + framework // old nodes must receive every required rule
		}
	}
	prompt, err = s.withStandingAuthorizations(ctx, m.ID, t.Cwd, prompt, repoPaths...)
	if err != nil {
		return "", "", err
	}
	// The user's attachments end it, copied here when this is not the assistant's computer (#2437): last, so the
	// pictures' <attached_images> block ends the message as it does one sent straight to an agent.
	if len(t.Attachments)+len(t.Mentioned) > 0 {
		handed := s.handAttachments(ctx, t.AttachFrom, m.ID, t.Attachments, t.Mentioned)
		prompt = withAttachments(prompt, handed)
		if params["task_instructions"] != nil && handed.text() != "" {
			params["task_attachments"] = handed.text()
			prompt = strings.TrimSuffix(prompt, "\n\n"+handed.text())
		}
	}
	// A to-do's stored pictures go with every start for it, as they go with the app's manual handoffs (#11084).
	// The node decodes them on this machine; any pictures the owner attached to this turn stay in the prompt too.
	if t.TodoID != "" {
		if current, ok := s.todoNow(t.TodoID); ok && len(current.Images) > 0 {
			rows, err := s.todoImageContents(ctx, current)
			if err != nil {
				return "", "", err
			}
			params["images"] = todoProtoImages(rows)
		}
	}
	params["cwd"], params["prompt"], params["tab_name"] = t.Cwd, prompt, localTabName(t.Title)
	if t.WaitInputID != "" {
		params["client_msg_id"] = t.WaitInputID
	}
	if w := t.WorkspaceResolved; w != nil && w.WorkspaceID != "" {
		params["workspace_id"] = w.WorkspaceID
		if w.Created || w.Reused {
			params["reopen_worktree_workspace"] = true
		}
	}
	ctx, unlockTaskSpace, err := s.withTaskSpaceStart(ctx, *t, m, params)
	if err != nil {
		return "", "", err
	}
	defer unlockTaskSpace()
	if t.Model != "" {
		params["model"] = t.Model
	}
	if modes {
		mode := t.Permission
		if mode == "" { // a plan saved before task_plan settled it, or a task started another way (tasks_permission.go)
			if fit.AllowAll() {
				mode = "bypassPermissions"
			} else {
				mode = s.taskPermission(ctx, m.ID, nil)
			}
		}
		params["permission_mode"] = mode
	} // else none, plan included: a read-only task's first message carries the constraint (above)
	if t.Ultracode != nil && *t.Ultracode {
		params["ultracode"] = true
	}
	if t.inPane != "" { // a retry in the tab an earlier try did not start in (start_remedy.go)
		params["in_pane"] = t.inPane
	}
	var res struct {
		Session  proto.Session            `json:"session"`
		Terminal *devicewire.TaskTerminal `json:"task_terminal,omitempty"`
		// What an engine that runs only its own launchers ran in place of what was asked (#8140).
		Instead *proto.StartInstead `json:"instead"`
	}
	picked, _ := params["launcher"].(string)
	if t.canWaitForReconnect() && (t.startAttempt != nil || t.StartOpID == "" && s.supportsStartIdempotency(m)) {
		if err := s.ensureStartAttempt(ctx, t, m.ID); err != nil {
			return "", "", err
		}
		params["idempotency_key"] = t.startAttempt.Key
		params["op_id"] = t.StartOpID // older managers can still reconcile this launch
	}
	t.TerminalTarget = taskTerminalTarget{}
	terminalToken := ""
	if t.CloseTabOnAccept && !retry && t.inPane == "" {
		if t.startAttempt != nil {
			terminalToken = t.startAttempt.TerminalToken
		} else {
			terminalToken = newStartSessionID()
		}
		params["task_terminal_token"] = terminalToken
	}
	// Remember the sessions already there, so a start whose answer never comes back can adopt only the session it
	// created (the same reconciliation agent_start gets, tools.go): a slow link can leave the node building the tab
	// after the hub's wait ends (#6540). Capture once per start lifecycle so automatic retries still recognize a late
	// session created by the first timed-out attempt (#21106). Its own short bound keeps a slow list out of the wait.
	if t.startAttemptAt.IsZero() {
		t.startAttemptAt = time.Now().UTC()
	}
	knownIDs := t.preStartSessionIDs
	if knownIDs == nil {
		lctx, lcancel := context.WithTimeout(ctx, agentStartListTimeout)
		knownIDs = s.knownSessionIDs(lctx, m.ID)
		lcancel()
		t.preStartSessionIDs = knownIDs
	}
	// Assign a durable op_id before dispatching session.start so retries and manual task_retry can reconcile via
	// start.status(op_id) and node-side beginStartOp deduplication (#21106).
	if _, hasOp := params["op_id"]; !hasOp && t.TodoID != "" && t.startAttempt == nil {
		if t.StartOpID == "" {
			t.StartOpID = "op_" + randomHex(12)
			if t.planID != "" {
				pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
				if saveErr := s.patchPlanTask(pctx, t.planID, t.planIndex, func(pt *PlanTask) {
					if pt.TodoID == t.TodoID && pt.StartOpID == "" {
						pt.StartOpID = t.StartOpID
					}
				}); saveErr != nil {
					s.logf("task %s: save start_op_id: %v", t.TodoID, saveErr)
				}
				pcancel()
			}
		}
		params["op_id"] = t.StartOpID
	}
	if t.TodoID != "" && s.supportsTodoCreationID(m) {
		params["todo_creation_id"] = t.TodoID
	}
	if t.TodoID != "" && t.hasDedicatedTaskWorkspace() {
		params["exclusive_workspace"] = true
	}
	// Name the session ourselves for a Claude start, so an unanswered start is reconciled by this exact id: two
	// workspace-none tasks share a directory and would otherwise be able to adopt each other's sessions. Agents that
	// pick their own ids keep the heuristic fallback with its open-todo exclusion (session_adopt.go).
	expectID := ""
	if s.models().LauncherAgent(ctx, m.ID, s.models().StartLauncher(ctx, picked)) == "claude" {
		expectID = newStartSessionID()
		params["session_id"] = expectID
	}
	s.setPlanThen(ctx, m.ID, params)
	deferredImages, _ := params["images"].([]proto.Image)
	deferredText := deferredTaskPrompt(prompt, params)
	companionTarget := t.inPane == "" && !t.backendWorkspace() && params["host"] == proto.HostAgy
	// A role-bearing Companion start must not attach MCP before linkPlanAgent can answer its identity-scoped tools/list.
	// The real ACP id comes back first; only a Companion that actually answers Starting is activated after the link.
	if companionTarget && (t.Role == roleLeader || t.Parent != "") && (deferredText != "" || len(deferredImages) > 0) {
		params["defer_mcp"] = true
		if id, _ := params["client_msg_id"].(string); id == "" {
			if t.startAttempt != nil {
				params["client_msg_id"] = "task-start:" + string(t.startAttempt.Key)
			} else {
				params["client_msg_id"] = "task-start:" + newStartSessionID()
			}
		}
	}
	noteDeferredStart := func(session proto.Session) {
		if params["defer_mcp"] != true || !session.Starting {
			return
		}
		clientMsgID, _ := params["client_msg_id"].(string)
		permMode, _ := params["permission_mode"].(string)
		t.deferredStart = &deferredTaskStart{text: deferredText, images: append([]proto.Image(nil), deferredImages...), clientMsgID: clientMsgID, permissionMode: permMode}
	}
	callNode := func() error {
		if err := s.checkContinuationScope(t); err != nil {
			return err
		}
		if err := s.checkRequestStart(ctx, *t); err != nil {
			return err
		}
		if err := s.checkClaimedGatewayStart(ctx, *t); err != nil {
			return err
		}
		if err := s.checkTodoDispatch(ctx, *t); err != nil {
			return err
		}
		if t.reconnectReplay {
			if err := s.checkReconnectTodo(ctx, *t); err != nil {
				return err
			}
		}
		bindCtx := context.WithValue(ctx, placementBindKey{}, p)
		if req, ok := sharedelegation.ConsumeTaskDelegation(&shareDel, &s.humanSent.planGrants, t.planID, t.planIndex, t.TodoID, retry, t.reconnectReplay, s.supportsTodoCreationID(m)); ok {
			bindCtx = devicewire.WithShareDelegation(bindCtx, req)
		}
		if !t.usesPreparedWorkspace() {
			if t.launchAttempted != nil {
				t.launchAttempted.Store(true)
			}
			return s.call(bindCtx, m.ID, DeviceSessionStart, params, &res)
		}
		return s.startBackendTask(bindCtx, t, params, &res)
	}
	start := func() error { return s.startWithCodexRouteNotice(ctx, t.TodoID, fit.Agent, params, callNode) }
	sentAt := time.Now()
	err = start()
	// Extras the agent it landed on cannot have (ultracode #3596, a start goal: start_defaults.go) are each dropped
	// once, in whatever order the node refuses them; both refusals come before anything starts.
	var skipped string
	var refused bool
	for range 3 {
		if reason, no := s.goalRefusal(err, params); no {
			delete(params, "goal")
			s.logf("task %s: start: %s; starting without a goal", t.TodoID, reason)
			if !defaultGoal { // a goal the owner never asked for is no news on the task's card
				t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_goal_skipped", i18n.Args{"reason": reason}))
			}
			err = start()
			continue
		}
		if reason, no := s.ultracodeRefusal(ctx, err, params); no {
			skipped, refused = reason, true
			delete(params, "ultracode")
			s.logf("task %s: start: %s; starting without ultracode", t.TodoID, skipped)
			err = start()
			continue
		}
		// The companion the hub picked went away before the start reached it: nothing ran, and the start goes to the
		// computer's default host instead (a pane), never for a read-only task, which does not fall back to a pane.
		if companionAway(err, companion) && !t.Readonly {
			companion = false
			delete(params, "host")
			delete(params, "defer_mcp")
			s.logf("task %s: start: the Antigravity companion is not connected on %s; starting in its default host", t.TodoID, m.ID)
			if err := s.checkContinuationScope(t); err != nil {
				return "", "", err
			}
			if err := s.checkRequestStart(ctx, *t); err != nil {
				return "", "", err
			}
			err = start()
			continue
		}
		break
	}
	if err == nil && res.Session.SessionID != "" {
		s.recordCustodyResolvedLaunch(ctx, m.ID, res.Session.SessionID, resolved, launchCustodyMeta{
			ParentKind: db.CustodyParentConversation, ParentSession: t.Supervisor, Origin: "task_plan", TodoID: t.TodoID,
		})
	}
	if err != nil {
		var stateErr *gatewayQueueStateError
		var blocked *todoStartBlocked
		if err == errGatewayTaskHandled || errors.As(err, &stateErr) || errors.As(err, &blocked) {
			return "", "", err
		}
		s.models().RecordStartFailure(ctx, m.ID, s.models().StartLauncher(ctx, picked), err)
		if t.startAttempt != nil && (startAttemptUnconfirmed(err) || s.reconnectStartError(ctx, *t, err)) {
			return "", "", err // only replay the saved key on its original computer
		}
		if refusedWith(err, proto.CodeWorkspaceSessionActive) && t.hasDedicatedTaskWorkspace() {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
			rm, rsid, found, _, _ := s.startedMeanwhile(rctx, *t)
			rcancel()
			if found && rsid != "" {
				s.logf("task %s: workspace already holds late session %s/%s; adopting instead of failing", t.TodoID, rm, rsid)
				sess, _ := s.session(context.WithoutCancel(ctx), rm, rsid)
				t.startedAgent = cmp.Or(sess.Agent, fit.Snapshot)
				noteDeferredStart(sess)
				s.nameAgentTabLater(agentTabNameStart(rm, sess, params["tab_name"].(string), t.Title))
				return rm, rsid, nil
			}
		}
		if startResultUnknown(err) {
			if opID := cmp.Or(t.StartOpID, t.HandoffID); opID != "" {
				qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
				st, ok := s.queryStartOpStatus(qctx, m.ID, opID)
				qcancel()
				if ok {
					switch st.State {
					case proto.StartStatusStarted:
						if rsid := strings.TrimSpace(st.SessionID.String()); rsid != "" {
							if linked, lok := s.openTodoSessionIDs(context.WithoutCancel(ctx), m.ID); lok && !linked[rsid] {
								s.logf("task %s: start.status(%s) confirmed session %s/%s; adopting", t.TodoID, opID, m.ID, rsid)
								sess, _ := s.session(context.WithoutCancel(ctx), m.ID, rsid)
								t.startedAgent = cmp.Or(sess.Agent, fit.Snapshot)
								noteDeferredStart(sess)
								s.nameAgentTabLater(agentTabNameStart(m.ID, sess, params["tab_name"].(string), t.Title))
								return m.ID, rsid, nil
							}
						}
					case proto.StartStatusPending:
						// The node confirmed the original start is still running; hand back to auto-retry's
						// start.status wait rather than polling or launching another start (#21106).
						return "", "", err
					}
				}
			}
		}
		if !t.usesPreparedWorkspace() && startResultUnknown(err) {
			if t.startWithoutReplay() {
				if expectID != "" {
					lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
					session, found := s.adoptStartedSession(lookup, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, nil)
					cancel()
					if found {
						t.startedAgent = cmp.Or(session.Agent, fit.Snapshot)
						noteDeferredStart(session)
						s.nameAgentTabLater(agentTabNameStart(m.ID, session, params["tab_name"].(string), t.Title))
						return m.ID, session.SessionID, nil
					}
				}
				return "", "", err
			}
			// The node may still have built the tab and launched the agent. Ask the machine itself before this is
			// called a failure: an adopted session returns through the normal success path, so the task is linked
			// once, with no failure receipt, retry or reroute (and no duplicate agent on another computer, #6540).
			if sess, ok := s.adoptTaskStartSession(ctx, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, knownIDs); ok {
				s.logf("task %s: start answered late on %s; adopted session %s from the machine's own list", t.TodoID, m.ID, sess.SessionID)
				t.startedAgent = cmp.Or(sess.Agent, fit.Snapshot)
				noteDeferredStart(sess)
				s.nameAgentTabLater(agentTabNameStart(m.ID, sess, params["tab_name"].(string), t.Title))
				return m.ID, sess.SessionID, nil
			}
			// Nothing found, and the link took the answer (it closed, or the machine is not reachable now): the
			// node may not have had the start at all. Wait for the link to come back and look once more; still
			// nothing, the caller starts it once again (#7511). A link that stayed up is a busy node: no retry.
			if s.startLinkDown(ctx, m.ID, err) {
				back := s.waitMachineBack(ctx, m.ID)
				if back {
					// A start that may have reached the node is looked for until the node's own start has run out
					// of time, so a retry never opens a second agent beside one still being built (#6540).
					if sess, ok := s.adoptTaskStartSessionUntil(ctx, m, s.models().StartLauncher(ctx, picked), t.Cwd, expectID, knownIDs, startMayHaveArrived(err, sentAt)); ok {
						s.logf("task %s: start's link dropped; adopted session %s on %s after it reconnected", t.TodoID, sess.SessionID, m.ID)
						t.startedAgent = cmp.Or(sess.Agent, fit.Snapshot)
						noteDeferredStart(sess)
						s.nameAgentTabLater(agentTabNameStart(m.ID, sess, params["tab_name"].(string), t.Title))
						return m.ID, sess.SessionID, nil
					}
				}
				return "", "", startLinkLost{err: err, machine: m.Name, back: back}
			}
		}
		return "", "", err
	}
	// Hosts may report the prepared directory with different separators, case or
	// a trailing separator. Use the same node-aware identity as workspace claims.
	if t.usesPreparedWorkspace() {
		dirKey := s.taskDirKey(ctx, m.ID)
		if dirKey(res.Session.Cwd) != dirKey(t.Cwd) {
			return "", "", taskworkspace.Failure("result_mismatch", "start", t.WorkspaceResolved.OperationID, "", t.Cwd)
		}
	}
	if res.Session.SessionID == "" || res.Session.MachineID != "" && res.Session.MachineID != m.ID {
		return "", "", &rpc.Error{Code: "identity_conflict", Message: i18n.T(s.lang(ctx), "assistant-tasks.start_identity_conflict")}
	}
	if terminalToken != "" && res.Terminal != nil && res.Terminal.Token == terminalToken &&
		res.Terminal.SessionID == res.Session.SessionID && res.Terminal.PaneID == res.Session.PaneID && !res.Session.Starting {
		t.TerminalTarget = taskTerminalTarget{Machine: m.ID, TaskTerminal: *res.Terminal}
	}
	ran := models.RanLauncher(s.models().StartLauncher(ctx, picked), res.Instead, res.Session)
	if res.Session.StartError != "" || res.Session.Starting {
		observed := res.Session
		observed.Launcher = ran
		s.models().FollowStarts(ctx, DeviceSessions{MachineID: m.ID, Sessions: []proto.Session{observed}})
		if observed.StartError != "" {
			return "", "", models.SessionStartErr(observed)
		}
	}
	if !res.Session.Starting {
		s.models().RecordStartSuccess(ctx, m.ID, ran)
	}
	// The engine ran a launcher of the same kind, its own default model or a lower effort in place of what the task
	// asked for (#8140): the task names what runs, and its why says so.
	if note := s.models().StartInsteadNote(ctx, m, res.Instead, res.Session); note != "" {
		if res.Instead.Launcher != "" && ran != picked {
			t.Launcher, t.Tier = ran, ""
			t.startNamed.Launcher = true
		}
		if res.Instead.Model != "" {
			t.Model = ""
			t.startNamed.NoModel = true
		}
		if res.Instead.Effort != "" {
			t.Effort = res.Session.Effort
			t.startNamed.Effort = true
		}
		t.noteWhy(note)
	}
	if refused { // only once it started here: a task moved elsewhere after a failed start asks again
		off := false
		t.Ultracode = &off // a retry does not ask again
		if t.callerPick != nil {
			t.callerPick.Ultracode = models.CopyBool(t.Ultracode) // nor a policy's later rule: off is the task's own now
		}
		t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.ultracode_skipped", i18n.Args{"reason": skipped}))
	}
	t.startedAgent = cmp.Or(res.Session.Agent, fit.Snapshot)
	noteDeferredStart(res.Session)
	s.nameAgentTabLater(agentTabNameStart(m.ID, res.Session, params["tab_name"].(string), t.Title))
	return m.ID, res.Session.SessionID, nil
}

// taskStartAdoptWait bounds how long after an unanswered task start the hub asks the machine for the session its
// node may still be creating: a node's tab.create can land after the hub's wait ended (a tab 23 seconds late in
// #6540's incident). taskStartAdoptPoll is the pause between lists. Vars so tests shorten them instead of sleeping
// through the production bounds.
var (
	taskStartAdoptWait         = 30 * time.Second
	taskStartAdoptPoll         = 2 * time.Second
	taskStartFinalAdoptTimeout = time.Minute
)

// adoptTaskStartSession gives a task start whose answer never came back a second opinion from the target machine's
// own session list, reusing agent_start's adoption rule (adoptStartedSession): the start's own session id is matched
// exactly first, then a session absent from the pre-start snapshot, hub-started, a non-assistant agent of the same
// launcher and directory with a fresh sign of life that no open todo links, newest wins. The start's own context may
// be spent, so the reconciliation runs on a detached one. A pre-start snapshot that failed (nil knownIDs) disables
// only the heuristic: the exact expectID still needs no snapshot. With neither a snapshot nor an exact id nothing can
// be adopted, but a nonzero until still holds the retry while the original request may be running. A machine that
// cannot answer confirms nothing: the caller keeps its failure behavior, and nothing is started elsewhere.
func (s *Service) adoptTaskStartSession(ctx context.Context, m Device, launcher, cwd, expectID string, knownIDs map[string]bool) (proto.Session, bool) {
	return s.adoptTaskStartSessionUntil(ctx, m, launcher, cwd, expectID, knownIDs, time.Time{})
}

// adoptTaskStartSessionUntil is adoptTaskStartSession that keeps looking until until when that is later than
// taskStartAdoptWait from now. For a start that may have reached its node (nonzero until), one final lookup uses a
// fresh context after the polling deadline: the last pre-deadline list can just miss the session (#7772).
func (s *Service) adoptTaskStartSessionUntil(ctx context.Context, m Device, launcher, cwd, expectID string, knownIDs map[string]bool, until time.Time) (proto.Session, bool) {
	if knownIDs == nil && expectID == "" && until.IsZero() {
		return proto.Session{}, false
	}
	wait := max(taskStartAdoptWait, time.Until(until))
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	for {
		if sess, ok := s.adoptStartedSession(actx, m, launcher, cwd, expectID, knownIDs); ok {
			return sess, true
		}
		if actx.Err() == nil {
			select {
			case <-time.After(taskStartAdoptPoll):
				continue
			case <-actx.Done():
			}
		}
		if until.IsZero() {
			return proto.Session{}, false
		}
		// Each list and the pause inside this final reconciliation have their own bounds, so the expired polling
		// context must not be reused. Without a snapshot or exact id this returns false after the same safe wait.
		// The final whole-call deadline also covers the todo book load used by heuristic adoption.
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), taskStartFinalAdoptTimeout)
		defer fcancel()
		return s.adoptStartedSession(fctx, m, launcher, cwd, expectID, knownIDs)
	}
}

// updatePlanTask keeps the machine, directory and why task i of started plan planID runs with now, its actual launch
// permission, and its ultracode when the start went without it. Of its launcher, model, effort, speed and tier it keeps
// the task's own (storedLaunch), not what a tier, Model configuration › Agents or a start-defaults policy filled in on
// this try: a later start reading the task back must not take those for its own choice (#12618).
func (s *Service) updatePlanTask(ctx context.Context, planID string, i int, t PlanTask) {
	launch := t.storedLaunch()
	if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		pt.Machine, pt.Cwd, pt.Why = t.Machine, t.Cwd, t.Why
		if t.Placement != nil {
			pt.Placement = t.Placement
		}
		pt.Reroute, pt.Ultracode, pt.AgyMode = t.Reroute, launch.Ultracode, launch.AgyMode
		pt.Workspace, pt.WorkspaceResolved, pt.MachinePolicy = t.Workspace, t.WorkspaceResolved, t.MachinePolicy
		pt.WorkspaceInferred, pt.ReservedTodoID = t.WorkspaceInferred, t.ReservedTodoID
		pt.Launcher, pt.Model, pt.Effort, pt.Speed, pt.Tier = launch.Launcher, launch.Model, launch.Effort, launch.Speed, launch.Tier
		pt.LauncherDefaultModel = t.LauncherDefaultModel
		pt.Permission = launch.Permission
		pt.StartPermission = t.Permission
	}); err != nil {
		s.logf("plan %s: %v", planID, err)
	}
}

// A typed pre-launch refusal is safe to retry once the task's conversations have
// the fallback notice. Never replay an uncertain start.
func (s *Service) startWithCodexRouteNotice(ctx context.Context, todoID, agent string, params map[string]any, start func() error) error {
	effort, _ := params["effort"].(string)
	if todoID == "" || agent != "codex" || effort == "" || params["codex_effort_fallback"] == proto.CodexFallbackAnnounced {
		return start()
	}
	params["codex_effort_fallback"] = proto.CodexFallbackNotify
	err := start()
	if !refusedWith(err, proto.CodeCodexEffortTerminal) {
		return err
	}
	task, ok := s.todoNow(todoID)
	if !ok || task.DoneAt != nil {
		return err
	}
	notice := noticeBody{Text: i18n.T(s.lang(ctx), codexRouteNoticeKey)}
	if _, err := s.appendFeed(ctx, task.Origin, feedNotice, todoID, notice); err != nil {
		return err
	}
	if v := task.Supervision; v != nil && v.Supervisor != "" && v.Supervisor != task.Origin {
		if _, err := s.appendFeed(ctx, v.Supervisor, feedNotice, todoID, notice); err != nil {
			return err
		}
	}
	params["codex_effort_fallback"] = proto.CodexFallbackAnnounced
	return start()
}

const codexRouteNoticeKey = "assistant-tasks.codex_effort_terminal"

// isCodexRouteNoticeText reports whether text matches the hub's Codex terminal
// fallback notice in any supported language.
func isCodexRouteNoticeText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return slices.ContainsFunc(i18n.Langs, func(lang i18n.Lang) bool {
		return trimmed == i18n.T(lang, codexRouteNoticeKey)
	})
}

// isCodexRouteProgress reports whether p is a legacy Codex terminal fallback
// notice previously stored in Supervision.Progress.
func isCodexRouteProgress(p *TaskProgress) bool {
	return p != nil && p.Kind == upReportProgress && isCodexRouteNoticeText(p.Text)
}

// readTaskNotice preserves the stored event ID and time for clients merging old feed pages.
// Older hubs recorded this notice as an Agent's progress report.
func readTaskNotice(item FeedItem) FeedItem {
	if item.Kind != feedReport || item.Ref == "" {
		return item
	}
	var report reportBody
	if json.Unmarshal(item.Body, &report) == nil && report.Kind == upReportProgress && isCodexRouteNoticeText(report.Text) {
		item.Kind = feedNotice
	}
	return item
}

// taskKeep is what a start of t keeps of its previous Agent: the dispatch its plan recorded (a retry, a queued or
// restarted start read back), else the latest dispatch recorded for its to-do (a task_plan continuation, which shares
// the to-do it continues). nil for a first start, or when the previous Agent did not run on a tier.
func (s *Service) taskKeep(ctx context.Context, t *PlanTask) *models.TierKeep {
	todo := cmp.Or(t.TodoID, t.ReuseTodo, t.Continues)
	var prev *models.TaskDispatch
	if t.Dispatch != nil {
		d := *t.Dispatch
		prev = &d
	} else if st, ok := s.store().(models.ModelRoutingLatest); ok && todo != "" {
		read, cancel := context.WithTimeout(ctx, estimateReadTimeout)
		row, err := st.LatestModelRouting(read, todo)
		cancel()
		if err != nil {
			s.logf("task %s: previous dispatch: %v", todo, err)
		}
		if row != nil {
			var detail models.ModelRoutingDetail
			_ = json.Unmarshal(row.Detail, &detail)
			prev = &models.TaskDispatch{Tier: row.Tier, Candidate: row.Candidate, Of: row.Of, Launcher: row.Launcher, Model: row.Model, Reason: row.Reason, Args: detail.Args}
		}
	}
	if prev == nil || strings.TrimSpace(prev.Tier) == "" || models.PresetDispatch(prev.Args) {
		return nil
	}
	keep := &models.TierKeep{Prev: *prev}
	if todo != "" {
		if td, ok, err := s.todo(ctx, todo); err == nil && ok && td.Supervision != nil {
			keep.Rework = td.Supervision.Round
		}
	}
	return keep
}

func (s *Service) resolvePlanTask(ctx context.Context, t *PlanTask, draftFn func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail], keep *models.TierKeep, target ...*Device) (assistantwire.ResolvedLaunchWire, *models.TierPick, models.StartAgent, map[string]any, error) {
	if draftFn == nil {
		draftFn = launchadapt.DraftFromTaskPlan
	}
	space := ""
	if t.Supervisor != "" && s.settings(ctx).Main != t.Supervisor {
		space, _ = s.selfSpace(ctx, t.Supervisor)
	}
	launcher, model, perm := t.Launcher, t.Model, t.Permission
	if t.defaulted {
		launcher = ""
		if t.callerPick != nil && t.callerPick.Model == "" {
			model = ""
		}
	}
	if t.CallerPermission != nil && !t.preservePermission {
		perm = *t.CallerPermission
	}
	var tgt *Device
	if len(target) > 0 {
		tgt = target[0]
	}
	var agent models.StartAgent
	resolved, pick, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: t.Machine, Pool: t.Pool, Workdir: t.Cwd, Host: t.Host, Preset: t.Tier, Runtime: t.Runtime, Channel: t.Channel,
			Launcher: launcher, Model: model, Effort: t.Effort, Speed: t.Speed, Capability: t.Capability,
			LegacyPermissionMode: perm, ReadonlyWork: t.Readonly, Todo: t.TodoID,
		},
		DraftFn: draftFn, Space: space, Keep: keep, TaskDispatch: true, Target: tgt, SkipModelDefaults: t.LauncherDefaultModel,
		RequireLauncher: t.Pool != "", OutAgent: &agent,
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, models.StartAgent{}, nil, err
	}
	if t.Resolved != nil && !t.Resolved.SameExplicitChoices(resolved) {
		return assistantwire.ResolvedLaunchWire{}, pick, models.StartAgent{}, nil, errors.New("resolved launch drifted from explicit preflight choices")
	}
	if resolvedLauncher := cmp.Or(resolved.LegacyLauncher, resolved.Runtime); pick == nil && resolvedLauncher != "" {
		pick = s.models().TaskQuotaBlock(ctx, string(resolved.Machine), resolvedLauncher, resolved.EffectiveModel())
	}
	cp, params := resolved, map[string]any{}
	t.Resolved = &cp
	s.models().ApplyResolvedToParams(ctx, resolved, params)
	return resolved, pick, agent, params, nil
}
