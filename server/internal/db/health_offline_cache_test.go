package db

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestHealthOfflineCacheAtomicDisableAndAdvisoryLock(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)

	now := time.Now().UTC().Truncate(time.Second)
	snap := func(cred string) assistantwire.HealthOfflineSnapshotRecord {
		return assistantwire.HealthOfflineSnapshotRecord{
			CredentialID:  wireids.DeviceID(cred),
			Kind:          assistantwire.HealthOfflineCacheKindSummary,
			DeviceName:    "Test iPhone",
			ClientHint:    "ios-app/3.0+400",
			AsOf:          now.Add(-5 * time.Minute),
			ExpiresAt:     now.Add(47 * time.Hour),
			TimeZone:      "UTC",
			WindowDays:    90,
			Metrics:       []string{"steps"},
			RowsJSON:      json.RawMessage(`{"2026-12-24":{"steps":5000}}`),
			PayloadBytes:  42,
			ContentSHA256: []byte("digest-" + cred),
			UpdatedAt:     now,
		}
	}

	// Disabled by default -> Upsert fails with ErrHealthOfflineCacheDisabled.
	if _, err := d.UpsertHealthOfflineSnapshot(ctx, snap("dev_1")); !errors.Is(err, assistantwire.ErrHealthOfflineCacheDisabled) {
		t.Fatalf("disabled upsert err = %v, want ErrHealthOfflineCacheDisabled", err)
	}

	// Enable with revision 0 -> revision 1.
	cur, purged, err := d.SetHealthOfflineCacheSettings(ctx, true, 0)
	if err != nil || !cur.Enabled || cur.Revision != 1 || purged != 0 {
		t.Fatalf("enable = (%+v, %d, %v)", cur, purged, err)
	}
	if _, _, err := d.SetHealthOfflineCacheSettings(ctx, false, 0); !errors.Is(err, assistantwire.ErrHealthOfflineCacheConflict) {
		t.Fatalf("stale revision err = %v, want ErrHealthOfflineCacheConflict", err)
	}

	// Upsert + sha256 dedupe + out-of-order older as_of must not overwrite newer snapshot even with different hash.
	unchanged, err := d.UpsertHealthOfflineSnapshot(ctx, snap("dev_1"))
	if err != nil || unchanged {
		t.Fatalf("first upsert = (%v, %v)", unchanged, err)
	}
	unchanged, err = d.UpsertHealthOfflineSnapshot(ctx, snap("dev_1"))
	if err != nil || !unchanged {
		t.Fatalf("second upsert dedupe = (%v, %v)", unchanged, err)
	}
	older := snap("dev_1")
	older.AsOf = now.Add(-30 * time.Minute)
	older.ContentSHA256 = []byte("older-different-digest")
	older.RowsJSON = json.RawMessage(`{"2026-12-24":{"steps":123}}`)
	unchanged, err = d.UpsertHealthOfflineSnapshot(ctx, older)
	if err != nil || !unchanged {
		t.Fatalf("older out-of-order upsert = (%v, %v), want (true, nil)", unchanged, err)
	}
	selected, unauthorized, hasExpired, err := d.SelectHealthOfflineSummary(ctx, assistantwire.HealthOfflineCacheKindSummary, "dev_1", []string{"dev_1"}, now)
	if err != nil || selected == nil || len(unauthorized) != 0 || hasExpired {
		t.Fatalf("select after older upsert = (%+v, %v, %v, %v)", selected, unauthorized, hasExpired, err)
	}
	if !selected.AsOf.Equal(now.Add(-5 * time.Minute)) {
		t.Fatalf("selected.AsOf = %v, want newer %v", selected.AsOf, now.Add(-5*time.Minute))
	}

	// Concurrent upserts racing with disable+purge must leave zero rows once disabled.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _ = d.UpsertHealthOfflineSnapshot(ctx, snap("dev_race_"+string(rune('a'+idx))))
		}(i)
	}
	cur, purged, err = d.SetHealthOfflineCacheSettings(ctx, false, 1)
	if err != nil || cur.Enabled || cur.Revision != 2 || purged < 1 {
		t.Fatalf("disable+purge = (%+v, %d, %v)", cur, purged, err)
	}
	wg.Wait()

	_, devices, err := d.GetHealthOfflineCacheSettings(ctx)
	if err != nil || len(devices) != 0 {
		t.Fatalf("post-disable devices = %+v, err=%v", devices, err)
	}

	// Under FROZEN authority, settings and snapshot writes are rejected.
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.SetHealthOfflineCacheSettings(ctx, true, 2); !errors.Is(err, ErrHealthAuthorityClosed) || !errors.Is(err, assistantwire.ErrHealthAuthorityClosed) {
		t.Fatalf("FROZEN SetHealthOfflineCacheSettings err = %v, want ErrHealthAuthorityClosed", err)
	}
}
