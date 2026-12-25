package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// healthOfflineCacheLock serializes settings transitions (especially true -> false purge) against concurrent
// snapshot upserts so a disabled cache can never retain a row committed by an in-flight upload.
const healthOfflineCacheLock = `SELECT pg_advisory_xact_lock(hashtextextended('health_offline_cache', 0))`

func readHealthOfflineCacheSettingsTx(ctx context.Context, q healthAuthorityRowQuerier) (assistantwire.HealthOfflineCacheSettings, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, assistantwire.HealthOfflineCacheSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantwire.HealthOfflineCacheSettings{}, nil
	}
	if err != nil {
		return assistantwire.HealthOfflineCacheSettings{}, err
	}
	var cur assistantwire.HealthOfflineCacheSettings
	if err := json.Unmarshal(raw, &cur); err != nil {
		return assistantwire.HealthOfflineCacheSettings{}, err
	}
	return cur, nil
}

// GetHealthOfflineCacheSettings returns the current opt-in toggle, revision, and non-sensitive metadata for
// unexpired cached snapshots. Health metric values are never returned.
func (d *DB) GetHealthOfflineCacheSettings(ctx context.Context) (assistantwire.HealthOfflineCacheSettings, []assistantwire.HealthOfflineCacheDeviceMeta, error) {
	cur, err := readHealthOfflineCacheSettingsTx(ctx, d.pool)
	if err != nil {
		return assistantwire.HealthOfflineCacheSettings{}, nil, err
	}
	rows, err := d.pool.Query(ctx, `SELECT credential_id, device_name, as_of, expires_at,
		COALESCE(jsonb_array_length(metrics), 0), payload_bytes
		FROM health_offline_snapshots
		WHERE kind = $1 AND expires_at > now()
		ORDER BY as_of DESC, credential_id ASC`, assistantwire.HealthOfflineCacheKindSummary)
	if err != nil {
		return assistantwire.HealthOfflineCacheSettings{}, nil, err
	}
	defer rows.Close()
	devices := []assistantwire.HealthOfflineCacheDeviceMeta{}
	for rows.Next() {
		var cred string
		var meta assistantwire.HealthOfflineCacheDeviceMeta
		if err := rows.Scan(&cred, &meta.DeviceName, &meta.AsOf, &meta.ExpiresAt, &meta.MetricsCount, &meta.PayloadBytes); err != nil {
			return assistantwire.HealthOfflineCacheSettings{}, nil, err
		}
		meta.CredentialID = wireids.DeviceID(cred)
		meta.AsOf = meta.AsOf.UTC()
		meta.ExpiresAt = meta.ExpiresAt.UTC()
		devices = append(devices, meta)
	}
	if err := rows.Err(); err != nil {
		return assistantwire.HealthOfflineCacheSettings{}, nil, err
	}
	return cur, devices, nil
}

// SetHealthOfflineCacheSettings atomically updates health.offline_cache with optimistic revision checking and,
// when transitioning from enabled to disabled, purges all cached snapshots in the same transaction under an
// advisory lock so concurrent uploads cannot leave behind stale rows.
func (d *DB) SetHealthOfflineCacheSettings(ctx context.Context, enabled bool, expectedRevision int64) (cur assistantwire.HealthOfflineCacheSettings, purged int64, err error) {
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkHealthWriteTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, healthOfflineCacheLock); err != nil {
			return err
		}
		cur, err = readHealthOfflineCacheSettingsTx(ctx, tx)
		if err != nil {
			return err
		}
		if expectedRevision != cur.Revision {
			return assistantwire.ErrHealthOfflineCacheConflict
		}
		if enabled == cur.Enabled {
			return nil
		}
		wasEnabled := cur.Enabled
		cur.Enabled = enabled
		cur.Revision++
		raw, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
			assistantwire.HealthOfflineCacheSettingKey, raw); err != nil {
			return err
		}
		if wasEnabled && !enabled {
			tag, err := tx.Exec(ctx, `DELETE FROM health_offline_snapshots`)
			if err != nil {
				return err
			}
			purged = tag.RowsAffected()
		}
		return nil
	})
	return cur, purged, err
}

// UpsertHealthOfflineSnapshot atomically verifies that the offline cache is enabled under the advisory lock and
// stores or deduplicates one snapshot row by (credential_id, kind).
func (d *DB) UpsertHealthOfflineSnapshot(ctx context.Context, snap assistantwire.HealthOfflineSnapshotRecord) (unchanged bool, err error) {
	kind := snap.Kind
	if kind == "" {
		kind = assistantwire.HealthOfflineCacheKindSummary
	}
	metricsRaw, err := json.Marshal(snap.Metrics)
	if err != nil {
		return false, err
	}
	now := snap.UpdatedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkHealthWriteTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, healthOfflineCacheLock); err != nil {
			return err
		}
		settings, err := readHealthOfflineCacheSettingsTx(ctx, tx)
		if err != nil {
			return err
		}
		if !settings.Enabled {
			return assistantwire.ErrHealthOfflineCacheDisabled
		}
		var existingSHA []byte
		var existingAsOf time.Time
		switch err := tx.QueryRow(ctx, `SELECT content_sha256, as_of FROM health_offline_snapshots
			WHERE credential_id = $1 AND kind = $2`, string(snap.CredentialID), kind).Scan(&existingSHA, &existingAsOf); {
		case err == nil:
			if snap.AsOf.Before(existingAsOf) {
				unchanged = true
				return nil
			}
			if bytes.Equal(existingSHA, snap.ContentSHA256) {
				if snap.AsOf.After(existingAsOf) {
					if _, err := tx.Exec(ctx, `UPDATE health_offline_snapshots
						SET device_name = $3, client_hint = $4, as_of = $5, expires_at = $6, updated_at = $7
						WHERE credential_id = $1 AND kind = $2 AND as_of <= $5`,
						string(snap.CredentialID), kind, snap.DeviceName, snap.ClientHint,
						snap.AsOf.UTC(), snap.ExpiresAt.UTC(), now); err != nil {
						return err
					}
				}
				unchanged = true
				return nil
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO health_offline_snapshots
			(credential_id, kind, device_name, client_hint, as_of, expires_at, time_zone, window_days,
			 metrics, rows_json, payload_bytes, content_sha256, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (credential_id, kind) DO UPDATE SET
				device_name = EXCLUDED.device_name,
				client_hint = EXCLUDED.client_hint,
				as_of = EXCLUDED.as_of,
				expires_at = EXCLUDED.expires_at,
				time_zone = EXCLUDED.time_zone,
				window_days = EXCLUDED.window_days,
				metrics = EXCLUDED.metrics,
				rows_json = EXCLUDED.rows_json,
				payload_bytes = EXCLUDED.payload_bytes,
				content_sha256 = EXCLUDED.content_sha256,
				updated_at = EXCLUDED.updated_at
			WHERE health_offline_snapshots.as_of <= EXCLUDED.as_of`,
			string(snap.CredentialID), kind, snap.DeviceName, snap.ClientHint,
			snap.AsOf.UTC(), snap.ExpiresAt.UTC(), snap.TimeZone, snap.WindowDays,
			metricsRaw, string(snap.RowsJSON), snap.PayloadBytes, snap.ContentSHA256, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			unchanged = true
		}
		return nil
	})
	return unchanged, err
}

// SelectHealthOfflineSummary selects the freshest unexpired snapshot allowed by allowCreds (and restricted to
// primaryCred when non-empty). It separately reports stored credential IDs outside allowCreds (for lazy deletion
// by credential_id) and whether any allowed credential has an expired row (for TTL-bounded pruning).
func (d *DB) SelectHealthOfflineSummary(ctx context.Context, kind, primaryCred string, allowCreds []string, now time.Time) (*assistantwire.HealthOfflineSnapshotRecord, []string, bool, error) {
	settings, err := readHealthOfflineCacheSettingsTx(ctx, d.pool)
	if err != nil {
		return nil, nil, false, err
	}
	if !settings.Enabled {
		return nil, nil, false, nil
	}
	if kind == "" {
		kind = assistantwire.HealthOfflineCacheKindSummary
	}
	now = now.UTC()
	rows, err := d.pool.Query(ctx, `SELECT credential_id, kind, device_name, client_hint, as_of, expires_at,
		time_zone, window_days, metrics, rows_json, payload_bytes, content_sha256, updated_at
		FROM health_offline_snapshots
		WHERE kind = $1
		ORDER BY as_of DESC, updated_at DESC, credential_id ASC`, kind)
	if err != nil {
		return nil, nil, false, err
	}
	defer rows.Close()

	allowed := make(map[string]bool, len(allowCreds))
	for _, c := range allowCreds {
		if c != "" {
			allowed[c] = true
		}
	}

	var selected *assistantwire.HealthOfflineSnapshotRecord
	var unauthorizedCreds []string
	var hasExpired bool
	for rows.Next() {
		var cred string
		var metricsRaw, rowsRaw []byte
		var rec assistantwire.HealthOfflineSnapshotRecord
		if err := rows.Scan(&cred, &rec.Kind, &rec.DeviceName, &rec.ClientHint, &rec.AsOf, &rec.ExpiresAt,
			&rec.TimeZone, &rec.WindowDays, &metricsRaw, &rowsRaw, &rec.PayloadBytes, &rec.ContentSHA256, &rec.UpdatedAt); err != nil {
			return nil, nil, false, err
		}
		rec.CredentialID = wireids.DeviceID(cred)
		rec.AsOf = rec.AsOf.UTC()
		rec.ExpiresAt = rec.ExpiresAt.UTC()
		rec.UpdatedAt = rec.UpdatedAt.UTC()
		if !allowed[cred] {
			if !slices.Contains(unauthorizedCreds, cred) {
				unauthorizedCreds = append(unauthorizedCreds, cred)
			}
			continue
		}
		expired := !rec.ExpiresAt.After(now) || now.Sub(rec.AsOf) > assistantwire.HealthOfflineCacheTTL
		if expired {
			hasExpired = true
			continue
		}
		if primaryCred != "" && cred != primaryCred {
			continue
		}
		if selected == nil {
			if err := json.Unmarshal(metricsRaw, &rec.Metrics); err != nil {
				continue
			}
			rec.RowsJSON = append(json.RawMessage(nil), rowsRaw...)
			copyRec := rec
			selected = &copyRec
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	return selected, unauthorizedCreds, hasExpired, nil
}

// DeleteHealthOfflineSnapshots deletes all cached snapshots for credentialID, or every row when credentialID is "".
func (d *DB) DeleteHealthOfflineSnapshots(ctx context.Context, credentialID string) (deleted int64, err error) {
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkHealthWriteTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, healthOfflineCacheLock); err != nil {
			return err
		}
		if credentialID == "" {
			tag, err := tx.Exec(ctx, `DELETE FROM health_offline_snapshots`)
			if err != nil {
				return err
			}
			deleted = tag.RowsAffected()
			return nil
		}
		tag, err := tx.Exec(ctx, `DELETE FROM health_offline_snapshots WHERE credential_id = $1`, credentialID)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

// PruneExpiredHealthOfflineSnapshots physically deletes snapshots whose expires_at is at or before now
// or whose as_of exceeds the hard 48-hour TTL.
func (d *DB) PruneExpiredHealthOfflineSnapshots(ctx context.Context, now time.Time) (deleted int64, err error) {
	now = now.UTC()
	cutoff := now.Add(-assistantwire.HealthOfflineCacheTTL)
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkHealthWriteTx(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM health_offline_snapshots WHERE expires_at <= $1 OR as_of < $2`, now, cutoff)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}
