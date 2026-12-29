package models

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEffortClampedAndSuffixFolded(t *testing.T) {
	d := testDecl()
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "m1", Effort: "max"}, "")
	if v.Level() != proto.CombinationNotice || v.WireEffort != "high" || !slices.Contains(reasonCodes(v), proto.ReasonEffortClamped) {
		t.Fatalf("clamp = %+v", v)
	}
	if got := clampEffort("medium", []string{"high", "max"}); got != "high" {
		t.Fatalf("clamp below the weakest = %q", got)
	}
	modelList := channelModels([]proto.ProviderModel{{ID: "m"}, {ID: "m-high"}, {ID: "m-low"}, {ID: "solo-high"}}, proto.ProtocolOpenAIChat)
	if len(modelList) != 2 || modelList[0].Canonical != "m" || !slices.Equal(modelList[0].Efforts, []string{"low", "high"}) ||
		len(modelList[0].Edges) != 1 || modelList[0].Edges[0].EffortVia != proto.EffortModelSuffix {
		t.Fatalf("folded = %+v", modelList)
	}
	if modelList[1].Canonical != "solo-high" {
		t.Fatalf("an id whose base is not listed is a model of its own: %+v", modelList[1])
	}
	ch := proto.ChannelSupply{Name: "s", Kind: proto.ChannelManaged, Runtime: "pi",
		Endpoints: []proto.WireProtocol{proto.ProtocolOpenAIChat}, Models: modelList}
	d.Channels["s"] = ch
	d.Runtimes["pi"] = proto.RuntimeCapability{Runtime: "pi", Protocols: []proto.WireProtocol{proto.ProtocolOpenAIChat}}
	d.Aliases = append(d.Aliases, ExecAlias{Name: "s-pi", Spec: proto.ExecutionSpec{Runtime: "pi", Channel: "s"}})
	v = d.Judge(proto.ExecutionSpec{Runtime: "pi", Channel: "s", Model: "m-high"}, "")
	if v.Blocked() || v.Spec.Model != "m" || v.Spec.Effort != "high" || v.WireModel != "m-high" {
		t.Fatalf("suffix model = %+v", v)
	}
}

// A Claude model no one gave thinking levels (a gateway's list, a launcher set up only through its env, whose alias
// names the model) is offered at every level the catalog knows for it, in any spelling, rather than once at its
// default: the model panel offered Opus 5.5 at "Automatic" alone. A model the catalog does not know, one that takes no
// level, a launcher that names no model and a runtime that takes no level are judged once, as before.
func TestVerdictsOfferTheCatalogsLevelsForAModelWithoutItsOwn(t *testing.T) {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	messages := []proto.WireProtocol{proto.ProtocolAnthropicMessages}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude", Endpoints: messages,
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5[1m]", Name: "Opus 5.5"},
			{Canonical: "vendor/claude-opus-5-5-20261101"},
			{Canonical: "relay-large", DefaultEffort: "high"},
			{Canonical: "claude-opus-5", EffortWire: &proto.EffortWire{Via: proto.EffortNone}},
		}}
	d.Channels["omp-gw"] = proto.ChannelSupply{Name: "omp-gw", Kind: proto.ChannelManaged, Runtime: "omp", Endpoints: messages,
		Models: []proto.ChannelModel{{Canonical: "claude-opus-5-5"}}}
	for _, name := range []string{"shell:work", "shell:plain"} {
		d.Channels[name] = proto.ChannelSupply{Name: name, Kind: proto.ChannelExternalShell, Runtime: "claude"}
	}
	d.Machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude", "omp"},
		Channels: []string{"gw", "omp-gw", "shell:work", "shell:plain"}}
	d.Aliases = []ExecAlias{
		{Name: "work", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:work", Model: "claude-opus-5-5[1m]"}},
		{Name: "plain", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "shell:plain"}},
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)

	got := map[string][]string{}
	for _, v := range d.Verdicts("m1", i18n.Lang("en")) {
		if !v.Recommended {
			t.Fatalf("not recommended: %+v", v)
		}
		key := v.Spec.Channel + " " + v.Spec.Model
		got[key] = append(got[key], v.Spec.Effort)
	}
	all := []string{"low", "medium", "high", "xhigh", "max"}
	for key, want := range map[string][]string{
		"gw claude-opus-5-5[1m]":             all,
		"gw vendor/claude-opus-5-5-20261101": all,
		"shell:work claude-opus-5-5[1m]":     all,
		"gw relay-large":                     {"high"},
		"gw claude-opus-5":                   {""},
		"omp-gw claude-opus-5-5":             {""},
		"shell:plain ":                       {""},
	} {
		if !slices.Equal(got[key], want) {
			t.Errorf("%s: efforts %q, want %q", key, got[key], want)
		}
	}
}

// A spec keeps its canonical model in every record; the upstream's id (an effort carried as its suffix) and the alias
// are made only where a turn goes out to a computer, beside the spec as "exec".
func TestSpecGoesOutAsExecTurn(t *testing.T) {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["ag"] = proto.ChannelSupply{Name: "ag", Kind: proto.ChannelManaged,
		Endpoints:   []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{{Canonical: "gemini-4-neon", Efforts: []string{"high", "xhigh"},
			EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix}}}}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	d.Aliases = []ExecAlias{{Name: "ag", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}}}
	p, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon-xhigh"}, "")
	if err != nil || p.Spec.Model != "gemini-4-neon" || p.Spec.Effort != "xhigh" || p.Launcher != "ag" {
		t.Fatalf("projected = %+v %v", p, err)
	}
	out, ok := d.ExecTurnOf(p.Spec)
	if !ok || out.Launcher != "ag" || !out.Folded || out.Turn.WireModel != "gemini-4-neon-xhigh" || out.Turn.WireEffort != "" ||
		out.Turn.Spec != (proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"}) {
		t.Fatalf("exec turn = %+v %v", out, ok)
	}
	if _, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "codex", Channel: "ag"}, ""); err == nil {
		t.Fatal("codex has no protocol on ag, yet projected")
	}
	if _, ok := d.ExecTurnOf(proto.ExecutionSpec{Model: "m"}); ok {
		t.Fatal("a pick without a spec went out as one")
	}
	// No alias runs the pair: nothing to start it with on a computer.
	d.Aliases = nil
	if _, err := d.ProjectSpec("", proto.ExecutionSpec{Runtime: "claude", Channel: "ag"}, ""); err == nil {
		t.Fatal("a pair no alias runs was projected")
	}
}

// The channels' sealed fields, and those of the ledger that keeps their earlier versions, are re-sealed by the key
// rotation.
func TestTheChannelsSealedFieldsAreReSealed(t *testing.T) {
	for key, typ := range map[string]reflect.Type{ExecChannelsKey: reflect.TypeOf(StoredChannel{}),
		execChannelLedgerKey: reflect.TypeOf(ledgerChannel{}), execChannelLedgerLaunchersKey: reflect.TypeOf(ledgerLauncher{})} {
		i := slices.IndexFunc(db.SealedSettings(), func(s db.SealedSetting) bool { return s.Key == key })
		if i < 0 || !db.SealedSettings()[i].List {
			t.Fatalf("%s is not a list in db.SealedSettings", key)
		}
		sealed := sealedJSONFields(typ)
		if len(sealed) == 0 {
			t.Fatalf("no sealed field found in %s", typ)
		}
		for _, name := range sealed {
			if !slices.Contains(db.SealedSettings()[i].Fields, name) {
				t.Errorf("%s's %s is sealed and not re-sealed by the key rotation", typ, name)
			}
		}
	}
	if got := persistedLaunchers(nil); got == nil {
		t.Fatal("persistedLaunchers(nil) must store an empty list, not null")
	}
}

// A managed provider model saved with NoEffort: true carries EffortWire{Via: EffortNone} into ChannelModel so verdicts
// judge it once without catalog effort backfill and explicit effort requests warn as ignored. The reverse projection
// (storedChannel.providerModels) preserves EffortNone as ProviderModel.NoEffort.
func TestChannelModelsAndVerdictsHonorNoEffort(t *testing.T) {
	modelList := channelModels([]proto.ProviderModel{
		{ID: "claude-opus-5-5", NoEffort: true},
		{ID: "claude-sonnet-5", NoEffort: true, Efforts: []string{"low"}, DefaultEffort: "low"},
		{ID: "claude-opus-5"},
	}, proto.ProtocolAnthropicMessages)
	if len(modelList) != 3 {
		t.Fatalf("models = %+v", modelList)
	}
	for _, idx := range []int{0, 1} {
		m := modelList[idx]
		if m.EffortWire == nil || m.EffortWire.Via != proto.EffortNone || len(m.Efforts) != 0 || m.DefaultEffort != "" {
			t.Errorf("channelModels[%d] (%s) = %+v, want EffortWire{Via: none} and empty efforts", idx, m.Canonical, m)
		}
	}
	if m := modelList[2]; m.EffortWire != nil || len(m.Efforts) != 0 {
		t.Errorf("channelModels[2] (%s) = %+v, want unknown efforts (nil EffortWire)", m.Canonical, m)
	}

	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["gw"] = proto.ChannelSupply{Name: "gw", Kind: proto.ChannelManaged, Runtime: "claude",
		Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, Models: modelList}
	d.Machines["m1"] = proto.MachineReadiness{Machine: "m1", Online: true, Known: true, Runtimes: []string{"claude"},
		Channels: []string{"gw"}}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)

	got := map[string][]string{}
	for _, v := range d.Verdicts("m1", i18n.Lang("en")) {
		key := v.Spec.Channel + " " + v.Spec.Model
		got[key] = append(got[key], v.Spec.Effort)
	}
	all := []string{"low", "medium", "high", "xhigh", "max"}
	for key, want := range map[string][]string{
		"gw claude-opus-5-5": {""},
		"gw claude-sonnet-5": {""},
		"gw claude-opus-5":   all,
	} {
		if !slices.Equal(got[key], want) {
			t.Errorf("%s: verdicts efforts %q, want %q", key, got[key], want)
		}
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "gw", Model: "claude-opus-5-5", Effort: "high"}, "m1"); v.WireEffort != "" || !slices.Contains(reasonCodes(v), proto.ReasonEffortIgnored) {
		t.Errorf("judge explicit effort on NoEffort model = %+v, want ReasonEffortIgnored and empty wireEffort", v)
	}

	ch := StoredChannel{
		Name: "ch",
		Models: []proto.ChannelModel{
			{Canonical: "claude-opus-5-5", EffortWire: &proto.EffortWire{Via: proto.EffortNone}},
			{Canonical: "claude-opus-5"},
		},
	}
	pms := ch.ProviderModels()
	if len(pms) != 2 || !pms[0].NoEffort || len(pms[0].Efforts) != 0 || pms[1].NoEffort {
		t.Errorf("storedChannel.providerModels() = %+v, want [0].NoEffort=true and [1].NoEffort=false", pms)
	}
}

// Claude Code on a gateway that serves Gemini over Messages: the protocols meet, the families do not, so it is an
// experimental bridge (allowed, with a notice); the effort travels as the model id's suffix and not as --effort.
func TestCrossFamilyBridgeAndSuffixEffort(t *testing.T) {
	d := ExecDecl{Runtimes: MergeRuntimeCaps(BuiltinRuntimeCaps(), nil), Channels: map[string]proto.ChannelSupply{},
		Machines: map[string]proto.MachineReadiness{}}
	d.Channels["ag"] = proto.ChannelSupply{Name: "ag", Kind: proto.ChannelManaged,
		Endpoints:   []proto.WireProtocol{proto.ProtocolAnthropicMessages, proto.ProtocolOpenAIResponses, proto.ProtocolGeminiNative},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough},
		Models: []proto.ChannelModel{{Canonical: "gemini-4-neon", Efforts: []string{"high", "xhigh"},
			EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix, Map: map[string]string{"xhigh": "gemini-4-neon-xhigh"}}}}}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	if got := d.Channels["ag"].Runtimes; !slices.Equal(got, []string{"agy", "claude", "codex", "omp"}) {
		t.Fatalf("runtimes by protocol = %v", got)
	}
	v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"}, "")
	if v.Blocked() || v.Tier != proto.EdgeBridgedExperimental || !slices.Contains(reasonCodes(v), proto.ReasonBridgedExperimental) ||
		v.WireModel != "gemini-4-neon-xhigh" || v.WireEffort != "" || v.Launcher != "" {
		t.Fatalf("claude running gemini = %+v", v)
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon-high"}, ""); v.Spec.Model != "gemini-4-neon" ||
		v.Spec.Effort != "high" || v.WireModel != "gemini-4-neon-high" {
		t.Fatalf("a suffixed id = %+v", v)
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "agy", Channel: "ag", Model: "gemini-4-neon"}, ""); v.Tier == proto.EdgeBridgedExperimental || v.Blocked() {
		t.Fatalf("agy running gemini = %+v", v)
	}
	if v := d.Resolve(proto.ExecutionSpec{Channel: "ag", Model: "gemini-4-neon"}, ""); v.Spec.Runtime != "agy" {
		t.Fatalf("resolve prefers the family's own runtime: %+v", v)
	}
	// An explicitly declared runtime that is not a managed adapter is unmanaged on a managed channel: the hub does not
	// project channel aliases for it. This uses a synthetic runtime instead of the former static built-in pi row; pi is
	// now covered by discovery or assistant.execution (see TestBuiltinRuntimeCapsExcludeStaticPi).
	d.Runtimes["external-shell"] = proto.RuntimeCapability{
		Runtime:   "external-shell",
		Protocols: []proto.WireProtocol{proto.ProtocolAnthropicMessages},
	}
	if v := d.Judge(proto.ExecutionSpec{Runtime: "external-shell", Channel: "ag"}, ""); reasonCodes(v)[0] != proto.ReasonRuntimeUnmanaged {
		t.Fatalf("an explicitly declared but unmanaged runtime = %+v", v)
	}
}

// The alias an older computer reads carries the launch tuning kept for its slot, and keepAliasName keeps it when a
// name without tuning replaces it.
func TestChannelAliasKeepsLaunchTuning(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	c := StoredChannel{Name: "gw", BaseURL: "https://gw.example.com",
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}, {Protocol: proto.ProtocolOpenAIResponses}}}
	c.KeepAliasName(ChannelAliasName{Runtime: "claude", Name: "gw", SmallModel: "s", CompactWindow: 120000})
	c.KeepAliasName(ChannelAliasName{Runtime: "codex", Name: "gw-cx", Args: []string{"--x"}})
	c.KeepAliasName(ChannelAliasName{Runtime: "claude", Name: "gw", Model: "m2"})
	got := map[string]StoredLauncher{}
	for _, r := range c.Runs(caps) {
		got[r.Name] = c.Alias(r)
	}
	if l := got["gw"]; l.SmallModel != "s" || l.CompactWindow != 120000 || l.Model != "m2" {
		t.Fatalf("claude alias = %+v", l.ManagedLauncher)
	}
	if l := got["gw-cx"]; !slices.Equal(l.Args, []string{"--x"}) || l.SmallModel != "" {
		t.Fatalf("codex alias = %+v", l.ManagedLauncher)
	}
	got["gw-cx"].Args[0] = "changed"
	if r := c.AliasNames[slices.IndexFunc(c.AliasNames, func(n ChannelAliasName) bool { return n.Name == "gw-cx" })]; r.Args[0] != "--x" {
		t.Fatalf("the alias shares the channel's args: %+v", r)
	}
}

// A channel stored with bindings (before endpoints had fields) reads as endpoints and alias names: the names, the
// per-binding Base URL and a direct API binding all survive.
func TestLegacyStoredBindingsRead(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	var c StoredChannel
	raw := `{"name":"gw","base_url":"https://gw.example.com","endpoints":["anthropic_messages","openai_responses"],
		"bindings":[{"runtime":"codex","alias":"gw-cx","base_url":"https://gw.example.com/v1"},{"api":"messages","alias":"gw-api","runtime":""}]}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	runs := c.Runs(caps)
	names := map[string]ChannelRun{}
	for _, r := range runs {
		names[r.Name] = r
	}
	if r := names["gw-cx"]; r.Runtime != "codex" || r.BaseURL != "https://gw.example.com/v1" {
		t.Fatalf("codex = %+v (%+v)", r, runs)
	}
	if r := names["gw-api"]; r.API != "messages" || r.Protocol != proto.ProtocolAnthropicMessages {
		t.Fatalf("direct API = %+v", r)
	}
	if _, ok := names["gw-claude"]; !ok {
		t.Fatalf("claude speaks Messages and runs under the default name: %+v", runs)
	}
	v := c.View(caps)
	if out, _ := json.Marshal(v); strings.Contains(string(out), `"bindings"`) || len(v.Aliases) != len(runs) {
		t.Fatalf("view = %s", out)
	}
}

// The built-in capability list declares only the managed adapters Persona ships. pi stays a supported external
// runtime (launcher discovery, its native channel and the node pi provider path), but its wire protocols are not a
// static hub truth: a deployment that binds pi to a managed channel declares them through assistant.execution
// (MergeRuntimeCaps). The former static pi row made the catalog claim protocols no node reported.
func TestBuiltinRuntimeCapsExcludeStaticPi(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	if _, ok := caps["pi"]; ok {
		t.Fatalf("BuiltinRuntimeCaps must not declare a static pi capability: %+v", caps["pi"])
	}
	for _, runtime := range []string{"claude", "omp", "codex", "agy"} {
		c, ok := caps[runtime]
		if !ok || !c.Managed {
			t.Fatalf("managed built-in runtime %q missing or not marked managed: %+v", runtime, c)
		}
	}
	d := ExecDecl{Runtimes: caps, Channels: map[string]proto.ChannelSupply{
		"ag": {Name: "ag", Kind: proto.ChannelManaged, Endpoints: []proto.WireProtocol{proto.ProtocolAnthropicMessages}},
	}}
	if codes := reasonCodes(d.Judge(proto.ExecutionSpec{Runtime: "pi", Channel: "ag"}, "")); len(codes) == 0 || codes[0] != proto.ReasonRuntimeUnknown {
		t.Fatalf("pi without a declaration should judge runtime_unknown, got codes %v", codes)
	}
}

func TestChannelUnknownEmptyUsesUnconfiguredCopyAndKeepsNamedCopy(t *testing.T) {
	caps := MergeRuntimeCaps(BuiltinRuntimeCaps(), nil)
	d := ExecDecl{Runtimes: caps, Channels: map[string]proto.ChannelSupply{}}
	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		emptyVerdict := d.Resolve(proto.ExecutionSpec{Runtime: "claude"}, "").ProtoVerdict(lang)
		if emptyVerdict.Level != proto.CombinationBlocked || len(emptyVerdict.Reasons) == 0 || emptyVerdict.Reasons[0].Code != proto.ReasonChannelUnknown {
			t.Fatalf("%s empty channel verdict = %+v, want blocked channel_unknown", lang, emptyVerdict)
		}
		wantEmpty := i18n.T(lang, "assistant-execution.reason_channel_unconfigured")
		if emptyVerdict.Reasons[0].Text != wantEmpty {
			t.Errorf("%s empty channel text = %q, want %q", lang, emptyVerdict.Reasons[0].Text, wantEmpty)
		}
		if strings.Contains(emptyVerdict.Reasons[0].Text, "「」") || strings.Contains(emptyVerdict.Reasons[0].Text, `""`) {
			t.Errorf("%s empty channel text rendered empty quotes: %q", lang, emptyVerdict.Reasons[0].Text)
		}

		namedVerdict := d.Resolve(proto.ExecutionSpec{Runtime: "claude", Channel: "foo"}, "").ProtoVerdict(lang)
		wantNamed := i18n.T(lang, "assistant-execution.reason_channel_unknown", i18n.Args{"channel": "foo"})
		if len(namedVerdict.Reasons) == 0 || namedVerdict.Reasons[0].Text != wantNamed {
			t.Errorf("%s named channel text = %+v, want %q", lang, namedVerdict.Reasons, wantNamed)
		}
	}
}
