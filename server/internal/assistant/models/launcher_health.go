package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Launcher health (docs/server/launcher-health.md): every launcher on every machine is checked now and then with the same
// one-word request "Test availability" sends (launchers.check); a failed start counts too. A launcher whose latest result is a
// failure is not used for a new agent while another machine has a healthy one; known errors are repaired (the node
// updates its CLI, else an agent with the configured skill), and what stays broken is blocked for the user to see.
// Nothing is pushed.

const LaunchersHealthKey = "launchers.health"

// The launcher/channel health states: assistantwire.LauncherHealthState's values, as strings (a record's State is one).
const (
	HealthOK          = string(assistantwire.LauncherHealthOK)
	HealthNotLoggedIn = string(assistantwire.LauncherHealthNotLoggedIn) // neutral state: native sign-in channel has no local login; not a red alert
	HealthFailing     = string(assistantwire.LauncherHealthFailing)     // failed, not repaired yet
	HealthRepairing   = string(assistantwire.LauncherHealthRepairing)   // a repair agent is on it
	HealthBlocked     = string(assistantwire.LauncherHealthBlocked)     // repairs did not help (or there is none): the user's to fix
)

// The classes of a launcher's error (classifyLauncherError): assistantwire.LauncherErrorKind's values, as strings.
const (
	// ErrKindOnboarding: Claude Code's first-run setup is unfinished (hasCompletedOnboarding is missing or false).
	// Only a person at the machine can finish it, so it never enters auto repair; periodic and on-demand probes
	// clear the record once setup is done.
	ErrKindOnboarding  = string(assistantwire.LauncherErrorOnboarding)
	ErrKindModelRoute  = string(assistantwire.LauncherErrorModelRoute)
	ErrKindAuth        = string(assistantwire.LauncherErrorAuth)
	ErrKindNotLoggedIn = string(assistantwire.LauncherErrorNotLoggedIn)
	ErrKindCLIOutdated = string(assistantwire.LauncherErrorCLIOutdated)
	ErrKindTimeout     = string(assistantwire.LauncherErrorTimeout)
	ErrKindOther       = string(assistantwire.LauncherErrorOther)
	// ErrKindUsageLimit: the subscription's usage limit is used up (LauncherHealth.ResetsAt, when known). Unusable until
	// it resets, then checked again; never repaired: nothing on the machine is broken.
	ErrKindUsageLimit = string(assistantwire.LauncherErrorUsageLimit)
	// ErrKindUpstream: the gateway reported an exhausted upstream account pool (#13372). Never repaired: nothing on the
	// machine is broken.
	ErrKindUpstream = string(assistantwire.LauncherErrorUpstream)
	// ErrKindNotInTerminal: a start's new terminal tab could not run the launcher, or its claude (node/shellmiss.go,
	// #1642): the terminal reads other startup files than the login shell the launchers are listed and checked in, so
	// a check passing says nothing of it, and no repair the manager has reaches it. Blocked at once; a start with it
	// that works clears it (or it goes stale).
	ErrKindNotInTerminal = string(assistantwire.LauncherErrorNotInTerminal)
)

var (
	// HealthTick is how often the loop looks at the machines; a launcher is checked again after the interval.
	HealthTick = 5 * time.Minute
	// HealthOnlineRecheck: a machine that comes online gets its launchers checked unless checked this recently (the
	// hub's restarts would otherwise check everything each time).
	HealthOnlineRecheck = 10 * time.Minute
	// HealthNotLoggedInRecheck: how long a native channel's not_logged_in record goes unchecked. Every round past it
	// checks the channel again, with launcher health on or off (#24277): the node's sign-in pre-check sends no model
	// request while the channel stays signed out, so a person who signs in gets the launcher back within a round or
	// two. Under healthTick, so each round takes it.
	HealthNotLoggedInRecheck = 4 * time.Minute
	// HealthSignedOutTrust: how long an explicit sign-in check's "signed out" (LauncherHealth.SignedOutAt) keeps the
	// launcher out of the pickers and of dispatch. The rounds renew it well within that while the channel stays signed
	// out; when they cannot (a check that times out, a node too old to tell), it lapses and the launcher is offered
	// again, the node's own pre-start check then being the guard (#24277: hide nothing on a guess).
	HealthSignedOutTrust = time.Hour
	// HealthStale: a failure older than this no longer keeps a launcher from being used (a usage limit with a known
	// reset, its own or one of its families': until the reset instead). An agent's turn counts from its own time.
	HealthStale = 6 * time.Hour
	// HealthLimitMax: a usage limit said to reset further ahead than this was misread (a weekly limit resets within 7
	// days): the record counts as one without a reset.
	HealthLimitMax = 8 * 24 * time.Hour
	// healthMaxRepairs: repair rounds for one run of failures before the launcher is blocked.
	healthMaxRepairs = 2
	// repairSettle and repairDeadline: a repair agent that stopped is rechecked once it has run this long; one that
	// has not stopped by the deadline is rechecked anyway.
	repairSettle   = 2 * time.Minute
	repairDeadline = 45 * time.Minute
	// HealthRecheckThrottle: how long a failing launcher keeps the on-demand probe's answer instead of probing again,
	// so a burst of starts does not turn into a burst of probes.
	HealthRecheckThrottle = 30 * time.Second
	// HealthCheckTimeout bounds one check (the node's own is 150 seconds).
	HealthCheckTimeout = 170 * time.Second
	// HealthStagger delays each machine's checks a bit more than the one before, so the same probe prompt does not
	// reach a model gateway once per machine at the same moment: every machine runs the same prompt, and a gateway
	// that pins a prompt to one upstream account serves a burst of them behind one another (2026-11-13: seven
	// machines at once queued for 90 seconds and every check timed out). The first machine starts at once, the
	// others 12, 24, … seconds later; one probe takes a few seconds, so the later ones find its prompt cached.
	HealthStagger = 12 * time.Second
)

const DefaultHealthInterval = 30 * time.Minute

// Other subscription failures recover while general scans and repair are off.
// AGY uses independent per-model cooldowns (15 minutes through two hours), not this interval.
const HealthQuotaRecheck = 5 * time.Minute

// defaultRepairPermission: the repair agent runs ssh and edits CLI settings; under the default mode it would stop on
// an approval card for each step (2026-11-05 user decision).
const defaultRepairPermission = "bypassPermissions"

// LauncherHealth is one channel (and compatible launcher view) on one machine as last checked.
type LauncherHealth struct {
	QuotaScope  string                         `json:"quota_scope,omitempty"`
	Machine     string                         `json:"machine"`
	Launcher    string                         `json:"launcher"`
	Channel     string                         `json:"channel,omitempty"`
	ChannelKind proto.ChannelKind              `json:"channel_kind,omitempty"`
	Endpoints   []assistantwire.EndpointHealth `json:"endpoints,omitempty"`
	Agent       string                         `json:"agent,omitempty"` // claude, codex… (as the check ran it)
	State       string                         `json:"state"`
	Kind        string                         `json:"kind,omitempty"` // the error's class; "" when it works
	Error       string                         `json:"error,omitempty"`
	Model       string                         `json:"model,omitempty"` // which model answered
	Millis      int                            `json:"millis,omitempty"`
	CheckedAt   time.Time                      `json:"checked_at"`
	Source      string                         `json:"source"`          // check | start (an agent's start failed) | session (an agent's turn met a usage limit)
	Fails       int                            `json:"fails,omitempty"` // failures in a row
	// MissingFails: of those, the latest ones in a row that found no claude command ("command not found: claude"); any
	// other outcome resets it. Readiness tells one such miss, which a Claude Code self-update can cause, from a removal.
	MissingFails int `json:"missing_fails,omitempty"`
	// Repairs are this run of failures' repair rounds; BlockedReason says why it was given up on.
	Repairs       int            `json:"repairs,omitempty"`
	Repair        *launcherFixed `json:"repair,omitempty"`
	BlockedReason string         `json:"blocked_reason,omitempty"`
	// ResetsAt: Kind is errKindUsageLimit and this is when the limit resets (read off the check's words when they name a
	// time zone, or an agent's own record of the limit): the launcher counts as unusable until then, and no longer after.
	// With LimitModels it is the latest of their resets, unknown while any of theirs is.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// LimitModels: Kind is errKindUsageLimit and these model families' own limits are used up (opus, sonnet, haiku),
	// or exact Antigravity model IDs prefixed with "model:";
	// none: the limit names no family, and any model's answer shows it is over (recordHealth's merge rules).
	LimitModels []string `json:"limit_models,omitempty"`
	// ModelCooldowns keeps each AGY model's retry independent of other models and estimated resets.
	ModelCooldowns map[string]modelQuotaCooldown `json:"model_cooldowns,omitempty"`
	// LimitResets: when each of LimitModels resets, for those whose reset is known. Without it a known ResetsAt is every
	// family's reset (limitResets: records from before it).
	LimitResets map[string]time.Time `json:"limit_resets,omitempty"`
	// Rev is the record's version in this hub (healthBook.rev): a probe's result is current only against the version
	// it read.
	Rev uint64 `json:"-"`
	// Unanswered recovery probes spend a retry without changing the launcher's health evidence.
	TransientMisses map[string]transientHealthMiss `json:"-"` // by launcher, including individual channel endpoints
	// SignedOutAt: State is not_logged_in and this is when an explicit sign-in check last found the channel signed out:
	// the node's zero-model sign-in pre-check (a check's not_logged_in flag) or a start the node refused for it
	// (claude_not_logged_in, codex_not_logged_in). Zero: the state rests on an error's words only (a turn's or a start's
	// "Not logged in", an older node's check), which hides nothing until a sign-in check confirms it. Kept with the
	// records (HealthStore.SignedOut), never on the wire: the pickers and dispatch read it through SignedOut.
	SignedOutAt time.Time `json:"-"`
}

// SignedOut reports whether an explicit sign-in check found this native channel signed out within
// healthSignedOutTrust of now: the one not_logged_in that keeps a launcher out of the pickers and of dispatch (#24277).
func (r LauncherHealth) SignedOut(now time.Time) bool {
	return r.State == HealthNotLoggedIn && !r.SignedOutAt.IsZero() && now.Sub(r.SignedOutAt) < HealthSignedOutTrust
}

// launcherFixed is the latest repair of a launcher.
type launcherFixed struct {
	Action    string    `json:"action"` // upgrade_cli | agent
	At        time.Time `json:"at"`
	OK        bool      `json:"ok"`
	Output    string    `json:"output,omitempty"`
	Machine   string    `json:"machine,omitempty"` // the repair agent's
	SessionID string    `json:"session_id,omitempty"`
	TodoID    string    `json:"todo_id,omitempty"`
}

// machineRepair is a repair agent at work on one machine's launchers.
type machineRepair struct {
	Machine      string    `json:"machine"` // the broken one
	Launchers    []string  `json:"launchers"`
	AgentMachine string    `json:"agent_machine"`
	SessionID    string    `json:"session_id"`
	TodoID       string    `json:"todo_id,omitempty"`
	StartedAt    time.Time `json:"started_at"`
}

// HealthStore is what launchersHealthKey holds.
type HealthStore struct {
	Records         []LauncherHealth                          `json:"records"`
	Repairs         []machineRepair                           `json:"repairs,omitempty"`
	QuotaLimits     []AccountQuotaLimit                       `json:"quota_limits,omitempty"`
	TransientMisses map[string]map[string]transientHealthMiss `json:"transient_misses,omitempty"` // by record key
	// SignedOut: LauncherHealth.SignedOutAt by record key, for the not_logged_in records an explicit sign-in check
	// confirmed. An older hub drops it on its next save; the next round's check puts it back.
	SignedOut map[string]time.Time `json:"signed_out,omitempty"`
	// Counted are the app's failed starts already counted (launcher_health_starts.go), kept across a restart while the
	// node may still list them.
	Counted []countedStart `json:"counted_starts,omitempty"`
}

type healthBook struct {
	Mu          sync.Mutex                            `json:"-"`
	Loaded      bool                                  `json:"-"`
	QuotaLimits map[AccountQuotaKey]AccountQuotaLimit `json:"-"`
	ManualQuota map[string]*manualQuotaRead           `json:"-"`
	Recs        map[string]*LauncherHealth            `json:"-"` // by healthKey
	rev         uint64                                // the latest LauncherHealth.rev given
	Repairs     map[string]*machineRepair             `json:"-"` // by broken machine
	online      map[string]bool                       // reachable at the last look
	checking    map[string]bool                       // machines being checked now
	wake        chan struct{}                         // new recovery deadlines to consider before the next round
	// The app's starts answered at once (launcher_health_starts.go): those seen starting, by machine and session, and
	// the failed ones already counted, when (kept with the records: healthStore.Counted).
	Starting  map[[2]string]startWatch  `json:"-"`
	Counted   map[[2]string]time.Time   `json:"-"`
	Recheck   map[string]*HealthRecheck `json:"-"` // on-demand probes in flight, by healthKey
	RecheckAt map[string]time.Time      `json:"-"` // last on-demand probe, by healthKey
}

// HealthRecheck is an on-demand launcher probe one start is running and concurrent starts wait for.
type HealthRecheck struct {
	done    chan struct{}
	res     HealthResult
	got     bool
	Waiters int `json:"-"` // starts that joined this probe instead of starting their own
}

func HealthKey(machine, launcher string) string { return machine + "/" + launcher }

// ChannelHealthKey is the canonical primary key for health records: (machine, channel).
func ChannelHealthKey(machine, channel string) string { return machine + "\x00" + channel }

// healthTarget resolves a launcher name or canonical channel ID to its channel identity and protocol metadata.
type healthTarget struct {
	channel     string
	channelKind proto.ChannelKind
	launcher    string
	runtime     string
	protocol    proto.WireProtocol
	multiProto  bool
}

func isNativeRuntimeName(name string) bool {
	switch name {
	case "claude", "codex", "agy", "pi", "omp", "traex":
		return true
	}
	return false
}

// inferStoredHealthChannel fills missing Channel and ChannelKind on legacy persisted health records without doing I/O.
func inferStoredHealthChannel(r *LauncherHealth) {
	if r.Channel != "" {
		if r.ChannelKind == "" {
			if _, ok := proto.NativeChannelRuntime(r.Channel); ok {
				r.ChannelKind = proto.ChannelNative
			} else if _, ok := proto.ShellChannelLauncher(r.Channel); ok {
				r.ChannelKind = proto.ChannelExternalShell
			} else {
				r.ChannelKind = proto.ChannelManaged
			}
		}
		if r.Launcher == "" {
			if rt, ok := proto.NativeChannelRuntime(r.Channel); ok {
				r.Launcher = rt
			} else if name, ok := proto.ShellChannelLauncher(r.Channel); ok {
				r.Launcher = name
			} else {
				r.Launcher = r.Channel
			}
		}
		return
	}
	if r.Launcher == "" {
		return
	}
	if isNativeRuntimeName(r.Launcher) {
		r.Channel = proto.NativeChannel(r.Launcher)
		r.ChannelKind = proto.ChannelNative
		return
	}
	r.Channel = proto.ShellChannel(r.Launcher)
	r.ChannelKind = proto.ChannelExternalShell
}

// ResolveHealthTarget maps a launcher name or canonical channel ID to its (channel, channelKind, runtime, protocol).
// Safe to call before acquiring s.health.mu.
func (s *Component) ResolveHealthTarget(ctx context.Context, machine, name string) healthTarget {
	name = strings.TrimSpace(name)
	if name == "" {
		return healthTarget{}
	}
	if rt, ok := proto.NativeChannelRuntime(name); ok {
		return healthTarget{channel: name, channelKind: proto.ChannelNative, launcher: rt, runtime: rt}
	}
	if sh, ok := proto.ShellChannelLauncher(name); ok {
		return healthTarget{channel: name, channelKind: proto.ChannelExternalShell, launcher: sh}
	}
	stored := s.StoredLaunchers(ctx)
	caps := s.RuntimeCaps(ctx)
	var apiMatch *StoredLauncher
	for i := range stored {
		l := stored[i]
		if l.Name != name {
			continue
		}
		if l.Kind == "api" {
			cp := l
			apiMatch = &cp
			continue
		}
		ch := cmp.Or(l.Channel, l.Name)
		return healthTarget{
			channel:     ch,
			channelKind: proto.ChannelManaged,
			launcher:    l.Name,
			runtime:     l.AgentType(),
			protocol:    managedProtocol(l.ManagedLauncher, caps),
			multiProto:  l.Channel != "",
		}
	}
	if apiMatch != nil {
		ch := cmp.Or(apiMatch.Channel, apiMatch.Name)
		return healthTarget{
			channel:     ch,
			channelKind: proto.ChannelManaged,
			launcher:    apiMatch.Name,
			runtime:     apiMatch.AgentType(),
			protocol:    managedProtocol(apiMatch.ManagedLauncher, caps),
			multiProto:  apiMatch.Channel != "",
		}
	}
	if catalog, ok := s.channelCatalog(ctx); ok {
		for _, c := range catalog {
			if c.Name == name {
				return healthTarget{channel: c.Name, channelKind: proto.ChannelManaged, multiProto: true}
			}
		}
	}
	if isNativeRuntimeName(name) {
		return healthTarget{channel: proto.NativeChannel(name), channelKind: proto.ChannelNative, launcher: name, runtime: name}
	}
	if rt := namedAgent(name, ""); rt != "" && rt == name {
		return healthTarget{channel: proto.NativeChannel(rt), channelKind: proto.ChannelNative, launcher: name, runtime: rt}
	}
	return healthTarget{channel: proto.ShellChannel(name), channelKind: proto.ChannelExternalShell, launcher: name}
}

// healthRecordLocked finds the canonical record for (machine, name), falling back to legacy keys (b.mu held).
func (b *healthBook) RecordFor(machine, name string, target healthTarget) (*LauncherHealth, string) {
	if target.channel != "" {
		if k := ChannelHealthKey(machine, target.channel); b.Recs[k] != nil {
			return b.Recs[k], k
		}
	}
	if name != "" {
		if k := ChannelHealthKey(machine, name); b.Recs[k] != nil {
			return b.Recs[k], k
		}
		if k := HealthKey(machine, name); b.Recs[k] != nil {
			return b.Recs[k], k
		}
		if k := ChannelHealthKey(machine, proto.ShellChannel(name)); b.Recs[k] != nil {
			return b.Recs[k], k
		}
	}
	if target.launcher != "" && target.launcher != name {
		if k := HealthKey(machine, target.launcher); b.Recs[k] != nil {
			return b.Recs[k], k
		}
		if k := ChannelHealthKey(machine, proto.ShellChannel(target.launcher)); b.Recs[k] != nil {
			return b.Recs[k], k
		}
	}
	return nil, ""
}

// normalizeNativeAuthRecord idempotently converts a historical native:* auth failure record into healthNotLoggedIn.
func normalizeNativeAuthRecord(r *LauncherHealth) bool {
	if r == nil || r.ChannelKind != proto.ChannelNative {
		return false
	}
	if r.State == HealthOK || r.State == HealthNotLoggedIn {
		return false
	}
	cleanErr := r.Error
	if cleanErr != "" {
		cleanErr = textfmt.LauncherErrorSummary(cleanErr, 400)
	}
	if r.Kind != ErrKindAuth {
		effectiveKind := r.Kind
		if effectiveKind == "" || effectiveKind == ErrKindOther {
			effectiveKind = ClassifyLauncherError(cleanErr)
		}
		if !isNativeNotLoggedIn(cleanErr, effectiveKind, "", false) {
			return false
		}
	}
	r.State = HealthNotLoggedIn
	r.Kind = ErrKindNotLoggedIn
	r.Fails = 0
	r.MissingFails = 0
	r.Repairs = 0
	r.BlockedReason = ""
	r.Repair = nil
	return true
}

func healthRecordSortKey(r LauncherHealth) string {
	return ChannelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher)) + "\x00" + r.Launcher
}

func findEndpointIndex(eps []assistantwire.EndpointHealth, p proto.WireProtocol) int {
	return slices.IndexFunc(eps, func(ep assistantwire.EndpointHealth) bool { return ep.Protocol == p })
}

func projectEndpointHealth(r LauncherHealth, target healthTarget) (LauncherHealth, bool) {
	if !target.multiProto || target.protocol == "" || len(r.Endpoints) == 0 {
		return r, true
	}
	i := findEndpointIndex(r.Endpoints, target.protocol)
	if i < 0 {
		return LauncherHealth{}, false
	}
	return r.withEndpoint(r.Endpoints[i], target.launcher), true
}

func (r LauncherHealth) withEndpoint(ep assistantwire.EndpointHealth, fallbackLauncher string) LauncherHealth {
	r.Launcher = cmp.Or(ep.Launcher, fallbackLauncher, r.Launcher)
	if ep.Runtime != "" {
		r.Agent = ep.Runtime
	}
	r.State = string(ep.State)
	r.Kind = string(ep.Kind)
	r.Error = string(ep.Error)
	r.Model = ep.Model
	r.Millis = ep.Millis
	if !ep.CheckedAt.IsZero() {
		r.CheckedAt = ep.CheckedAt
	}
	if r.State == HealthOK {
		r.Fails, r.Repairs, r.BlockedReason = 0, 0, ""
	}
	return r
}

// HealthConfig is manager.json agents.launcher_health with its defaults.
type HealthConfig struct {
	on       bool
	Interval time.Duration                      `json:"-"`
	Repair   assistantwire.LauncherRepairConfig `json:"-"`
}

func (s *Component) HealthConfig(ctx context.Context) HealthConfig {
	c := s.host.Hello(ctx).Agents.LauncherHealth
	out := HealthConfig{on: c.Enabled != nil && *c.Enabled, Interval: DefaultHealthInterval, Repair: c.Repair}
	if out.Repair.Permission == "" {
		out.Repair.Permission = defaultRepairPermission
	}
	if c.IntervalMinutes > 0 {
		out.Interval = time.Duration(c.IntervalMinutes) * time.Minute
	}
	return out
}

// ---- what is stored ----

// HealthLoadLocked reads the records once (b.mu held).
func (s *Component) HealthLoadLocked(ctx context.Context) {
	b := &s.health
	if b.Loaded {
		return
	}
	b.QuotaLimits = map[AccountQuotaKey]AccountQuotaLimit{}
	b.Recs, b.Repairs = map[string]*LauncherHealth{}, map[string]*machineRepair{}
	if b.online == nil {
		b.online, b.checking = map[string]bool{}, map[string]bool{}
	}
	if b.Recheck == nil {
		b.Recheck, b.RecheckAt = map[string]*HealthRecheck{}, map[string]time.Time{}
	}
	var stored HealthStore
	if st := s.host.Store(); st != nil {
		// Bounded: b.mu is held, and every start waits for it (#5467).
		rctx, cancel := context.WithTimeout(ctx, s.host.HistoryTimeout())
		_, err := st.Setting(rctx, LaunchersHealthKey, &stored)
		cancel()
		if err != nil {
			s.host.Logf("launcher health: read: %v", err)
			return // read again next time
		}
	}
	migrated := false
	for i := range stored.Records {
		r := stored.Records[i]
		hadChannel := r.Channel != "" && r.ChannelKind != ""
		inferStoredHealthChannel(&r)
		if normalizeNativeAuthRecord(&r) {
			migrated = true
		}
		key := ChannelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))
		r.TransientMisses = stored.TransientMisses[key]
		if r.State == HealthNotLoggedIn {
			r.SignedOutAt = stored.SignedOut[key]
		}
		if existing := b.Recs[key]; existing != nil {
			if existing.CheckedAt.After(r.CheckedAt) {
				migrated = true
				continue
			}
			migrated = true
		}
		if !hadChannel && r.Channel != "" {
			migrated = true
		}
		cp := r
		b.Recs[key] = &cp
	}
	b.QuotaLimits = make(map[AccountQuotaKey]AccountQuotaLimit, len(stored.QuotaLimits))
	now := time.Now()
	for _, limit := range stored.QuotaLimits {
		if limit.Reset.After(now) {
			b.QuotaLimits[limit.AccountQuotaKey] = limit
		}
	}
	for i := range stored.Repairs {
		r := stored.Repairs[i]
		b.Repairs[r.Machine] = &r
	}
	for _, c := range stored.Counted {
		if b.Counted == nil {
			b.Counted = map[[2]string]time.Time{}
		}
		if key := [2]string{c.Machine, c.Session}; b.Counted[key].IsZero() {
			b.Counted[key] = c.At
		}
	}
	b.Loaded = true
	if migrated {
		s.healthSaveLocked(ctx)
	}
}

// healthSaveLocked writes the records (b.mu held); no database keeps them in memory only.
func (c *Component) healthSaveLocked(ctx context.Context) {
	st := c.host.Store()
	b := &c.health
	if st == nil || !b.Loaded {
		return // not over what could not be read
	}
	out := HealthStore{Records: make([]LauncherHealth, 0, len(b.Recs))}
	for _, r := range b.Recs {
		out.Records = append(out.Records, *r)
		if len(r.TransientMisses) > 0 {
			if out.TransientMisses == nil {
				out.TransientMisses = make(map[string]map[string]transientHealthMiss)
			}
			out.TransientMisses[ChannelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))] = r.TransientMisses
		}
		if r.State == HealthNotLoggedIn && !r.SignedOutAt.IsZero() {
			if out.SignedOut == nil {
				out.SignedOut = make(map[string]time.Time)
			}
			out.SignedOut[ChannelHealthKey(r.Machine, cmp.Or(r.Channel, r.Launcher))] = r.SignedOutAt
		}
	}
	sort.Slice(out.Records, func(i, j int) bool {
		return healthRecordSortKey(out.Records[i]) < healthRecordSortKey(out.Records[j])
	})
	for _, limit := range b.QuotaLimits {
		if limit.Reset.After(time.Now()) {
			out.QuotaLimits = append(out.QuotaLimits, limit)
		}
	}
	sort.Slice(out.QuotaLimits, func(i, j int) bool {
		a, b := out.QuotaLimits[i], out.QuotaLimits[j]
		return HealthKey(a.Machine, a.Scope) < HealthKey(b.Machine, b.Scope)
	})
	for _, r := range b.Repairs {
		out.Repairs = append(out.Repairs, *r)
	}
	sort.Slice(out.Repairs, func(i, j int) bool { return out.Repairs[i].Machine < out.Repairs[j].Machine })
	for key, at := range b.Counted {
		if time.Since(at) <= startFollowFor {
			out.Counted = append(out.Counted, countedStart{Machine: key[0], Session: key[1], At: at})
		}
	}
	sort.Slice(out.Counted, func(i, j int) bool {
		return out.Counted[i].Machine+"/"+out.Counted[i].Session < out.Counted[j].Machine+"/"+out.Counted[j].Session
	})
	// Bounded: b.mu is held, and every start waits for it; the records stay in memory either way (#5467).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
	defer cancel()
	if err := st.PutSetting(wctx, LaunchersHealthKey, out); err != nil {
		c.host.Logf("launcher health: save: %v", err)
	}
}

type healthDeviceInventory struct {
	complete bool
	devices  []assistantwire.Device
	paired   map[string]assistantwire.Device
	others   map[string]bool
}

func (c *Component) readHealthDeviceInventory(ctx context.Context) healthDeviceInventory {
	if c.host.Standalone() || c.host.InRequestDeviceMemo(ctx) {
		return healthDeviceInventory{}
	}
	var res struct {
		Devices  []assistantwire.Device `json:"devices"`
		Complete bool                   `json:"complete"`
		Others   []string               `json:"others"`
	}
	if err := c.host.Call(ctx, assistantwire.DeviceAll, assistantwire.DeviceDevicesList, map[string]any{}, &res); err != nil || !res.Complete {
		return healthDeviceInventory{}
	}
	inv := healthDeviceInventory{
		complete: true,
		devices:  res.Devices,
		paired:   make(map[string]assistantwire.Device, len(res.Devices)),
		others:   make(map[string]bool, len(res.Others)),
	}
	for _, d := range res.Devices {
		if d.ID != "" {
			inv.paired[d.ID] = d
		}
		if canon := c.host.Canonical(d.ID); canon != "" {
			inv.paired[canon] = d
		}
	}
	for _, id := range res.Others {
		if id != "" {
			inv.others[id] = true
		}
		if canon := c.host.Canonical(id); canon != "" {
			inv.others[canon] = true
		}
	}
	return inv
}

func (inv healthDeviceInventory) deviceOf(c *Component, machine string) (assistantwire.Device, bool) {
	if d, ok := inv.paired[machine]; ok {
		return d, true
	}
	if canon := c.host.Canonical(machine); canon != "" {
		if d, ok := inv.paired[canon]; ok {
			return d, true
		}
	}
	for _, d := range inv.devices {
		if c.host.SameMachine(machine, d.ID) {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}

func (inv healthDeviceInventory) isOther(c *Component, machine string) bool {
	if inv.others[machine] {
		return true
	}
	if canon := c.host.Canonical(machine); canon != "" && inv.others[canon] {
		return true
	}
	return false
}

// pruneRemovedMachinesLocked drops persisted health state for computers that are no longer paired when the hub
// reported a complete device inventory (paired offline machines stay; ids in others are left intact). b.Mu held.
func (c *Component) pruneRemovedMachinesLocked(ctx context.Context, inv healthDeviceInventory) int {
	if !inv.complete {
		return 0
	}
	b := &c.health
	removed := 0
	isRemoved := func(machine string) bool {
		if machine == "" {
			return false
		}
		if _, ok := inv.deviceOf(c, machine); ok {
			return false
		}
		return !inv.isOther(c, machine)
	}
	for key, r := range b.Recs {
		if r == nil {
			delete(b.Recs, key)
			removed++
			continue
		}
		if !isRemoved(r.Machine) {
			continue
		}
		delete(b.Recs, key)
		delete(b.RecheckAt, key)
		delete(b.RecheckAt, HealthKey(r.Machine, r.Launcher))
		delete(b.online, r.Machine)
		removed++
	}
	for machine := range b.Repairs {
		if isRemoved(machine) {
			delete(b.Repairs, machine)
			removed++
		}
	}
	for key := range b.QuotaLimits {
		if isRemoved(key.Machine) {
			delete(b.QuotaLimits, key)
			removed++
		}
	}
	for key := range b.Counted {
		if isRemoved(key[0]) {
			delete(b.Counted, key)
			removed++
		}
	}
	if removed > 0 {
		c.healthSaveLocked(ctx)
	}
	return removed
}

func (c *Component) pruneRemovedMachineHealthRecords(ctx context.Context) int {
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	hasAny := len(b.Recs) > 0 || len(b.Repairs) > 0 || len(b.QuotaLimits) > 0 || len(b.Counted) > 0
	b.Mu.Unlock()
	if !hasAny {
		return 0
	}
	inv := c.readHealthDeviceInventory(ctx)
	if !inv.complete {
		return 0
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	return c.pruneRemovedMachinesLocked(ctx, inv)
}

// nativeChannelUnexposedOnOnlineMachine reports whether rec is a residual native-channel record for a runtime that
// an online paired computer with a known launcher inventory does not expose (for example a Windows host without
// Claude Code carrying an old not_in_terminal error). Offline computers are never filtered here because node.info
// fields such as ClaudeVersion may be absent until reconnect.
func nativeChannelUnexposedOnOnlineMachine(rec LauncherHealth, dev assistantwire.Device, z ZshrcLaunchers, hasZ bool) bool {
	if rec.ChannelKind != proto.ChannelNative || (!dev.Online && !dev.Reachable) {
		return false
	}
	if !hasZ || (len(z.Launchers) == 0 && z.Sync.SyncedAt == nil) {
		return false
	}
	rt, ok := proto.NativeChannelRuntime(rec.Channel)
	if !ok || rt == "" {
		return false
	}
	if rt == "claude" && strings.TrimSpace(dev.ClaudeVersion) != "" {
		return false
	}
	for _, l := range z.Launchers {
		if l.Source == "persona" || proto.IsExternalLauncher(l.Name) {
			continue
		}
		if snapshotRuntime(l) == rt {
			return false
		}
	}
	if rec.Kind == ErrKindNotInTerminal {
		return true
	}
	return z.Sync.SyncedAt != nil && !rec.CheckedAt.IsZero() && !z.Sync.SyncedAt.Before(rec.CheckedAt)
}

// isStaleFailure reports whether r is a failing, repairing, or blocked record whose validity window has elapsed
// (HealthStale, or a usage limit whose reset has passed; active AGY quota limits never expire by clock alone).
// Records with a zero CheckedAt stay visible for synthetic fixtures without timestamps.
func (r LauncherHealth) isStaleFailure() bool {
	if r.State == "" || r.State == HealthOK || r.State == HealthNotLoggedIn {
		return false
	}
	if r.CheckedAt.IsZero() {
		return false
	}
	return !r.Failing()
}

// projectFreshHealth drops expired non-quota failing/repairing/blocked records (and expired failing protocol
// endpoints on multi-protocol managed channels) from read views without mutating the underlying store.
func projectFreshHealth(rec LauncherHealth) (LauncherHealth, bool) {
	if len(rec.Endpoints) > 0 && rec.Kind != ErrKindUsageLimit {
		freshEps := make([]assistantwire.EndpointHealth, 0, len(rec.Endpoints))
		dropped := false
		for _, ep := range rec.Endpoints {
			epState := string(ep.State)
			if epState != "" && epState != HealthOK && epState != HealthNotLoggedIn &&
				string(ep.Kind) != ErrKindUsageLimit &&
				!ep.CheckedAt.IsZero() && time.Since(ep.CheckedAt) >= HealthStale {
				dropped = true
				continue
			}
			freshEps = append(freshEps, ep)
		}
		if dropped {
			if len(freshEps) == 0 {
				return LauncherHealth{}, false
			}
			rec.Endpoints = freshEps
			aggregateEndpoints(&rec, rec.Launcher)
		}
	}
	if rec.isStaleFailure() {
		return LauncherHealth{}, false
	}
	return rec, true
}

// HealthRecords are the records, by machine and channel; state and machine filter them when set.
func (c *Component) HealthRecords(ctx context.Context, state, machine string) []LauncherHealth {
	return c.healthRecordsFor(ctx, state, machine, "")
}

// healthRecordsFor returns the active health records filtered by optional state, machine, and channel.
// ?state=failing strictly excludes healthNotLoggedIn. When the hub provides a complete device inventory, records
// belonging to removed/unpaired computers are pruned and unexposed native-channel residuals on online computers are
// filtered out; expired non-quota failing/repairing/blocked records past HealthStale are omitted from read views.
func (c *Component) healthRecordsFor(ctx context.Context, state, machine, channel string) []LauncherHealth {
	state, machine, channel = strings.TrimSpace(state), strings.TrimSpace(machine), strings.TrimSpace(channel)
	c.pruneDisallowedHealthRecords(ctx, machine)
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	hasRecs := len(b.Recs) > 0
	b.Mu.Unlock()
	if !hasRecs {
		return []LauncherHealth{}
	}

	inv := c.readHealthDeviceInventory(ctx)
	var seenByMachine map[string]ZshrcLaunchers
	if inv.complete && len(inv.devices) > 0 {
		seen, _ := c.ZshrcLaunchersLastSeen(ctx, inv.devices...)
		if len(seen) > 0 {
			seenByMachine = make(map[string]ZshrcLaunchers, len(seen))
			for _, z := range seen {
				seenByMachine[z.MachineID] = z
			}
		}
	}

	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	if inv.complete {
		c.pruneRemovedMachinesLocked(ctx, inv)
	}
	out := []LauncherHealth{}
	for _, r := range b.Recs {
		if r == nil {
			continue
		}
		rec := *r
		inferStoredHealthChannel(&rec)
		if inv.complete {
			dev, ok := inv.deviceOf(c, rec.Machine)
			if !ok {
				continue
			}
			if z, hasZ := seenByMachine[dev.ID]; nativeChannelUnexposedOnOnlineMachine(rec, dev, z, hasZ) {
				continue
			}
		}
		fresh, keep := projectFreshHealth(rec)
		if !keep {
			continue
		}
		rec = fresh
		if state != "" {
			if state == HealthFailing && rec.State == HealthNotLoggedIn {
				continue
			}
			if rec.State != state {
				continue
			}
		}
		if machine != "" && rec.Machine != machine {
			continue
		}
		if channel != "" && rec.Channel != channel && rec.Launcher != channel {
			continue
		}
		out = append(out, cleanHealth(rec))
	}
	b.Mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return healthRecordSortKey(out[i]) < healthRecordSortKey(out[j])
	})
	return out
}

// launcherHealth is launcher's (or channel's) record on machine.
// launcherHealthSnapshot is a copy of every launcher's health record and of the accounts' quota limits (the
// orchestration's autopull reads them).
func (c *Component) LauncherHealthSnapshot(ctx context.Context) ([]LauncherHealth, []AccountQuotaLimit) {
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	recs := make([]LauncherHealth, 0, len(b.Recs))
	for _, r := range b.Recs {
		if r != nil {
			recs = append(recs, *r)
		}
	}
	limits := make([]AccountQuotaLimit, 0, len(b.QuotaLimits))
	for _, limit := range b.QuotaLimits {
		limits = append(limits, limit)
	}
	b.Mu.Unlock()
	return recs, limits
}

// HealthLoaded: the launchers' health records were read from the store.
func (c *Component) HealthLoaded() bool {
	c.health.Mu.Lock()
	defer c.health.Mu.Unlock()
	return c.health.Loaded
}

func (c *Component) LauncherHealth(ctx context.Context, machine, launcher string) (LauncherHealth, bool) {
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	if r, _ := b.RecordFor(machine, launcher, target); r != nil {
		rec := cleanHealth(*r)
		return projectEndpointHealth(rec, target)
	}
	return LauncherHealth{}, false
}

// cleanHealth is a copy of r whose text is safe to show: records written before the cleanup (an older hub, a raw
// start's error) can still carry terminal escapes and shell startup noise in Postgres, and every list hands them out.
func cleanHealth(r LauncherHealth) LauncherHealth {
	if r.Error != "" {
		r.Error = textfmt.LauncherErrorSummary(r.Error, 400)
	}
	if r.BlockedReason != "" {
		r.BlockedReason = textfmt.Clip(textfmt.OneLine(textfmt.StripTerminalEscapes(r.BlockedReason)), 600)
	}
	if len(r.Endpoints) > 0 {
		eps := slices.Clone(r.Endpoints)
		for i := range eps {
			if eps[i].Error != "" {
				eps[i].Error = assistantwire.LauncherErrorText(textfmt.LauncherErrorSummary(string(eps[i].Error), 400))
			}
		}
		r.Endpoints = eps
	}
	return r
}

// CleanCheck cleans a check's answer as it is handed on: a node from before the cleanup still sends the terminal's
// escapes and shell startup noise in it, and one from before #18444 an error line as a passing answer.
func CleanCheck(c *proto.LauncherCheck) {
	if c.Error != "" {
		c.Error = textfmt.LauncherErrorSummary(c.Error, 400)
	}
	c.Answer = textfmt.StripTerminalEscapes(c.Answer)
	// A node from before #18444 passes a check whose whole answer is the CLI's error line (a used-up quota).
	c.FailOnCLIError()
}

// Failing reports whether the record represents an active fault (failing, repairing, or blocked within its validity
// window). Used for alerts, FailingLaunchers, healthLines, and UI warning badges; healthNotLoggedIn is always false.
func (r LauncherHealth) Failing() bool {
	if r.State == "" || r.State == HealthOK || r.State == HealthNotLoggedIn {
		return false
	}
	if r.AgyQuota() {
		return true
	} // estimated reset times never prove recovery
	if reset, ok := r.LimitReset(); ok {
		return time.Now().Before(reset)
	}
	return time.Since(r.CheckedAt) < HealthStale || r.familyResetAhead()
}

// UnusableForDispatch reports whether this (machine, channel) cannot currently execute work: either it is actively
// failing, or it is a native channel an explicit sign-in check recently found signed out (SignedOut). A not_logged_in
// read off an error's words alone, or one whose check has lapsed, does not keep work off it (#24277).
func (r LauncherHealth) UnusableForDispatch() bool {
	if r.State == HealthNotLoggedIn {
		return r.SignedOut(time.Now())
	}
	return r.Failing()
}

// Unusable reports whether this launcher/channel cannot be dispatched to right now (alias of unusableForDispatch).
func (r LauncherHealth) Unusable() bool {
	return r.UnusableForDispatch()
}

// familyResetAhead: r's usage limit has a family whose own reset is known and still ahead (and not past
// healthLimitMax from the record's evidence). Another family whose reset is unknown makes the limit's reset unknown
// (familiesReset), and that family's evidence goes stale, but it takes nothing from this one: nothing a failure adds
// shortens a limit (foldLimit, #9646).
func (r LauncherHealth) familyResetAhead() bool {
	if r.Kind != ErrKindUsageLimit {
		return false
	}
	now := time.Now()
	for _, t := range r.LimitResets {
		if now.Before(t) && t.Sub(r.CheckedAt) <= HealthLimitMax {
			return true
		}
	}
	return false
}

// LimitReset is when the usage limit r records resets: r failed on the subscription's usage limit, and its reset is
// known and not past healthLimitMax from when it was recorded.
func (r LauncherHealth) LimitReset() (time.Time, bool) {
	if r.Kind != ErrKindUsageLimit || r.ResetsAt == nil || r.State == HealthOK || r.ResetsAt.Sub(r.CheckedAt) > HealthLimitMax {
		return time.Time{}, false
	}
	return *r.ResetsAt, true
}

// limitFamilies are the model families r's usage limit holds for; a record from before limit_models has them in its
// error's words.
func (r LauncherHealth) LimitFamilies() []string {
	if len(r.LimitModels) > 0 {
		return r.LimitModels
	}
	return limitFamilies(r.Error)
}

// limitResets are the known resets of r's limitModels, a copy. A record without limit_resets has its known resets_at
// for each family: main's format (no limit_models either, the families in its error's words). A record that has
// families and no limit_resets has no resets_at but from that format, since every family's reset is known whenever
// resets_at is (familiesReset).
func (r LauncherHealth) limitResets() map[string]time.Time {
	out := maps.Clone(r.LimitResets)
	if out == nil {
		out = map[string]time.Time{}
	}
	if len(out) == 0 && r.ResetsAt != nil {
		for _, f := range r.LimitFamilies() {
			out[f] = *r.ResetsAt
		}
	}
	return out
}

// familiesReset is when a limit on families resets: the latest of their resets, nil while any is unknown.
func familiesReset(families []string, resets map[string]time.Time) *time.Time {
	var latest *time.Time
	for _, f := range families {
		t, ok := resets[f]
		if !ok {
			return nil
		}
		if latest == nil || t.After(*latest) {
			latest = &t
		}
	}
	return latest
}

// resetNote is how agents_list's lines and a detour's reason say when r's usage limit resets ("" without one):
// machine-readable, and how far off.
func (r LauncherHealth) resetNote() string {
	reset, ok := r.LimitReset()
	if !ok {
		return ""
	}
	return fmt.Sprintf("resets_at=%s, %s", reset.UTC().Format(time.RFC3339), until(reset))
}

// LauncherUnusable is launcher's record on machine when it does not work.
func (c *Component) LauncherUnusable(ctx context.Context, machine, launcher string) (LauncherHealth, bool) {
	r, ok := c.LauncherHealth(ctx, machine, launcher)
	// A limit may predate this hub connection, so no turn-ended event will record it. Read only the cached
	// matching sessions; a newer successful check must not be undone by an old stopped turn.
	limited, _ := c.host.NodeSessionsWhere(machine, func(sess *proto.Session) bool {
		return sess.QuotaScope() == "" && sess.Launcher == launcher && sess.TurnErrorKind == proto.TurnErrorUsageLimit &&
			sess.TurnError != "" && (sess.Agent == "agy" || launcher == "agy" || sess.TurnErrorResetsAt != nil && sess.TurnErrorResetsAt.After(time.Now())) &&
			(!ok || r.State != HealthOK || sess.UpdatedAt.After(r.CheckedAt))
	})
	for _, sess := range limited {
		c.RecordLauncherSessionLimit(ctx, machine, sess)
	}
	if len(limited) > 0 {
		r, ok = c.LauncherHealth(ctx, machine, launcher)
	}
	return r, ok && r.Unusable() && !r.AgyQuota()
}

// ---- classifying ----

var launcherErrorKinds = []struct {
	kind string
	re   *lazyre.Regexp
}{
	// First: its markers are specific to the node's onboarding messages (node/claudeonboarding.go). Both the Chinese
	// and the English message carry hasCompletedOnboarding, so no Chinese literal is needed here (i18n baseline).
	{ErrKindOnboarding, lazyre.New(`hasCompletedOnboarding|first-run setup`)},
	// Then the limit: its words name no other cause, and its line may carry a prefix ("Error: …"). Claude Code's own
	// line ("You've hit your session limit · resets 4:20pm (…)", an older "Claude AI usage limit reached|…") and
	// Codex's (its message, its error kinds in a rollout and the app-server). A gateway's 429, "rate limit" or "quota"
	// is not a subscription's limit and stays in its class.
	{ErrKindUsageLimit, lazyre.New(`(?i)\byou(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|usage limit reached|usage_limit_exceeded|usageLimitExceeded|\b(?:individual|third-party) quota reached\b`)},
	// Before model_route: an exhausted upstream pool message may also name the requested model ("no eligible upstream
	// account for model …"), which is a pool outage rather than a bad model name (#13372).
	{ErrKindUpstream, lazyre.New(`(?i)no other eligible account|no eligible upstream|upstream attempt budget`)},
	{ErrKindModelRoute, lazyre.New(`(?i)bare claude model name|cannot be routed|no account match|model[^.\n]{0,60}(not found|not supported|not available|does not exist|unknown)|unknown model|invalid model`)},
	{ErrKindAuth, lazyre.New(`(?i)\b40[13]\b|invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|authentication_error|authentication[ _-]?required|unauthenticated|auth_required|unauthori[sz]ed|not logged in|please run /login|token (has )?expired|permission_error|forbidden|requires \w+ auth|no \w+ auth token|auth login`)},
	// A JSON-RPC "Method not found" is a CLI that predates a method its runtime calls (an Antigravity CLI without
	// session/set_mode, #14533): updating the CLI is the fix.
	{ErrKindCLIOutdated, lazyre.New(`(?i)unknown option|unrecognized option|unexpected argument|method not found|please (update|upgrade)|(update|upgrade) (claude|codex|your)|version[^.\n]{0,40}(too old|no longer supported|not supported|outdated)|minimum (required )?version|requires (a )?newer`)},
	{ErrKindTimeout, lazyre.New(`(?i)context deadline exceeded|deadline exceeded|timed? ?out|秒内没有回答`)},
}

// ClassifyLauncherError names the class of a launcher's error, the first that matches. A CLI's own quota line (agy's
// "⚠ RESOURCE_EXHAUSTED (code 429): …", proto.CLIErrorKind) is its account's limit, as the Antigravity runtime
// classes the same error in a turn: nothing on the machine is broken, so no repair is tried (#18444).
func ClassifyLauncherError(text string) string {
	if kind, _ := proto.CLIErrorKind(text); kind == proto.CLIErrorQuota {
		return ErrKindUsageLimit
	} else if kind == proto.CLIErrorSignedOut {
		return ErrKindAuth
	}
	for _, k := range launcherErrorKinds {
		if k.re.MatchString(text) {
			return k.kind
		}
	}
	return ErrKindOther
}

var nativeNotLoggedInRe = lazyre.New(`(?i)not logged in|please run /login|missing bearer|401\s+unauthori[sz]ed|\bunauthori[sz]ed\b|unauthenticated|auth_required|authentication[ _-]?required|no oauth token|no \w+ auth token|requires \w+ auth|auth login|codex_not_logged_in|sign in|please log in|authentication_error|invalid (or missing )?(api[ _-]?key|x-api-key|token|bearer)|token (has )?expired`)

// isNativeNotLoggedIn reports whether a failure on a native sign-in channel means missing local credentials rather
// than a broken managed gateway or CLI defect.
func isNativeNotLoggedIn(cleanErr, kind, code string, explicit bool) bool {
	if explicit || kind == ErrKindNotLoggedIn {
		return true
	}
	if code == proto.CodeCodexNotLoggedIn || code == proto.CodeClaudeNotLoggedIn || code == proto.TurnErrorNotLoggedIn {
		return true
	}
	if cliKind, _ := proto.CLIErrorKind(cleanErr); cliKind == proto.CLIErrorSignedOut {
		return true
	}
	if kind == ErrKindAuth && nativeNotLoggedInRe.MatchString(cleanErr) {
		return true
	}
	return false
}

// codedLauncherErrorKinds are the node's coded start failures that name their class themselves. Their words are in the
// node's language, so the class comes from the code, never from a guess at the text.
var codedLauncherErrorKinds = map[string]string{
	proto.CodeCodexNotLoggedIn:  ErrKindAuth, // Codex opened on its sign-in screen (node/codex_start.go)
	proto.CodeClaudeNotLoggedIn: ErrKindAuth, // Claude's pre-start auth probe authoritatively reported signed out (node/claude_start_signin.go)
	// The bounded agy work-agent wait expired after the tab and command were dispatched and the agent never
	// registered (#24107): the agy launcher/runtime failed on this computer (e.g. its embedded runtime package is
	// missing), a launcher-specific timeout rather than a pre-run request refusal.
	proto.CodeAgyStartTimeout: ErrKindTimeout,
}

// CodedLauncherErrorKind is the class err's code names (codedLauncherErrorKinds), "" when it names none: its words
// are then what classifyLauncherError reads.
func CodedLauncherErrorKind(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return codedLauncherErrorKinds[re.Code]
	}
	return ""
}

// RepairNow: a current failure the repairs know right away; the others wait for a second one in a row. Never a usage limit,
// an exhausted upstream account pool, an unfinished first-run setup, or a native channel that is simply not logged in.
func (r LauncherHealth) RepairNow() bool {
	if r.State == HealthNotLoggedIn || r.State != HealthFailing || !r.Failing() {
		return false
	}
	switch r.Kind {
	case ErrKindUsageLimit, ErrKindOnboarding, ErrKindUpstream, ErrKindNotLoggedIn:
		return false
	case ErrKindModelRoute, ErrKindAuth, ErrKindCLIOutdated:
		return true
	}
	return r.Fails >= 2
}

type executionHealthResponse struct {
	Records []LauncherHealth `json:"records"`
}

// ---- the loop and the routes ----

// HealthLoop checks every healthTick or at an earlier recovery deadline.
func (c *Component) HealthLoop(ctx context.Context) {
	wake := make(chan struct{}, 1)
	c.health.Mu.Lock()
	c.health.wake = wake
	c.health.Mu.Unlock()
	var refreshWG sync.WaitGroup
	if !c.host.Hello(ctx).Assistant.Standby {
		refreshWG.Add(1)
		go func() {
			defer refreshWG.Done()
			c.refreshStoredImageInputMetadata(ctx)
		}()
	}
	defer refreshWG.Wait()
	for ctx.Err() == nil {
		if c.host.Hello(ctx).Assistant.Standby { // a member hub's machines are its center's to check
			select {
			case <-ctx.Done():
				return
			case <-time.After(HealthTick):
			}
			continue
		}
		interval := c.HealthRound(ctx, false)
		c.waitHealthRound(ctx, wake, interval)
	}
}

func (c *Component) waitHealthRound(ctx context.Context, wake <-chan struct{}, interval time.Duration) {
	now := time.Now()
	next := now.Add(c.HealthRoundDelay(now, interval))
	for time.Now().Before(next) {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			return
		case <-wake:
			timer.Stop()
			now := time.Now()
			if earlier := now.Add(c.HealthRoundDelay(now, interval)); earlier.Before(next) {
				next = earlier
			}
		}
	}
}

func (c *Component) LauncherHealthRoutes() {
	c.manualQuotaRoutes()
	c.host.Handle("GET /api/v1/launchers/health", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		apierr.WriteJSON(w, executionHealthResponse{Records: c.healthRecordsFor(r.Context(), q.Get("state"), q.Get("machine"), q.Get("channel"))})
	})
	// A check now: of one launcher on one machine, all of a machine's, or every reachable machine's.
	c.host.Handle("POST /api/v1/launchers/health/check", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		q := r.URL.Query()
		machine, launcher := q.Get("machine"), q.Get("launcher")

		cfg := c.HealthConfig(ctx)
		cfg.Interval = 0 // everything is due
		var out []LauncherHealth
		for _, d := range c.host.Devices(ctx) {
			if (machine != "" && d.ID != machine) || !d.Reachable {
				continue
			}
			records, _ := c.CheckMachine(ctx, d, cfg, false, launcher)
			out = append(out, records...)
		}
		if out == nil {
			out = []LauncherHealth{}
		}
		apierr.WriteJSON(w, executionHealthResponse{Records: out})
	})
	// Channel × Machine health matrix query and on-demand check.
	c.host.Handle("GET /api/v1/execution/health", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		apierr.WriteJSON(w, executionHealthResponse{Records: c.healthRecordsFor(r.Context(), q.Get("state"), q.Get("machine"), q.Get("channel"))})
	})
	c.host.Handle("POST /api/v1/execution/health/check", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		q := r.URL.Query()
		machine, channel := strings.TrimSpace(q.Get("machine")), strings.TrimSpace(q.Get("channel"))
		cfg := c.HealthConfig(ctx)
		cfg.Interval = 0 // everything is due
		var out []LauncherHealth
		for _, d := range c.host.Devices(ctx) {
			if (machine != "" && d.ID != machine) || !d.Reachable {
				continue
			}
			records := c.checkMachineChannel(ctx, d, cfg, channel)
			out = append(out, records...)
		}
		if out == nil {
			out = []LauncherHealth{}
		}
		apierr.WriteJSON(w, executionHealthResponse{Records: out})
	})
}

func (c *Component) HealthyLauncherAlternatives(ctx context.Context, machine, exclude string) []string {
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	var names []string
	seen := map[string]bool{exclude: true}
	for _, r := range b.Recs {
		if r == nil || r.Machine != machine || r.Launcher == "" || seen[r.Launcher] {
			continue
		}
		if r.State == HealthOK && !r.Unusable() {
			seen[r.Launcher] = true
			names = append(names, r.Launcher)
		}
	}
	b.Mu.Unlock()
	slices.Sort(names)
	if len(names) > 3 {
		names = names[:3]
	}
	return names
}
