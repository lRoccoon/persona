package extmgr

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// autohandoffMarketIDs are the same 15 published standard extensions as in
// server/internal/modules/all/autohandoff_test.go. The extmgr white-box test
// registers the real server/extensions/<id>/manifest.json through the same
// addStandardBuiltin path the composition root uses and feeds the published
// extensions/<id>/persona-extension.json through the real market-upgrade
// predicates.
var autohandoffMarketIDs = []string{
	"briefing",
	"cache-monitor",
	"deepseek-speech",
	githubHandoffID,
	imessageExtensionID,
	"knowledge-history",
	mailID,
	"openai-speech",
	"outbound-style",
	"proposal-brief",
	"recording",
	"second-opinion",
	"volc",
	"web-publishing",
	"weekly-review",
}

// autohandoffConsentOnly lists the packages whose published manifest asks for
// a capability the compiled predecessor's stored grant does not cover, so the
// first handoff is deliberately owner-confirmed rather than unattended. The
// unattended candidate state and the install guard both fail closed.
var autohandoffConsentOnly = map[string]bool{
	// The A2 GitHub package adds the CI-log host and the two UI surfaces.
	githubHandoffID: true,
	// The compiled Messages reader is host-trusted and its built-in grant is
	// projected empty; the standalone node package asks for machines:read and
	// the node's files/macOS-privacy permissions through normal consent.
	imessageExtensionID: true,
	// The market package adds assistant tools absent from the built-in grant.
	"weekly-review": true,
}

// realAutoHandoffHub registers one real standard built-in with the requested
// AutoHandoff policy and creates a finalized, enabled persisted row, mirroring
// an existing owner installation. It does not start the extension process:
// the handoff compatibility predicates only need the registry and store.
func realAutoHandoffHub(t *testing.T, id string, optIn bool) (h *Manager, old *extension.Extension, market *extension.Manifest, rec extension.MarketRecord) {
	t.Helper()
	h, _, _ = marketHub(t)
	h.SyncModules(moduleswitch.Set{})
	h.opts.PackageContracts = []moduleslot.Contract{recordinghost.PackageContract("recording")}
	store := &marketTestStore{extensionStore: newExtensionStore()}
	h.store = store
	h.opts.Store = store
	raw, err := os.ReadFile(filepath.Join("../../extensions", id, "manifest.json"))
	if err != nil {
		t.Fatalf("read built-in manifest %s: %v", id, err)
	}
	desc := builtinext.StandardExtension{Module: id, Subcommand: id, Manifest: raw, AutoHandoff: optIn}
	reg, ctx := restartWithBuiltin(t, h, id, desc), t.Context()
	// Toggle once so the enabled default (or an enabled switch) is persisted
	// with InstalledAt/UpdatedAt: an uninstalled shell is never auto-eligible.
	if err := reg.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatalf("disable %s: %v", id, err)
	}
	if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatalf("enable %s: %v", id, err)
	}
	old = reg.SnapshotExact(id)
	if old == nil {
		t.Fatalf("no active built-in snapshot for %s", id)
	}

	marketRaw, err := os.ReadFile(filepath.Join("../../../extensions", id, "persona-extension.json"))
	if err != nil {
		t.Fatalf("read market manifest %s: %v", id, err)
	}
	market, err = extension.Parse(marketRaw)
	if err != nil {
		t.Fatalf("parse market manifest %s: %v", id, err)
	}
	if market.ID != id {
		t.Fatalf("market id %q does not match slot %q", market.ID, id)
	}

	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	rec = extension.MarketRecord{
		ID: "official", Spec: extension.Official.Spec,
		Signature: extension.MarketSignature{State: extension.SigSigned, KeyID: keyIDText(t, key.text)},
	}
	return h, old, market, rec
}

// TestBuiltinAutoHandoffRealPublishedManifests runs the unattended policy
// against the exact built-in and market manifests for the published
// extensions. Shape and eligibility must accept every slot; packages
// that add consent dimensions must be diverted to owner confirmation.
func TestBuiltinAutoHandoffRealPublishedManifests(t *testing.T) {
	for _, id := range autohandoffMarketIDs {
		t.Run(id, func(t *testing.T) {
			h, old, market, rec := realAutoHandoffHub(t, id, true)
			if !h.autoHandoffEligible(old) {
				t.Fatal("a persisted enabled finalized opted-in built-in must be auto-eligible")
			}
			entry := &extension.MarketEntry{Parsed: market}
			if !h.builtinAutoMarketUpgrade(rec, entry) {
				t.Fatal("published package failed the unattended handoff compatibility/shape policy")
			}
			// The explicit owner-initiated path shares the shape contract and
			// must also accept the same official package.
			if !h.builtinMarketUpgrade(rec, entry) {
				t.Fatal("published package failed the explicit handoff policy")
			}
			// First built-in -> market handoff skips cross-source SemVer order.
			if !extension.HandoffVersionAccepted(true, market.Version, old.Record.Version) {
				t.Fatalf("first handoff must accept market version %q from built-in %q", market.Version, old.Record.Version)
			}

			needsConsent := extension.MorePermissions(old, market) || extension.AutoUpgradeNeedsConsent(old, market)
			if wants := autohandoffConsentOnly[id]; needsConsent != wants {
				t.Fatalf("consent gate = %v, want %v (granted=%+v)", needsConsent, wants, old.Record.Granted)
			}

			// Source/provenance fail-closed matrix. Each mutation independently
			// must reject the same-ID package even though its manifest is valid.
			wrongSigner := newMarketKey(t)
			variants := []struct {
				name  string
				rec   extension.MarketRecord
				entry extension.MarketEntry
			}{
				{"private market", func() extension.MarketRecord { r := rec; r.Spec = "github:example/private"; return r }(), *entry},
				{"unsigned", func() extension.MarketRecord { r := rec; r.Signature.State = extension.SigUnsigned; return r }(), *entry},
				{"wrong signer", func() extension.MarketRecord {
					r := rec
					r.Signature.KeyID = keyIDText(t, wrongSigner.text)
					return r
				}(), *entry},
				{"empty market id", func() extension.MarketRecord { r := rec; r.ID = ""; return r }(), *entry},
				{"rename replaces", rec, extension.MarketEntry{Parsed: market, Replaces: "other"}},
				{"forged manifest id", rec, func() extension.MarketEntry {
					forged := *market
					forged.ID = "other"
					return extension.MarketEntry{Parsed: &forged}
				}()},
			}
			for _, tc := range variants {
				t.Run(tc.name, func(t *testing.T) {
					if h.builtinAutoMarketUpgrade(tc.rec, &tc.entry) {
						t.Fatal("untrusted source/identity accepted for automatic handoff")
					}
				})
			}
		})
	}
}

// TestBuiltinAutoHandoffOptInIsRequired proves the AutoHandoff descriptor flag
// gates the unattended path while the explicit owner path stays available.
func TestBuiltinAutoHandoffOptInIsRequired(t *testing.T) {
	for _, id := range autohandoffMarketIDs {
		t.Run(id, func(t *testing.T) {
			h, _, market, rec := realAutoHandoffHub(t, id, false)
			entry := &extension.MarketEntry{Parsed: market}
			if h.builtinAutoMarketUpgrade(rec, entry) {
				t.Fatal("opt-out built-in became an automatic handoff candidate")
			}
			if !h.builtinMarketUpgrade(rec, entry) {
				t.Fatal("explicit owner-initiated handoff must remain available without AutoHandoff")
			}
		})
	}
}

// TestBuiltinAutoHandoffEscalationRequiresConsent feeds each real manifest a
// new network destination and asserts the exact consent predicates the
// candidate state machine and the unattended install guard use: an added
// permission is never silently granted.
func TestBuiltinAutoHandoffEscalationRequiresConsent(t *testing.T) {
	for _, id := range autohandoffMarketIDs {
		t.Run(id, func(t *testing.T) {
			_, old, market, _ := realAutoHandoffHub(t, id, true)
			escalated := *market
			escalated.Permissions.Network = append(append([]string(nil), market.Permissions.Network...), "escalation.example")
			if !extension.MorePermissions(old, &escalated) {
				t.Fatal("new network host was not detected as a permission increase")
			}
			if !extension.AutoUpgradeNeedsConsent(old, &escalated) {
				t.Fatal("an added permission must require owner consent before install")
			}
		})
	}
}
