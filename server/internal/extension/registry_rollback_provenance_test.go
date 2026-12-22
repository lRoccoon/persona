package extension

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upgradedNotes installs example-notes 1.2.0 and upgrades it to 1.3.0, both from directories.
func upgradedNotes(t *testing.T) (*Registry, *memStore) {
	t.Helper()
	ctx := context.Background()
	r, store, _ := newTestRegistry(t)
	pkg := t.TempDir()
	writePackage(t, pkg, nil)
	pv, err := r.Preview(ctx, pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Install(ctx, pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatal(err)
	}
	next := t.TempDir()
	writePackage(t, next, func(m map[string]any) { m["version"] = "1.3.0" })
	pv, err = r.Preview(ctx, next, "example-notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Upgrade(ctx, "example-notes", pv.ID, pv.Digest, "cli"); err != nil {
		t.Fatal(err)
	}
	return r, store
}

// rewriteRow edits the stored row and reloads the registry from it, as a restart does.
func rewriteRow(t *testing.T, r *Registry, store *memStore, edit func(*Record)) *Registry {
	t.Helper()
	store.mu.Lock()
	row := store.rows["example-notes"]
	edit(&row)
	store.rows["example-notes"] = row
	store.mu.Unlock()
	reopened := NewRegistry(r.dir, store, rot13{}, 202611100000)
	if err := reopened.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return reopened
}

// An upgrade keeps the provenance of the version it replaces next to PreviousVersion, and a rollback restores it.
func TestUpgradeKeepsPreviousProvenance(t *testing.T) {
	r, store := upgradedNotes(t)
	cur := r.Get("example-notes").Record
	if cur.PreviousVersion != "1.2.0" || cur.PreviousOrigin == "" || cur.PreviousMarketKey != "" {
		t.Fatalf("upgrade lost the previous version's provenance: %+v", cur)
	}
	oldDigest, err := packageFingerprint(r.installedDir("example-notes", "1.2.0"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cur.PreviousPackageDigest == "" || cur.PreviousPackageDigest != oldDigest {
		t.Fatalf("previous fingerprint %q, want %q", cur.PreviousPackageDigest, oldDigest)
	}
	r = rewriteRow(t, r, store, func(row *Record) {
		row.Origin, row.MarketKey = "market:example-market/example-notes", "ed25519:new"
		row.PreviousOrigin, row.PreviousMarketKey = "market:example-market/example-notes", "ed25519:old"
	})
	p, err := r.Rollback(context.Background(), "example-notes", "cli")
	if err != nil {
		t.Fatal(err)
	}
	if p.Record.Version != "1.2.0" || p.Record.MarketKey != "ed25519:old" || p.Record.PreviousMarketKey != "" || p.Record.PreviousOrigin != "" {
		t.Fatalf("rollback did not restore the old version's provenance: %+v", p.Record)
	}
	if p.Record.PackageDigest != oldDigest || p.Record.PreviousPackageDigest != "" {
		t.Fatalf("rollback did not restore the old package fingerprint: %+v", p.Record)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if row := store.rows["example-notes"]; row.MarketKey != "ed25519:old" || row.PackageDigest != oldDigest || row.PreviousPackageDigest != "" {
		t.Fatalf("stored provenance/fingerprint %q %q %q", row.MarketKey, row.PackageDigest, row.PreviousPackageDigest)
	}
}

// A rollback whose row has no snapshot of the old version's provenance (an upgrade from before it was kept) drops
// the verified key rather than lending the current version's to the old code.
func TestRollbackWithoutProvenanceSnapshotClearsMarketKey(t *testing.T) {
	r, store := upgradedNotes(t)
	r = rewriteRow(t, r, store, func(row *Record) {
		row.Origin, row.MarketKey = "market:example-market/example-notes", "ed25519:new"
		row.PreviousOrigin, row.PreviousMarketKey, row.PreviousPackageDigest = "", "", ""
	})
	var logs []string
	r.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	p, err := r.Rollback(context.Background(), "example-notes", "cli")
	if err != nil {
		t.Fatal(err)
	}
	if p.Record.Version != "1.2.0" || p.Record.MarketKey != "" {
		t.Fatalf("rollback kept the newer version's verified key: %+v", p.Record)
	}
	if p.Record.Origin != "market:example-market/example-notes" {
		t.Fatalf("an unknown previous origin changed the origin: %q", p.Record.Origin)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "no saved fingerprint") {
		t.Fatalf("legacy rollback did not log the missing fingerprint: %v", logs)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if row := store.rows["example-notes"]; row.MarketKey != "" {
		t.Fatalf("stored key %q", row.MarketKey)
	}
}

// planBaselineStore records the records a plan commit sends; the ordinary memStore does not enforce CAS.
type planBaselineStore struct {
	*memStore
	plans [][]Record
}

func (s *planBaselineStore) PutExtensionPlan(ctx context.Context, rows []Record) error {
	cp := make([]Record, len(rows))
	copy(cp, rows)
	s.plans = append(s.plans, cp)
	return s.memStore.PutExtensionPlan(ctx, rows)
}

// An upgrade pins the full validated baseline, including an empty origin, so the database can reject a concurrent
// provenance change instead of overwriting it from the stale preview.
func TestUpgradePinsDatabaseBaselineIncludingEmptyOrigin(t *testing.T) {
	ctx := t.Context()
	store := &planBaselineStore{memStore: newMemStore()}
	r := NewRegistry(t.TempDir(), store, rot13{}, 202611100000)
	pkg := t.TempDir()
	writePackage(t, pkg, nil)
	pv, err := r.Preview(ctx, pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	row := store.rows["example-notes"]
	row.Origin = ""
	store.rows["example-notes"] = row
	store.mu.Unlock()
	r = NewRegistry(r.dir, store, rot13{}, 202611100000)
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	before := r.Get("example-notes").Record

	next := t.TempDir()
	writePackage(t, next, func(m map[string]any) { m["version"] = "1.3.0" })
	pv, err = r.Preview(ctx, next, "example-notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Upgrade(ctx, "example-notes", pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if len(store.plans) < 2 { // the initial install and the upgrade both use the plan store
		t.Fatalf("plan commits captured: %+v", store.plans)
	}
	last := store.plans[len(store.plans)-1]
	if len(last) != 1 {
		t.Fatalf("upgrade plan captured: %+v", last)
	}
	sent := last[0]
	if sent.ExpectedID != before.ID || sent.ExpectedVersion != before.Version || sent.ExpectedSource != before.Source ||
		!sent.ExpectedUpdatedAt.Equal(before.UpdatedAt) || sent.ExpectedOrigin == nil || *sent.ExpectedOrigin != "" {
		t.Fatalf("upgrade did not pin its baseline: before=%+v expected id=%q version=%q source=%q origin=%v updated=%v",
			before, sent.ExpectedID, sent.ExpectedVersion, sent.ExpectedSource, sent.ExpectedOrigin, sent.ExpectedUpdatedAt)
	}
}

// A previous directory whose bytes or modes changed fails closed before the row changes. Restoring the exact
// files makes the same rollback succeed, so the refusal does not wedge the installation.
func TestRollbackRejectsTamperedPreviousPackage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tamper func(t *testing.T, path string) func()
	}{
		{"bytes", func(t *testing.T, path string) func() {
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(original, []byte("# tampered\n")...), 0o755); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.WriteFile(path, original, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"mode", func(t *testing.T, path string) func() {
			if err := os.Chmod(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Chmod(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store := upgradedNotes(t)
			previousDir := r.installedDir("example-notes", "1.2.0")
			bin := filepath.Join(previousDir, "bin", "notes")
			restore := tc.tamper(t, bin)
			before := r.Get("example-notes").Record
			_, err := r.Rollback(t.Context(), "example-notes", "cli")
			if messageKey(err) != "extension-identity.rollback_digest_mismatch" {
				t.Fatalf("tampered rollback error = %v", err)
			}
			after := r.Get("example-notes").Record
			if after.Version != before.Version || after.PackageDigest != before.PackageDigest ||
				after.PreviousPackageDigest != before.PreviousPackageDigest {
				t.Fatalf("refused rollback changed the active row: before=%+v after=%+v", before, after)
			}
			store.mu.Lock()
			stored := store.rows["example-notes"]
			store.mu.Unlock()
			if stored.Version != "1.3.0" || stored.PackageDigest != before.PackageDigest {
				t.Fatalf("refused rollback wrote the store: %+v", stored)
			}
			restore()
			if _, err := r.Rollback(t.Context(), "example-notes", "cli"); err != nil {
				t.Fatalf("rollback after restoring the previous files: %v", err)
			}
		})
	}
}

// A legacy official row has no saved fingerprint to compare. It must not roll back on trust alone.
func TestRollbackRefusesMissingOfficialPreviousDigest(t *testing.T) {
	r, store := upgradedNotes(t)
	r = rewriteRow(t, r, store, func(row *Record) {
		row.PreviousOrigin, row.PreviousMarketKey = MarketOrigin(officialMarketID(), "example-notes"), Official.SigningKey
		row.PreviousPackageDigest = ""
	})
	before := r.Get("example-notes").Record
	_, err := r.Rollback(t.Context(), "example-notes", "cli")
	if messageKey(err) != "extension-identity.rollback_digest_missing" {
		t.Fatalf("missing official fingerprint error = %v", err)
	}
	after := r.Get("example-notes").Record
	if after.Version != before.Version || after.PackageDigest != before.PackageDigest {
		t.Fatalf("refused rollback changed the active row: before=%+v after=%+v", before, after)
	}
}

// An official previous package is recognized by production's market id even without a saved market key or
// fingerprint; rollback refuses it and the detail affordance does not offer it.
func TestRollbackRefusesOfficialMarketOriginWithoutDigest(t *testing.T) {
	r, store := upgradedNotes(t)
	r = rewriteRow(t, r, store, func(row *Record) {
		row.PreviousOrigin, row.PreviousMarketKey, row.PreviousPackageDigest = MarketOrigin(officialMarketID(), "example-notes"), "", ""
	})
	if version, builtin, ok := r.RollbackTargetFor(r.Get("example-notes")); ok || version != "" || builtin {
		t.Fatalf("affordance for missing official fingerprint = version %q builtin=%v ok=%v, want unavailable", version, builtin, ok)
	}
	if _, err := r.Rollback(t.Context(), "example-notes", "cli"); messageKey(err) != "extension-identity.rollback_digest_missing" {
		t.Fatalf("missing official market fingerprint error = %v", err)
	}
}

// A saved previous fingerprint still permits rollback from the official market and for legacy non-official rows.
func TestRollbackTargetForKeepsVerifiedAndLegacyPrevious(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Record)
	}{
		{name: "official digest", edit: func(row *Record) {
			row.PreviousOrigin, row.PreviousMarketKey = MarketOrigin(officialMarketID(), "example-notes"), ""
		}},
		{name: "legacy non-official", edit: func(row *Record) {
			row.PreviousOrigin, row.PreviousMarketKey, row.PreviousPackageDigest = MarketOrigin("example-market", "example-notes"), "", ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store := upgradedNotes(t)
			r = rewriteRow(t, r, store, tc.edit)
			if version, builtin, ok := r.RollbackTargetFor(r.Get("example-notes")); !ok || builtin || version != "1.2.0" {
				t.Fatalf("affordance = version %q builtin=%v ok=%v, want previous package 1.2.0", version, builtin, ok)
			}
		})
	}
}
