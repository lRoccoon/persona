package extmgr

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// Modules from extensions (#16254, docs/architecture/core-and-modules.md "Modules from extensions"): an installed
// extension supplies a module's flag only when the host's own list (modapi.ExtensionModules) names its id and the
// installation is the official one. What the package's manifest says never counts: it cannot name a module, and the
// reserved features are dropped from what it publishes (extension_api.go).

func (h *Manager) isModuleAlias(id string) bool {
	return slices.Contains(h.opts.BuiltinModuleAliases, id)
}

// Match the full declaration, including contributions the owner switched off.
// The effective manifest and runtime continue to enforce those choices.
func (h *Manager) verifyContribution(ctx context.Context, p *extension.Extension) extension.VerifiedProvenance {
	m := p.Full
	if !m.Runtime.SpeaksRPC() {
		return extension.VerifiedProvenance{}
	}
	// Mail is a reserved connector rather than a module alias. A fresh official package may provide it and use
	// its isolated store; this verifies public contribution provenance only, never legacy global-data access.
	if m.ID == mailID {
		if mailHandoff(m) && p.Record.Remote == nil && officialPackage(p.Record, h.signedMarketSpec(ctx)) {
			return extension.OfficialSigned()
		}
		return extension.VerifiedProvenance{}
	}
	if !h.isModuleAlias(m.ID) {
		return extension.VerifiedProvenance{}
	}
	for _, alias := range modapi.ExtensionAliases() {
		if string(alias.ID) != p.Record.ID || !officialPackage(p.Record, h.signedMarketSpec(ctx)) || !providesModule(alias, m) {
			continue
		}
		return extension.OfficialSigned()
	}
	return extension.VerifiedProvenance{}
}

// moduleMarketWait bounds reading the markets for the report: the first report after a start may be the one that
// reads them from the database.
const moduleMarketWait = 10 * time.Second

// reportModules are the approved installed extensions that supply a module, each with whether its flag is on now.
func (h *Manager) reportModules() []extwire.ModuleProvider {
	ps := h.extensions
	if ps == nil {
		return nil
	}
	var out []extwire.ModuleProvider
	for _, m := range modapi.ExtensionModules() {
		p := ps.reg.SnapshotExact(string(m.ID))
		if p == nil {
			continue
		}
		if !approvedModuleProvider(m, p.Record, h.marketSpec) {
			continue
		}
		out = append(out, extwire.ModuleProvider{ID: extwire.ModuleID(m.ID), On: h.moduleProviderOn(m, p)})
	}
	return out
}

// An approved provider must also pass the connector's own switch or match the host's skill grant.
// A signed package may lack the program that a skill needs.
func (h *Manager) moduleProviderOn(m modapi.ExtensionModule, p *extension.Extension) bool {
	if !moduleProviderOn(m, p.Record, h.modules()) {
		return false
	}
	for _, c := range m.Contributions {
		point, id, _ := strings.Cut(c, "/")
		switch point {
		case "connectors":
			if !h.connectorSwitchShown(id) {
				return false
			}
		case "skills":
			if p.Manifest == nil || !slices.ContainsFunc(p.Manifest.AgentSkills(), func(s extension.SkillItem) bool {
				_, matches := matchesSkillGrant(p, s, path.Base(s.Dir))
				return s.ID == id && matches
			}) {
				return false
			}
		}
	}
	return true
}

// moduleConnectorSwitch reports whether connector id is the own switch of a connectors/<id> contribution of a
// host-owned module provider (today imessage -> module.imessage). Flipping that connector changes moduleProviderOn,
// so the connector-settings path must push a fresh report to the hub, as it does for the wechat connector.
func moduleConnectorSwitch(id string) bool {
	for _, m := range modapi.ExtensionModules() {
		for _, c := range m.Contributions {
			point, cid, ok := strings.Cut(c, "/")
			if ok && point == "connectors" && cid == id {
				return true
			}
		}
	}
	return false
}

// The host selects the module ID. An official package cannot claim another module.
func approvedModuleProvider(m modapi.ExtensionModule, rec extension.Record, specOf func(id string) (string, bool)) bool {
	if rec.ID != string(m.ID) || !officialPackage(rec, specOf) {
		return false
	}
	var full extension.Manifest
	return json.Unmarshal(rec.Manifest, &full) == nil && full.ID == rec.ID && providesModule(m, &full)
}

func providesModule(m modapi.ExtensionModule, full *extension.Manifest) bool {
	if m.RequiresHTTP && (full.Runtime == nil || !full.Runtime.HTTP) {
		return false
	}
	for _, required := range m.Contributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(full.Items(point), id) {
			return false
		}
	}
	return true
}

// A fresh alias or a connector handling credentials also needs a trusted
// catalog today. The installed package may have been signed before a key rotation.
func (h *Manager) signedMarketSpec(ctx context.Context) func(string) (string, bool) {
	return func(id string) (string, bool) {
		market, ok := h.moduleMarket(ctx, id)
		return market.Spec, ok && market.ID == id && market.HasTrustedSignature()
	}
}

// installedOfficialPackage checks the signer recorded at installation against the official market's pins.
// The installed record keeps its verified signer across catalog refreshes.
func (h *Manager) installedOfficialPackage(ctx context.Context, rec extension.Record) bool {
	return officialPackage(rec, func(id string) (string, bool) {
		market, ok := h.moduleMarket(ctx, id)
		return market.Spec, ok && market.ID == id
	})
}

// An attached program retains its package's provenance. Callers handing
// over credentials must separately require a local runtime.
func officialPackage(rec extension.Record, specOf func(id string) (string, bool)) bool {
	id := rec.ID
	if rec.Source != extension.SourceInstalled || (rec.Remote != nil && !rec.AttachedPackage()) {
		return false
	}
	mid := extension.FromMarket(rec.Origin)
	if mid == "" || rec.Origin != extension.MarketOrigin(mid, id) {
		return false
	}
	spec, ok := specOf(mid)
	if !ok || !extension.IsOfficialMarket(spec) {
		return false
	}
	return officialSigningKey(rec.MarketKey)
}

// officialSigningKey: key is the official market's signing key, current or retired.
func officialSigningKey(key string) bool {
	o := extension.Official
	if key == "" || o.SigningKey == "" {
		return false
	}
	return key == o.SigningKey || slices.Contains(o.PreviousSigningKeys, key)
}

// moduleProviderOn: the approved provider supplies module m's flag now: it is enabled, every contribution m needs is
// on, and the modules setting leaves m on. Whether its program runs, or has a problem, does not count: the flag says
// the owner's choice, and a program that is restarting keeps it.
func moduleProviderOn(m modapi.ExtensionModule, rec extension.Record, sw moduleswitch.Set) bool {
	if !rec.Enabled || !sw.On(string(m.ID)) {
		return false
	}
	for _, c := range m.Contributions {
		if slices.Contains(rec.DisabledContributions, c) {
			return false
		}
	}
	return true
}

// marketSpec is the spec of market id as the manager keeps it, false when there is none or the markets cannot be
// read. Every extension tool list may need it to decide the package's Agents tools. Concurrent first reads share one
// store load, including one that fails and leaves the cache unloaded, instead of serially repeating the same slow I/O.
// DoChan keeps each caller's own bound even when another caller supplied the shared load's context.
func (h *Manager) marketSpec(id string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), moduleMarketWait)
	defer cancel()
	ms := h.marketsState()
	if ms == nil {
		return "", false
	}
	// Do not queue behind the store load before joining its flight: marketsLoad holds this lock during the I/O.
	if ms.mu.TryLock() {
		if ms.loaded {
			state := ms.byID[id]
			ms.mu.Unlock()
			if state == nil {
				return "", false
			}
			return state.rec.Spec, true
		}
		ms.mu.Unlock()
	}
	loading := ms.loading.DoChan("markets", func() (any, error) { return nil, h.marketsLoad(ctx) })
	select {
	case <-ctx.Done():
		return "", false
	case result := <-loading:
		if result.Err != nil {
			return "", false
		}
	}
	market, ok := h.moduleMarket(ctx, id)
	return market.Spec, ok
}

func (h *Manager) marketSpecFor(ctx context.Context, id string) (string, bool) {
	market, ok := h.moduleMarket(ctx, id)
	return market.Spec, ok
}

func (h *Manager) moduleMarket(ctx context.Context, id string) (extension.MarketRecord, bool) {
	if h.marketsLoad(ctx) != nil {
		return extension.MarketRecord{}, false
	}
	ms := h.marketsState()
	ms.mu.Lock()
	defer ms.mu.Unlock()
	s := ms.byID[id]
	if s == nil {
		return extension.MarketRecord{}, false
	}
	return s.rec, true
}

// packageContract is what a package of extension id must declare (Options.PackageContracts); nil when the composition
// asks nothing of it.
func (h *Manager) packageContract(id string) *moduleslot.Contract {
	i := slices.IndexFunc(h.opts.PackageContracts, func(c moduleslot.Contract) bool { return c.ID == id })
	if i < 0 {
		return nil
	}
	return &h.opts.PackageContracts[i]
}

// breaksPackageContract reports whether m takes the slot or the routes of a contract it does not fulfill, or does so from
// outside a market.
func (h *Manager) breaksPackageContract(m *extension.Manifest, fromMarket bool) bool {
	return slices.ContainsFunc(h.opts.PackageContracts, func(c moduleslot.Contract) bool {
		return c.Claims(m) && (!fromMarket || !c.Complete(m))
	})
}

// heldInstallRefusal is the registry's HeldInstall: only a package that fulfills a contract may go in while its module is
// off.
func (h *Manager) heldInstallRefusal(ctx context.Context, m *extension.Manifest, official bool) error {
	var saved db.ModuleSwitch
	if h.store == nil || h.opts.EnableModule == nil {
		return extension.ErrIdentity
	}
	if _, err := h.store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil {
		return err
	}
	turnOn := h.withheld(m.ID)
	if turnOn == nil { // switched off since the manager started
		turnOn = extension.ErrIdentity
	}
	_, compiled := builtinext.LookupProgram(m.ID)
	contract := h.packageContract(m.ID)
	return moduleslot.InstallRefusal(moduleslot.InstallFacts{Compiled: compiled,
		SwitchedOff: slices.Contains(saved.Disabled, m.ID), Official: official && contract != nil && contract.Complete(m)}, turnOn)
}

// openHeldModules turns on the modules whose packages the owner confirmed while they were off. It runs before the
// install commits: a module left on without a package is harmless, a package its module holds back is not.
func (h *Manager) openHeldModules(ctx context.Context, previewID string, refs []bundleRef) error {
	reg := h.extensions.reg
	for _, ref := range append([]bundleRef{{PreviewID: previewID}}, refs...) {
		pv := reg.PreviewOf(ref.PreviewID)
		if pv == nil || !reg.ModuleHeld(pv.Manifest.ID) {
			continue
		}
		// A held id has a preview only from the official market; the owner may have switched the module off since.
		if err := h.heldInstallRefusal(ctx, pv.Manifest, true); err != nil {
			return err
		}
		if err := h.opts.EnableModule(ctx, pv.Manifest.ID); err != nil {
			return err
		}
		reg.HoldModule(pv.Manifest.ID, false)
	}
	return nil
}
