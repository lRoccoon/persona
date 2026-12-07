package models

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// Pace-based quota headroom of a tier's candidate (docs/assistant/model-profiles.md "Choosing a candidate",
// docs/server/usage-windows.md "UI (web)" pace). The web's pace (web/src/lib/usage-pace.ts) compares a window's use
// with an even spread: expected = elapsed / window length. Dispatch uses the same elapsed share with two additions:
//
//   - a start share, so a window that has just reset lets some work start instead of none (5 h: one hour's share,
//     0.2; 7 d: one day's share, 1/7);
//   - a reserve kept for the owner's own conversations (5 h: 15 %, 7 d: 10 %).
//
// Per account and window: headroom (percentage points) = max(elapsed share, start share) × (1 − reserve) × 100 − used.
// An account's headroom is the smallest of its windows that apply to the candidate's model, floored at zero; the
// candidate's headroom H is the sum over the deduplicated accounts of its launcher's usage provider, in units of one
// account-window (0.17 = 17 points). What was not used earlier stays available later, because the elapsed share only
// grows. A stale reading, or none at all, is unknown, never full and never empty.

// GatewayQuotaPool is an explicit operator assertion about the shared account
// pool behind the named launchers in a group. Gateway IDs and provider names
// must agree with usage.gateway_accounts. Nothing is inferred from the engine.
type GatewayQuotaPool struct {
	Source   string `json:"source"`
	Provider string `json:"provider"`
}

func (p GatewayQuotaPool) Valid() bool {
	return len(p.Source) <= 128 && p.Source != "" && strings.TrimSpace(p.Source) == p.Source &&
		strings.IndexFunc(p.Source, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
		}) < 0 && (p.Provider == "claude" || p.Provider == "codex" || p.Provider == "antigravity" || p.Provider == "auto")
}

// LauncherGroup is a set of launchers, by name, that share one budget, and the most tasks that may run on them at once
// across every computer (the admission setting's launcher_groups). Names are matched exactly, because a launcher's
// agent kind cannot tell a launcher that draws on the pool from a compatible one that does not. A launcher belongs to
// at most one group.
type LauncherGroup struct {
	Name      string            `json:"name"`
	Launchers []string          `json:"launchers"`
	Cap       int               `json:"cap"`
	QuotaPool *GatewayQuotaPool `json:"quota_pool,omitempty"`
}

// LauncherGroupOf is the group of groups launcher belongs to; false when no group names it.
func LauncherGroupOf(groups []LauncherGroup, launcher string) (LauncherGroup, bool) {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return LauncherGroup{}, false
	}
	for _, g := range groups {
		for _, name := range g.Launchers {
			if strings.TrimSpace(name) == launcher {
				return g, true
			}
		}
	}
	return LauncherGroup{}, false
}

// paceWindow is one window length's start share and reserve.
type paceWindow struct {
	start, reserve float64
}

var (
	paceShort = paceWindow{start: 0.2, reserve: 0.15}     // the 5-hour window
	paceLong  = paceWindow{start: 1.0 / 7, reserve: 0.10} // the weekly window
)

// paceFor is the parameters of a window of this length: a window under a day is paced like the 5-hour one, a longer
// one like the weekly one.
func paceFor(minutes int) paceWindow {
	if minutes < 24*60 {
		return paceShort
	}
	return paceLong
}

// usageWindowMinutes is a window's length from its label ("5h", "7d"), falling back to window_minutes, as the web's
// windowMinutes does.
func usageWindowMinutes(w proto.UsageWindow) int {
	label := strings.TrimSpace(strings.ToLower(w.Label))
	if n := len(label); n > 1 {
		var v int
		ok := true
		for _, r := range label[:n-1] {
			if r < '0' || r > '9' {
				ok = false
				break
			}
			v = v*10 + int(r-'0')
		}
		if ok && v > 0 {
			switch label[n-1] {
			case 'm':
				return v
			case 'h':
				return v * 60
			case 'd':
				return v * 24 * 60
			}
		}
	}
	return w.WindowMinutes
}

// windowHeadroom is one window's headroom in percentage points and when it turns positive again; ok is false when the
// window cannot be judged (no length, no reset time on a window in use, or a reset time that has passed or lies beyond
// one window). A window with nothing used and no reset time has not started its clock (Antigravity's per-model pools
// report no reset until their first use, #17011): it is judged as one that has just reset, its start share.
func windowHeadroom(w proto.UsageWindow, now time.Time) (pp float64, recovers time.Time, ok bool) {
	return windowHeadroomFor(w, now, CandidatePolicyPace)
}

// windowHeadroomFor is windowHeadroom under policy. Ordered ignores elapsed pace and keeps the whole allowance above
// the window's reserve available until it is used; exhaustion recovers only at the window reset.
func windowHeadroomFor(w proto.UsageWindow, now time.Time, policy string) (pp float64, recovers time.Time, ok bool) {
	minutes := usageWindowMinutes(w)
	if minutes <= 0 {
		return 0, time.Time{}, false
	}
	p := paceFor(minutes)
	allowed := (1 - p.reserve) * 100
	ordered := policy == CandidatePolicyOrdered
	if w.ResetsAt == nil || w.ResetsAt.IsZero() || w.ResetsAt.Unix() <= 0 {
		if w.UsedPercent != 0 {
			return 0, time.Time{}, false
		}
		if ordered {
			return allowed, now, true
		}
		return p.start * allowed, now, true
	}
	length := time.Duration(minutes) * time.Minute
	left := w.ResetsAt.Sub(now)
	if left <= 0 || left > length {
		return 0, time.Time{}, false
	}
	if ordered {
		pp = allowed - w.UsedPercent
		if pp > 0 {
			return pp, now, true
		}
		return pp, *w.ResetsAt, true
	}
	elapsed := float64(length-left) / float64(length)
	share := max(elapsed, p.start)
	pp = share*allowed - w.UsedPercent
	if pp > 0 {
		return pp, now, true
	}
	// The window turns positive once the elapsed share needs no more than used; past the end, at its reset.
	need := w.UsedPercent / allowed
	start := w.ResetsAt.Add(-length)
	recovers = *w.ResetsAt
	if need < 1 {
		if at := start.Add(time.Duration(need * float64(length))); at.Before(recovers) {
			recovers = at
		}
	}
	return pp, recovers, true
}

// windowForModel is whether window w measures model's use: a plan window always does; a per-model window
// (proto.UsageWindow.Model, such as one pool of a provider's models) only when the candidate's model belongs to it.
// Without a model the per-model windows cannot be matched and are left out.
func windowForModel(w proto.UsageWindow, model string) bool {
	if w.Model == "" {
		return true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false
	}
	named := strings.ToLower(strings.TrimSpace(w.Model))
	if strings.Contains(named, "-") && !strings.ContainsAny(named, " /") {
		return proto.SameLauncherModel(named, model)
	}
	if named == model || strings.Contains(model, named) || strings.Contains(named, model) {
		return true
	}
	// A window named for a group of models ("Alpha and Beta models") matches a model id that carries one of its
	// family words ("alpha-2-large").
	for _, word := range strings.FieldsFunc(named, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(word) < 3 || modelGroupFiller[word] {
			continue
		}
		if strings.Contains(model, word) {
			return true
		}
	}
	return false
}

// Antigravity reports either a model ID or a named allowance shared by a model family.
func accountWindowForModel(a proto.UsageAccount, w proto.UsageWindow, model string) bool {
	if canonicalHeadroomProvider(a.Provider) != "antigravity" {
		return windowForModel(w, model)
	}
	family := proto.ModelFamily(proto.ChannelModel{}, strings.TrimSpace(model))
	switch a.AntigravityQuotaScope(w) {
	case "gemini":
		return family == "gemini"
	case "claude/gpt":
		return family == "claude" || family == "gpt"
	default:
		return w.Model == "" || model != "" && proto.SameLauncherModel(w.Model, model)
	}
}

// modelGroupFiller are the words of a group window's name that name no model family.
var modelGroupFiller = map[string]bool{"and": true, "models": true, "model": true, "the": true, "all": true, "other": true, "others": true}

// candidateHeadroom is a candidate's pace-based headroom (the contract's dispatch headroom).
type candidateHeadroom struct {
	// Known: at least one fresh account of the provider had a window that applies. Unknown headroom is neither full
	// nor empty: it adds nothing to the score and excludes nothing.
	Known bool `json:"known"`
	// H is the sum of the accounts' headroom in account-windows (0.17 = 17 percentage points); meaningful with Known.
	H float64 `json:"h"`
	// Percent is H in percentage points, as the candidates route shows it.
	Percent float64 `json:"percent"`
	// exhaustedUntil is the first reset that releases an account when every matching
	// account has a fresh, applicable window reporting at least 100% use. A pace or reserve limit alone leaves it zero.
	exhaustedUntil time.Time
	// Stale: the provider had accounts, but every one of them was out of date.
	Stale bool `json:"stale"`
	// Accounts is how many fresh accounts were counted.
	Accounts int `json:"accounts,omitempty"`
	// RecoversAt is, when H ≤ 0, the earliest time one counted account has headroom again; nil otherwise.
	RecoversAt *time.Time `json:"recovers_at,omitempty"`
}

// canonicalHeadroomProvider is a provider id as the merged usage accounts name it (devices canonicalUsageProvider):
// lower case, with the Antigravity launcher's short name folded into the provider's.
func canonicalHeadroomProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "agy" {
		return "antigravity"
	}
	return p
}

// accountStale is the client rule of docs/server/usage-windows.md: Stale, or past StaleAt.
func accountStale(a proto.UsageAccount, now time.Time) bool {
	return a.Stale || a.StaleAt != nil && !now.Before(*a.StaleAt)
}

// HeadroomOf is provider's pace-based headroom for model over the merged accounts at now. Pure. Accounts are
// deduplicated by their row id (the merge already folds one account seen by several sources into one row).
func HeadroomOf(accounts []proto.UsageAccount, provider, model string, now time.Time) candidateHeadroom {
	return headroomOfFor(accounts, provider, model, now, CandidatePolicyPace)
}

// headroomOfFor is headroomOf under policy.
func headroomOfFor(accounts []proto.UsageAccount, provider, model string, now time.Time, policy string) candidateHeadroom {
	provider = canonicalHeadroomProvider(provider)
	var out candidateHeadroom
	if provider == "" {
		return out
	}
	seen := map[string]bool{}
	matched, stale, exhausted := 0, 0, 0
	var earliestReset time.Time
	var recovers *time.Time
	for _, a := range accounts {
		if canonicalHeadroomProvider(a.Provider) != provider {
			continue
		}
		if key := cmp.Or(a.Ref, a.ID); key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		matched++
		if accountStale(a, now) {
			stale++
			continue
		}
		pp, at, reset, ok := accountHeadroomFor(a, model, now, policy)
		if !reset.IsZero() {
			exhausted++
			if earliestReset.IsZero() || reset.Before(earliestReset) {
				earliestReset = reset
			}
		}
		if !ok {
			continue
		}
		out.Known = true
		out.Accounts++
		if pp > 0 {
			out.H += pp / 100
			continue
		}
		if recovers == nil || at.Before(*recovers) {
			t := at
			recovers = &t
		}
	}
	out.Stale = matched > 0 && stale == matched
	if exhausted > 0 && exhausted == matched {
		out.exhaustedUntil = earliestReset
	}
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
	}
	return out
}

// accountHeadroomFor returns the tightest applicable window, pace recovery and the
// last reset of a truly exhausted window. All exhausted windows must reset before a start.
func accountHeadroomFor(a proto.UsageAccount, model string, now time.Time, policy string) (float64, time.Time, time.Time, bool) {
	var (
		least                    float64
		recovers, exhaustedUntil time.Time
		found                    bool
	)
	for _, w := range a.Windows {
		if !accountWindowForModel(a, w, model) {
			continue
		}
		pp, at, ok := windowHeadroomFor(w, now, policy)
		if !ok {
			continue
		}
		if !found || pp < least {
			least = pp
		}
		if pp <= 0 && at.After(recovers) {
			recovers = at
		}
		if w.UsedPercent >= 100 && w.ResetsAt != nil && w.ResetsAt.After(exhaustedUntil) {
			exhaustedUntil = *w.ResetsAt
		}
		found = true
	}
	return least, recovers, exhaustedUntil, found
}

// UsageAccounts is the merged usage accounts; nil without a fleet.
func (c *Component) UsageAccounts(ctx context.Context) []proto.UsageAccount {
	if c.host.DeviceLayer() == nil {
		return nil
	}
	return c.host.DeviceLayer().UsageAccounts(ctx)
}

// CandidateHeadroomAt is the headroom of launcher + model on machine, given the accounts read once for a dispatch. The
// usage provider is the launcher's (docs/assistant/model-profiles.md "Choosing a candidate"): a launcher in an
// admission group with a gateway quota_pool reads that pool's provider, else an alias of a channel that declares its
// quota source (execution_channels.go) the channel's, the model counted under the pool the channel names for it; any
// other the agent it runs (launcherProvider: claude, codex, agy → antigravity); "" is unknown.
//
// A launcher with a gateway quota_pool counts only that gateway's accounts (poolAccounts), never a computer's own
// subscription of the same provider (#17011). A non-gateway local subscription launcher counts only the local accounts
// reported by machine (machineLocalAccounts), so distinct accounts on different machines keep separate headroom while a
// shared account reported by multiple machines remains visible to each of them; when machine has no fresh local reading
// it stays unknown/stale rather than falling back to provider-wide capacity across other machines. When the usage
// windows say nothing fresh about a gateway provider (a gateway lists accounts whose numbers carry no time window, so
// they never become usage rows), the account-pool view that already decides detours answers instead: the pool's
// inventory for a quota_pool launcher, or the provider's capacity (capacityHeadroom) for an unmatched custom-gateway
// launcher.
func (c *Component) CandidateHeadroomAt(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time) candidateHeadroom {
	return c.CandidateHeadroomAtFor(ctx, accounts, machine, launcher, model, now, CandidatePolicyPace)
}

// CandidateHeadroomAtFor is candidateHeadroomAt under policy.
func (c *Component) CandidateHeadroomAtFor(ctx context.Context, accounts []proto.UsageAccount, machine, launcher, model string, now time.Time, policy string) candidateHeadroom {
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	target, _ := launcherInSnapshot(seen, machine, launcher)
	target.Name = launcher
	return c.candidateHeadroom(ctx, accounts, machine, target, model, now, policy)
}

func (c *Component) candidateHeadroom(ctx context.Context, accounts []proto.UsageAccount, machine string, target proto.Launcher, model string, now time.Time, policy string) candidateHeadroom {
	launcher := target.Name
	pool, pooled := c.GatewayPoolFor(ctx, machine, launcher)
	var provider string
	attributed := pooled
	customGateway := false
	if pooled {
		var ok bool
		pool, model, ok = c.resolvePoolProvider(ctx, machine, launcher, model, pool)
		if !ok {
			return candidateHeadroom{}
		}
		provider = pool.Provider
		accounts = poolAccounts(accounts, pool.Source)
	} else {
		provider = canonicalHeadroomProvider(cmp.Or(target.Agent, c.LauncherProvider(ctx, machine, launcher)))
		customGateway = c.isCustomGatewayLauncher(ctx, machine, launcher)
		if !customGateway {
			accounts, attributed = c.machineLocalAccounts(ctx, accounts, machine, provider, target)
		} else if target.QuotaScope != "" {
			return candidateHeadroom{}
		}
	}
	if provider == "" {
		return candidateHeadroom{}
	}
	h := headroomOfFor(accounts, provider, model, now, policy)
	if !h.exhaustedUntil.IsZero() && (!attributed || pooled && c.host.DeviceLayer() != nil &&
		!poolWindowsCoverInventory(accounts, c.host.DeviceLayer().UsageGatewayAccounts(), pool)) {
		h.exhaustedUntil = time.Time{}
	}
	if h.Known || h.Stale || c.host.DeviceLayer() == nil {
		return h
	}
	if pooled {
		return inventoryHeadroom(c.host.DeviceLayer().UsageGatewayAccounts(), pool, now)
	}
	if !customGateway {
		return h
	}
	return capacityHeadroom(c.CapacitySnapshot(ctx), provider)
}

// isCustomGatewayLauncher reports whether launcher on machine routes through a non-official third-party gateway
// BaseURL (not an empty local endpoint and not official Anthropic / OpenAI API hosts). Such launchers do not use
// the machine's local subscription accounts and may fall back to provider-wide capacity when unmatched to a pool.
func (c *Component) isCustomGatewayLauncher(ctx context.Context, machine, launcher string) bool {
	baseURL := strings.TrimSpace(c.launcherBaseURL(ctx, machine, launcher))
	if baseURL == "" || proto.AnthropicAPI(baseURL) || isOfficialOpenAIAPI(baseURL) {
		return false
	}
	return true
}

func isOfficialOpenAIAPI(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// machineLocalAccounts keeps only usage accounts that belong to machine's local subscriptions.
// Accounts carrying canonical MachineIDs match exclusively by machine ID (including shared accounts folded across
// multiple machines). Legacy rows without MachineIDs fall back to local Origin ("<machine id>/...") and display
// Machines; gateway-only rows are excluded, while completely unattributed rows (neither machine nor gateway
// provenance) remain readable for single-machine fixtures.
func (c *Component) machineLocalAccounts(ctx context.Context, accounts []proto.UsageAccount, machine, provider string, target proto.Launcher) ([]proto.UsageAccount, bool) {
	if machine == "" {
		return nil, false
	}
	ids, names := c.machineUsageMatchers(ctx, machine)
	source := localQuotaSource(provider, target)
	var exact, legacy []proto.UsageAccount
	keyedOnMachine := false
	for _, a := range accounts {
		if canonicalHeadroomProvider(a.Provider) != provider || !matchesLocalAccountMachine(a, ids, names) {
			continue
		}
		readings := a.LocalReadings
		if len(readings) == 0 {
			readings = []proto.UsageAccount{a}
		}
		for _, r := range readings {
			if !matchesLocalAccountMachine(r, ids, names) {
				continue
			}
			id, key, keyed := strings.Cut(r.Origin, "/source/")
			if !keyed {
				legacy = append(legacy, r)
				continue
			}
			if !slices.Contains(ids, id) {
				continue
			}
			keyedOnMachine = true
			if strings.HasPrefix(key, "runtime:") && r.CodexAccountKey != "" {
				key = strings.TrimSuffix(key, ":"+r.CodexAccountKey)
			}
			if source != "" && key == source {
				exact = append(exact, r)
			}
		}
	}
	if len(exact) == 1 {
		return exact, true
	}
	// Older nodes may only identify the machine. Retain its single unscoped
	// reading, but never infer a profile from a sibling or a display name.
	if !keyedOnMachine && target.QuotaScope == "" && len(legacy) == 1 {
		return legacy, false
	}
	return nil, false
}

// Node source keys identify a profile directory, a wrapper's own usage command,
// or the built-in Antigravity companion's single active account.
func localQuotaSource(provider string, target proto.Launcher) string {
	launcher, scope := target.Name, target.QuotaScope
	if target.Assistant && target.Source != "" && scope == proto.RuntimeQuotaScope(target.Source, launcher) {
		return "runtime:" + target.Source
	}
	switch provider {
	case "codex":
		if key, ok := strings.CutPrefix(scope, "codex:"); ok {
			return key
		}
	case "claude":
		if key, ok := strings.CutPrefix(scope, "claude:"); ok && key != "" {
			return "claude-cli:" + key
		}
	case "antigravity":
		if launcher == "agy" && (scope == "" || scope == proto.RuntimeQuotaScope("agy", launcher)) {
			return "runtime:agy"
		}
		if scope == "" {
			return proto.AgyLauncherUsageSource(launcher)
		}
	}
	return ""
}

func (c *Component) machineUsageMatchers(ctx context.Context, machine string) (ids, names []string) {
	addID := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	addName := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(names, v) {
			names = append(names, v)
		}
	}
	addID(machine)
	if c.host.DeviceLayer() != nil {
		addID(c.host.DeviceLayer().Canonical(machine))
		if target, canonical, redirected := c.host.LogicalLiveTarget(machine); redirected {
			addID(target)
			addID(canonical)
		}
		if phys := c.host.PhysicalDeviceLayer(); phys != nil {
			addID(phys.Canonical(machine))
		}
		for _, id := range slices.Clone(ids) {
			if sum, ok := c.host.DeviceLayer().Summary(id); ok {
				addID(sum.ID)
				addName(sum.Name)
			}
		}
	}
	if dev, ok := c.host.MachineByName(ctx, machine); ok {
		addID(dev.ID)
		addName(dev.Name)
	}
	for _, id := range ids {
		addName(id)
	}
	return ids, names
}

func matchesLocalAccountMachine(a proto.UsageAccount, machineIDs, machineNames []string) bool {
	if len(a.MachineIDs) > 0 {
		for _, mid := range a.MachineIDs {
			if slices.Contains(machineIDs, mid.String()) {
				return true
			}
		}
		return false
	}
	originID := localAccountOriginMachine(a)
	if originID != "" && len(a.Machines) <= 1 {
		return slices.Contains(machineIDs, originID)
	}
	if originID != "" || len(a.Machines) > 0 {
		if originID != "" && slices.Contains(machineIDs, originID) {
			return true
		}
		for _, name := range a.Machines {
			if slices.Contains(machineNames, name) {
				return true
			}
		}
		return false
	}
	if len(a.Sources) > 0 || a.Ref != "" || a.Pass {
		return false
	}
	return true
}

func localAccountOriginMachine(a proto.UsageAccount) string {
	if !a.Local || len(a.Sources) > 0 || a.Origin == "" {
		return ""
	}
	id, _, ok := strings.Cut(a.Origin, "/")
	if !ok || id == "" || strings.ContainsAny(id, ":#") {
		return ""
	}
	return id
}

func isQuotaProvider(p string) bool {
	return p == "claude" || p == "codex" || p == "antigravity"
}

// GatewayPoolFor resolves launcher's gateway quota pool on machine: an explicit admission-group or channel-alias
// binding first (gatewayPool), else an unambiguous gateway match by the launcher's custom BaseURL (such as
// ANTHROPIC_BASE_URL in launchers.zshrc or a managed launcher) against configured channels, admission-group
// launchers, or enabled usage gateway sources. Official Anthropic endpoints never match a third-party gateway pool.
func (s *Component) GatewayPoolFor(ctx context.Context, machine, launcher string) (GatewayQuotaPool, bool) {
	if pool, ok := s.host.GatewayPool(ctx, launcher); ok {
		return pool, true
	}
	baseURL := s.launcherBaseURL(ctx, machine, launcher)
	if baseURL == "" || proto.AnthropicAPI(baseURL) {
		return GatewayQuotaPool{}, false
	}
	want := NormalGatewayEndpoint(baseURL)
	if want == "" {
		return GatewayQuotaPool{}, false
	}
	var (
		matched  GatewayQuotaPool
		found    bool
		conflict bool
	)
	record := func(p GatewayQuotaPool) {
		if !p.Valid() || conflict {
			return
		}
		if !found {
			matched, found = p, true
			return
		}
		if matched.Source != p.Source {
			conflict = true
			return
		}
		if canonicalHeadroomProvider(matched.Provider) != canonicalHeadroomProvider(p.Provider) {
			matched.Provider = "auto"
		}
	}
	catalog, _ := s.channelCatalog(ctx)
	for _, c := range catalog {
		if c.Quota == nil {
			continue
		}
		pool := GatewayQuotaPool{Source: c.Quota.Source, Provider: c.Quota.Provider}
		if !pool.Valid() {
			continue
		}
		urlMatch := NormalGatewayEndpoint(c.BaseURL) == want
		for _, ep := range c.Endpoints {
			if !urlMatch && ep.BaseURL != "" && NormalGatewayEndpoint(ep.BaseURL) == want {
				urlMatch = true
			}
		}
		if urlMatch {
			record(pool)
		}
	}
	if groups, on := s.host.AdmissionLauncherGroups(ctx); on {
		for _, g := range groups {
			if g.QuotaPool == nil || !g.QuotaPool.Valid() {
				continue
			}
			for _, member := range g.Launchers {
				if u := s.launcherBaseURL(ctx, machine, member); u != "" && NormalGatewayEndpoint(u) == want {
					record(*g.QuotaPool)
					break
				}
			}
		}
	}
	if conflict {
		return GatewayQuotaPool{}, false
	}
	if found {
		return matched, true
	}
	if s.host.DeviceLayer() != nil {
		if src, ok := s.host.DeviceLayer().UsageGatewaySourceForURL(baseURL); ok {
			pool := GatewayQuotaPool{Source: src, Provider: "auto"}
			if pool.Valid() {
				return pool, true
			}
		}
	}
	return GatewayQuotaPool{}, false
}

// resolvePoolProvider splits multi-provider gateway readings (Claude vs Codex vs Antigravity) by resolving
// Provider == "auto" to the model's explicit provider pool or the launcher's own provider, and refusing to mix
// readings when a launcher's known provider conflicts with an explicit pool provider (matching deferGatewayStart).
func (c *Component) resolvePoolProvider(ctx context.Context, machine, launcher, model string, pool GatewayQuotaPool) (GatewayQuotaPool, string, bool) {
	poolModel := c.channelPoolModel(ctx, launcher, model)
	launcherProv := canonicalHeadroomProvider(c.LauncherProvider(ctx, machine, launcher))
	poolProv := canonicalHeadroomProvider(pool.Provider)
	modelPoolProv := ""
	if poolModel != model {
		if p := canonicalHeadroomProvider(poolModel); isQuotaProvider(p) {
			modelPoolProv = p
		}
	}
	if poolProv == "auto" {
		if modelPoolProv != "" {
			pool.Provider = modelPoolProv
			return pool, model, true
		}
		if launcherProv == "" {
			return GatewayQuotaPool{}, "", false
		}
		pool.Provider = launcherProv
		return pool, poolModel, true
	}
	if !isQuotaProvider(poolProv) {
		return GatewayQuotaPool{}, "", false
	}
	pool.Provider = poolProv
	if modelPoolProv != "" {
		if modelPoolProv != poolProv {
			return GatewayQuotaPool{}, "", false
		}
		return pool, model, true
	}
	if launcherProv != "" && launcherProv != poolProv {
		return GatewayQuotaPool{}, "", false
	}
	return pool, poolModel, true
}

// poolAccounts keeps the usage rows gateway source reported: their gateway reference or origin is scoped by the
// source's id ("<source>:<account>", "<source>#<n>").
func poolAccounts(accounts []proto.UsageAccount, source string) []proto.UsageAccount {
	var out []proto.UsageAccount
	for _, a := range accounts {
		if strings.HasPrefix(a.Ref, source+":") || strings.HasPrefix(a.Origin, source+":") || strings.HasPrefix(a.Origin, source+"#") {
			out = append(out, a)
		}
	}
	return out
}

// Relay inventory can include seats that produced no usage row. Their capacity is
// unknown to the window scorer, so an incomplete set of readings cannot refuse a pool.
func poolWindowsCoverInventory(accounts []proto.UsageAccount, inventory proto.GatewayAccounts, pool GatewayQuotaPool) bool {
	for _, source := range inventory.Sources {
		if source.ID == pool.Source && (!source.Complete || source.Error != "") {
			return false
		}
	}
	for _, seat := range inventory.Accounts {
		if seat.Source != pool.Source || canonicalHeadroomProvider(seat.Provider) != pool.Provider || seat.Status == "disabled" {
			continue
		}
		ref := seat.Source + ":" + seat.AccountID
		if seat.Stale || !slices.ContainsFunc(accounts, func(a proto.UsageAccount) bool {
			return canonicalHeadroomProvider(a.Provider) == pool.Provider && a.Ref == ref
		}) {
			return false
		}
	}
	return true
}

// noReadingHeadroom is what one schedulable account with no window reading counts: a window that has just reset, the
// short window's start share (0.17).
var noReadingHeadroom = paceShort.start * (1 - paceShort.reserve)

// inventoryHeadroom is a gateway pool's headroom from its account list when its accounts carry no window numbers.
// Pure. Each fresh, enabled account of the pool's provider counts noReadingHeadroom when the gateway can schedule it
// now, and nothing when it cannot (cooling down, exhausted), recovering at its cooldown end or nearest window reset.
// Unknown when the pool has no such account or every one is stale.
func inventoryHeadroom(inv proto.GatewayAccounts, pool GatewayQuotaPool, now time.Time) candidateHeadroom {
	var out candidateHeadroom
	matched, stale := 0, 0
	var recovers *time.Time
	for _, a := range inv.Accounts {
		if a.Source != pool.Source || canonicalHeadroomProvider(a.Provider) != canonicalHeadroomProvider(pool.Provider) || a.Status == "disabled" {
			continue
		}
		matched++
		if a.Stale {
			stale++
			continue
		}
		out.Known = true
		out.Accounts++
		cooling := a.CooldownUntil != nil && a.CooldownUntil.After(now)
		if a.Schedulable && !cooling {
			out.H += noReadingHeadroom
			continue
		}
		at := inventoryRecovery(a, cooling, now)
		if at != nil && (recovers == nil || at.Before(*recovers)) {
			recovers = at
		}
	}
	out.Stale = matched > 0 && stale == matched
	out.Percent = out.H * 100
	if out.Known && out.H <= 0 {
		out.RecoversAt = recovers
	}
	return out
}

// inventoryRecovery is when an account the gateway cannot schedule may take work again: its cooldown end, else its
// nearest future window reset; nil when no time is known.
func inventoryRecovery(a proto.GatewayAccount, cooling bool, now time.Time) *time.Time {
	if cooling {
		t := *a.CooldownUntil
		return &t
	}
	var soonest *time.Time
	for _, w := range a.Windows {
		if w.ResetsAt != nil && w.ResetsAt.After(now) && (soonest == nil || w.ResetsAt.Before(*soonest)) {
			t := *w.ResetsAt
			soonest = &t
		}
	}
	return soonest
}

// capacityHeadroom is a provider's headroom from the account-pool capacity view when no window says more. Pure.
// Fresh and saturated: known, none, recovering at the nearest recovery. Fresh with schedulable accounts: each counts
// noReadingHeadroom. Stale or not known: unknown.
func capacityHeadroom(snap proto.CapacitySnapshot, provider string) candidateHeadroom {
	p, ok := snap.Provider(provider)
	if !ok || p.Accounts == 0 {
		return candidateHeadroom{}
	}
	if p.Stale {
		return candidateHeadroom{Stale: true}
	}
	out := candidateHeadroom{Known: true, Accounts: p.Accounts, H: float64(p.Available) * noReadingHeadroom}
	out.Percent = out.H * 100
	if out.H <= 0 && p.EarliestRecovery != nil {
		t := *p.EarliestRecovery
		out.RecoversAt = &t
	}
	return out
}
