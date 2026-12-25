package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func resetHealthAuthorityFixture(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	for _, table := range healthLegacyTables {
		_, _ = d.pool.Exec(ctx, `DROP TRIGGER IF EXISTS `+pgx.Identifier{healthTriggerName(table)}.Sanitize()+
			` ON `+pgx.Identifier{table}.Sanitize())
		_, _ = d.pool.Exec(ctx, `DROP TRIGGER IF EXISTS `+pgx.Identifier{healthTruncateTriggerName(table)}.Sanitize()+
			` ON `+pgx.Identifier{table}.Sanitize())
	}
	_, _ = d.pool.Exec(ctx, `DROP TRIGGER IF EXISTS health_authority_settings_guard ON settings`)
	_, _ = d.pool.Exec(ctx, `DELETE FROM schema_migrations WHERE name = $1`, healthAuthorityReceiptName)
	_, _ = d.pool.Exec(ctx, `ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`)
	_, _ = d.pool.Exec(ctx, `DELETE FROM health_authority`)
	_, err := d.pool.Exec(ctx, `INSERT INTO health_authority (singleton, state, epoch) VALUES (1, 'LEGACY', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = d.pool.Exec(ctx, `ALTER TABLE health_authority ENABLE TRIGGER health_authority_row_guard`)
	d.healthAuthority.required.Store(false)
	d.healthAuthority.mu.Lock()
	d.healthAuthority.gate = nil
	d.healthAuthority.mu.Unlock()
}

func enableHealthAuthorityForTest(t *testing.T, d *DB) *ManagerWriterLease {
	t.Helper()
	resetHealthAuthorityFixture(t, d)
	lease, err := d.TakeoverManagerWriterLease(t.Context(), "health-authority-test", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("acquire writer lease: %+v %v", lease, err)
	}
	d.SetWriterLease(lease)
	if err := d.EnableHealthAuthority(t.Context()); err != nil {
		t.Fatalf("enable health authority: %v", err)
	}
	t.Cleanup(func() {
		d.SetWriterLease(nil)
		if !d.isClosedForHealthAuthorityTest() {
			resetHealthAuthorityFixture(t, d)
		}
	})
	return lease
}

func (d *DB) isClosedForHealthAuthorityTest() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	return d.pool.Ping(ctx) != nil
}

func TestHealthAuthorityDefaultsLegacyAndGuardsInstall(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	a, err := d.HealthAuthoritySnapshot(ctx)
	if err != nil || a.State != HealthAuthorityLegacy || a.Epoch != 1 {
		t.Fatalf("authority = %+v, err = %v", a, err)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestHealthAuthorityAllLegacyWritesBlockedOutsideLegacy(t *testing.T) {
	for _, state := range []string{HealthAuthorityFrozen, HealthAuthorityClaimed} {
		t.Run(state, func(t *testing.T) {
			d, ctx := open(t), t.Context()
			enableHealthAuthorityForTest(t, d)
			if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
				t.Fatal(err)
			}
			if state == HealthAuthorityClaimed {
				if _, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{ExpectedEpoch: 2,
					Target: HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 7}, Evidence: HealthAuthorityEvidence{Source: "confirmed", AuthorizationDigest: "sha256:owner"}}); err != nil {
					t.Fatal(err)
				}
			}
			for _, table := range healthLegacyTables {
				q := fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES`, pgx.Identifier{table}.Sanitize())
				if _, err := d.pool.Exec(ctx, q); err == nil || !strings.Contains(err.Error(), "health legacy writes are closed") {
					t.Errorf("raw INSERT on %s was not blocked: %v", table, err)
				}
			}
			keys := []string{"health.intake", "health.items", "health.intake.water_reminder",
				"health.intake.water_import", "health.archive", "health.offline_cache", "health.training_chat", "health.main_chat",
				"health.workout.receipt.00000000-0000-4000-8000-000000000001"}
			for _, key := range keys {
				if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, 'true')`, key); err == nil ||
					!strings.Contains(err.Error(), "health legacy writes are closed") {
					t.Errorf("settings INSERT %s not blocked: %v", key, err)
				}
			}
			for _, q := range []string{
				`INSERT INTO settings (key, value) VALUES ('unrelated.setting', 'true')`,
				`UPDATE settings SET value = 'false' WHERE key = 'unrelated.setting'`,
				`DELETE FROM settings WHERE key = 'unrelated.setting'`,
			} {
				if _, err := d.pool.Exec(ctx, q); err != nil {
					t.Errorf("unrelated settings write %q blocked: %v", q, err)
				}
			}
		})
	}
}

func TestHealthAuthoritySettingsRenameAndHostChatException(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES
		('health.intake', '{}'), ('unrelated.setting', '{}'), ('health.training_chat', '{}'), ('health.main_chat', '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE settings SET key = 'unrelated.renamed' WHERE key = 'health.intake'`,
		`UPDATE settings SET key = 'health.intake' WHERE key = 'unrelated.setting'`,
		`DELETE FROM settings WHERE key = 'health.intake'`,
	} {
		if _, err := d.pool.Exec(ctx, q); err == nil {
			t.Fatalf("protected rename/delete succeeded: %s", q)
		}
	}
	if _, err := d.AbortHealthAuthority(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeHealthAuthority(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{ExpectedEpoch: 4,
		Target: HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 8}, Evidence: HealthAuthorityEvidence{Source: "confirmed", AuthorizationDigest: "sha256:owner"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutHealthHostChatSetting(ctx, "health.training_chat", map[string]any{"day": "2026-12-23"}); err != nil {
		t.Fatalf("host training chat: %v", err)
	}
	if err := d.PutHealthHostChatSetting(ctx, "health.main_chat", map[string]any{"session": "s"}); err != nil {
		t.Fatalf("host main chat: %v", err)
	}
	if err := d.PutSetting(ctx, "health.training_chat", map[string]any{"day": "blocked"}); !errors.Is(err, ErrHealthAuthorityClosed) {
		t.Fatalf("generic settings path error = %v", err)
	}
	if err := d.PutHealthHostChatSetting(ctx, "health.intake", map[string]any{}); !errors.Is(err, ErrHealthAuthorityClosed) {
		t.Fatalf("non-host key exception error = %v", err)
	}
}

func TestHealthAuthorityLeaseFailClosed(t *testing.T) {
	d, ctx := open(t), t.Context()
	lease := enableHealthAuthorityForTest(t, d)
	row := HealthIntakeRow{ID: "00000000-0000-4000-8000-000000000010", Kind: "water", Amount: 1, At: time.Now()}
	d.SetWriterLease(nil)
	if _, _, err := d.HealthIntakeAdd(ctx, row); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("nil lease error = %v", err)
	}
	d.SetWriterLease(lease)
	other, err := d.TakeoverManagerWriterLease(ctx, "new-manager", time.Minute)
	if err != nil || other == nil {
		t.Fatalf("takeover: %+v %v", other, err)
	}
	if _, _, err := d.HealthIntakeAdd(ctx, row); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale epoch error = %v", err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE manager_writer_leases SET probation = true WHERE lease_key = $1`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(other)
	if _, _, err := d.HealthIntakeAdd(ctx, row); !errors.Is(err, ErrWriterLeaseProbation) {
		t.Fatalf("probation error = %v", err)
	}
}

func TestHealthAuthorityFreezeDrainsAndPersistsRestart(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d1, ctx := open(t), t.Context()
	lease := enableHealthAuthorityForTest(t, d1)
	started, release := make(chan struct{}), make(chan struct{})
	committed := make(chan error, 1)
	go func() {
		committed <- pgx.BeginFunc(ctx, d1.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO health_tells (id, client_id, text) VALUES ('drain-1', 'drain-1', 'pending')`); err != nil {
				return err
			}
			close(started)
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not enter transaction")
	}
	freezeDone := make(chan error, 1)
	go func() {
		_, err := d1.FreezeHealthAuthority(ctx, 1)
		freezeDone <- err
	}()
	waitForPGBackendLock(t, d1, ctx, `%FROM health_authority WHERE singleton = 1 FOR UPDATE%`, freezeDone)
	close(release)
	if err := <-committed; err != nil {
		t.Fatalf("old write before freeze commit: %v", err)
	}
	select {
	case err := <-freezeDone:
		if err != nil {
			t.Fatalf("freeze: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("freeze did not finish after old writer committed")
	}
	a, err := d1.HealthAuthoritySnapshot(ctx)
	if err != nil || a.State != HealthAuthorityFrozen || a.Epoch != 2 {
		t.Fatalf("frozen authority = %+v err=%v", a, err)
	}
	if _, _, err := d1.HealthIntakeAdd(ctx, HealthIntakeRow{ID: "00000000-0000-4000-8000-000000000011", Kind: "water", Amount: 1, At: time.Now()}); !errors.Is(err, ErrHealthAuthorityClosed) {
		t.Fatalf("write after freeze error = %v", err)
	}
	d1.Close()
	d2, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d2.Close)
	d2.SetWriterLease(lease)
	if err := d2.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	a, err = d2.HealthAuthoritySnapshot(ctx)
	if err != nil || a.State != HealthAuthorityFrozen || a.Epoch != 2 {
		t.Fatalf("restart authority = %+v err=%v", a, err)
	}
}

func TestHealthAuthorityConcurrentClaimsHaveOneWinnerAndOldPolicyRefuses(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{ExpectedEpoch: 2,
				Target: HealthAuthorityTarget{Extension: "health", StorageKey: fmt.Sprintf("space-%d", i), SpaceID: "space", InstallationGeneration: int64(i + 1)}, Evidence: HealthAuthorityEvidence{Source: "confirmed", AuthorizationDigest: "sha256:owner"}})
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrHealthAuthorityConflict):
			conflicts++
		default:
			t.Fatalf("claim error = %v", err)
		}
	}
	if wins != 1 || conflicts != n-1 {
		t.Fatalf("wins=%d conflicts=%d", wins, conflicts)
	}
	a, err := d.HealthAuthoritySnapshot(ctx)
	if err != nil || a.State != HealthAuthorityClaimed || a.Epoch != 3 {
		t.Fatalf("claimed = %+v err=%v", a, err)
	}
	ledger, err := ReadMigrationLedger(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	old := CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: GenerationRange{Min: 1, Max: 1}, Write: GenerationRange{Min: 1, Max: 1}}
	if err := ledger.RequireWritableAt(old, ledger.Generation(ManagerMigrationTrack())); !errors.Is(err, ErrUnsupportedGeneration) {
		t.Fatalf("N-1 rollback compatibility error = %v", err)
	}
}

func TestHealthAuthorityFreezeSurvivesManagerCopy(t *testing.T) {
	ctx := context.Background()
	from, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	lease, err := from.TakeoverManagerWriterLease(ctx, "copy-source", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("lease: %+v %v", lease, err)
	}
	from.SetWriterLease(lease)
	if _, err := from.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyTables(ctx, from, to, t.Logf); err != nil {
		t.Fatal(err)
	}
	a, err := to.HealthAuthoritySnapshot(ctx)
	if err != nil || a.State != HealthAuthorityFrozen || a.Epoch != 2 {
		t.Fatalf("copied authority = %+v err=%v", a, err)
	}
}

func TestHealthAuthorityClaimedRestartOpensOnlyForExactReceipt(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d := open(t)
	ctx := t.Context()
	enableHealthAuthorityForTest(t, d)
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{ExpectedEpoch: 2,
		Target:   HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 9},
		Evidence: HealthAuthorityEvidence{Source: "confirmed", AuthorizationDigest: "sha256:owner"}}); err != nil {
		t.Fatal(err)
	}
	d.Close()
	reopened, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatalf("claimed database did not reopen: %v", err)
	}
	defer reopened.Close()
	if err := reopened.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	ledger, err := ReadMigrationLedger(ctx, reopened)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Generation(ManagerMigrationTrack()) != HealthAuthorityDataGeneration {
		t.Fatalf("generation = %d", ledger.Generation(ManagerMigrationTrack()))
	}
	old := CompatibilityPolicy{Track: ManagerMigrationTrack(), Read: GenerationRange{1, 1}, Write: GenerationRange{1, 1}}
	if err := ledger.RequireWritableAt(old, ledger.Generation(ManagerMigrationTrack())); !errors.Is(err, ErrUnsupportedGeneration) {
		t.Fatalf("N-1 policy error = %v", err)
	}
}

func TestHealthAuthorityIgnoresOtherSchemaTriggersAndRejectsDisabledGuard(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	if _, err := d.pool.Exec(ctx, `CREATE SCHEMA health_other_schema`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.pool.Exec(context.Background(), `DROP SCHEMA health_other_schema CASCADE`)
	})
	// Same names in another schema must not inflate the installer's current-schema count.
	if _, err := d.pool.Exec(ctx, `CREATE TABLE health_other_schema.settings (key text PRIMARY KEY, value jsonb);
		CREATE FUNCTION health_other_schema.noop_guard() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE TRIGGER health_authority_settings_guard BEFORE INSERT OR UPDATE OR DELETE ON health_other_schema.settings
		FOR EACH ROW EXECUTE FUNCTION health_other_schema.noop_guard()`); err != nil {
		t.Fatal(err)
	}
	if err := d.InstallHealthAuthorityGuards(ctx); err != nil {
		t.Fatalf("other-schema trigger affected install: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `ALTER TABLE settings DISABLE TRIGGER health_authority_settings_guard`); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("disabled guard startup error = %v, want ErrHealthAuthorityUnavailable", err)
	}
	if _, err := d.pool.Exec(ctx, `ALTER TABLE settings ENABLE TRIGGER health_authority_settings_guard`); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatalf("restored guard: %v", err)
	}
}

func TestHealthAuthorityMissingSingletonAndGuardFailClosed(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	if _, err := d.pool.Exec(ctx, `DROP TRIGGER health_authority_settings_guard ON settings`); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("missing trigger startup error = %v", err)
	}
	if _, err := d.pool.Exec(ctx, `ALTER TABLE health_authority DISABLE TRIGGER health_authority_row_guard`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM health_authority`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.HealthAuthoritySnapshot(ctx); !errors.Is(err, ErrHealthAuthorityUnavailable) {
		t.Fatalf("missing singleton snapshot error = %v", err)
	}
}
