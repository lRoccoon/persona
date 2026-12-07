package extmgr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Plugins (docs/extensions/extensions.md): one registry of every plugin — built into personad, written in hub.json, installed on
// this machine — and the plugin host running them. A plugin's contributions plug into the hub where they belong: a
// connector into the connector registry, a voice plugin into the app's voice conversation (relayed under
// /api/v1/plugins/<id>/…).

// ExtensionConfig is hub.json's plugins[]: a process the hub runs next to itself (docs/extensions/extensions.md "Extensions in
// hub.json"). The hub starts it, restarts it when it exits and relays /api/v1/plugins/{id}/… to the HTTP server it
// serves on the unix socket in PERSONA_PLUGIN_SOCKET (WebSockets included). Without a command the plugin runs elsewhere
// and only its socket is here (e.g. forwarded with ssh -R from a machine that reaches what the plugin needs). The
// registry gives it a manifest made from the entry; it is changed in hub.json only.
type ExtensionConfig struct {
	ID       string            `json:"id"`
	Name     string            `json:"name,omitempty"`
	Kind     string            `json:"kind"`
	Command  string            `json:"command,omitempty"`
	Socket   string            `json:"socket,omitempty"` // default ~/.persona/plugins/<id>.sock
	Args     []string          `json:"args,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Dir      string            `json:"dir,omitempty"` // working directory; "~/" is the hub machine's home
	Disabled bool              `json:"disabled,omitempty"`
	// Config is the plugin's own settings, handed over as JSON in PERSONA_PLUGIN_CONFIG (the built-in voice plugin's
	// providers, docs/extensions/extensions.md "Built-in voice extension").
	Config json.RawMessage `json:"config,omitempty"`
}

// ExtensionView is a plugin as the app sees it (GET /api/v1/plugins). id, name, kind, status and error are what it has
// always said; the rest came with the plugin base.
type ExtensionView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Status string `json:"status"` // disabled | needs_setup | incompatible | stopped | starting | running | error
	Error  string `json:"error,omitempty"`

	Version            string              `json:"version,omitempty"`
	Source             string              `json:"source,omitempty"` // builtin | hub.json | installed
	Enabled            bool                `json:"enabled"`
	Description        string              `json:"description,omitempty"`
	Clients            []string            `json:"clients,omitempty"`
	IconURL            string              `json:"icon_url,omitempty"`
	Downloads          *int64              `json:"downloads,omitempty"`
	DownloadsUpdatedAt string              `json:"downloads_updated_at,omitempty"`
	Contributes        map[string][]string `json:"contributes,omitempty"`
	NeedsSetup         []string            `json:"needs_setup,omitempty"`
	Warnings           []string            `json:"warnings,omitempty"`

	// A plugin from a market (extension_autoupgrade.go): its own auto-upgrade switch, why that switch does not apply
	// now ("market_removed": its market is no longer registered; "disabled": the extension is switched off; the switch
	// is kept either way), the market it upgrades from (kept after that market is removed, so removing a market can say
	// which extensions stop upgrading), its newer version and what happened last with an upgrade.
	AutoUpgrade       *bool                 `json:"auto_upgrade,omitempty"`
	AutoUpgradePaused string                `json:"auto_upgrade_paused,omitempty"`
	Market            string                `json:"market,omitempty"`
	Upgrade           *ExtensionUpgrade     `json:"upgrade,omitempty"`
	UpgradeNote       *ExtensionUpgradeNote `json:"upgrade_note,omitempty"`
	// Nodes: its program on each computer it is switched on for (extension_nodes.go), for a plugin with one.
	Nodes []ExtensionNodeView `json:"nodes,omitempty"`
	// NodeStatus summarizes Nodes across machines; when the hub runs no process of its own for the plugin, its
	// Status is aggregated from this instead of saying "stopped" while the program runs on every machine.
	NodeStatus *ExtensionNodeStatusView `json:"node_status,omitempty"`
	// Sandbox: an installed extension's sandbox and its connections through the egress proxy (extension_sandbox.go).
	Sandbox *SandboxView `json:"sandbox,omitempty"`
	// Auth is its sign-in (manifest.auth, extension_auth.go); Tools the command-line programs this version runs with
	// (manifest.tools).
	Auth  *ExtensionAuth      `json:"auth,omitempty"`
	Tools []ExtensionToolView `json:"tools,omitempty"`
	// Attached: an extension running on its own that the manager reaches on its sockets (a remote: install), and how it
	// is connected.
	Attached *ExtensionAttached `json:"attached,omitempty"`
	// MarketSignature: how an extension installed from a market was verified (extension_market_keys.go).
	// State: official | signed | key_removed | unsigned | market_invalid.
	MarketSignature *MarketSignatureView `json:"market_signature,omitempty"`

	// manifest carries the immutable declaration used for this view into detailOut.
	manifest *extension.Manifest
}

// ExtensionAttached is how an attached extension is connected (docs/extensions/extensions.md "Attached extensions").
type ExtensionAttached struct {
	Online bool `json:"online"`
	// Since is when it came online or went offline (none while it is switched off or nothing needs it), in the user's
	// zone.
	Since time.Time `json:"since,omitzero"`
	// Error is why it is offline, also while its status is still starting.
	Error string `json:"error,omitempty"`
	// Version is the version the program says it is, when that is not the approved Version: it is not used until
	// that version is approved.
	Version string `json:"version,omitempty"`
}

// ExtensionToolView is one of an extension's command-line programs: Reused when it is the machine's own copy.
type ExtensionToolView struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
	Reused  bool   `json:"reused,omitempty"`
}

// Statuses besides the host's.
const (
	extensionDisabled     = "disabled"
	extensionNeedsSetup   = "needs_setup"
	extensionIncompatible = "incompatible"
)

var extensionIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// hubExtension is one plugin as the hub runs it now.
type hubExtension struct {
	recordUpdatedAt  time.Time
	settingsEpoch    *uint64
	contributionsMu  sync.Mutex
	contributions    map[string][]extension.ExportedContribution
	invalid          invalidations
	modelChannel     modelChannelDebouncer
	webBundleActions checkLimiter

	id     string
	kind   string
	socket string // its HTTP socket, when it serves HTTP
	proxy  *httputil.ReverseProxy
	client *http.Client
	// proxyTransport is proxy's: closeIdle closes its idle connections.
	proxyTransport *http.Transport

	pending   bool // made before the plugins start (newExtensions): startExtensions runs it
	builtinUI func(context.Context, extension.UIParams) *extension.View
	proc      *host.Proc   // nil while it does not run (disabled, needs setup, incompatible, nothing to run)
	conns     []*proc.Conn // its connectors
	links     []*proc.Link // theirs, to proc
	status    string       // when proc is nil
	err       string

	// gateCommands are the commands of its assistant gates (the gate files' command), read when it starts, for an enabled
	// extension without a problem whether or not it runs a program (the ones assistantGates reads): which writes the
	// node's gate proxy reports (lark.sent) are its own (sent_recall_gate.go).
	gateCommands []string
	// recallNotBefore is when this install of an installed extension began (zero for any other: a built-in or a dev one is
	// not replaced by another under its id): a ledger row from before it was not the extension's (sent_recall_gate.go).
	recallNotBefore time.Time

	// agentSources are its agent_sources registered with the agents service (extension_agents.go).
	agentSources []string
	// stats count its calls, runs and log (extension_metrics.go); nil in tests that make one by hand.
	stats *extensionStats
}

// healthy says whether its HTTP side answers /health.
func (p *hubExtension) healthy(ctx context.Context) bool { return p.proc != nil && p.proc.Healthy(ctx) }

func (p *hubExtension) stop() {
	p.invalid.retire()
	p.modelChannel.retire()
	if p.proc != nil {
		p.proc.Stop()
		if release := p.proc.Spec().Release; release != nil {
			release()
		}
	}
	p.closeIdle()
}

type runtimeApplyLock struct {
	mu   sync.Mutex
	refs int
}

// plugins is the registry and what runs of it.
type extensions struct {
	// checks limit how often each extension's settings.check runs (extension_settings_check.go).
	checks checkLimiter
	// resolves limit how often each secret provider is asked for a value; words keeps references' descriptions
	// (secret_providers.go).
	resolves checkLimiter
	words    secretWords
	kept     keptSecrets // resolved launcher keys (secret_kept.go)
	dir      string      // the hub's data directory
	root     string      // where the extensions are kept: <dir>/extensions (extensionsRoot)
	reg      *extension.Registry
	// loadFailed records that reg.Load failed at startup so installed extension settings cannot be trusted.
	loadFailed atomic.Bool
	// logf is the hub's log, each line about an extension kept with its log too; journal only the hub's (the host's
	// lines reach the extension's log through its Observe).
	logf, journal func(string, ...any)
	// stats are how the extensions run (extension_metrics.go).
	stats *extensionMetrics
	// switchMu puts the user's Enabled switches one after another (switchExtension, enableChannel): a pack's switch
	// reads and writes its record of members (#1830). Taken before any registry operation, never inside one.
	switchMu sync.Mutex
	// packageMu serializes package changes with automatic rollback and data restoration.
	// Registry callbacks may take a runtime lock, but must not acquire packageMu.
	packageMu sync.Mutex

	h            *Manager
	ctx          context.Context
	mu           sync.Mutex
	byID         map[string]*hubExtension
	runtimeLocks map[string]*runtimeApplyLock
	// messaging coalesces the messaging sources' changes before they reach the apps (extension_messaging.go).
	messaging messagingChanges
	// dropLogs folds repeated contribution-mismatch drop lines per (extension, gate, target)
	// (drop_log_ratelimit.go); it only aggregates log output, the drop gates themselves are unchanged.
	dropLogs dropLogLimiter
	// skillsSent remembers which skill digests each machine was sent (machine id → *sync.Map of name → digest), so
	// the files go once (again after the hub restarts).
	skillsSent sync.Map
	// programSkills caches the digests of skills with programs per build (extension_skill_programs.go).
	programSkills programSkills
	// agentSkillsState is what each computer took of the skills for its Agents (agent_skills.go).
	agentSkillsState agentSkillsState
	// dataMu guards dataState, what the assistant reads now of the extensions' data instructions
	// (extension_assistant_data.go); nil until first read from the store.
	dataMu    sync.Mutex
	dataState *assistantDataState
	// dataLogged: the last line logged about each data contribution, so a lasting problem is logged once (dataLog).
	dataLogged sync.Map
	// markets are the plugin markets (extension_market.go); upgrades their plugins' auto-upgrade
	// (extension_autoupgrade.go).
	markets  markets
	upgrades extensionUpgrades
	// upgradeBackups are the snapshots of data taken before automatic upgrades, held until each one is known to stay
	// (extension_upgrade_backup.go).
	upgradeBackups pendingBackups
	// ops are the installs, upgrades and uninstalls in progress or just over (extension_operations.go).
	ops extensionOps
	// auth is the last sign-in status of the extensions that sign in (extension_auth.go).
	auth authCache
	// loopback holds short-lived one-time tokens for same-machine Web loopback OAuth (extension_auth_loopback.go).
	loopback loopbackAuthStore
	// dev streams what the extensions being written log (extension_dev.go).
	dev devTaps
	// badges are the plugins' badges on their nav_pages' entries ("<plugin>/<ui>" → extension.Badge; extension_ui.go).
	badges sync.Map
	// events, todoEvents and larkEvents keep slow extension programs out of the assistant bus read loop and sync runs:
	// separate queues so a flood of one does not push out another's.
	events     extensionEvents
	todoEvents extensionEvents
	larkEvents extensionEvents
	// filtersSent are the agent filters last handed to the nodes, as JSON (agent_filters.go); nil before the first.
	filtersSent []byte
	// widgets are the views drawn for widgets and the widgets each device has (extension_system.go).
	widgets widgets
	// nodes are plugins' programs on computers (extension_nodes.go).
	nodes extensionNodes
	// sandboxes are the owner's sandbox choices and the egress proxy (extension_sandbox.go).
	sandboxes extensionSandboxes
	// eventGrants are the implied event grants of the extensions installed before their topics needed a scope
	// (event_scope_grants.go).
	eventGrants extensionEventGrants
	// sentLimit is the rate limit of the extensions' sent.record calls (sent_ledger.go).
	sentLimit sentLimiter
	// eventLimit is the rate limit of the extensions' assistant.event calls (extension_assistant_event.go).
	eventLimit eventLimiter
	// voice is the hub.json entry the built-in voice extension took over (nil without one); voiceID the built-in's id
	// once registered, "" when there is none (voice_extension.go).
	voice            *ExtensionConfig
	voiceID          string
	voiceGatewaySent string
	// voiceVolcSent is the Volcengine upstream the built-in voice extension was last started with (voiceVolcSpec).
	voiceVolcSent string
	// hubRelay is how a relayed manager's extensions reach the hub's API (hub_relay.go).
	hubRelay hubRelay
	// moduleSwitch is the manager's run-time module switch (Options.Modules), given when it made the extensions.
	moduleSwitch moduleswitch.Set
}

// newExtensions is the registry with hub.json's plugins: a bad entry is logged and skipped. Built-in and installed ones
// join when the hub attaches its database (attachExtensions).
func newExtensions(dir string, cfgs []ExtensionConfig, logf func(string, ...any)) *extensions {
	return newExtensionsWith(dir, cfgs, logf, moduleswitch.Set{})
}

// newExtensionsWith is newExtensions under the manager's run-time module switch: a hub.json entry that runs a
// switched-off module's program is not taken over by its built-in extension.
func newExtensionsWith(dir string, cfgs []ExtensionConfig, logf func(string, ...any), modules moduleswitch.Set) *extensions {
	root := extensionsRoot(dir, logf)
	ps := &extensions{moduleSwitch: modules, dir: dir, root: root, reg: extension.NewRegistry(root, nil, nil, 0), journal: logf, byID: map[string]*hubExtension{},
		stats: newExtensionMetrics(), resolves: checkLimiter{most: secretResolvesMost, window: secretResolveWindow}}
	// The hub's lines about an extension go into its log too (the host's own go there through the spec's Observe).
	ps.logf = func(format string, args ...any) {
		logf(format, args...)
		ps.stats.hubLine(fmt.Sprintf(format, args...))
	}
	for _, c := range cfgs {
		if !extensionIDPattern.MatchString(c.ID) || (c.Command == "" && c.Socket == "") {
			logf("plugin %q: skipped (needs an id of a-z0-9_- and a command or a socket)", c.ID)
			continue
		}
		if c.Name == "" {
			c.Name = c.ID
		}
		socket, kind := ps.legacySocket(c), c.Kind
		switch {
		case ps.reg.Get(c.ID) != nil || ps.voice != nil && ps.voice.ID == c.ID:
			logf("plugin %q: skipped (duplicate id)", c.ID)
			continue
		case ps.voice == nil && takesOverVoice(ps.modules(), c):
			// `personad voice`: the built-in voice extension under this id (attachExtensions, voice_extension.go).
			taken := c
			ps.voice, socket, kind = &taken, filepath.Join(ps.root, c.ID+".sock"), "voice"
			if c.Socket != "" {
				logf("plugin %q: socket is not used: the built-in voice extension serves on %s", c.ID, socket)
			}
		default:
			if err := ps.reg.AddHubJSON(legacyManifest(c), c, !c.Disabled); err != nil {
				logf("plugin %q: skipped (duplicate id)", c.ID)
				continue
			}
		}
		// Known before it runs: its socket (the model settings ask a voice plugin for its models through it).
		hp := &hubExtension{id: c.ID, kind: kind, socket: socket, status: host.StateStarting, pending: true, stats: ps.stats.of(c.ID)}
		if c.Disabled {
			hp.status = extensionDisabled
		}
		hp.setProxy(c.ID)
		ps.byID[c.ID] = hp
	}
	return ps
}

// legacySocket is where a hub.json plugin serves HTTP.
func (ps *extensions) legacySocket(c ExtensionConfig) string {
	if c.Socket != "" {
		return expandHome(c.Socket)
	}
	return filepath.Join(ps.root, c.ID+".sock")
}

// maxSocketPath is the longest path a Unix socket can have here: sockaddr_un's sun_path less its NUL (macOS 103
// bytes, Linux 107).
const maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// checkSocketPath fails, saying what to do, when path is too long for a Unix socket here; binding it would fail with
// only "invalid argument". An external manager's directory (managers/<id> in the data directory) leaves the least room.
func checkSocketPath(path string) error {
	if len(path) <= maxSocketPath {
		return nil
	}
	return i18n.Err("hub-extensions.socket_path_too_long", i18n.Args{"path": path, "length": len(path), "max": maxSocketPath})
}

// legacyManifest is a hub.json entry as a manifest: a program serving HTTP (no protocol) contributing its kind, run
// from the start, with the hub's API (it has always had the hub's token).
func legacyManifest(c ExtensionConfig) *extension.Manifest {
	kind := c.Kind
	if kind == "" {
		kind = "voice"
	}
	m := &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: c.ID, Name: c.Name, Version: "0.0.0",
		Runtime:          &extension.Runtime{Command: extension.Command{Path: c.Command}, Args: c.Args, RPC: "none", HTTP: true},
		ActivationEvents: []string{extension.OnStartup}, Permissions: extension.Permissions{HubAPI: true},
		Contributes: map[string]json.RawMessage{}}
	item, _ := json.Marshal([]map[string]string{{"id": c.ID, "name": c.Name}})
	m.Contributes[kind] = item
	return m
}

// list is every plugin, by id.
func (ps *extensions) list() []ExtensionView {
	out := []ExtensionView{}
	for _, p := range ps.reg.List() {
		out = append(out, ps.view(context.Background(), p))
	}
	return out
}

func (ps *extensions) summaryView(ctx context.Context, p *extension.Extension) ExtensionView {
	m := p.Full
	l := ps.h.contextLang(ctx)
	v := ExtensionView{ID: p.Record.ID, Name: p.L10n.Name(l, m.Name), Kind: m.Kind(), Version: p.Record.Version, Source: p.Record.Source,
		Enabled: p.Record.Enabled, Description: p.L10n.Description(l, m.Description), Clients: m.Clients, Contributes: m.Contributions(), Warnings: p.WarningTexts(l)}
	if c, ok := p.Legacy.(ExtensionConfig); ok {
		v.Kind, v.Version = c.Kind, ""
	}
	ps.mu.Lock()
	hp := ps.byID[p.Record.ID]
	ps.mu.Unlock()
	switch {
	case !p.Record.Enabled:
		v.Status = extensionDisabled
	case p.Problem != "":
		v.Status, v.Error = extensionIncompatible, p.ProblemText(ps.h.contextLang(ctx))
	case hp == nil:
		v.Status = host.StateStarting
	case hp.proc == nil:
		v.Status, v.Error = hp.status, hp.err
	default:
		v.Status, v.Error = hp.proc.Status()
	}
	if v.Status == extensionNeedsSetup || (hp == nil && p.Record.Enabled) {
		v.NeedsSetup = ps.reg.Missing(ctx, p)
		if len(v.NeedsSetup) > 0 {
			v.Status = extensionNeedsSetup
			v.Error = i18n.T(l, "hub-extensions.missing", i18n.Args{"fields": strings.Join(v.NeedsSetup, i18n.T(l, "hub-extensions.list_separator"))})
		}
	}
	v.Error = i18n.ExtensionStatusText(l, v.Error)
	if p.Record.Remote != nil {
		v.Attached = &ExtensionAttached{}
		if hp != nil && hp.proc != nil && v.Status != host.StateStopped { // stopped: nothing needs it, so not connected
			link := hp.proc.Link()
			v.Attached.Online, v.Attached.Since = link.Online, link.Since
			if !link.Since.IsZero() {
				v.Attached.Since = link.Since.In(ps.h.userLocation()) // `extension list` prints it as it comes
			}
			if !link.Online {
				v.Attached.Error = i18n.ExtensionStatusText(l, link.Why)
			}
			if link.Said != "" && link.Said != p.Record.Version {
				v.Attached.Version = link.Said
				if v.Status == host.StateError {
					key := "extension-status.attached_version"
					if p.Record.AttachedPackage() { // its package's version is the one approved: no upgrade while attached
						key = "extension-status.attached_package_version"
					}
					v.Error = i18n.T(l, key, i18n.Args{"current": link.Said, "approved": p.Record.Version, "id": p.Record.ID})
				}
			}
		}
	}
	if p.Record.Enabled && ps.h != nil && ps.h.hubJSONWaitsForTriageModel(ctx, p) { // runs, but its inbox waits
		v.Status, v.NeedsSetup = extensionNeedsSetup, append(v.NeedsSetup, needsTriageModelSetup(ps.h.contextLang(ctx)))
	}
	if ps.h != nil {
		ps.voiceView(ctx, p, &v)    // runs, but no conversation starts without an upstream (voice_extension.go)
		ps.volcView(ctx, p, &v)     // runs, but nothing transcribes or reads aloud without a key (volc_extension.go)
		ps.imessageView(ctx, p, &v) // no connector until its one Mac is picked (imessage_extension.go)
	}
	if m.NodeProgram() != nil {
		v.Nodes = ps.nodes.views(p.Record.ID)
		// A plugin whose work happens on computers: while the hub runs no process of its own for it (it has none, or
		// its on-call process is idle), its top-level status says what the program does across the machines it is
		// switched on for, not the hub process's idle "stopped" or the declaration-only "running". A live hub process,
		// and the disabled / needs_setup / incompatible states, keep the hub's say; node_status is present only while
		// the aggregate drives the status, so clients never pair a hub-process status with machine counts.
		if aggregated, summary, hasNodes := nodeStatus(v.Nodes); hasNodes {
			hubProcessIdle := hp == nil || hp.proc == nil
			if v.Status == host.StateStopped || (hubProcessIdle && v.Status == host.StateRunning) {
				v.Status = aggregated
				v.Error = ""
				v.NodeStatus = &summary
			}
		}
	}
	return v
}

func (ps *extensions) view(ctx context.Context, p *extension.Extension) ExtensionView {
	v := ps.summaryView(ctx, p)
	v.manifest = p.Full
	if ps.h != nil {
		ps.h.extensionUpgrades().decorate(ctx, &v, p)
		ps.h.decorateMarketMetadata(ctx, &v, p)
		v.MarketSignature = ps.h.marketSignatureOf(ctx, p)
		ps.h.decorateInstalledLogo(&v, p)
	}
	if v.Auth = ps.authView(p, ps.h.contextLang(ctx)); v.Auth != nil && ps.h != nil {
		if line := authWarning(ps.h.contextLang(ctx), v.Auth); line != "" {
			v.Warnings = append(slices.Clone(v.Warnings), line)
		}
	}
	for _, t := range ps.reg.Tools(p.Record.ID, p.Record.Version) {
		v.Tools = append(v.Tools, ExtensionToolView{Name: t.Name, Title: t.Title, Version: t.Version, Reused: t.Reused})
	}
	if st := ps.sandboxOf(ctx, p); st.applies {
		sv := st.SandboxView
		v.Sandbox = &sv
		if st.Why != "" {
			v.Warnings = append(slices.Clone(v.Warnings), st.Why)
		}
	}
	return v
}

// get is the running state of plugin id (nil when none).
func (ps *extensions) get(id string) *hubExtension {
	if ps.reg != nil {
		id = ps.reg.CanonicalID(id)
	}
	return ps.runtimeAt(id)
}

func (ps *extensions) runtimeAt(id string) *hubExtension {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.byID[id]
}

// lockRuntime serializes replacement of a runtime, including its socket and registrations.
func (ps *extensions) lockRuntime(id string) func() {
	ps.mu.Lock()
	if ps.runtimeLocks == nil {
		ps.runtimeLocks = map[string]*runtimeApplyLock{}
	}
	l := ps.runtimeLocks[id]
	if l == nil {
		l = &runtimeApplyLock{}
		ps.runtimeLocks[id] = l
	}
	l.refs++
	ps.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		ps.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(ps.runtimeLocks, id)
		}
		ps.mu.Unlock()
	}
}

func sameExtensionRevision(a, b *extension.Extension) bool {
	return a != nil && b != nil && a.Record.ID == b.Record.ID && a.Full == b.Full && a.Manifest == b.Manifest &&
		a.Record.Version == b.Record.Version && a.Record.UpdatedAt.Equal(b.Record.UpdatedAt) &&
		a.Record.InstalledAt.Equal(b.Record.InstalledAt)
}

// hubSealer seals plugin secrets with secret.key.
type hubSealer struct{ h *Manager }

func (s hubSealer) Seal(plain string) (string, error)  { return s.h.sealKey(plain) }
func (s hubSealer) Open(sealed string) (string, error) { return s.h.openKey(sealed) }

// attachExtensions gives the registry the database, the hub's build and the built-in plugins, reads the rows and
// registers the connectors plugins contribute (startConnectors calls it between the hub's own connectors and Start).
func (h *Manager) attachExtensions(ctx context.Context) {
	if h.extensions == nil {
		h.extensions = newExtensionsWith(h.dataDirOrTemp(), nil, h.logf, h.modules())
	}
	ps := h.extensions
	ps.mu.Lock()
	ps.h, ps.ctx = h, ctx
	ps.mu.Unlock()
	var store extension.Store
	if s, ok := h.store.(extension.Store); ok {
		store = s
	}
	reg := extension.NewRegistry(ps.root, store, hubSealer{h}, h.build.Number)
	for _, p := range ps.reg.List() { // hub.json's
		_ = reg.AddHubJSON(p.Manifest, p.Legacy, p.Record.Enabled)
	}
	reg.RemoteManifest = ps.remoteManifest
	reg.Logf = h.logf                    // what Load did about an interrupted uninstall
	reg.CanEnable = h.canEnableExtension // the inbox's rules (extension_inbox.go)
	reg.PlanCandidates = h.extensionPlanCandidates
	reg.PlanGuard = h.guardExtensionPlan
	// The voice extension's key goes with its address (voice_extension.go).
	reg.BoundSecrets = func(p *extension.Extension, old, next json.RawMessage) []string {
		return append(ps.voiceKeyFollowsURL(p, old, next), directUsageKeysToClear(p, old, next)...)
	}
	reg.SecretNeeds = func(p *extension.Extension, name string, config json.RawMessage) error {
		if err := ps.voiceKeyNeedsURL(p, name, config); err != nil {
			return err
		}
		return directUsageKeyNeedsURL(p, name, config)
	}
	reg.SettingsCheck = ps.settingsCheck // settings_check (extension_settings_check.go)
	// The official imessage package is the built-in Messages connector's hand-off successor with the same inbox
	// admission (its Inbox items enter through the host's built-in path, not extension triage), and its manifest
	// carries only the machines setting by the hand-off shape; exempt that verified official-market package from the
	// generic triage_rules install gate. The exemption is source- and slot-aware (imessageTriageRulesExempt): the
	// id/shape alone is not proof of admission, so a dev directory, browser upload, remote plugin or private-market
	// package with the same shape keeps the gate.
	reg.TriageRulesExempt = imessageTriageRulesExempt
	var own []string
	for _, c := range h.connectors.All() {
		if !slices.Contains(connector.MigratableConnectors, c.ID()) { // a plugin may take these over (connectors_migrate.go)
			own = append(own, c.ID())
		}
	}
	reg.Reserve("connectors", own...)
	// Current and retired app-drawn IDs stay reserved; the hub separately gives its own packs precedence.
	reg.Reserve("looks", extension.BuiltinLooks...)
	reg.Reserve("looks", extension.RetiredLookIDs...)
	// The hub's own assistant tool names are reserved under mcp_tools; the registry also refuses every family of
	// them (extension/mcp_tools.go), so an extension cannot declare ask_more beside ask_user or kb_newthing beside
	// kb_search.
	reg.Reserve("mcp_tools", prompts.ToolNames()...)
	// No agent_sources id is reserved: the hub has no personal agents source of its own (extension_agents.go).
	if err := reg.AddBuiltin(cuaManifest(h), "", false); err != nil { // off until the user turns it on (computer.go)
		h.logf("plugin cua: %v", err)
	}
	if err := reg.AddBuiltin(egoManifest(h), "", false); err != nil { // the same, for ego lite (browser.go)
		h.logf("plugin ego: %v", err)
	}
	if err := reg.AddBuiltinTranslated(iphoneManifest(h), "", false, iphoneTranslations()); err != nil { // the same, for paired iPhones (iphone.go)
		h.logf("plugin iphone: %v", err)
	}
	if m := imessageManifest(h); m != nil { // which Mac's Messages (imessage_extension.go); none without the module
		if err := reg.AddBuiltin(m, "", false); err != nil {
			h.logf("plugin imessage: %v", err)
		} else {
			// #16271: the official imessage package may take this row over (catalog upgrade, rollback and orphan
			// adoption as for volc/voice); a node that announces builtin_handoffs runs the package's reader instead of
			// the compiled-in one.
			reg.AllowBuiltinHandoff(imessageExtensionID)
		}
	}
	h.addCacheMonitor(reg)
	h.addVoiceExtension(ctx, reg, store) // `personad voice`, taking hub.json's entry of it over (voice_extension.go)
	h.addVolcExtension(ctx, reg, store)  // `personad volc`, off until the owner turns it on (volc_extension.go)
	// The rows of a module an installed extension may supply wait unread while nothing may serve them: a built-in's
	// row on a build without it, or any row of a module the modules setting switched off (module_providers.go).
	for _, m := range modapi.ExtensionModules() {
		reg.HoldModule(string(m.ID), !h.modules().On(string(m.ID)))
	}
	loadErr := reg.Load(ctx)
	ps.loadFailed.Store(loadErr != nil)
	if loadErr != nil {
		h.logf("plugins: %v", loadErr)
		// Without every extension read, the computers' Agents would lose the skills of those that were not: none are
		// sent until the manager starts again (agent_skills.go).
		ps.agentSkillsState.hold()
	}
	h.fixMachineSettings(ctx, reg) // machine names typed into settings become ids (extension_machines.go)
	reg.OnChange = ps.changed
	ps.mu.Lock()
	ps.reg = reg
	ps.mu.Unlock()
	go ps.refreshLeaseReadiness(ctx)        // the plugins' lease round answers from memory from the start (#18578)
	ps.loadSandboxes(ctx)                   // before any of them starts (extension_sandbox.go)
	ps.loadEventGrants(ctx, loadErr == nil) // the same: what an older install keeps hearing (event_scope_grants.go)
	for _, p := range reg.DependencyOrder() {
		if len(p.Manifest.Items("connectors")) > 0 {
			ps.apply(ctx, p.Record.ID)
		}
	}
	// A node that connected while the extensions were loading was told of none (agent_filters.go), and was sent no
	// skills for its Agents (agent_skills.go).
	h.agentFiltersChanged(ctx)
	h.syncAgentSkillsEverywhere(ctx)
}

// dataDirOrTemp is where plugins keep their packages and sockets.
func (h *Manager) dataDirOrTemp() string {
	if h.cfg != nil && h.cfg.dir != "" {
		return h.cfg.dir
	}
	return os.TempDir()
}

// startExtensions runs every plugin that is not running yet (connectors' ones run since attachExtensions).
func (h *Manager) startExtensions(ctx context.Context) {
	if h.extensions == nil {
		return
	}
	ps := h.extensions
	ps.mu.Lock()
	if ps.h == nil {
		ps.h = h
	}
	if ps.ctx == nil {
		ps.ctx = ctx
	}
	ps.mu.Unlock()
	for _, p := range ps.reg.DependencyOrder() {
		if hp := ps.get(p.Record.ID); hp == nil || hp.pending {
			ps.apply(ctx, p.Record.ID)
		}
	}
}

// changed is the registry's news: the plugin runs again as it is now; one just upgraded that fails to come up is
// rolled back.
func (ps *extensions) changed(c extension.Change) {
	// The scheduler's off-state fence runs FIRST, before applyRuntime stops or restarts the program: a disable,
	// contribution switch-off, upgrade drop, uninstall or rename must bump the off generation and write the row
	// pause (or delete the rows) synchronously before the mutating registry call returns, so a coalesced change
	// pair cannot leave a due unpaused row for this tick's runDue (#23098 round-3 finding B2). It is wake-only after
	// the durable transition; the loop's reconcile does the rest.
	if ps.h != nil {
		ps.h.scheduleRegistryChanged(ps.runtimeContext(nil), c)
	}
	if ps.h != nil {
		prune := c.Old != nil && c.Old.Full != nil && len(c.Old.Full.WebBundleItems()) != 0
		if c.Kind == "enabled" && !prune {
			next := ps.reg.Snapshot(c.ID)
			prune = next != nil && next.Full != nil && len(next.Full.WebBundleItems()) != 0
		}
		ctx := ps.runtimeContext(nil)
		if c.Old != nil && c.Old.Record.ID != c.ID {
			ps.h.webBundleInstallationChanged(ctx, c.Old.Record.ID, prune)
		}
		ps.h.webBundleInstallationChanged(ctx, c.ID, prune)
	}
	memorySourcesChanged()                                               // the memory sources are read again at the next assembly (memory_sources.go)
	go ps.refreshLeaseReadiness(ps.runtimeContext(context.Background())) // read the readiness again off the lease round's path
	if ps.h != nil && ps.h.opts.TranscriptionChanged != nil {
		defer ps.h.opts.TranscriptionChanged()
	}
	if ps.h != nil && ps.h.opts.TracksChanged != nil {
		defer ps.h.opts.TracksChanged()
	}
	ctx := ps.runtimeContext(nil)
	if c.Kind == "config" {
		ps.settingsMoved(c.ID) // before the restart: the old address is refused from now on
	}
	ps.eventGrantsChanged(ctx, c) // a revision of its own is never granted events by implication (event_scope_grants.go)
	if c.Old != nil && c.Old.Record.ID != c.ID {
		// Retire the old public identity synchronously before opening the same data slot.
		// This is not an uninstall: connector data and upgrade preferences survive.
		ps.apply(ctx, c.Old.Record.ID)
		ps.forgetAuth(c.Old.Record.ID)
		ps.dropNodePackages(c.Old.Record.ID)
		if err := ps.h.moveHandoffRules(ctx, c.Old.Record.ID, c.ID); err != nil { // its Always rules for hand-offs follow it
			ps.logf("plugin %s is %s now: its hand-off rules were not moved: %v", c.Old.Record.ID, c.ID, err)
		}
	}
	var rollbackFrom *extension.Extension
	if c.Kind == "rolled_back" && c.Old != nil {
		rollbackFrom = c.Old
	}
	p, hp := ps.applyRuntime(ctx, c.ID, rollbackFrom)
	ps.notifyAssistantGateChange(ctx, c, p, hp)
	ps.notifyModelChannelsLifecycle(ctx, c, p, hp)
	if ps.voiceID != "" && c.ID != ps.voiceID {
		next, nextVolc := string(ps.voiceGatewaySpec(ctx)), string(ps.voiceVolcSpec(ctx, true))
		ps.mu.Lock()
		changedGW := next != ps.voiceGatewaySent || nextVolc != ps.voiceVolcSent
		ps.mu.Unlock()
		if changedGW {
			// Only the built-in is given the gateway's and Volcengine's upstreams (voiceSpec): a package that took its id
			// is not restarted, which would drop its calls.
			if vp := ps.reg.Get(ps.voiceID); vp != nil && vp.Record.Enabled && ps.isVoice(vp) {
				ps.apply(ctx, ps.voiceID)
			}
		}
	}
	ps.forgetAuth(c.ID) // another version, removed, switched, set up again: ask again
	// The kept values and words go only with the provider, or with its claim on their scheme: an upgrade or a restart
	// keeps them (secret_kept.go, secret_words.go).
	ps.keptProviderChanged(ctx, c)
	ps.wordsProviderChanged(ctx, c)
	// A removed provider's Always rules for hand-offs go with it (secret_handoff_rules.go).
	if c.Kind == "removed" {
		if c.Old != nil && c.Old.Full != nil && ps.h.avatars != nil {
			for _, api := range c.Old.Full.APIs() {
				if api.Prefix == "lark" {
					ps.h.avatars.Drop(larkAvatarCache(c.ID))
				}
			}
			for _, source := range c.Old.Full.Messaging() {
				ps.h.avatars.Drop(messagingAvatarCache(source.ID))
			}
		}
		ps.forgetAssistantData(ctx, c.ID) // what the assistant read of its data directory goes with it
		// What the user let it read of the assistant's sensitive information goes too (#13246): installed again, it
		// starts as a third party's with no grant.
		if _, err := buswire.Call(ctx, assistantCaller(ps.h.callAssistant), assistantwire.ExtensionTrustForgetMethod, assistantwire.ExtensionTrustForget{Extension: c.ID}); err != nil {
			ps.logf("plugin %s removed: its trust was not forgotten: %v", c.ID, err)
		}
		if n, err := ps.h.removeHandoffRules(ctx, c.ID, ""); err != nil {
			ps.logf("plugin %s removed: its hand-off rules were not: %v", c.ID, err)
		} else if n > 0 {
			ps.logf("plugin %s removed: %d hand-off rules with it", c.ID, n)
		}
	}
	switch c.Kind {
	case "removed", "upgraded", "rolled_back": // only the version installed now keeps its packages for computers
		ps.dropNodePackages(c.ID)
	}
	affected := ps.modelChanged(ctx, c)
	nodeChanged := c.Old != nil && c.Old.Manifest.NodeProgram() != nil
	for _, p := range affected {
		nodeChanged = nodeChanged || p.Manifest.NodeProgram() != nil
	}
	if ps.h != nil && nodeChanged {
		ps.h.syncExtensionNodesEverywhere(ctx) // its program on computers starts, changes or stops there (extension_nodes.go)
	}
	if ps.h != nil {
		ps.h.agentFiltersChanged(ctx)       // only when they changed (agent_filters.go)
		ps.h.syncAgentSkillsEverywhere(ctx) // only to computers whose set changed (agent_skills.go)
	}
	if ps.h != nil && textLookupTouched(c.Old, c.ID, ps.reg) {
		ps.h.textLookupChanged() // the apps ask GET /api/v1/text-lookup again
	}
	if ps.h != nil && codeIntelTouched(c.Old, c.ID, ps.reg) {
		ps.h.codeIntelChanged() // the file viewer asks GET /api/v1/machines/{mid}/code-intel/status again
	}
	if ps.h != nil {
		ps.h.sendReport() // its looks came or went: the hub serves them from the report (hub/looks.go)
		if c.Kind == "removed" && c.Old != nil && len(c.Old.Full.Looks()) > 0 && ps.h.opts.Hub != nil {
			var ids []string
			for _, l := range c.Old.Full.Looks() {
				ids = append(ids, l.ID)
			}
			_ = ps.h.opts.Hub.Notify(extwire.EventLooksGone, extwire.LooksGone{IDs: ids})
		}
	}
	if c.ID == cuaExtensionID && ps.h != nil {
		ps.h.computerChanged(ctx)
	}
	if c.ID == egoExtensionID && ps.h != nil {
		ps.h.browserChanged(ctx)
	}
	if c.ID == iphoneExtensionID && ps.h != nil {
		ps.h.iphoneChanged(ctx)
	}
	if c.ID == imessageExtensionID && ps.h != nil {
		ps.h.applyIMessage() // its Mac changed, or it went on or off (imessage_extension.go)
	}
	if c.Kind == "removed" && c.Old != nil && ps.h != nil {
		now := ps.reg.Get(c.ID) // a built-in the removed plugin had taken the place of (Yields) keeps its connectors' sign-in
		for _, id := range c.Old.Manifest.Items("connectors") {
			if now != nil && slices.Contains(now.Manifest.Items("connectors"), id) {
				continue
			}
			if ps.h.hasOwnConnector(id) { // the hub's own is back (a migratable id): its sign-in and settings stay
				continue
			}
			ps.h.forgetConnector(ctx, id)
		}
	}
	if c.Kind == "removed" && c.Old != nil && ps.h != nil && ps.reg.Get(c.ID) == nil {
		if c.Old.Record.StorageKey() != c.ID {
			ps.forgetSandbox(ctx, c.Old.Record.StorageKey())
		}
		ps.h.extensionUpgrades().forget(ctx, c.Old.Record.StorageKey()) // installed again later, it starts afresh (extension_autoupgrade.go)
	}
	if (c.Kind == "upgraded" || c.Kind == "renamed") && c.Old != nil && p != nil && p.Record.Source == extension.SourceInstalled {
		from, to := c.Old.Record.Version, p.Record.Version
		var backup *pendingBackup
		if held, ok := ps.upgradeBackups.take(p.Record.StorageKey(), to, false); ok {
			backup = &held
		}
		go func() {
			rolledBack, why := ps.watchUpgrade(ctx, p, hp, backup)
			if ps.h != nil {
				ps.h.extensionUpgrades().watched(ctx, c.ID, from, to, rolledBack, why)
			}
		}()
	}
	// The scheduler's registry-change entry (synchronous off-pause/delete plus the wake kick) runs as the first
	// statement of this hook via h.scheduleRegistryChanged; nothing scheduler-specific remains at the tail.
}

// watchUpgrade rolls an upgraded plugin back when it does not come up (only one that runs by itself or for a
// connector that is on: a plugin started by calls is not started for this, unless it declares upgrade.health_check),
// or when its upgrade.health check fails, and says whether it did and why. The snapshot of its data taken before an
// automatic upgrade goes back with the old version (extension_upgrade_backup.go).
func (ps *extensions) watchUpgrade(ctx context.Context, p *extension.Extension, hp *hubExtension, backup *pendingBackup) (rolledBack bool, why string) {
	if p == nil || hp == nil || hp.proc == nil {
		return false, ""
	}
	id, checks := p.Record.ID, p.Manifest.UpgradeHealthCheck()
	wctx, cancel := context.WithTimeout(ctx, host.ReadyWithin+5*time.Second)
	defer cancel()
	onCall := hp.proc.Spec().OnCall
	for wctx.Err() == nil {
		if ps.runtimeAt(id) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
			return false, ""
		}
		ch := hp.proc.Changes()
		state, why := hp.proc.Status()
		switch {
		case state == host.StateRunning, state == host.StateStopped && checks && onCall:
			if !checks {
				return false, ""
			}
			why := ps.upgradeHealth(wctx, id, hp)
			if why == "" {
				return false, ""
			}
			if ps.h != nil && extensionHasAnyModelChannels(p) {
				ps.h.notifyModelChannelsChanged(ctx, id, "", assistantwire.ExtensionChannelEventUpgradeFailed, sanitizeChannelDetail(why))
			}
			return ps.rollBackUpgrade(ctx, p, hp, backup, why)
		case state == host.StateError:
			if ps.h != nil && extensionHasAnyModelChannels(p) {
				ps.h.notifyModelChannelsChanged(ctx, id, "", assistantwire.ExtensionChannelEventUpgradeFailed, sanitizeChannelDetail(why))
			}
			return ps.rollBackUpgrade(ctx, p, hp, backup, why)
		}
		select {
		case <-wctx.Done():
		case <-ch:
		}
	}
	return false, ""
}

// runtimeContext is the long-lived lifecycle context for extension processes and manager-owned restarts. Once the
// manager has started, processes follow ps.ctx (or h.ctx), never a caller's short-lived HTTP or RPC request context.
// When no manager context has been attached (isolated unit tests), it detaches cancellation from fallback so request
// teardown cannot kill the process.
func (ps *extensions) runtimeContext(fallback context.Context) context.Context {
	ps.mu.Lock()
	ctx := ps.ctx
	h := ps.h
	ps.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	if h != nil && h.ctx != nil {
		return h.ctx
	}
	if fallback != nil {
		return context.WithoutCancel(fallback)
	}
	return context.Background()
}

// apply makes plugin id run as the registry says: whatever ran of it stops (its connectors leave the registry), and
// it starts again if it is there, switched on, compatible and set up. The started process and its setup belong to the
// manager's lifecycle (runtimeContext), never to a short-lived caller request context.
func (ps *extensions) apply(ctx context.Context, id string) {
	ps.applyRuntime(ctx, id, nil)
}

func (ps *extensions) applyRuntime(ctx context.Context, id string, rollbackFrom *extension.Extension) (*extension.Extension, *hubExtension) {
	unlock := ps.lockRuntime(id)
	defer unlock()
	ctx = ps.runtimeContext(ctx)
	var restore *pendingBackup
	if rollbackFrom != nil {
		if held, ok := ps.upgradeBackups.take(rollbackFrom.Record.StorageKey(), rollbackFrom.Record.Version, true); ok {
			restore = &held
		}
	} else if ps.upgradeBackups.restoring(ps.reg.StorageKeyOf(id)) {
		// The rollback callback will apply the latest settings after restoring the old version's data.
		return nil, nil
	}
	ps.mu.Lock()
	old := ps.byID[id]
	delete(ps.byID, id)
	ps.mu.Unlock()
	why := tokenStopReason(ps.reg.SnapshotExact(id))
	if ps.h != nil {
		ps.h.widgetsDropExtension(id)
		// Wake after the replacement is published, so a catalog refresh sees the new contributions.
		defer ps.h.widgetsWake(id, nil, true)
		ps.h.pageDropExtension(id)
		// Switched off, upgraded (maybe to fewer scopes), uninstalled or reconfigured: its token goes now, and a new
		// one comes with its next start.
		ps.h.extTokens.revoke(id, why)
	}
	ps.forgetEgress(id) // the same for its proxy credential (extension_sandbox.go)
	if ps.h != nil {
		ps.h.forgetImages(id) // and the pictures it served (extension_images.go)
	}
	if old != nil {
		ps.removeAgentSources(old)
		for _, c := range old.conns {
			if ps.h != nil && ps.h.connectors != nil {
				ps.h.removeExtensionConnector(c.ID())
			}
		}
		old.stop()
	}
	if ps.h != nil {
		// Stop waits for the old start/initialize callbacks too: a token minted during shutdown must not survive.
		ps.h.extTokens.revoke(id, why)
	}
	if restore != nil {
		ps.restoreUpgradeBackup(id, *restore)
	}
	p, epoch := ps.reg.SnapshotExactWithSettingsEpoch(id)
	if p == nil {
		// An alias still owns this slot; only a genuine removal forgets its preferences.
		if ps.reg.Get(id) == nil {
			ps.forgetSandbox(ctx, id)
		}
		return nil, nil
	}
	hp := &hubExtension{id: id, kind: p.Manifest.Kind(), stats: ps.stats.of(id), recordUpdatedAt: p.Record.UpdatedAt, settingsEpoch: &epoch}
	hp.webBundleActions.most = 8
	hp.webBundleActions.window = webBundleActionWindow
	if p.Manifest.Exports != nil {
		hp.contributions = ps.reg.ContributionsToContext(ctx, id)
	}
	if c, ok := p.Legacy.(ExtensionConfig); ok {
		hp.kind = c.Kind
	}
	if p.Record.Enabled && p.Problem == "" { // the extensions whose gates the assistant is given (assistantGates), running or not
		hp.gateCommands = gateCommandsOf(p)
	}
	if p.Record.Source == extension.SourceInstalled {
		hp.recallNotBefore = p.Record.InstalledAt
	}
	var published chan struct{}
	switch missing := ps.reg.Missing(ctx, p); {
	case !p.Record.Enabled:
		hp.status = extensionDisabled
	case p.Problem != "":
		hp.status, hp.err = extensionIncompatible, p.Problem
	case len(missing) > 0:
		l := ps.h.contextLang(ctx)
		hp.status, hp.err = extensionNeedsSetup, i18n.T(l, "hub-extensions.missing", i18n.Args{"fields": strings.Join(missing, i18n.T(l, "hub-extensions.list_separator"))})
	case p.Manifest.Runtime == nil:
		hp.builtinUI = ps.cacheMonitorUI(p)
		hp.status = host.StateRunning // nothing to run: its declarations are in effect
	default:
		spec, err := ps.spec(ctx, p, hp)
		if err != nil {
			ps.logf("plugin %s: %v", id, err)
			hp.status, hp.err = host.StateError, err.Error()
			break
		}
		if spec.OnEvent != nil || spec.OnUp != nil {
			published = make(chan struct{})
			if onEvent := spec.OnEvent; onEvent != nil {
				spec.OnEvent = func(event string, params json.RawMessage) {
					<-published
					if ps.runtimeAt(id) == hp {
						onEvent(event, params)
					}
				}
			}
			if onUp := spec.OnUp; onUp != nil {
				spec.OnUp = func() {
					<-published
					if ps.runtimeAt(id) == hp {
						onUp()
					}
				}
			}
		}
		hp.proc = host.Start(ctx, spec)
		for _, l := range hp.links {
			l.Proc = hp.proc
		}
	}
	if hp.socket != "" {
		hp.setProxy(id)
	}
	ps.addAgentSources(id, p.Manifest, hp) // before hp is published: its agentsrc.updated finds them
	ps.mu.Lock()
	ps.byID[id] = hp
	ps.mu.Unlock()
	if published != nil {
		close(published)
	}
	if hp.proc != nil && ps.h != nil && ps.h.connectors != nil {
		for _, c := range hp.conns {
			if err := ps.h.addExtensionConnector(ctx, c, p.Record.Source == extension.SourceBuiltin); err != nil {
				ps.logf("plugin %s: %v", id, err)
			} else if c.ID() == "github" {
				// after this start: the move changes its settings, which restarts it
				go ps.h.migrateGitHubConfig(ctx, id)
			}
		}
	}
	return p, hp
}

// setProxy relays the app's requests to the plugin's HTTP side.
func (hp *hubExtension) setProxy(id string) {
	socket := hp.socket
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	hp.client = &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
	hp.proxyTransport = &http.Transport{DialContext: dial}
	prefix := "/api/v1/extensions/" + id
	hp.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "plugin"
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, prefix)
			if r.Out.URL.Path == "" {
				r.Out.URL.Path = "/"
			}
			// Keep what the caller escaped (an id with "/" in it, as %2F): the plugin reads EscapedPath.
			r.Out.URL.RawPath = ""
			if raw := strings.TrimPrefix(r.In.URL.EscapedPath(), prefix); raw != "" && raw != r.Out.URL.Path {
				r.Out.URL.RawPath = raw
			}
			// The hub has already checked the caller: the plugin never sees the app's credential.
			q := r.Out.URL.Query()
			q.Del("token")
			r.Out.URL.RawQuery = q.Encode()
			r.Out.Header.Del("Authorization")
			r.Out.Host = "plugin"
		},
		Transport:     hp.proxyTransport,
		FlushInterval: -1, // stream (audio, server-sent events) as it comes
		// The plugin says how its answers may be cached (images, emojis); the hub's no-store only when it says nothing.
		// The caller drops the hub's own Cache-Control first (serveExtensionHTTP): the proxy adds headers, it does not
		// replace them, and "no-store, private, max-age=3600" kept the apps from caching anything.
		ModifyResponse: func(res *http.Response) error {
			if res.Header.Get("Cache-Control") == "" {
				res.Header.Set("Cache-Control", "no-store")
			}
			return addLarkAvatarResponse(res)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Cache-Control", "no-store")
			writeErr(w, http.StatusBadGateway, fmt.Errorf("plugin %s is not answering: %w", id, err))
		},
	}
}

// closeIdle closes the idle connections of its client and proxy once it no longer runs: their transports have no
// idle timeout, and an extension served from elsewhere stays up, so each restart would leave them open for good.
func (hp *hubExtension) closeIdle() {
	if hp.client != nil {
		hp.client.CloseIdleConnections()
	}
	if hp.proxyTransport != nil {
		hp.proxyTransport.CloseIdleConnections()
	}
}

// serveExtensionHTTP hands one request to the plugin's HTTP side, counted by route (extension_metrics_relay.go).
func (hp *hubExtension) serveExtensionHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Del("Cache-Control") // set by the hub's auth for its own answers: the plugin's own goes instead
	if hp.stats == nil {
		hp.proxy.ServeHTTP(w, r)
		return
	}
	sw := &relayStatusWriter{ResponseWriter: w}
	start := time.Now()
	hp.proxy.ServeHTTP(sw, r)
	took := time.Since(start)
	if sw.status == http.StatusSwitchingProtocols {
		took = -1 // a WebSocket: how long it was open is not a latency
	}
	hp.stats.Call(httpRoute(hp.id, r.URL.Path), took, httpCode(r, sw.status))
}

// selfExecutable is this very binary (a built-in plugin's "personad").
func selfExecutable() string {
	if self, err := os.Executable(); err == nil {
		return self
	}
	return "personad"
}

// spec is how the host runs p; it also makes p's connectors (hp.conns) and its HTTP socket (hp.socket).
func (ps *extensions) spec(ctx context.Context, p *extension.Extension, hp *hubExtension) (host.Spec, error) {
	s, err := ps.specOf(ctx, p, hp)
	if err == nil {
		ps.applyResourcePolicy(p, &s)
		err = ps.confine(ctx, p, hp, &s) // its sandbox and the egress proxy (extension_sandbox.go)
	}
	// The HTTP socket the manager hands out, where confine left it; the program binds it itself. One that serves only
	// HTTP has nothing to run without it. One that speaks the protocol still starts and its log says why its HTTP side
	// will not: a program that keeps serving the protocol without that socket keeps working (the Go SDK's Main exits).
	if err == nil && s.HTTP && p.Record.Remote == nil && p.Legacy == nil {
		if err = checkSocketPath(s.Socket); err != nil && s.RPC {
			ps.logf("extension %s: %v", p.Record.ID, err)
			err = nil
		}
	}
	s.Env = withExtensionEnv(s.Env)
	return s, err
}

// specOf is spec with only the old names of the extension's variables (PERSONA_PLUGIN_*).
func (ps *extensions) specOf(ctx context.Context, p *extension.Extension, hp *hubExtension) (host.Spec, error) {
	settingsEpoch := hp.settingsEpoch
	if ps.reg != nil && settingsEpoch == nil {
		if snapshot, epoch := ps.reg.SnapshotExactWithSettingsEpoch(p.Record.ID); snapshot != nil {
			p, settingsEpoch = snapshot, &epoch
		}
	}
	m := p.Manifest
	id := p.Record.ID
	s := host.Spec{ID: id, Name: m.Name, Logf: ps.hostLogf()}
	if st := ps.stats.of(id); st != nil {
		s.Observe = st
	}
	if p.Record.Source == extension.SourceDev { // what it logs and the hub's calls to it go to `personad extension dev` too
		s.Observe = &devObserver{next: s.Observe, taps: &ps.dev, id: id}
	}
	hubEnv := ps.hubEnv()
	var hubToken startToken // its token of the hub's API this start (extension_scopes.go)
	if ps.h != nil {
		s.Release = func() { hubToken.release(ps, id) }
		var onRun func(event, detail string)
		if extensionHasAnyModelChannels(p) {
			onRun = func(event, detail string) {
				switch event {
				case host.RunExit:
					ps.notifyModelChannelsProcessState(id, hp, p, assistantwire.ExtensionChannelEventProcessCrashed, detail)
				case host.RunStop:
					ps.notifyModelChannelsProcessState(id, hp, p, assistantwire.ExtensionChannelEventProcessStopped, detail)
				}
			}
			prevUp := s.OnUp
			s.OnUp = func() {
				if prevUp != nil {
					prevUp()
				}
				ps.notifyModelChannelsProcessState(id, hp, p, assistantwire.ExtensionChannelEventProcessRunning, "")
			}
		}
		s.Observe = &runtimeObserver{Observer: s.Observe, release: s.Release, onRun: onRun}
	}
	// A relayed manager hands its extensions no token of the hub's own: those granted it get one of every scope, through
	// its relay (hub_relay.go). An extension of a manager other than the built-in one is told whose it is.
	relayed := ps.h != nil && ps.h.relayed()
	var managerEnv []string
	if ps.h != nil && !ps.h.builtin() {
		managerEnv = []string{"PERSONA_MANAGER=" + ps.h.opts.ManagerID}
	}

	if c, ok := p.Legacy.(ExtensionConfig); ok { // hub.json's, exactly as it has always run
		hp.socket = ps.legacySocket(c)
		s.HTTP, s.Socket, s.Startup = true, hp.socket, true
		if c.Command != "" {
			command := expandHome(c.Command)
			if extension.IsBuiltinCommand(command) {
				if len(c.Args) > 0 && builtinext.ProgramOff(ps.modules(), c.Args[0]) {
					return s, errModuleProgramOff(c.Args[0])
				}
				command = selfExecutable()
			}
			s.Command, s.Args, s.Dir = command, c.Args, expandHome(c.Dir)
			s.Env = append(slices.Clone(hubEnv), "PERSONA_PLUGIN_ID="+c.ID, "PERSONA_PLUGIN_SOCKET="+hp.socket)
			s.Env = append(s.Env, managerEnv...)
			for k, v := range c.Env {
				s.Env = append(s.Env, k+"="+v)
			}
			if len(c.Config) > 0 {
				s.Env = append(s.Env, "PERSONA_PLUGIN_CONFIG="+string(c.Config))
			}
			if relayed {
				start, err := ps.hubStartEnv(&hubToken, p, true)
				if err != nil {
					return s, err
				}
				s.StartEnv = func() []string { return identity.Environment(start()) }
			}
		}
		return s, nil
	}

	rt := m.Runtime
	activation := m.Activation()
	conns := m.Connectors()
	s.RPC = rt.SpeaksRPC()
	s.Startup = slices.Contains(activation, extension.OnStartup)
	s.OnCall = slices.Contains(activation, extension.OnCall) && len(conns) == 0 // a connector's switch holds it instead
	s.OnHTTP = slices.Contains(activation, extension.OnHTTP)
	if len(conns) > 0 {
		s.CallTimeout = 2 * time.Minute // the connector protocol's
	}
	if rt.IsDeno() && p.Record.Remote != nil {
		return s, errors.New("source runtimes cannot use remote process sockets")
	}
	if r := p.Record.Remote; r != nil {
		s.RPCSocket, s.Socket = r.RPCSocket, r.HTTPSocket
		s.RPC, s.HTTP = r.RPCSocket != "", r.HTTPSocket != ""
		hp.socket = r.HTTPSocket
		s.Attached = true
		s.Version = p.Record.Version // the program on the sockets must say it is this one before Init gives it anything
	} else {
		if rt.IsDeno() {
			if err := ps.sourceSpec(ctx, p, &s); err != nil {
				return s, err
			}
		} else {
			cmd, ok := rt.Command.For(runtime.GOOS + "-" + runtime.GOARCH)
			if !ok {
				return s, i18n.Err("hub-extensions.no_program", i18n.Args{"platform": runtime.GOOS + "-" + runtime.GOARCH})
			}
			if extension.IsBuiltinCommand(cmd) {
				if len(rt.Args) > 0 && builtinext.ProgramOff(ps.modules(), rt.Args[0]) {
					return s, errModuleProgramOff(rt.Args[0])
				}
				s.Command = selfExecutable()
			} else {
				s.Command = filepath.Join(p.Dir, filepath.FromSlash(cmd))
			}
			s.Args = rt.Args
		}
		s.Dir = p.Dir
		s.CleanEnv = p.Record.Source == extension.SourceInstalled || p.Record.Source == extension.SourceDev // not the hub's own credentials
		dataDir := ps.reg.DataDir(id)
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return s, err
		}
		s.Env = []string{"PERSONA_PLUGIN_ID=" + id, "PERSONA_PLUGIN_DIR=" + p.Dir, "PERSONA_PLUGIN_DATA=" + dataDir,
			// The same settings also arrive at initialize. Supplying them here
			// lets a supervisor choose a configured interpreter before it can
			// speak RPC; this is configuration, never decrypted secrets.
			"PERSONA_PLUGIN_CONFIG=" + string(ps.reg.Config(p))}
		s.Env = append(s.Env, managerEnv...)
		// Its command-line programs (manifest.tools, installed with this version) first on PATH, for it and what it runs.
		if len(ps.reg.Tools(id, p.Record.Version)) > 0 {
			s.Env = append(s.Env, "PATH="+ps.reg.ToolPath(id, p.Record.Version, os.Getenv("PATH")))
		}
		for k, v := range rt.Env {
			s.Env = append(s.Env, k+"="+v)
		}
		if rt.HTTP {
			hp.socket = filepath.Join(ps.root, p.Record.StorageKey()+".sock")
			s.HTTP, s.Socket = true, hp.socket
			s.Env = append(s.Env, "PERSONA_PLUGIN_SOCKET="+hp.socket)
		}
		if full := p.Record.Granted.FullHub(); full && !relayed {
			s.Env = append(s.Env, hubEnv...)
		} else if (full || len(p.Record.Granted.Hub) > 0) && ps.h != nil {
			start, err := ps.hubStartEnv(&hubToken, p, full)
			if err != nil {
				return s, err
			}
			s.StartEnv = func() []string { return identity.Environment(start()) }
		}
		if !s.RPC { // no initialize to carry them
			secrets, err := ps.programSecrets(ctx, id)
			if err != nil {
				return s, err
			}
			if settingsEpoch != nil && ps.reg.SettingsMoved(id, *settingsEpoch) {
				return s, extension.ErrSettingsMoved
			}
			b, _ := json.Marshal(secrets)
			s.Env = append(s.Env, "PERSONA_PLUGIN_CONFIG="+string(ps.reg.Config(p)), "PERSONA_PLUGIN_SECRETS="+string(b))
		}
		ps.voiceSpec(p, &s) // what the hub.json entry it took over had (voice_extension.go)
	}
	s.Init = func(ctx context.Context) (extension.InitializeParams, error) {
		secrets, err := ps.programSecrets(ctx, id)
		if err != nil {
			return extension.InitializeParams{}, err
		}
		if settingsEpoch != nil && ps.reg.SettingsMoved(id, *settingsEpoch) {
			return extension.InitializeParams{}, extension.ErrSettingsMoved
		}
		info := extension.ExtensionInfo{ID: id, Version: p.Record.Version}
		if p.Record.Remote == nil { // paths on the manager's machine, for the program it runs
			info.Dir, info.DataDir = p.Dir, ps.reg.DataDir(id)
		}
		var build int64
		if ps.h != nil {
			build = ps.h.build.Number
		}
		role, tz, locale := "center", "", ""
		if ps.h != nil && ps.h.isMember() {
			role = "member"
		}
		if ps.h != nil {
			tz, locale = ps.h.userTZName(), string(ps.h.userLang())
		}
		var inboxVisibility json.RawMessage
		if ps.h != nil && ps.h.cfg != nil {
			visibility := ps.h.cfg.Inbox.Visibility
			if err := validateInboxVisibilityCapabilities(visibility, p.Full.Connectors()); err != nil {
				return extension.InitializeParams{}, err
			}
			inboxVisibility = inboxVisibilityForConnectors(visibility, p.Full.Connectors())
		}
		config, err := inboxVisibilityInitializeConfig(ps.reg.Config(p), inboxVisibility)
		if err != nil {
			return extension.InitializeParams{}, err
		}
		params := extension.InitializeParams{Hub: extension.HubInfo{Build: build, ExtensionPoints: extension.PointVersions(), Role: role, Timezone: tz,
			Locale:       locale,
			Capabilities: extension.HubCapabilities()}, Extension: info,
			Config: config, InboxVisibility: inboxVisibility, Secrets: secrets, Granted: p.Record.Granted, Active: map[string][]string{}}
		if ps.h != nil && !ps.h.builtin() {
			params.Hub.Manager = ps.h.opts.ManagerID
		}
		// An attached package granted the full token the old way (hub_api) gets one of every scope instead: never the
		// hub's own, whatever runs on its sockets. One installed from remote: gets none, as before.
		attachedFull := p.Record.AttachedPackage() && p.Record.Granted.FullHub()
		if g := p.Record.Granted; (attachedFull || !g.FullHub() && len(g.Hub) > 0) && ps.h != nil {
			url, err := ps.hubURL()
			if err != nil {
				return extension.InitializeParams{}, err
			}
			// The program the hub started has it already (StartEnv); one elsewhere gets its first here.
			tok := hubToken.current()
			if tok == "" || p.Record.Remote != nil {
				tok = hubToken.renew(ps, p, attachedFull)
			}
			scopes := slices.Clone(g.Hub)
			if attachedFull { // the routes' scopes: model calls and transcription are granted by name only
				scopes = slices.DeleteFunc(extension.EveryScope(), func(s string) bool {
					return s == extension.ScopeModels || s == extension.ScopeTranscription
				})
			}
			params.Hub.URL, params.Hub.Token, params.Hub.Scopes = url, tok, scopes
		}
		for _, c := range conns {
			if ps.h == nil || ps.h.connectorOnForProgram(c.ID) {
				params.Active["connectors"] = append(params.Active["connectors"], c.ID)
			}
		}
		for _, c := range m.Channels() {
			params.Active["channel"] = append(params.Active["channel"], c.ID)
		}
		for point := range m.Contributes { // the rest, without what the user switched off (docs/extensions/extensions.md "Turning contributions on and off")
			if ids := m.Items(point); len(ids) > 0 && point != "connectors" && point != "channel" {
				params.Active[point] = ids
			}
		}
		if m.Exports != nil {
			hp.contributionsMu.Lock()
			params.ContributionsToMe = ps.reg.ContributionsToContext(ctx, id)
			hp.contributions = params.ContributionsToMe
			hp.contributionsMu.Unlock()
		}
		if err := ps.storageStart(ctx, p); err != nil {
			return extension.InitializeParams{}, storeError(ctx, err)
		}
		return params, nil
	}
	s.Accept = func(res extension.InitializeResult) error {
		ps.clearBadges(id)
		var said []extension.ConnectorItem
		_ = json.Unmarshal(res.Contributes["connectors"], &said)
		for _, c := range conns {
			i := slices.IndexFunc(said, func(x extension.ConnectorItem) bool { return x.ID == c.ID })
			switch {
			case i < 0:
				ps.logf("plugin %s: the program does not say it has connector %s (the manifest's is used)", id, c.ID)
			case !sameItem(said[i], c):
				ps.logf("plugin %s: the program declares connector %s as %+v, the manifest as %+v (the manifest's is used)", id, c.ID, said[i], c)
			}
		}
		return nil
	}
	byID := map[string]*proc.Conn{}
	s.Handle = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
			return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "retired extension runtime"}
		}
		if strings.HasPrefix(method, "storage.") {
			// Keep this process's captured epoch/grants. Re-resolving after the
			// preliminary fence could lend a retired run the replacement's scope.
			return ps.storageCall(ctx, p, method, params)
		}
		switch method {
		case kbImportCheckpoint, kbSentMarkers:
			return ps.kbProviderCall(ctx, p, hp, settingsEpoch, method, params)
		case "kb.list", "kb.get", "kb.day", "kb.search", "kb.update", "kb.owner", "kb.recent", "kb.put_recording", "kb.put_doc":
			return ps.extensionKBCall(ctx, id, method, params)
		case "assistant.conversations", "assistant.messages", "assistant.memory", assistantwire.MethodAssistantEntriesList,
			assistantwire.MethodAssistantRulebooksList: // assistant.read, assistant.memory.read, assistant.entries.read (extension_assistant_read.go)
			return ps.extensionAssistantCall(ctx, id, method, params)
		case assistantwire.MethodAssistantEntriesWrite, assistantwire.MethodAssistantEntriesWithdraw: // assistant.entries.write (rulebook_tokens.go)
			return ps.extensionRulebookCall(ctx, id, method, params)
		case "machines.pair_link", "machines.status": // machines.pair / machines.read (extension_machines.go)
			return ps.extensionMachinesCall(ctx, id, method, params)
		case "browser.machines", "browser.run": // browser.run (extension_browser.go)
			return ps.extensionBrowserCall(ctx, id, method, params)
		case assistantwire.MethodAssistantEvent: // assistant.events (extension_assistant_event.go)
			return ps.extensionAssistantEvent(ctx, id, params)
		case "device.relay.devices", "device.relay.call", "device.relay.cancel": // device.relay:<channel> (extension_device_relay.go)
			return ps.extensionDeviceRelayCall(ctx, id, method, params)
		case "model.complete": // assistantwire.MethodModelComplete (extension_model_calls.go)
			return ps.extensionModelCall(ctx, id, params)
		case assistantwire.MethodTranscriptionStart, assistantwire.MethodTranscriptionAudio, assistantwire.MethodTranscriptionFinish,
			assistantwire.MethodTranscriptionCancel: // the transcription scope's (extension_transcription.go)
			return ps.extensionTranscriptionCall(ctx, id, method, params)
		case assistantwire.MethodAssistantDataStatus: // its own data contributions only, no scope (extension_assistant_data.go)
			items := ps.assistantDataStatus(ctx, id, false)
			if items == nil {
				items = []AssistantDataView{}
			}
			return assistantwire.AssistantDataStatusResult{Items: items}, nil
		case connector.MethodSentRecord:
			return ps.extensionSentRecord(ctx, id, params)
		case "cli.call":
			if len(p.Manifest.HostIntegrations) != 1 || ps.h == nil {
				return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: "host CLI: no declared integration"}
			}
			return ps.h.extensionHostCLICall(ctx, id, p.Manifest.HostIntegrations[0], params)
		}
		if rest, ok := strings.CutPrefix(method, serve.Namespace+"."); ok {
			c := byID[contributionOf(params)]
			if c == nil && len(byID) == 1 {
				for _, only := range byID {
					c = only
				}
			}
			if c == nil {
				return nil, &rpc.Error{Code: extension.CodeNoContribution, Message: "no connector " + contributionOf(params)}
			}
			return c.Handle(ctx, rest, params)
		}
		if rest, ok := strings.CutPrefix(method, channel.Namespace+"."); ok && ps.h != nil {
			return ps.h.extensionChannelCall(id, rest, params)
		}
		if method == "quota.http" || method == "gateway.http" || method == "usage.http" {
			return ps.quotaHTTP(ctx, id, params)
		}
		if (method == "gateway.launchers" || method == "gateway.open") && ps.h != nil {
			return ps.h.gatewayCall(ctx, id, method, params)
		}
		if method == "usage.gateway_accounts" && ps.h != nil { // the gateways' account lists (extension_usage.go)
			return ps.h.usageGatewayAccounts(ctx, id)
		}
		if method == "nodes.call" && ps.h != nil { // its program on a computer (extension_nodes.go)
			return ps.h.nodesCall(ctx, id, params)
		}
		return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method}
	}
	s.OnEvent = func(event string, params json.RawMessage) {
		if !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
			return // A retired run cannot publish through an owner alias or replace newer state.
		}
		if event == "ui.page.snapshot" && ps.h != nil && hp.proc != nil {
			ps.h.pageSnapshot(id, hp.proc, params)
			return
		}
		if event == "api.broadcast" {
			ps.apiBroadcast(id, params)
			return
		}
		if event == "messaging.changed" {
			ps.messagingChanged(id, params)
			return
		}
		if event == "agentsrc.updated" {
			ps.agentSourceUpdated(id, hp, params)
			return
		}
		if event == "ui.badge" {
			ps.setBadge(id, params)
			return
		}
		if event == "ui.invalidate" {
			ps.invalidate(hp, p, params)
			return
		}
		if event == "auth.changed" {
			ps.authChanged(id, params)
			return
		}
		if event == extwire.EventModelChannelChanged {
			ps.modelChannelChangedEvent(hp, p, params)
			return
		}
		if rest, ok := strings.CutPrefix(event, serve.Namespace+"."); ok {
			if c := byID[contributionOf(params)]; c != nil {
				c.Event(rest, params)
			} else if len(byID) == 1 {
				for _, only := range byID {
					only.Event(rest, params)
				}
			}
		}
	}
	// The connectors reach the process through their links, filled in by apply once the host has started it.
	for _, c := range conns {
		link := &proc.Link{ID: c.ID}
		hp.links = append(hp.links, link)
		var secrets connector.Secrets
		var kbase connector.KnowledgeBase
		if ps.h != nil {
			secrets, kbase = ps.h.secretsFor(c.ID), ps.h.kbFor(c.ID)
		}
		for kind, d := range c.KindDescriptions {
			extensionKinds.Store(c.ID+"/"+kind, d)
		}
		if p.Record.Source == extension.SourceBuiltin {
			extensionConnectors.Delete(c.ID)
		} else if c.ID == imessagewire.ID && ps.h != nil && approvedIMessageProvider(p.Record, ps.h.marketSpec) {
			// The approved official Messages package supplies the same id the built-in module used: its connector is
			// admitted like the built-in's (its Inbox items enter directly, without extension triage), and
			// addExtensionConnector atomically swaps the module Remote for this proc.Conn so the id has one connector
			// at every step of the hand-off.
			extensionConnectors.Delete(c.ID)
		} else {
			extensionConnectors.Store(c.ID, p.Record.Source)
		}
		cfg := proc.Config{ID: c.ID, Name: c.Name, Manifest: ps.knownOnly(id, connectorManifest(c)), Secrets: secrets, KB: kbase,
			Logf: ps.logf, Link: link, Identity: &connector.ExtensionIdentity{
				Extension: p.Record.ID,
				Version:   p.Record.Version,
				Source:    p.Record.Source,
				MarketKey: p.Record.MarketKey,
				Remote:    p.Record.Remote != nil,
			}}
		cfg.RecallNotBefore = hp.recallNotBefore // the program is not asked about a send before this install, whoever asks
		if p.Record.Granted.GhLogin && ps.h != nil {
			cfg.GhToken = ps.h.ghTokenFor
		}
		conn := proc.New(cfg)
		byID[c.ID] = conn
		hp.conns = append(hp.conns, conn)
	}
	return s, nil
}

func contributionOf(params json.RawMessage) string {
	var t extension.Target
	_ = json.Unmarshal(params, &t)
	return t.Contribution
}

func sameItem(a, b extension.ConnectorItem) bool {
	ja, _ := json.Marshal(connectorManifest(a))
	jb, _ := json.Marshal(connectorManifest(b))
	return string(ja) == string(jb)
}

// knownOnly is a plugin connector's manifest without the capabilities this hub does not have (a plugin made for a
// newer hub): the connector runs with the rest, rather than being refused, and each is logged once per plugin.
func (ps *extensions) knownOnly(extensionID string, m connector.Manifest) connector.Manifest {
	kept := m.Capabilities[:0:0]
	for _, cp := range m.Capabilities {
		if connector.Known(cp) {
			kept = append(kept, cp)
		} else if _, logged := unknownCapabilities.LoadOrStore(extensionID+"\x00"+string(cp), true); !logged {
			ps.logf("plugin %s: this hub has no connector capability %q: its connectors run without it", extensionID, cp)
		}
	}
	m.Capabilities = kept
	return m
}

var unknownCapabilities sync.Map

// extensionKinds are the plugin connectors' kinds of inbox things as they describe them: "<connector>/<kind>" → words.
var extensionKinds sync.Map

// extensionConnectors are the connectors a plugin provides (installed, or from hub.json), not a built-in plugin's: their
// new inbox items are triaged before they enter (the manager's inbox_admit.go; a round says it: InboxSource.Extension).
// Connector id → the plugin's
// source (extension.SourceInstalled, extension.SourceHubJSON).
var extensionConnectors sync.Map

// fromExtension says whether a connector (an item's source) is provided by a plugin.
func fromExtension(connectorID string) bool {
	_, ok := extensionConnectors.Load(connectorID)
	return ok
}

// extensionSource is where the plugin providing a connector comes from ("" not a plugin's).
func extensionSource(connectorID string) string {
	v, _ := extensionConnectors.Load(connectorID)
	s, _ := v.(string)
	return s
}

// connectorManifest is a contribution to connectors as the connector registry declares it.
func connectorManifest(c extension.ConnectorItem) connector.Manifest {
	m := serve.Manifest{ID: c.ID, Name: c.Name, Capabilities: slices.Clone(c.Capabilities), Hosts: c.Hosts, AgentTools: c.AgentTools,
		Unlisted: c.Unlisted, ConfirmAlways: c.ConfirmAlways, WritePolicies: c.WritePolicies, PollSeconds: c.PollSeconds, Kinds: c.Kinds, ArchiveSources: c.ArchiveSources,
		MetaDescription: c.MetaDescription, CLI: c.CLI}.Of()
	slices.Sort(m.Capabilities)
	return m
}

// hubEnv is what a plugin granted hub_api (and every hub.json one) gets from a manager that is not relayed (the
// built-in one): the hub's address and token on this machine. A relayed manager's get a token of every scope instead
// (hubStartEnv): none of the hub's own, even should its directory hold a hub.json with one.
func (ps *extensions) hubEnv() []string {
	if ps.h == nil || ps.h.cfg == nil || ps.h.relayed() {
		return nil
	}
	// A plugin granted it is configured or accepted by whoever runs the hub, so it gets the hub's own credential to
	// call its API with (the knowledge base, the agents, …): like a node, it is part of the hub.
	return identity.Environment(nil, "PERSONA_HUB_URL="+hubLocalURL(ps.h.cfg.Listen), "PERSONA_HUB_TOKEN="+ps.h.cfg.Token)
}

// hubStartEnv is the hub's address and p's new token of the hub's API at each start of its program (all: of every
// scope; else of the scopes it was granted).
func (ps *extensions) hubStartEnv(tok *startToken, p *extension.Extension, all bool) (func() []string, error) {
	url, err := ps.hubURL()
	if err != nil {
		return nil, err
	}
	return func() []string {
		return []string{"PERSONA_HUB_URL=" + url, "PERSONA_HUB_TOKEN=" + tok.renew(ps, p, all)}
	}, nil
}

// remoteManifest asks a plugin elsewhere for its manifest: initialize over its protocol socket says who it is and
// what it contributes; one serving HTTP only answers GET /manifest with persona-plugin.json.
func (ps *extensions) remoteManifest(ctx context.Context, r extension.Remote) (*extension.Manifest, error) {
	if r.RPCSocket == "" {
		dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", r.HTTPSocket)
		}
		// One request per transport: nothing reuses its connection, which would otherwise stay idle (and keep its
		// goroutines and descriptor) until the plugin closes it.
		tr := &http.Transport{DialContext: dial, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/manifest", nil)
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET /manifest: HTTP %d", res.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, extension.ManifestMost+1))
		if err != nil {
			return nil, err
		}
		return extension.Parse(b)
	}
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := d.DialContext(dctx, "unix", r.RPCSocket)
	cancel()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	peer := rpc.New("h", conn)
	go func() { _ = peer.Serve(ctx, bufio.NewReader(conn)) }()
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var m extension.Manifest
	if err := peer.Call(ictx, extension.MManifest, struct{}{}, &m); err != nil {
		return nil, fmt.Errorf("the plugin does not answer manifest: %w", err)
	}
	b, _ := json.Marshal(m)
	return extension.Parse(b)
}

// addExtensionConnector registers a plugin's connector: built-in ones start switched off until the user turns them on,
// installed ones on; the user's switches and settings apply.
func (h *Manager) addExtensionConnector(ctx context.Context, c *proc.Conn, off bool) error {
	ch := h.connectorChange(c.ID())
	ch.mu.Lock()
	defer ch.mu.Unlock()
	// The official package's connector takes the id from the built-in module Remote (#16271, T16271-5 follow-up).
	// The Remote is retained until the package connector passes the hub-tool shadow check and registry validation,
	// and the registry swaps the two atomically (Registry.Replace): readers never observe zero or two connectors of
	// id imessage during the hand-off, and a registration that fails leaves the module Remote serving. This path holds
	// connectorChange(imessage).mu and must not take imessageSettingsMu (the lock order is the other way:
	// imessageSettingsMu first, then this lock).
	swapIMessageRemote := c.ID() == imessagewire.ID && h.imessage() != nil
	if off {
		h.connectorsOff.Store(c.ID(), true)
	}
	cs, readErr := h.readConnectorSettings(ctx)
	if readErr != nil {
		h.logf("connectors: settings: %v", readErr)
	}
	// Until its saved switches apply, the connector is registered off; the program starting for it must not be told
	// so (see connectorChange.registering).
	ch.registering.Lock()
	registered := false
	endRegistration := func() {
		if !registered {
			registered = true
			ch.registering.Unlock()
		}
	}
	defer endRegistration()
	h.yieldOwnConnector(c.ID())
	// Every imessage registration enters the package derivation with the host-off marker and StartOff's the id so
	// Registry.Replace/Add inherit off and the package's Run/Watch cannot start before the saved switches are
	// derived. The single equation makes the pre-bridge window E=false itself (the bridge is still nil, readiness is
	// an input), so no caller-supplied hold flag is needed and retry/commit paths share the same transition state.
	// Every other id with no incumbent uses the same StartOff so its saved preferences apply before it can run.
	if c.ID() == imessagewire.ID {
		h.imessageMarkHostOffLocked()
		h.connectors.StartOff(c.ID())
	} else if h.connectors.Get(c.ID()) == nil {
		h.connectors.StartOff(c.ID())
	}
	var addErr error
	if swapIMessageRemote {
		addErr = h.replaceConnector(c)
	} else {
		addErr = h.addConnector(c)
	}
	if addErr != nil {
		if c.ID() == imessagewire.ID {
			// The package registration was rejected after StartOff marked/cancelled the incumbent (the swap case):
			// reconcile the retained incumbent from this registration's own settings read under the same connector
			// lock. The regime classifier sees the module Remote (Builtin) plus the hostOff marker, so the
			// reconciler restores exactly the stored generic switch G (or the unread fail-closed state) instead of
			// leaving the id disabled by the package hold.
			h.applyIMessageHoldLocked(ctx, ch, &connectorSettingsRead{cs: cs, err: readErr})
		}
		h.restoreOwnConnector(c.ID())
		return addErr
	}
	// Apply the saved options/feeds and derive the effective switch through the single imessage equation; with the
	// bridge still absent the package stays off for the whole restore (no transient SetEnabled(true)).
	h.restoreConnectorPreferences(c, cs, readErr, ch)
	endRegistration()
	if c.ID() == "github" {
		h.clearGitHubExtToken()
		if readErr == nil {
			h.githubExtensionTaken(ctx, c, cs)
		}
	}
	return nil
}

// forgetConnector deletes what the hub kept for a connector of a removed plugin: its secret and its settings.
func (h *Manager) forgetConnector(ctx context.Context, id string) {
	if h.store == nil {
		return
	}
	ch := h.connectorChange(id)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if st, ok := h.store.(secretStore); ok {
		if err := st.DeleteConnectorSecret(ctx, id); err != nil {
			h.logf("connector %s: removed, but its sign-in is still stored: %v", id, err)
		}
	}
	fields := map[string]json.RawMessage{
		"switch": nil, "options": nil, "archive": nil, "inbox": nil,
	}
	if ch.cleanup != nil {
		if ch.cleanup.archiveOnly {
			delete(fields, "archive")
		} else {
			delete(fields, "switch")
		}
	}
	if _, err := h.patchConnectorPreferences(ctx, id, fields); err != nil {
		h.logf("connector %s: removed, but its settings are still stored: %v", id, err)
	}
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, p[2:])
	}
	return p
}

// hubLocalURL is how a plugin on this machine reaches the hub's API.
func hubLocalURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://127.0.0.1:18660"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// roleChanged restarts plugins that run connectors or APIs so initialize receives the new extension.HubInfo.Role.
// Local voice extensions are intentionally kept warm in standby: while a mesh member forwards voice traffic to the
// primary hub when the primary is healthy, keeping the enabled local voice process running lets the member fall back
// immediately with zero cold-start delay if the primary hub is unreachable or its voice extension is unavailable.
// Idle `personad voice` opens no hub WebSocket, runs no background timers, and serves only local /health probes.
func (ps *extensions) roleChanged(ctx context.Context) {
	if ps == nil {
		return
	}
	runCtx := ps.runtimeContext(ctx)
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Problem != "" {
			continue
		}
		if len(p.Manifest.Connectors()) == 0 && len(p.Manifest.APIs()) == 0 {
			continue
		}
		if hp := ps.get(p.Record.ID); hp != nil && hp.proc != nil {
			ps.logf("plugin %s: restarted for the hub's new role in its group", p.Record.ID)
			ps.apply(runCtx, p.Record.ID)
		}
	}
}

// connectorSwitched restarts the extension whose connector id the user just switched on or off: its program got the
// connectors that were on at initialize (active.connectors) and is never told again, so one that works for a connector
// by itself (a listener, replies) would go on after the switch (docs/extensions/extensions.md "Turning contributions
// on and off"). Only one that runs now (an extension that is off has no process and no connectors registered); the
// hub's own connectors restart nothing. Called once the choice is kept, outside the manager's locks.
func (ps *extensions) connectorSwitched(ctx context.Context, id string, on bool) {
	if ps == nil || ps.h == nil || ps.h.connectors == nil {
		return
	}
	c := ps.h.connectors.Get(id)
	if c == nil {
		return
	}
	owner := ""
	ps.mu.Lock()
	for eid, hp := range ps.byID {
		if hp.proc != nil && slices.ContainsFunc(hp.conns, func(x *proc.Conn) bool { return connector.Connector(x) == c }) {
			owner = eid
		}
	}
	ps.mu.Unlock()
	if owner == "" {
		return
	}
	state := "off"
	if on {
		state = "on"
	}
	ps.logf("plugin %s: restarted for its connector %s switched %s", owner, id, state)
	if id == imessagewire.ID && ps.h != nil && ps.h.imessageRestartTrace != nil {
		ps.h.imessageRestartTrace(id)
	}
	ps.apply(ps.runtimeContext(ctx), owner)
}

// errModuleProgramOff: an extension runs `personad <name>`, a module's program, and the manager's `modules` setting has
// that module switched off (builtinext.ProgramOff), so it does not start, as in a build without the module.
func errModuleProgramOff(name string) error {
	return i18n.Err("hub-extensions.module_program_off", i18n.Args{"name": name})
}
