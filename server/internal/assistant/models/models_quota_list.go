package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
)

// Every gateway's quota together (#29464, docs/integrations/launchers.md "Quota"): GET /api/v1/launchers/quotas, what
// the Resources page lists as its gateway quotas. Each launcher with a gateway address is read as
// GET /api/v1/launchers/{name}/quota reads it (LauncherQuota, through the same one-minute cache), and the launchers
// that share a gateway and a key name are one entry, so a client draws the list without asking per launcher or
// merging anything itself. A launcher no quota extension knows, or with no gateway, is left out; one that could not be
// read is an entry with why, in the request's language.

// quotaListReads is how many launchers are read at once: each may wait on its gateway.
const quotaListReads = 4

var errQuotaMachineOffline = i18n.Err("assistant-models_launchers.quota_machine_offline")

// gatewayQuotaLauncher is a launcher of an entry: its name and the name shown for it ("" shows Name).
type gatewayQuotaLauncher struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
}

// gatewayQuota is one entry of the list: a gateway and key with its report, or a launcher that could not be read with
// the reason (Error, no report).
type gatewayQuota struct {
	Launchers []gatewayQuotaLauncher `json:"launchers"`
	Machine   string                 `json:"machine,omitempty"`
	CheckedAt time.Time              `json:"checked_at"`
	Quota     *quota.Report          `json:"quota,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// quotaRead is one launcher's read: its entry (nil when there is nothing to list) and the key that merges it.
type quotaRead struct {
	key   string
	entry *gatewayQuota
}

// quotaTarget is one upstream quota read after pre-query deduplication of channel aliases and managed gateway+key
// pairs. queryName is a concrete launcher name passed to LauncherQuota; launchers lists the distinct channel/launcher
// identities represented by this read.
type quotaTarget struct {
	queryName string
	source    string
	root      string
	launchers []gatewayQuotaLauncher
	aliases   []string
}

type channelRootKey struct {
	channel string
	root    string
}

type managedKeyGroup struct {
	root    string
	keyHash [sha256.Size]byte
}

func appendUniqueQuotaLaunchers(dst, src []gatewayQuotaLauncher) []gatewayQuotaLauncher {
	for _, l := range src {
		if slices.ContainsFunc(dst, func(existing gatewayQuotaLauncher) bool { return existing.Name == l.Name }) {
			continue
		}
		dst = append(dst, l)
	}
	return dst
}

// quotaListTargets prepares the deduplicated list of gateway quota reads for LauncherQuotas.
//  1. Aliases of the same execution channel sharing the same normalized gateway root collapse into one read whose
//     launcher identity is {Name: v.Channel, DisplayName: v.DisplayName}; distinct gateway roots stay separate.
//  2. Persona-managed targets whose key opens to a non-empty secret with no per-machine key override conflict are
//     grouped in memory by (normalizedRoot, sha256(key)) so identical gateway+key pairs issue one upstream query.
//     Neither plaintext keys nor key hashes leave this function; unreadable keys stay ungrouped so they report errors
//     individually.
func (c *Component) quotaListTargets(ctx context.Context) []quotaTarget {
	var views []LauncherView
	for _, v := range c.LauncherViews(ctx) {
		if v.BaseURL != "" {
			views = append(views, v)
		}
	}
	if len(views) == 0 {
		return nil
	}

	collapsed := make([]quotaTarget, 0, len(views))
	channelAt := map[channelRootKey]int{}
	hasManagedRoot := false
	for _, v := range views {
		root, rootOK := normalizedQuotaRoot(v.BaseURL)
		if compat.Source(v.Source) == "persona" && rootOK {
			hasManagedRoot = true
		}
		if v.Channel != "" && rootOK {
			ck := channelRootKey{channel: v.Channel, root: root}
			if idx, ok := channelAt[ck]; ok {
				collapsed[idx].aliases = append(collapsed[idx].aliases, v.Name)
				if len(collapsed[idx].launchers) > 0 && collapsed[idx].launchers[0].DisplayName == "" && v.DisplayName != "" {
					collapsed[idx].launchers[0].DisplayName = v.DisplayName
				}
				continue
			}
			channelAt[ck] = len(collapsed)
			collapsed = append(collapsed, quotaTarget{
				queryName: v.Name,
				source:    v.Source,
				root:      root,
				launchers: []gatewayQuotaLauncher{{Name: v.Channel, DisplayName: v.DisplayName}},
				aliases:   []string{v.Name},
			})
			continue
		}
		launcher := gatewayQuotaLauncher{Name: v.Name, DisplayName: v.DisplayName}
		if v.Channel != "" {
			launcher.Name = v.Channel
		}
		collapsed = append(collapsed, quotaTarget{
			queryName: v.Name,
			source:    v.Source,
			root:      root,
			launchers: []gatewayQuotaLauncher{launcher},
			aliases:   []string{v.Name},
		})
	}

	if !hasManagedRoot {
		return collapsed
	}

	storedByName := map[string]StoredLauncher{}
	for _, l := range c.StoredLaunchers(ctx) {
		storedByName[l.Name] = l
	}
	machineKeys, machineKeysErr := c.launcherMachineKeys(ctx)

	targets := make([]quotaTarget, 0, len(collapsed))
	keyGroupAt := map[managedKeyGroup]int{}
	for _, t := range collapsed {
		gk, ok := c.managedQuotaKeyGroup(ctx, t, storedByName, machineKeys, machineKeysErr)
		if !ok {
			targets = append(targets, t)
			continue
		}
		if idx, exists := keyGroupAt[gk]; exists {
			targets[idx].launchers = appendUniqueQuotaLaunchers(targets[idx].launchers, t.launchers)
			continue
		}
		keyGroupAt[gk] = len(targets)
		targets = append(targets, t)
	}
	return targets
}

func (c *Component) managedQuotaKeyGroup(ctx context.Context, t quotaTarget, storedByName map[string]StoredLauncher, machineKeys map[string][]MachineKey, machineKeysErr error) (managedKeyGroup, bool) {
	if compat.Source(t.source) != "persona" || t.root == "" || machineKeysErr != nil {
		return managedKeyGroup{}, false
	}
	l, ok := storedByName[t.queryName]
	if !ok || l.KeySealed == "" {
		return managedKeyGroup{}, false
	}
	key, err := c.OpenManagedKey(ctx, l, l.KeySealed, "")
	if err != nil || key == "" {
		return managedKeyGroup{}, false
	}
	for _, alias := range t.aliases {
		al, ok := storedByName[alias]
		if !ok || c.hasMachineKeyConflict(ctx, al, key, true, machineKeys[alias]) {
			return managedKeyGroup{}, false
		}
	}
	return managedKeyGroup{root: t.root, keyHash: sha256.Sum256([]byte(key))}, true
}

// LauncherQuotas reads every launcher with a gateway (at most quotaListReads at a time) and merges them by gateway and
// key name; lang is the language the reasons are written in.
func (c *Component) LauncherQuotas(ctx context.Context, lang i18n.Lang) []gatewayQuota {
	targets := c.quotaListTargets(ctx)
	reads := make([]quotaRead, len(targets))
	slots := make(chan struct{}, quotaListReads)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			reads[i] = c.readGatewayQuota(ctx, target, lang)
		}()
	}
	wg.Wait()
	out := []gatewayQuota{}
	at := map[string]int{}
	for _, r := range reads {
		if r.entry == nil {
			continue
		}
		if i, ok := at[r.key]; ok {
			out[i].Launchers = appendUniqueQuotaLaunchers(out[i].Launchers, r.entry.Launchers)
			continue
		}
		at[r.key] = len(out)
		r.entry.Launchers = appendUniqueQuotaLaunchers(nil, r.entry.Launchers)
		out = append(out, *r.entry)
	}
	// the gateways by name and key, then the ones that could not be read
	slices.SortStableFunc(out, func(a, b gatewayQuota) int {
		if (a.Quota == nil) != (b.Quota == nil) {
			if a.Quota == nil {
				return 1
			}
			return -1
		}
		if a.Quota == nil {
			return cmp.Compare(a.Launchers[0].Name, b.Launchers[0].Name)
		}
		return cmp.Or(cmp.Compare(cmp.Or(a.Quota.GatewayName, a.Quota.Gateway), cmp.Or(b.Quota.GatewayName, b.Quota.Gateway)),
			cmp.Compare(a.Quota.KeyName, b.Quota.KeyName))
	})
	return out
}

// readGatewayQuota reads one deduplicated target. Its entry merges with others of the same gateway and key name; a
// report with no key name, and a failure, stay the target's own.
func (c *Component) readGatewayQuota(ctx context.Context, target quotaTarget, lang i18n.Lang) quotaRead {
	who := slices.Clone(target.launchers)
	e, err := c.LauncherQuota(ctx, target.queryName, "", false)
	fail := func(cause error) quotaRead {
		return quotaRead{key: "\x00" + target.queryName, entry: &gatewayQuota{Launchers: who, CheckedAt: time.Now().UTC(), Error: i18n.Localize(cause, lang)}}
	}
	switch {
	case errors.Is(err, ErrNoLauncher):
		return quotaRead{}
	case errors.Is(err, apierr.ErrOffline):
		return fail(errQuotaMachineOffline)
	case err != nil && ctx.Err() != nil:
		return fail(i18n.Err("http-status.timeout"))
	case err != nil:
		return fail(err)
	case e.Cause != nil && (errors.Is(e.Cause, ErrNoGateway) || strings.Contains(e.Cause.Error(), errUnsupported.Error())):
		return quotaRead{} // no quota extension reads this gateway: nothing to list
	case e.Cause != nil:
		r := fail(e.Cause)
		r.entry.Machine, r.entry.CheckedAt = e.machine, e.at.UTC()
		return r
	}
	report := e.report
	key := "\x00" + target.queryName
	if report.KeyName != "" {
		key = report.Gateway + "\x00" + report.KeyName
	}
	return quotaRead{key: key, entry: &gatewayQuota{Launchers: who, Machine: e.machine, CheckedAt: e.at.UTC(), Quota: &report}}
}

// launcherQuotasRoute is GET /api/v1/launchers/quotas: {"gateways": [...]}, an empty list with no gateway to read;
// LauncherQuotaRoutes registers it beside the one launcher's route.
func (c *Component) launcherQuotasRoute() {
	c.host.Handle("GET /api/v1/launchers/quotas", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		apierr.WriteJSON(w, map[string]any{"gateways": c.LauncherQuotas(ctx, c.RequestCtxLang(r.Context()))})
	})
}
