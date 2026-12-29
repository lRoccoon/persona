package extmgr

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/mailwire"
)

// builtinMarketUpgrade checks the catalog offer and the final plan against the
// full installation, including contributions the owner has switched off.
func (h *Manager) builtinMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	return h.builtinMarketUpgradePolicy(rec, entry, false)
}

// builtinAutoMarketUpgrade is the unattended first-handoff compatibility check:
// the explicit auto-handoff policy and persisted eligibility replace the
// manual AllowBuiltinHandoff gate.
func (h *Manager) builtinAutoMarketUpgrade(rec extension.MarketRecord, entry *extension.MarketEntry) bool {
	return h.builtinMarketUpgradePolicy(rec, entry, true)
}

func (h *Manager) builtinMarketUpgradePolicy(rec extension.MarketRecord, entry *extension.MarketEntry, auto bool) bool {
	if rec.ID == "" || !extension.IsOfficialMarket(rec.Spec) || !marketVerified(rec) || entry == nil || entry.Parsed == nil || entry.Replaces != "" {
		return false
	}
	m := entry.Parsed
	old := h.extensions.reg.SnapshotExact(m.ID)
	if old == nil && auto {
		old = h.extensions.reg.Orphan(m.ID)
	}
	if old == nil || old.Full == nil || old.Full.ID != m.ID || old.Record.ID != m.ID || old.ReadOnly() {
		return false
	}
	// Built-ins may carry the host's version. Only after the first handoff do
	// both sides have a market data provider and comparable package versions.
	if old.Record.Source == extension.SourceBuiltin {
		if auto {
			if !h.autoHandoffEligible(old) {
				return false
			}
		} else if !h.extensions.reg.CanHandoffBuiltin(m.ID) {
			return false
		}
	} else {
		next := extension.Record{Origin: extension.MarketOrigin(rec.ID, m.ID), MarketKey: extension.Official.SigningKey, Version: m.Version}
		if !old.Record.VerifiedBuiltinPredecessor() || old.Record.Remote != nil || old.Full.Version != old.Record.Version ||
			!extension.NewerVersion(m.Version, old.Record.Version) || !next.AcceptsData(old.Record.DataProvider(), old.Record.Version) {
			return false
		}
	}
	switch m.ID {
	case mailID:
		if !mailHandoff(m) || !reflect.DeepEqual(old.Full.Connectors(), m.Connectors()) || !old.Record.Granted.Covers(m.Permissions) {
			return false
		}
	case githubwire.ID:
		// GitHub's contract lives in github_handoff.go: the A2 package adds a
		// closed connector/UI/network delta, and only its new CI-log host may
		// still await the owner's explicit permission confirmation.
		if !githubHandoffUpgrade(old.Full, m) || !githubGrantAllows(old, m) {
			return false
		}
	}
	if c := h.packageContract(m.ID); c != nil && (!c.Complete(m) || !old.Record.Granted.Covers(m.Permissions)) {
		return false
	}
	if m.ID == imessagewire.ID && !archivedReaderHandoff(m, old.Record.Config) {
		return false
	}
	if old.Full.Runtime != nil && old.Full.Runtime.HTTP && (m.Runtime == nil || !m.Runtime.HTTP) {
		return false
	}
	if old.Full.Runtime.SpeaksRPC() && !m.Runtime.SpeaksRPC() {
		return false
	}
	if !extension.CoversNodeProgram(old.Full, m) {
		return false
	}
	needed := old.Full.Contributions()
	if len(needed) == 0 && old.Full.Runtime == nil && old.Full.NodeProgram() == nil {
		return false
	}
	return extension.OffersEvery(needed, m) && !h.extensions.voiceStaysBuiltin(context.Background(), old) && !h.imessageStaysBuiltin(old)
}

// builtinHandoffShape checks the host-owned shape without an installed manifest.
// Messages also uses it for inbox admission, independently of the upgrade path.
func builtinHandoffShape(id string, m *extension.Manifest) bool {
	if id != imessagewire.ID {
		return m.Runtime != nil && m.Runtime.HTTP
	}
	return m.ID == id && archivedReaderHandoff(m, nil)
}

func archivedReaderHandoff(manifest *extension.Manifest, saved json.RawMessage) bool {
	if !manifest.Runtime.SpeaksRPC() || manifest.Runtime.IsDeno() || manifest.Runtime.HTTP {
		return false
	}
	node := manifest.NodeProgram()
	if !node.SpeaksRPC() || node.HTTP || node.KeepRunning != "" && node.KeepRunning != extension.KeepLease || node.Machines != "machines" || !extension.SingleMachinePicker(manifest, "darwin", saved) {
		return false
	}
	if !localReaderPermissions(manifest) {
		return false
	}
	items := manifest.Connectors()
	if len(manifest.Contributes) != 1 || len(items) != 1 || items[0].ID != manifest.ID || items[0].SendsAsUser || len(items[0].ArchiveSources) != 0 {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(items[0].Capabilities)), []string{"archive", "catalog", "events", "inbox", "machines", "status", "tools"}) &&
		slices.Equal(slices.Sorted(slices.Values(items[0].Kinds)), []string{"dm", "group"})
}

func localReaderPermissions(manifest *extension.Manifest) bool {
	allowed := extension.Permissions{Hub: []string{extension.ScopeMachinesRead}}
	node := manifest.Node
	return allowed.Covers(manifest.Permissions) && !manifest.Permissions.HubAPI && slices.Equal(manifest.Permissions.Hub, allowed.Hub) &&
		node.Permissions.Files && node.Permissions.MacOSPrivacy && len(node.Permissions.Network) == 0 && len(node.Secrets) == 0 &&
		len(manifest.Secrets) == 0 && len(manifest.Tools) == 0 && len(manifest.HostIntegrations) == 0 && manifest.Auth == nil
}

// imessageTriageRulesExempt is the Registry.TriageRulesExempt policy for the Messages hand-off (#16271): only the
// imessage-shaped package that arrived from the market verified against the pinned official signing key may skip
// the generic triage_rules gate, because its inbox is admitted through the compiled-in Messages connector's own
// path. The manifest id and hand-off shape identify the slot but never prove the source: a dev directory, a browser
// upload, a remote plugin or a private-market package carrying the same id and shape is an ordinary inbox extension
// and must declare triage_rules like every other. Occupied/dormant slot identity is enforced separately by the
// hand-off and dormant-adoption checks (ErrIdentity), which this gate does not bypass.
func imessageTriageRulesExempt(m *extension.Manifest, source extension.Source, verifiedOfficial bool) bool {
	if m == nil || m.ID != imessagewire.ID || !builtinHandoffShape(imessagewire.ID, m) {
		return false
	}
	return source.Kind == "market" && verifiedOfficial
}

func (h *Manager) imessageStaysBuiltin(old *extension.Extension) bool {
	if old == nil || old.Record.ID != imessagewire.ID || old.Record.Source != extension.SourceBuiltin {
		return false
	}
	_, legacy := h.imessageSelection(old)
	return legacy
}

// voiceStaysBuiltin says whether the built-in voice extension has something its official package cannot take over,
// so no upgrade is offered and the hub keeps the built-in (#16264): a quota gateway's, Volcengine Speech's or
// DeepSeek Speech's derived upstream (#1229), which only the built-in is given (voiceSpec), or a computer to archive
// calls on, whose machine files routes stay closed to extension tokens until a bounded archive capability ships.
// A verified successor is past that choice: upgrading it again is the package's own update.
func (ps *extensions) voiceStaysBuiltin(ctx context.Context, old *extension.Extension) bool {
	if !ps.isVoice(old) {
		return false
	}
	return ps.voiceGatewayState(ctx) != nil || ps.voiceVolcSpec(ctx, false) != nil || ps.voiceDeepSeekSpec(ctx, false) != nil ||
		voiceArchiveSet(ps.reg.SavedConfig(old))
}

func (h *Manager) signedOfficialPackage(rec extension.Record) bool {
	ctx, cancel := context.WithTimeout(context.Background(), moduleMarketWait)
	defer cancel()
	return officialPackage(rec, h.signedMarketSpec(ctx))
}

// The verified Mail package must keep the exact read, write and archive capabilities.
func mailManifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapActions, connector.CapArchive, connector.CapStatus, connector.CapTools},
		AgentTools:    []string{"mail_*"},
		ConfirmAlways: []string{},
		VisibleWrites: []connector.VisibleWritePolicy{
			{
				Action:            mailwire.ToolSend,
				Audience:          connector.VisibleWriteAudienceHumanExternal,
				Format:            connector.VisibleWriteFormatPlain,
				VisibleTextFields: []string{"subject", "text", "html"},
			},
			{
				Action:   mailwire.ToolMove,
				Audience: connector.VisibleWriteAudienceOwnerInternal,
			},
		},
		Poll:  kbMailPoll,
		Proxy: true,
	}
}
