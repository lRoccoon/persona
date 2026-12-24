package models

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models/staleread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A launcher's quota at its gateway (docs/integrations/launchers.md "Quota"): GET /api/v1/launchers/{name}/quota. Which gateway and
// which machine is the launchers' business (here); reading it is the quota plugins' (the hub's, plugins.quota), and
// what they send goes back here with the key (models.launcher_http). Answers are kept a minute: the page opens often,
// the gateways count every read.
//
// A gateway can take seconds to answer, longer than a person keeps the panel open: an answer past its minute but
// under ten minutes old is given at once while a read refreshes it, and a read finishes, within the route's 45 seconds,
// even when the request that started it gave up (staleread, #35400). refresh=1 always waits for a read.
const quotaFresh, quotaStale = time.Minute, 10 * time.Minute

var quotaPolicy = staleread.NewPolicy(quotaFresh, quotaStale, 45*time.Second)

type quotaEntry struct {
	report  quota.Report
	machine string
	Cause   error `json:"-"` // why there is no report, for people in the language of the request reading it
	at      time.Time
}

var (
	ErrNoGateway   = i18n.Err("assistant-models_launchers.no_gateway")
	ErrNoLauncher  = errors.New("no such launcher")
	errUnsupported = quota.ErrUnsupported
)

// normalizedQuotaRoot returns the normalized gateway root URL for quota deduplication (lowercase host, trailing slash
// and trailing /v1 stripped by quota.Root). Returns ("", false) when baseURL is not a valid http(s) gateway URL.
func normalizedQuotaRoot(baseURL string) (string, bool) {
	u, err := quota.Root(baseURL)
	if err != nil {
		return "", false
	}
	u.Host = strings.ToLower(u.Host)
	return u.String(), true
}

// hasMachineKeyConflict reports whether any entry in mkeys overrides l's main key with a different (or unreadable) key.
// When haveMainKey is false, l's main key is opened lazily only if an entry differs from l.KeySealed.
func (c *Component) hasMachineKeyConflict(ctx context.Context, l StoredLauncher, mainKey string, haveMainKey bool, mkeys []MachineKey) bool {
	for _, mk := range mkeys {
		if mk.KeySealed == "" || mk.KeySealed == l.KeySealed {
			continue
		}
		if !haveMainKey {
			if l.KeySealed == "" {
				return true
			}
			var err error
			mainKey, err = c.OpenManagedKey(ctx, l, l.KeySealed, "")
			if err != nil || mainKey == "" {
				return true
			}
			haveMainKey = true
		}
		other, err := c.OpenManagedKey(ctx, l, mk.KeySealed, mk.Machine)
		if err != nil || other != mainKey {
			return true
		}
	}
	return false
}

// hasIndependentChannelMachineKey reports whether channel alias l has a per-machine key override for machine (or for
// any machine when machine == "") that differs from the channel's main key, or whether that cannot be verified.
func (c *Component) hasIndependentChannelMachineKey(ctx context.Context, l StoredLauncher, machine string) bool {
	machineKeys, err := c.launcherMachineKeys(ctx)
	if err != nil {
		return true
	}
	mkeys := machineKeys[l.Name]
	if len(mkeys) == 0 {
		return false
	}
	if machine != "" {
		sealed := c.keySealedFor(l, mkeys, machine)
		if sealed == l.KeySealed {
			return false
		}
		return c.hasMachineKeyConflict(ctx, l, "", false, []MachineKey{{Launcher: l.Name, Machine: machine, KeySealed: sealed}})
	}
	return c.hasMachineKeyConflict(ctx, l, "", false, mkeys)
}

// quotaCacheKey returns the staleread cache key and singleflight key for LauncherQuota.
//
// A Persona-managed execution channel alias (ChannelAlias != "" and valid BaseURL) shares its credential with the
// channel's other aliases at the same normalized gateway root, and LauncherHTTP reads it on the manager with the
// channel's global key rather than the caller's machine. Sharing one cache and singleflight key across those aliases
// avoids duplicate upstream reads when the model panel queries every alias concurrently, while non-channel launchers
// and aliases with an independent machine key keep the original per-name cache key and machine matcher.
func (c *Component) quotaCacheKey(ctx context.Context, name, machine string) (cacheKey, flightKey string, shared bool) {
	cacheKey, flightKey = name, name+"\x00"+machine
	var alias StoredLauncher
	found := false
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == name {
			alias, found = l, true
			break
		}
	}
	if !found || alias.ChannelAlias == "" || alias.BaseURL == "" {
		return cacheKey, flightKey, false
	}
	root, ok := normalizedQuotaRoot(alias.BaseURL)
	if !ok {
		return cacheKey, flightKey, false
	}
	if c.hasIndependentChannelMachineKey(ctx, alias, machine) {
		return cacheKey, flightKey, false
	}
	sharedKey := "\x00channel:" + alias.ChannelAlias + "\x00" + root
	return sharedKey, sharedKey, true
}

// LauncherQuota reads (or recalls) one launcher's quota; machine picks which machine reads a ~/.zshrc launcher. An
// error is this request's failure (no such launcher, the machine offline, the hub away); a gateway that has nothing to
// read or says no is an entry with its cause.
func (c *Component) LauncherQuota(ctx context.Context, name, machine string, refresh bool) (quotaEntry, error) {
	cacheKey, flightKey, shared := c.quotaCacheKey(ctx, name, machine)
	var sameMachine func(quotaEntry) bool
	if !shared {
		sameMachine = func(e quotaEntry) bool { return machine == "" || machine == e.machine }
	}
	return c.models.quotas.Get(ctx, quotaPolicy, cacheKey, flightKey, refresh, sameMachine, func(ctx context.Context) (quotaEntry, error) {
		return c.readLauncherQuota(ctx, name, machine)
	})
}

// readLauncherQuota reads name's quota; an error is no answer to remember.
func (c *Component) readLauncherQuota(ctx context.Context, name, machine string) (quotaEntry, error) {
	e := quotaEntry{at: time.Now()}
	gw, err := c.LauncherHTTP(ctx, name, machine, nil)
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoLauncher:
		return quotaEntry{}, ErrNoLauncher
	case errors.As(err, &re) && re.Code == assistantwire.CodeMachineOffline:
		return quotaEntry{}, apierr.ErrOffline
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoGateway:
		e.Cause = ErrNoGateway
		if e.machine == "" {
			e.machine = machine // the cache is keyed by name but matched per machine; remember which machine asked
		}
	case err != nil:
		e.Cause = err
	}
	if err == nil {
		where, _ := gw.(map[string]any)
		base, _ := where["base_url"].(string)
		e.machine, _ = where["machine"].(string)
		var res struct {
			Report quota.Report `json:"report"`
		}
		params := map[string]any{"name": name, "machine": e.machine, "base_url": base, "tz": c.host.Location(ctx).String()}
		if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsQuota, params, &res); err != nil {
			if errors.As(err, &re) && re.Code == assistantwire.CodeAssistantOffline {
				return quotaEntry{}, err
			}
			if !strings.Contains(err.Error(), errUnsupported.Error()) && ctx.Err() != nil {
				return quotaEntry{}, err // cancelled: nothing to remember
			}
			e.Cause = err
		} else {
			e.report = res.Report
		}
	}
	return e, nil
}

// knownGatewaylessLauncher reports whether name is a launcher the machines advertise but launcherViews omits from the
// quota-capable list because it has no gateway address Persona can infer: the plain built-in `claude` (the zshrc merge
// skips the name, builtinClaude is appended only to the /launchers list) and runtime bridge launchers whose source is
// a runtime id such as "orca" (orca-claude/orca-codex/orca-antigravity, synthesized by the Orca bridge with no
// BaseURL). The panel polls these names, so they degrade to the unsupported quota answer instead of a 502 no_launcher.
// A machine filter narrows the scan to the machine the request names; an empty machine scans every snapshot.
func (c *Component) knownGatewaylessLauncher(ctx context.Context, name, machine string) bool {
	for _, m := range c.ZshrcLaunchers(ctx, false) {
		if machine != "" && m.MachineID != machine {
			continue
		}
		for _, l := range m.Launchers {
			if l.Name == name && l.BaseURL == "" {
				return true
			}
		}
	}
	return false
}

func (c *Component) LauncherQuotaRoutes() {
	c.launcherQuotasRoute()
	c.host.Handle("GET /api/v1/launchers/{name}/quota", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		e, err := c.LauncherQuota(ctx, r.PathValue("name"), r.URL.Query().Get("machine"), r.URL.Query().Get("refresh") == "1")
		if err != nil {
			apierr.Call(w, err)
			return
		}
		out := map[string]any{"machine": e.machine, "checked_at": e.at.UTC()}
		if e.Cause != nil {
			// Not a failure of this request: the gateway has nothing to read, or said no; the page shows why.
			out["error"] = i18n.Localize(e.Cause, c.RequestCtxLang(r.Context()))
			out["unsupported"] = strings.Contains(e.Cause.Error(), errUnsupported.Error()) || errors.Is(e.Cause, ErrNoGateway)
		} else {
			out["quota"] = e.report
		}
		apierr.WriteJSON(w, out)
	})
}
