package node

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Live model and effort switching on running Antigravity CLI (agy) terminal sessions (#14870).
//
// Terminal agy sessions accept `/model <id>` and `/effort <level>` directly in the TUI.
// Unlike Claude Code, agy echoes only `> /model` or `> /effort` without the argument, so
// confirmation compares newly printed transcript lines against the pre-command screen snapshot.

type agyCatalogEntry struct {
	efforts       []string
	defaultEffort string
}

var agyModelCatalogCache = struct {
	sync.Mutex
	byID map[string]agyCatalogEntry
}{byID: map[string]agyCatalogEntry{}}

func agyCatalogEntryFrom(e agy.SwitchOrchEntry) agyCatalogEntry {
	return agyCatalogEntry{efforts: slices.Clone(e.Efforts), defaultEffort: e.DefaultEffort}
}

func switchOrchModeOf(m sessionModes) agy.SwitchOrchMode {
	om := agy.SwitchOrchMode{
		Mode:        m.Mode,
		Effort:      m.Effort,
		EffortAt:    m.EffortAt,
		EffortModel: m.agyEffortModel,
	}
	if m.Model != nil {
		om.Model = &agy.SwitchOrchPendingModel{Model: m.Model.Model, From: m.Model.From, At: m.Model.At}
	}
	return om
}

// agyModelCatalogCacheDeps binds only the global catalog cache; recordAgyModelCatalog has no Node.
func agyModelCatalogCacheDeps() agy.SwitchOrchDeps {
	return agy.SwitchOrchDeps{
		AgyAgent:     agyAgent,
		Candidates:   agyModelCandidates,
		GlobalLock:   agyModelCatalogCache.Lock,
		GlobalUnlock: agyModelCatalogCache.Unlock,
		GlobalGet: func(key string) (agy.SwitchOrchEntry, bool) {
			entry, ok := agyModelCatalogCache.byID[key]
			return agy.SwitchOrchEntry{Efforts: entry.efforts, DefaultEffort: entry.defaultEffort}, ok
		},
		GlobalPut: func(key string, entry agy.SwitchOrchEntry) {
			agyModelCatalogCache.byID[key] = agyCatalogEntry{
				efforts:       slices.Clone(entry.Efforts),
				defaultEffort: entry.DefaultEffort,
			}
		},
	}
}

// switchOrchDeps binds Node state and root helpers the switch orchestration
// reads. Mutable maps and locks stay in the root; closures keep the historical
// locking order.
func (n *Node) switchOrchDeps() agy.SwitchOrchDeps {
	d := agyModelCatalogCacheDeps()
	d.PendingTTL = pendingModelTTL
	if n == nil {
		return d
	}
	d.HasNode = true
	d.Home = n.home
	d.HasRuntimes = n.runtimes != nil

	d.Fingerprint = n.catalogFingerprint
	d.CachedModels = func(key string) ([]proto.AgentModel, bool) {
		launcherModelsCache.Lock()
		cached, ok := launcherModelsCache.got[key]
		launcherModelsCache.Unlock()
		return cached.Models, ok
	}
	d.RuntimeCatalog = func(name, model string) (agy.SwitchOrchEntry, bool) {
		entry, found := n.agyRuntimeCatalogLookup(name, model)
		return agy.SwitchOrchEntry{Efforts: entry.efforts, DefaultEffort: entry.defaultEffort}, found
	}

	d.ShownModel = n.shownModel
	d.StateLauncherModel = func(id string) (string, string) {
		if n.state != nil {
			if st, ok := n.state.get(id); ok {
				return st.Launcher, st.Model
			}
		}
		return "", ""
	}
	d.StateAppMode = func(id string) string {
		if n.state != nil {
			if st, ok := n.state.get(id); ok {
				return st.AppMode
			}
		}
		return ""
	}
	d.Mode = func(id string) (agy.SwitchOrchMode, bool) {
		n.mu.Lock()
		m, has := n.modes[id]
		n.mu.Unlock()
		return switchOrchModeOf(m), has
	}
	d.Agents = func() []host.Agent {
		v := n.panes.View()
		out := make([]host.Agent, 0, v.AgentCount())
		for _, a := range v.Agents() {
			out = append(out, a)
		}
		return out
	}

	d.Conversation = n.agyConversation
	d.RuntimeModel = func(conversation string) (string, bool) {
		row, _, ok := n.runtimes.rowOf(conversation)
		return row.Model, ok
	}
	d.TranscriptMetaModel = func(conversation string) string {
		if u, ok := n.agyTranscriptMeta(conversation); ok {
			return u.Model()
		}
		return ""
	}

	d.SwitchingRefusal = n.switchingRefusal
	d.TakeWrites = func(id string) func() { return n.execution().Writes().Take(id) }
	d.Agent = n.agent
	d.WorkSentRecent = func(pane string, at time.Time) bool { return n.workSent.recent(pane, at) }
	d.CheckPane = n.checkPane
	d.StartNotice = panebind.StartNotice
	d.BusyRefusal = func() error {
		return refusal(notDelivered, "Agent is busy; wait for the current turn to finish before switching model or effort", nil)
	}
	d.DraftRefusal = func() error {
		return refusal(screen.InputDraft, "Terminal input box has an unsent draft; clear it before switching model or effort", nil)
	}
	d.UnreadBoxRefusal = unreadBoxRefusal
	d.ModesUnsupported = func() error {
		return refusal(proto.CodeModesUnsupported, i18n.T(i18n.Default, "rpc-errors.modes_unsupported"), nil)
	}
	d.NoPaneForModes = n.noPaneForModes

	d.HostPrompt = n.hostPrompt
	d.DeliveryRefusal = deliveryRefusal
	d.Uncertain = uncertain
	d.TypeInput = func(pane, cmd string) { n.execution().Input().Typed(pane, cmd) }
	d.Sleep = func(ctx context.Context) bool { return sleepCtx(ctx, modelLook) }
	d.ReadPane = n.readPane
	d.SendKeys = func(ctx context.Context, pane, keys string) error { return n.sendKeys(ctx, pane, keys) }

	d.NoteSwitch = n.noteAgySwitch
	d.RuntimeModelEffort = n.agyRuntimeModelEffort
	d.NotifySessions = n.notifySessions
	d.NoteModes = n.noteModes
	d.PrevEffort = func(id string) string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.modes[id].Effort
	}
	return d
}

// recordAgyModelCatalog caches discovered `agy models` effort metadata so live terminal
// agy sessions can advertise supported efforts without spawning a subprocess per list call.
func recordAgyModelCatalog(models []proto.AgentModel) bool {
	return agy.SwitchOrchRecordCatalog(models, agyModelCatalogCacheDeps())
}

func lookupAgyCatalogEntry(models []proto.AgentModel, model string) (agyCatalogEntry, bool) {
	entry, found := agy.SwitchOrchLookupCatalog(models, model, agyModelCandidates(model))
	return agyCatalogEntryFrom(entry), found
}

// agyCatalogFor looks up a model's discovered effort metadata without blocking on CLI execution.
func (n *Node) agyCatalogFor(launcher, model string) (agyCatalogEntry, bool) {
	entry, found := agy.SwitchOrchCatalogFor(n.switchOrchDeps(), launcher, model)
	return agyCatalogEntryFrom(entry), found
}

func (n *Node) agyRuntimeCatalogLookup(name, model string) (agyCatalogEntry, bool) {
	h := n.runtimes.launcherRuntime(name)
	res, ok := launcherModelsOf(h, name)
	if !ok || (res.Agent != "" && res.Agent != agyAgent) || len(res.Models) == 0 {
		return agyCatalogEntry{}, false
	}
	if name == agyAgent && (n.isBuiltinAgyRuntime(h) || h.localAgyRuntime()) {
		return lookupAgyCatalogEntry(agy.NormalizePaneModels(res.Models), model)
	}
	return lookupAgyCatalogEntry(res.Models, model)
}

// agyModelEffort extracts the trailing effort tier from a suffixed agy model ID, or "" if none.
func agyModelEffort(model string) string { return agy.ModelEffort(model) }

func (n *Node) agyCatalogModels(launcher string) []proto.AgentModel {
	if n == nil {
		return nil
	}
	name := cmp.Or(strings.TrimSpace(launcher), agyAgent)
	key := n.home + "\x00" + name + "\x00" + agyAgent + "\x00" + n.catalogFingerprint(name)
	launcherModelsCache.Lock()
	cached, ok := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	if ok && len(cached.Models) > 0 {
		return cached.Models
	}
	if n.runtimes != nil {
		if res, ok := launcherModelsOf(n.runtimes.launcherRuntime(name), name); ok && (res.Agent == "" || res.Agent == agyAgent) && len(res.Models) > 0 {
			return res.Models
		}
		if name != agyAgent {
			if res, ok := launcherModelsOf(n.runtimes.launcherRuntime(agyAgent), agyAgent); ok && len(res.Models) > 0 {
				return res.Models
			}
		}
	}
	return nil
}

// agyRuntimeModelEffort uses the companion's concrete rows. Older companions
// without a catalog can only resolve a model that already carries a suffix.
func (n *Node) agyRuntimeModelEffort(launcher, model, effort string) (string, string) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" {
		return model, effort
	}
	if rows := n.agyCatalogModels(launcher); len(rows) > 0 {
		match := proto.ResolveCatalogModelEffort(rows, model, effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
		if match.Matched {
			return match.ConcreteModel, match.WireEffort
		}
	} else if resolved, ok := proto.ResolveEffortVariantModel(model, effort); ok {
		return resolved, ""
	}
	return model, effort
}

func agySameModel(a, b string) bool { return agy.SameModel(a, b) }

func agyShownEffort(m sessionModes, activeModel, fromTranscript string) string {
	return agy.SwitchOrchShownEffort(switchOrchModeOf(m), activeModel, fromTranscript, pendingModelTTL)
}

// agyPaneControls populates live model, effort and permission controls on a terminal agy row.
func (n *Node) agyPaneControls(s *proto.Session, id string) {
	agy.SwitchOrchPaneControls(n.switchOrchDeps(), s, id)
}

func (n *Node) hasLiveAgyPane() bool {
	if n == nil {
		return false
	}
	return agy.SwitchOrchHasLivePane(n.switchOrchDeps())
}

// agyModelCommand builds `/model <model>` after validating model against proto.ValidModelID.
func agyModelCommand(model string) (string, error) { return agy.ModelCommand(model) }

// agyEffortCommand builds `/effort <effort>` for agy's native effort levels (low..max).
func agyEffortCommand(effort string) (string, error) { return agy.EffortCommand(effort) }

// agySwitchUnconfirmed indicates that the agy terminal screen showed neither confirmation nor rejection.
type agySwitchUnconfirmed = agy.SwitchUnconfirmed

// agyHasDraft reports whether agy's input box currently contains unsent user text.
func agyHasDraft(text string) bool { return agy.HasDraft(text) }

// agyScreenDelta returns the lines newly appended in after relative to before, tolerating terminal scroll.
func agyScreenDelta(before, after string) string { return agy.ScreenDelta(before, after) }

// agyPickerOpen reports whether an interactive agy model/effort picker is currently open.
func agyPickerOpen(text string) bool { return agy.PickerOpen(text) }

// agyModelOutcome checks newly printed agy output after `/model <model>`.
func agyModelOutcome(delta, model string) error { return agy.ModelOutcome(delta, model) }

// agyEffortOutcome checks newly printed agy output after `/effort <effort>`.
func agyEffortOutcome(delta, effort string) error { return agy.EffortOutcome(delta, effort) }

func (n *Node) agyTranscriptModel(id, pane string) string {
	return agy.SwitchOrchTranscriptModel(n.switchOrchDeps(), id, pane)
}

func (n *Node) noteAgySwitch(id, model, from, effortModel, effort string, setEffort bool) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	om := switchOrchModeOf(m)
	agy.SwitchOrchNoteSwitch(&om, model, from, effortModel, effort, setEffort, now, pendingModelTTL)
	if om.ClearAwaited {
		m.Awaited = nil
	}
	if om.Model != nil {
		m.Model = &pendingModel{Model: om.Model.Model, From: om.Model.From, At: om.Model.At}
	} else {
		m.Model = nil
	}
	m.Effort, m.EffortAt, m.agyEffortModel = om.Effort, om.EffortAt, om.EffortModel
	n.modes[id] = m
}

func (n *Node) runAgySwitchCommand(ctx context.Context, pane, cmd, before string, check func(delta string) error) (string, error) {
	return agy.SwitchOrchRunCommand(n.switchOrchDeps(), ctx, pane, cmd, before, check)
}

func (n *Node) agyPaneModesCall(ctx context.Context, id string, a host.Agent, params json.RawMessage) error {
	var p struct {
		Model          string                    `json:"model"`
		PermissionMode string                    `json:"permission_mode"`
		Effort         string                    `json:"effort"`
		Orchestrator   *proto.OrchestratorConfig `json:"orchestrator"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return err
	}
	if err := p.Orchestrator.Validate(); err != nil {
		return refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	if !p.Orchestrator.Empty() {
		return refusal("orchestrator_override_unsupported", "Live Antigravity terminal sessions do not support per-session Orchestrator Planner/Executor changes; configure defaults in Antigravity Settings (~/.gemini/antigravity-cli/settings.json) or start a new terminal session", nil)
	}
	return n.setAgyPaneModes(ctx, id, a, p.Model, p.PermissionMode, p.Effort)
}

func (n *Node) agyPanePermissionModeState(id string) string {
	return agy.SwitchOrchPermissionModeState(n.switchOrchDeps(), id)
}

// setAgyPaneModes switches model, effort or permission mode on a live terminal agy session.
func (n *Node) setAgyPaneModes(ctx context.Context, id string, a host.Agent, model, mode, effort string) error {
	return agy.SwitchOrchSetPaneModes(n.switchOrchDeps(), ctx, id, model, mode, effort)
}

// The CLI puts its cycle-mode hints inside the composer. Inspect only that box.
func agyPanePermissionMode(text string) string {
	return agy.SwitchOrchPanePermissionMode(text, panebind.StartNotice)
}

func (n *Node) setAgyPermissionMode(ctx context.Context, pane, want string) error {
	return agy.SwitchOrchSetPermissionMode(n.switchOrchDeps(), ctx, pane, want)
}

// reconcileAgyEffort computes the effective effort after switching to model: a suffixed variant
// selects its own tier; an unsuffixed model keeps the previous effort only if supported.
func (n *Node) reconcileAgyEffort(id, launcher, model string) string {
	return agy.SwitchOrchReconcileEffort(n.switchOrchDeps(), id, launcher, model)
}
