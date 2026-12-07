package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func (d ExecDecl) launchFacts() (launch.LaunchFacts, bool) {
	built, fail := kitoutcome.Unpack(launchadapt.BuildLaunchFacts(d.factsSnapshot()))
	return built, fail == nil
}

func (d ExecDecl) factsSnapshot() assistantwire.LaunchFactsSnapshot {
	snap := assistantwire.LaunchFactsSnapshot{ReadonlyUnsupported: d.readonlyUnsupported}
	for _, name := range slices.Sorted(maps.Keys(d.Runtimes)) {
		snap.Runtimes = append(snap.Runtimes, d.Runtimes[name])
	}
	for _, name := range slices.Sorted(maps.Keys(d.Channels)) {
		ch := d.Channels[name]
		if base, ok := d.unhydratedChannels[name]; ok {
			ch = base
		}
		snap.Channels = append(snap.Channels, ch)
	}
	for _, a := range d.Aliases {
		snap.Aliases = append(snap.Aliases, proto.LauncherAlias{Launcher: a.Name, Spec: a.Spec})
	}
	pairs := d.pairs()
	for _, id := range slices.Sorted(maps.Keys(d.Machines)) {
		mr := d.Machines[id]
		snap.Machines = append(snap.Machines, mr)
		for chName, notLogged := range d.channelNotLoggedIn[id] {
			if notLogged {
				snap.NotLoggedIn = append(snap.NotLoggedIn, assistantwire.LaunchMachineFlagInput{Machine: id, Channel: chName})
			}
		}
		for _, up := range d.unhealthyPairs[id] {
			snap.Unhealthy = append(snap.Unhealthy, assistantwire.LaunchMachineFlagInput{Machine: id, Runtime: up[0], Channel: up[1]})
		}
		if !mr.Online {
			continue
		}
		for _, p := range pairs {
			if d.Judge(proto.ExecutionSpec{Runtime: p.runtime, Channel: p.channel}, id).Blocked() {
				continue
			}
			ch, rc := d.channelOn(p.channel, id), d.Runtimes[p.runtime]
			sup := proto.ChannelSupply{Name: ch.Name, DisplayName: ch.DisplayName, Kind: ch.Kind, Runtime: ch.Runtime, Endpoints: ch.Endpoints, ModelPolicy: ch.ModelPolicy}
			for _, cm := range ch.Models {
				if len(cm.Efforts) == 0 && (cm.EffortWire == nil || cm.EffortWire.Via != proto.EffortNone) {
					cm.Efforts = d.catalogEfforts(p.runtime, cm.Canonical)
				}
				edge := proto.ChannelEdge{Tier: proto.EdgeNative}
				if ch.Kind == proto.ChannelManaged {
					if e, ok := bestEdge(rc, ch, cm); ok {
						if len(cm.Edges) == 0 && len(rc.Families) > 0 && e.Tier.Rank() < proto.EdgeBridgedExperimental.Rank() {
							if fam := proto.ModelFamily(cm, cm.Canonical); fam != "" && !slices.Contains(rc.Families, fam) {
								e.Tier = proto.EdgeBridgedExperimental
							}
						}
						edge = proto.ChannelEdge{Tier: e.Tier, WireModel: e.WireModel, EffortVia: e.EffortVia}
					}
				}
				cm.Edges = []proto.ChannelEdge{edge}
				sup.Models = append(sup.Models, cm)
			}
			snap.PairCatalogs = append(snap.PairCatalogs, assistantwire.LaunchPairCatalogInput{
				Machine: id, Runtime: p.runtime, Channel: p.channel, Supply: sup,
				Known: len(sup.Models) > 0 || proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyFixed,
			})
		}
	}
	return snap
}

func (d ExecDecl) catalogView(machine string, lang i18n.Lang) []assistantwire.LaunchCatalogMachine {
	facts, ok := d.launchFacts()
	if !ok {
		return []assistantwire.LaunchCatalogMachine{}
	}
	return launchadapt.LocalizeCatalog(launchadapt.WireCatalog(launchadapt.ProjectCatalog(facts, machine)), string(lang))
}

func (d ExecDecl) executionCatalog(machine string, lang i18n.Lang) proto.ExecutionCatalog {
	out := d.catalog(machine)
	if machine != "" {
		out.Verdicts = d.Verdicts(machine, lang)
	}
	_ = d.catalogView(machine, lang)
	return out
}

func (c *Component) LaunchCatalog(ctx context.Context, machine string) []assistantwire.LaunchCatalogMachine {
	return c.ExecDecl(ctx).catalogView(strings.TrimSpace(machine), c.host.Lang(ctx))
}

func FormatLaunchRefusalFromCatalog(catalog []assistantwire.LaunchCatalogMachine, machine, runtime, channel string, lang i18n.Lang) string {
	return launchadapt.FormatRefusalFromCatalog(catalog, machine, runtime, channel, string(lang)).Text
}

func FormatLaunchFailure(f launch.Fail, lang i18n.Lang, reqArgs ...string) error {
	if f == nil {
		return nil
	}
	asked, rawModel := "", ""
	if len(reqArgs) > 0 {
		asked = reqArgs[0]
	}
	if len(reqArgs) > 1 {
		rawModel = reqArgs[1]
	}
	return formatLaunchFailure(f, lang, asked, rawModel, nil)
}

func formatLaunchFailure(f launch.Fail, lang i18n.Lang, asked, rawModel string, decl *ExecDecl) error {
	d := launchadapt.InspectFailure(f)
	var launchers []string
	if decl != nil && d.BlockReason == "readonly_unsupported" && d.Runtime == "codex" {
		launchers = []string{}
		blocked := decl.readonlyUnsupported[string(d.Machine)]
		for _, alias := range decl.Aliases {
			if alias.Spec.Runtime == d.Runtime && !slices.Contains(blocked, alias.Name) && slices.ContainsFunc(d.Alternatives, func(a assistantwire.LaunchAlternative) bool {
				return a.Runtime == alias.Spec.Runtime && a.Channel == alias.Spec.Channel
			}) {
				launchers = append(launchers, alias.Name)
			}
		}
	}
	err := launchadapt.FormatFailureWithContext(f, assistantwire.LaunchFailureContext{
		Lang: string(lang), Asked: asked, RawModel: rawModel, AgentLabel: KindName(d.Runtime), ReadonlyLaunchers: launchers,
	})
	if d.Code == assistantwire.LaunchFailMachineUnavailable && d.BlockReason == "offline" {
		return fmt.Errorf("%w: %s", apierr.ErrOffline, err.Error())
	}
	return err
}

func FormatLaunchNotices(r assistantwire.ResolvedLaunchWire, lang i18n.Lang) string {
	return launchadapt.FormatNoticesForReceipt(r, string(lang)).Text
}

// PreflightUnplacedTask validates the draft and refuses a known read-only conflict before the task is queued.
func (c *Component) PreflightUnplacedTask(ctx context.Context, in assistantwire.LaunchDraftInput, lang i18n.Lang) error {
	if _, df := kitoutcome.Unpack(launchadapt.DraftFromTaskPlan(in)); df != nil {
		return FormatLaunchFailure(df, lang)
	}
	if strings.TrimSpace(in.Launcher) != "" {
		_, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: in, DraftFn: launchadapt.DraftFromTaskPlan, Lang: lang})
		var refusal *rpc.Error
		if errors.As(err, &refusal) && refusal.Code == "readonly_unsupported" {
			return err
		}
	}
	return nil
}

type LaunchResolveReq struct {
	Draft         assistantwire.LaunchDraftInput
	DraftFn       func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail]
	Space         string
	SpaceDefaults *assistantwire.LaunchDefaultsInput
	Caller        assistantwire.LaunchCallerInput
	Keep          *TierKeep
	TaskDispatch  bool `json:"-"`
	Lang          i18n.Lang
	Target        *assistantwire.Device
	OutAgent      *StartAgent

	SkipModelDefaults, IgnorePresetPermission, AllowUnlistedMachine, AllowUnlistedExplicitLauncher, AllowManagedAgyReadonly, RequireLauncher, LauncherDefaultEffort, SkipPresenceCheck bool
	// FailClosedReadonly is the unified capability-closure gate for dispatch entries: a readonly intent on a
	// runtime that cannot enforce it strongly (the prompt-only class, e.g. native/managed Antigravity) is refused
	// with readonly_unsupported and the machine's enforceable alternatives, instead of being allowed through the
	// soft prompt-only escape and silently started writable. Strong-enforcing runtimes (Claude plan/sandbox,
	// Codex sandbox) are unaffected.
	FailClosedReadonly bool
}

func (c *Component) modelStartDefaults(ctx context.Context, skipModel bool) assistantwire.LaunchDefaultsInput {
	b, err := c.ResolveModel(ctx, "agent.new")
	if err != nil {
		return assistantwire.LaunchDefaultsInput{}
	}
	launcher, _ := strings.CutPrefix(b.Provider, "launcher.")
	out := assistantwire.LaunchDefaultsInput{Launcher: launcher, Effort: b.Effort, Capability: b.PermissionMode}
	if !skipModel && b.Model != "" && proto.ValidModelID(b.Model) {
		out.Model = b.Model
	}
	return out
}

func applyDeclPatch(d *ExecDecl, mr *proto.MachineReadiness, patch assistantwire.UnknownTargetPatch, overwriteNonManaged bool) {
	for _, rt := range patch.Runtimes {
		if _, ok := d.Runtimes[rt.Runtime]; !ok && rt.Runtime != "" {
			d.Runtimes[rt.Runtime] = rt
		}
		if mr != nil {
			mr.Runtimes = execAdd(mr.Runtimes, rt.Runtime)
		}
	}
	for _, ch := range patch.Channels {
		if _, ok := d.Channels[ch.Name]; !ok {
			d.Channels[ch.Name] = ch
		}
		if mr != nil {
			mr.Channels = execAdd(mr.Channels, ch.Name)
		}
	}
	for _, a := range patch.Aliases {
		if idx := slices.IndexFunc(d.Aliases, func(x ExecAlias) bool { return x.Name == a.Launcher }); idx < 0 {
			d.Aliases = append(d.Aliases, ExecAlias{Name: a.Launcher, Spec: a.Spec})
		} else if overwriteNonManaged && d.Channels[d.Aliases[idx].Spec.Channel].Kind != proto.ChannelManaged {
			d.Aliases[idx].Spec = a.Spec
		}
	}
}

func (c *Component) synthesizeUnknown(ctx context.Context, d *ExecDecl, machine string, aliases []string) {
	hints := make([]assistantwire.UnknownAliasHint, 0, len(aliases))
	for _, raw := range aliases {
		if raw = strings.TrimSpace(raw); raw == "" || proto.IsExternalLauncher(raw) {
			continue
		}
		if existing, ok := d.Alias(raw); ok {
			hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: existing.Spec.Runtime})
			continue
		}
		rt := ""
		if machine != "" {
			for _, ov := range c.host.Hello(ctx).Models.Launchers[machine] {
				if ov.Name == raw && ov.AgentType != "" && !proto.IsExternalLauncher(ov.Name) {
					rt = ov.AgentType
					break
				}
			}
			rt = cmp.Or(rt, c.LastSeenAgent(ctx, machine, raw).Agent)
		}
		hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: rt})
	}
	applyDeclPatch(d, nil, launchadapt.SynthesizeUnknownPatch(hints), false)
}

func (c *Component) hydrateExecDeclTarget(
	ctx context.Context, d *ExecDecl, dev assistantwire.Device, hasDev bool, machine, host, wantModel string,
	wantRO, allowUnlisted, hasPreset bool, aliases []string,
) (list []proto.Launcher, nodeLaunchers []proto.LauncherEnvelope, effHost string, hostRuntime, liveKnown bool) {
	if machine == "" {
		anyUnknown := false
		for id, mr := range d.Machines {
			if mr.Online && mr.Known && len(mr.Runtimes) == 0 {
				mr.Known = false
				d.Machines[id] = mr
			}
			anyUnknown = anyUnknown || (mr.Online && !mr.Known)
		}
		if anyUnknown {
			c.synthesizeUnknown(ctx, d, "", aliases)
		}
		d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
		return nil, nil, "", false, false
	}
	mr, exists := d.Machines[machine]
	if !exists && hasDev {
		mr, machine, exists = proto.MachineReadiness{Machine: dev.ID, Name: dev.Name, Online: dev.Online || dev.Reachable || dev.Kind == "local"}, dev.ID, true
	}
	if !exists && (allowUnlisted || len(d.Machines) == 0) {
		mr, dev, exists = proto.MachineReadiness{Machine: machine, Name: machine, Online: true}, assistantwire.Device{ID: machine, Name: machine, Online: true}, true
	}
	effHost = AgentStartHost(dev, host)
	if exists && mr.Known && len(mr.Runtimes) == 0 && effHost == "" {
		mr.Known = false
	}
	missingAlias := slices.ContainsFunc(aliases, func(a string) bool {
		a = strings.TrimSpace(a)
		al, ok := d.Alias(a)
		return a != "" && a != "claude" && !proto.IsExternalLauncher(a) && (!ok || !slices.Contains(mr.Channels, al.Spec.Channel))
	})
	needLive := effHost != "" || wantModel != "" || wantRO || hasPreset || len(c.StoredLaunchers(ctx)) > 0 || missingAlias ||
		slices.ContainsFunc(aliases, func(a string) bool { a = strings.TrimSpace(a); return a != "" && a != "claude" })
	if exists && needLive {
		lctx, cancel := context.WithTimeout(WithLauncherStartRead(WithUnhidden(ctx, aliases...)), c.host.AgentStartListTimeout())
		res, err := c.machineLauncherListing(lctx, machine, effHost)
		if err == nil {
			nodeLaunchers = res.Launchers
			list, hostRuntime = c.MachineLaunchersFrom(lctx, machine, res, true)
		}
		cancel()
		liveKnown = nodeLaunchers != nil && (hostRuntime || slices.ContainsFunc(list, func(l proto.Launcher) bool {
			src := compat.Source(l.Source)
			return src != "persona" && src != "builtin"
		}))
		if err == nil && (len(list) > 0 || liveKnown) {
			list = c.launchersWithinScope(ctx, machine, list)
			for _, ov := range c.host.Hello(ctx).Models.Launchers[machine] {
				if ov.Name != "" && !proto.IsExternalLauncher(ov.Name) && ov.Source != proto.ExternalLauncherSource &&
					!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == ov.Name }) {
					list = append(list, ov.Launcher)
				}
			}
			if hostRuntime {
				mr.Runtimes, mr.Channels = nil, nil
			}
			mr.Known = liveKnown
			if d.machineChannels[machine] == nil {
				d.machineChannels[machine] = map[string]proto.ChannelSupply{}
			}
			items := make([]assistantwire.LiveLauncherInput, 0, len(list))
			delete(d.readonlyUnsupported, machine)
			for _, l := range list {
				rt := snapshotRuntime(l)
				if rt == "codex" && l.ReadonlyUnsupported {
					d.readonlyUnsupported[machine] = append(d.readonlyUnsupported[machine], l.Name)
				}
				ch, kind := snapshotChannel(l, rt)
				if existing, ok := d.Alias(l.Name); l.Source == "persona" && ok {
					ch, kind = existing.Spec.Channel, proto.ChannelManaged
				}
				items = append(items, assistantwire.LiveLauncherInput{Name: l.Name, Runtime: rt, Channel: ch, Kind: kind, Model: l.Model})
			}
			applyDeclPatch(d, &mr, launchadapt.ProjectLivePatch(items), true)
		} else if !liveKnown {
			mr.Known = false
		}
		d.Machines[machine] = mr
	}
	if _, bare := bareModelFamily(wantModel); exists && wantModel != "" && (bare || proto.ModelFamily(proto.ChannelModel{}, wantModel) != "") {
		if d.machineChannels[machine] == nil {
			d.machineChannels[machine] = map[string]proto.ChannelSupply{}
		}
		names := slices.Clone(aliases)
		for _, l := range list {
			names = execAdd(names, l.Name)
		}
		for _, name := range names {
			name = strings.TrimSpace(name)
			a, ok := d.Alias(name)
			if name == "" || proto.IsExternalLauncher(name) || !ok || len(d.machineChannels[machine][a.Spec.Channel].Models) > 0 || len(d.Channels[a.Spec.Channel].Models) > 0 {
				continue
			}
			mctx, mcancel := context.WithTimeout(ctx, 3*time.Second)
			if effHost != "" {
				mctx = context.WithValue(mctx, LauncherModelHostKey{}, effHost)
			}
			if rows, rerr := c.LauncherModelRows(mctx, machine, name, false); rerr == nil && len(rows.Models) > 0 {
				sup := hydrateChannelModels(d.Channels[a.Spec.Channel], rows.Models)
				if rows.Locked != "" {
					sup.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyFixed}
				}
				d.machineChannels[machine][a.Spec.Channel] = sup
			}
			mcancel()
		}
	}
	if exists && !mr.Known {
		d.Machines[machine] = mr
		c.synthesizeUnknown(ctx, d, machine, aliases)
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	return list, nodeLaunchers, effHost, hostRuntime, liveKnown
}

// companionRuns follows the node's startRuntime ownership. Use the node's own list before Persona-managed entries
// or hub.json overrides are applied, since an explicit shell definition shadows a runtime or a managed launcher.
func companionRuns(list []proto.LauncherEnvelope, name string, managed bool) bool {
	if managed {
		if shellLauncherShadows(list, name) {
			return false
		}
		name = proto.HostAgy // the node runs a managed agy launcher through the companion's base launcher
	}
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && l.Agent == "agy" && compat.Source(l.Source) == proto.HostAgy
	})
}

// runtimeRuns: a runtime on the node owns its agy launcher name (the list names that runtime as the source, as for
// Antigravity ACP; node runtimes_registry.go), so the launcher starts there and not in a pane, and the runtime holds
// plan itself, as it does for a managed launcher. A shell or PATH entry with the same name still shadows it
// (shellLauncherShadows).
func runtimeRuns(list []proto.LauncherEnvelope, name string) bool {
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && l.Agent == "agy" && RuntimeSource(l.Source)
	})
}

func shellLauncherShadows(list []proto.LauncherEnvelope, name string) bool {
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && (IsTerminalLauncherSource(l.Source, l.Agent) || compat.Source(l.Source) == "shell")
	})
}

func (c *Component) managedAgy(ctx context.Context, machine, name string) bool {
	l, ok := c.ManagedNamed(ctx, name)
	return ok && l.Kind != "api" && l.AgentType() == "agy" && c.managedLauncherScopeErr(ctx, machine, l) == nil
}

func hasCompanionInList(list []proto.Launcher) bool {
	return slices.ContainsFunc(list, func(l proto.Launcher) bool {
		return compat.Source(l.Source) == proto.HostAgy && l.Agent == "agy"
	})
}

func (c *Component) HasAgyCompanion(ctx context.Context, machine string) bool {
	if dev, ok := c.host.MachineByName(ctx, machine); ok {
		list, known := c.LaunchersHere(WithUnhidden(ctx, proto.HostAgy), dev.ID)
		return known && hasCompanionInList(list)
	}
	return false
}

func (c *Component) resolvedStartAgent(ctx context.Context, machine string, list []proto.Launcher, liveKnown bool, r assistantwire.ResolvedLaunchWire) StartAgent {
	if r.Runtime == "unknown" {
		return StartAgent{}
	}
	launcher, overrides := cmp.Or(r.LegacyLauncher, r.Runtime), c.host.Hello(ctx).Models.Launchers[machine]
	if liveKnown {
		discovered := make([]assistantwire.ConfiguredLauncher, len(list))
		for i, l := range list {
			discovered[i] = assistantwire.ConfiguredLauncher{Launcher: l}
		}
		if a := ConfiguredStartAgentLookup(discovered, overrides)(launcher); a.Agent != "" {
			return a
		}
	}
	if managed, ok := c.ManagedNamed(ctx, launcher); ok {
		k := managed.AgentType()
		return StartAgent{Agent: k, Snapshot: k, Source: "persona"}
	}
	for _, ov := range overrides {
		if ov.Name == launcher && ov.AgentType != "" && ov.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(ov.Name) {
			return StartAgent{Agent: ov.AgentType, Snapshot: ov.AgentType, Source: ov.Source, AutoAccept: ov.AutoAccept, PermissionModes: ov.PermissionModes}
		}
	}
	if last := c.LastSeenAgent(ctx, machine, launcher); last.Agent != "" {
		return last
	}
	snap := ""
	if slices.Contains([]string{"claude", "codex", "traex", "agy"}, launcher) {
		snap = launcher
	}
	return StartAgent{Agent: r.Runtime, Snapshot: snap}
}

// ResolveLaunch is the single unified server-side pipeline: draftFrom<entry> -> launch.Resolve -> ResolvedLaunchWire.
func (c *Component) ResolveLaunch(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	lang, draftIn := cmp.Or(req.Lang, c.RequestCtxLang(ctx)), req.Draft
	targetMachine, targetDev, hasTargetDev := strings.TrimSpace(draftIn.Machine), assistantwire.Device{}, false
	if req.Target != nil && (targetMachine == "" || req.Target.ID == targetMachine || strings.EqualFold(req.Target.Name, targetMachine)) {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = *req.Target, true, req.Target.ID, req.Target.ID
	} else if dev, ok := c.host.MachineByName(ctx, targetMachine); targetMachine != "" && ok {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = dev, true, dev.ID, dev.ID
	} else if targetMachine == "" && req.AllowUnlistedMachine {
		targetMachine, draftIn.Machine = "_", "_"
	}
	var spaceDefs assistantwire.LaunchDefaultsInput
	if req.SpaceDefaults != nil {
		spaceDefs = *req.SpaceDefaults
	} else if req.Space != "" {
		spaceDefs = c.host.SpaceDispatchDefaults(ctx, req.Space)
	}
	modelDefs := c.modelStartDefaults(ctx, req.SkipModelDefaults)

	var pick *TierPick
	var presetInput *assistantwire.LaunchPresetInput
	if draftIn.Preset != "" {
		picked, err := c.PickTierCandidate(ctx, draftIn.Preset, TierFacts{
			Machine: targetMachine, Launcher: strings.TrimSpace(draftIn.Launcher), Model: strings.TrimSpace(draftIn.Model), Keep: req.Keep, TaskDispatch: req.TaskDispatch,
		})
		if err != nil {
			return assistantwire.ResolvedLaunchWire{}, nil, err
		}
		if picked.Bypass {
			draftIn.Preset = ""
		} else {
			pick, draftIn.Preset = &picked, picked.Name
			if draftIn.Model != "" && picked.ResolvedModel != "" {
				draftIn.Model = picked.ResolvedModel
			}
			pi := launchadapt.BuildPresetInput(assistantwire.PresetMergeInput{
				Name: picked.Name, Description: picked.description, Launcher: picked.Tier.Launcher, Model: picked.Tier.Model,
				Effort: picked.Tier.Effort, Speed: picked.Tier.Speed, PermissionMode: picked.Tier.PermissionMode,
				Host: picked.Tier.StartHost(), CallerModel: draftIn.Model, IgnorePermission: req.IgnorePresetPermission,
			})
			presetInput = &pi
		}
	}

	selLauncher, selModel, presetLauncher, presetPerm := strings.TrimSpace(draftIn.Launcher), strings.TrimSpace(draftIn.Model), "", ""
	if presetInput != nil {
		presetLauncher, presetPerm = strings.TrimSpace(presetInput.Launcher), presetInput.Capability
		if selLauncher == "" {
			selLauncher, selModel = presetLauncher, cmp.Or(selModel, strings.TrimSpace(presetInput.Model))
		}
	}
	if effLauncher := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); proto.IsExternalLauncher(effLauncher) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("external-adapter.purpose_unsupported")
	} else if slices.ContainsFunc(c.StoredLaunchers(ctx), func(sl StoredLauncher) bool {
		return sl.Name == effLauncher && sl.Kind == "api" && !MessagesAPI(sl.API)
	}) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-models.err_api_as_launcher")
	}

	var preloaded []assistantwire.Device
	if hasTargetDev {
		preloaded = []assistantwire.Device{targetDev}
	}
	d := c.ExecDeclOf(ctx, true, "", preloaded)
	wantModel := cmp.Or(selModel, spaceDefs.Model, modelDefs.Model)
	wantRO := draftIn.ReadonlyWork || draftIn.Capability == "readonly" || draftIn.LegacyPermissionMode == "plan" ||
		presetPerm == "plan" || presetPerm == "readonly" || spaceDefs.Capability == "plan" || spaceDefs.Capability == "readonly" ||
		modelDefs.Capability == "plan" || modelDefs.Capability == "readonly" || req.Caller.Ceiling == "readonly"
	aliases := []string{draftIn.Launcher, presetLauncher, spaceDefs.Launcher, modelDefs.Launcher}
	if strings.TrimSpace(draftIn.Runtime) != "" && selLauncher == "" {
		aliases = append(aliases, draftIn.Runtime)
	}
	list, nodeLaunchers, effHost, hostRuntime, liveKnown := c.hydrateExecDeclTarget(
		ctx, &d, targetDev, hasTargetDev, targetMachine, strings.TrimSpace(draftIn.Host), wantModel,
		wantRO, req.AllowUnlistedMachine, presetInput != nil, aliases,
	)

	var swapNotes []assistantwire.LaunchSwapNoteInput
	targetName := textfmt.FirstNonEmpty(targetDev.Name, targetMachine)
	if defDesktop := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); !personStart(ctx) && selLauncher == "" && draftIn.Runtime == "" && draftIn.Channel == "" &&
		defDesktop != "" && c.desktopAppProvider(ctx, LauncherProvider(defDesktop)) {
		to := LauncherInsteadForFamily(targetDev, list, c.preferredReplacementKind(ctx, targetMachine, defDesktop))
		spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
		if mr, ok := d.Machines[targetMachine]; ok {
			cd, ca := proto.ShellChannel(ClaudeDesktopLauncher), proto.ShellChannel("codex-app")
			mr.Channels = slices.DeleteFunc(mr.Channels, func(ch string) bool { return ch == cd || ch == ca })
			if !mr.Known {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{to})
			}
			d.Machines[targetMachine] = mr
		}
		swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDesktop, Machine: targetName, From: defDesktop, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
	}
	if defL := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); selLauncher == "" && draftIn.Runtime == "" && draftIn.Channel == "" &&
		defL != "" && hasTargetDev && !hostRuntime && len(swapNotes) == 0 {
		// A start that names no launcher, whose default a sign-in check found signed out here, runs what New Agent's
		// form showed instead (SignedInStandIn, #24277), and says so: a person's, a task's or the assistant's alike.
		here := list
		if r, ok := c.LauncherHealth(ctx, targetMachine, defL); ok && r.SignedOut(time.Now()) && here == nil {
			here, _ = c.LaunchersHere(ctx, targetMachine) // not read for a plain claude default: only once it is signed out
		}
		if to := c.SignedInStandIn(ctx, targetMachine, defL, here); to != "" {
			spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteStandIn, From: defL, To: to,
				Text: i18n.T(lang, "assistant-tasks.launcher_signed_out_default", i18n.Args{"launcher": defL, "machine": targetName, "to": to})})
		}
	}
	if hostRuntime && liveKnown && strings.TrimSpace(draftIn.Channel) == "" {
		if asked := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); asked == "" {
			if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return compat.Source(l.Source) == effHost }); i >= 0 {
				modelDefs.Launcher = list[i].Name
			}
		} else if !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == asked }) {
			if req.RequireLauncher || strings.TrimSpace(draftIn.Pool) != "" {
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("apierr-apierr.launcher_missing", i18n.Args{"machine": targetName, "launcher": asked})
			}
			kind := c.launcherKindOn(ctx, targetMachine, asked)
			standIn := sameKindLauncher(list, effHost, kind)
			if standIn == "" {
				var names []string
				for _, l := range list {
					if compat.Source(l.Source) == effHost {
						names = append(names, l.Name)
					}
				}
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_kind_missing", i18n.Args{
					"engine": proto.EngineNames[effHost], "machine": targetName, "launcher": asked, "kind": KindName(kind), "launchers": cmp.Or(strings.Join(names, ", "), "—"),
				})
			}
			draftIn.Launcher = standIn
			if presetInput != nil {
				presetInput.Launcher = standIn
			}
			dropped := ""
			if wantModel != "" && strings.TrimSpace(draftIn.Model) == "" && !c.LauncherModelSet(ctx, targetMachine, standIn)[wantModel] && !c.isCustomModel(ctx, targetMachine, standIn, wantModel) {
				dropped, modelDefs.Model, spaceDefs.Model = wantModel, "", ""
				if presetInput != nil {
					presetInput.Model = ""
				}
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteStandIn, From: asked, To: standIn, Text: apierr.StartInstead(lang, proto.EngineNames[effHost], targetName, &proto.StartInstead{Launcher: asked, Model: dropped}, proto.Session{Launcher: standIn})})
		}
	}
	strict := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher)
	if strict == "" && req.RequireLauncher {
		strict = cmp.Or(spaceDefs.Launcher, modelDefs.Launcher)
	}
	launcherPresent := func(mr proto.MachineReadiness, name string) bool {
		a, ok := d.Alias(name)
		return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) || (ok && slices.Contains(mr.Channels, a.Spec.Channel))
	}
	if strict != "" && targetMachine != "" && !hostRuntime {
		if scopeErr := c.LauncherScopeErr(ctx, targetMachine, strict); scopeErr != nil {
			c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
			return assistantwire.ResolvedLaunchWire{}, pick, scopeErr
		}
		if mr, ok := d.Machines[targetMachine]; ok && mr.Known && !launcherPresent(mr, strict) {
			if req.SkipPresenceCheck || (req.AllowUnlistedExplicitLauncher && strings.TrimSpace(draftIn.Launcher) != "" && draftIn.Preset == "") {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{strict})
				if a, aok := d.Alias(strict); aok {
					mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, a.Spec.Runtime), execAdd(mr.Channels, a.Spec.Channel)
					d.Machines[targetMachine] = mr
				}
			} else {
				c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_not_on_machine", i18n.Args{
					"machine": targetName, "launcher": strict, "launchers": strings.Join(LauncherNamesOn(targetDev, list), ", "),
				})
			}
		}
	} else if defL := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); defL != "" && targetMachine != "" && !hostRuntime && len(swapNotes) == 0 {
		if mr, ok := d.Machines[targetMachine]; ok && (mr.Known || c.LauncherScopeErr(ctx, targetMachine, defL) != nil) &&
			(!launcherPresent(mr, defL) || c.LauncherScopeErr(ctx, targetMachine, defL) != nil) {
			c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": defL})
			to := LauncherInsteadForFamily(targetDev, list, c.preferredReplacementKind(ctx, targetMachine, defL))
			spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
			if targetDev.ClaudeVersion != "" && to == "claude" && !slices.Contains(mr.Channels, proto.NativeChannel("claude")) {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{"claude"})
				mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, "claude"), execAdd(mr.Channels, proto.NativeChannel("claude"))
				d.Machines[targetMachine] = mr
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDefault, Machine: targetName, From: defL, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
		}
	}

	ompNative := false
	if mr, mrok := d.Machines[targetMachine]; mrok && mr.Known {
		if a, ok := d.Alias("omp"); ok && a.Spec.Runtime == "omp" && a.Spec.Channel == proto.NativeChannel("omp") {
			ompNative = true
		}
	}
	defaultHost := proto.EngineHostsOf(targetDev.Engine).Default
	modelDefs = launchadapt.AdjustModelDefaults(assistantwire.LaunchModelDefaultsAdjustInput{
		SelectedLauncher: selLauncher, SelectedModel: selModel, DraftLauncher: draftIn.Launcher, DraftEffort: draftIn.Effort,
		DraftHost: draftIn.Host, DefaultEngineHost: defaultHost,
		OmpIsNative: ompNative, LauncherDefaultEffort: req.LauncherDefaultEffort, ModelDefaults: modelDefs,
	})

	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	caller := req.Caller
	caller.Ceiling = cmp.Or(strings.TrimSpace(caller.Ceiling), "full")
	caller.PromptReadonly = caller.PromptReadonly || hostRuntime
	_, shellChannel := proto.ShellChannelLauncher(strings.TrimSpace(draftIn.Channel))
	// FailClosedReadonly (G19) skips the Antigravity companion/managed prompt-only soft grant for the dispatch
	// entries; the resolver then refuses a prompt-only readonly pair with readonly_unsupported and the machine's
	// alternatives. The hostRuntime engine-bridge allowance above is kept because that bridge enforces readonly.
	if !req.FailClosedReadonly && !caller.PromptReadonly && !shellChannel && targetMachine != "" && !proto.IsEngineHost(strings.TrimSpace(draftIn.Host)) {
		exp := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher, spaceDefs.Launcher, modelDefs.Launcher, strings.TrimSpace(draftIn.Runtime))
		managed := c.managedAgy(ctx, targetMachine, exp)
		caller.PromptReadonly = companionRuns(nodeLaunchers, exp, managed) ||
			(req.AllowManagedAgyReadonly && (managed || runtimeRuns(nodeLaunchers, exp)) && !shellLauncherShadows(nodeLaunchers, exp))
	}

	snap := d.factsSnapshot()
	snap.EffectiveHost, snap.DeferNoModeExplicitEffort = cmp.Or(strings.TrimSpace(draftIn.Host), defaultHost), personStart(ctx)
	snap.Preset, snap.SpaceDefaults, snap.ModelDefaults, snap.Caller = presetInput, spaceDefs, modelDefs, caller
	wire, rf := kitoutcome.Unpack(launchadapt.ResolveDraft(req.DraftFn, assistantwire.LaunchResolveInput{
		Draft: draftIn, Facts: snap, SwapNotes: swapNotes, PresetPerm: presetPerm,
	}))
	if rf != nil {
		return assistantwire.ResolvedLaunchWire{}, pick, formatLaunchFailure(rf, lang, draftIn.Launcher, draftIn.Model, &d)
	}
	if !personStart(ctx) && !shellChannel && wire.Runtime == "agy" && wire.Host == "" {
		name := cmp.Or(wire.LegacyLauncher, wire.Runtime)
		if companionRuns(nodeLaunchers, name, c.managedAgy(ctx, string(wire.Machine), name)) {
			wire.Host = "companion"
		}
	}
	if req.OutAgent != nil {
		*req.OutAgent = c.resolvedStartAgent(ctx, targetMachine, list, liveKnown, wire)
	}
	return wire, pick, nil
}

func (c *Component) ApplyResolvedToParams(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any) {
	launcher := r.ApplyToParams(params, PermissionModeSupported(r.Runtime, 0, r.LegacyMode))
	if launcher == "" {
		return
	}
	b := assistantwire.ModelBinding{Provider: LauncherProvider(launcher), Model: r.EffectiveModel()}
	if r.WireEffort != "" && !r.Folded {
		b.Effort = r.WireEffort
	}
	if rawOrch, ok := params["orchestrator"]; ok && rawOrch != nil {
		if orch, err := ParseOrchestratorParam(rawOrch); err == nil && orch != nil {
			b.Orchestrator = orch.Value()
		}
	}
	c.stampBindingFingerprints(ctx, params, b)
}

// IsTerminalLauncherSource reports whether a launcher's provenance represents a terminal pane rather than a runtime
// or desktop app. Empty is a legacy shell launcher (proto.Launcher).
func IsTerminalLauncherSource(source, agent string) bool {
	source = compat.Source(source)
	if source == "persona" && agent == "agy" {
		return false // managed agy starts on its runtime (node/runtimes_start.go), not a pane
	}
	return source == "" || source == "zshrc" || source == "path" || source == "persona" || source == "builtin" && agent == "claude"
}
