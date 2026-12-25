// Package offlinecache implements the Manager Health module's transient 48-hour offline
// daily health summary cache: HTTP API, strict payload validation, 8-gate caller space
// isolation, summary projection, expired-row pruning, and credential revocation cleanup.
//
//persona:layer application
package offlinecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Store mirrors the Health host persistence contract using only shared wire types.
type Store = interface {
	GetHealthOfflineCacheSettings(context.Context) (assistantwire.HealthOfflineCacheSettings, []assistantwire.HealthOfflineCacheDeviceMeta, error)
	SetHealthOfflineCacheSettings(context.Context, bool, int64) (assistantwire.HealthOfflineCacheSettings, int64, error)
	UpsertHealthOfflineSnapshot(context.Context, assistantwire.HealthOfflineSnapshotRecord) (bool, error)
	SelectHealthOfflineSummary(context.Context, string, string, []string, time.Time) (*assistantwire.HealthOfflineSnapshotRecord, []string, bool, error)
	DeleteHealthOfflineSnapshots(context.Context, string) (int64, error)
	PruneExpiredHealthOfflineSnapshots(context.Context, time.Time) (int64, error)
}

// Host is what the offline cache service needs from the Health module.
type Host interface {
	Logf(format string, args ...any)
	OfflineCacheStore() Store
}

// Service serves the Health offline cache HTTP routes, revocation cleanup, expiration pruning, and fallback reads.
type Service struct {
	h   Host
	now func() time.Time
}

// New creates a Service backed by h.
func New(h Host) *Service {
	return &Service{h: h, now: time.Now}
}

// WithClock overrides the clock (for deterministic unit tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	if now != nil {
		s.now = now
	}
	return s
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) logf(format string, args ...any) {
	if s.h != nil {
		s.h.Logf(format, args...)
	}
}

// Routes registers the 4 offline-cache HTTP endpoints through handle.
func (s *Service) Routes(handle func(pattern string, fn http.HandlerFunc)) {
	handle("GET "+assistantwire.RouteHealthOfflineCacheSettings, s.getSettings)
	handle("PUT "+assistantwire.RouteHealthOfflineCacheSettings, s.putSettings)
	handle("PUT "+assistantwire.RouteHealthOfflineCacheSummary, s.putSummary)
	handle("DELETE "+assistantwire.RouteHealthOfflineCache, s.deleteSnapshots)
}

// CredentialRevoked immediately deletes any cached snapshots for a revoked device credential.
func (s *Service) CredentialRevoked(ctx context.Context, credentialID string) {
	if credentialID == "" || s.h == nil {
		return
	}
	st := s.h.OfflineCacheStore()
	if st == nil {
		return
	}
	n, err := st.DeleteHealthOfflineSnapshots(ctx, credentialID)
	if err != nil {
		s.logf("health offline cache: revoke cleanup for %s failed: %v", hashCred(credentialID), err)
		return
	}
	if n > 0 {
		s.logf("health offline cache: deleted %d snapshot(s) for revoked credential %s", n, hashCred(credentialID))
	}
}

// PruneLoop periodically deletes expired snapshots once per hour until ctx is canceled.
func (s *Service) PruneLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.PruneOnce(ctx)
		}
	}
}

// PruneOnce deletes snapshots whose expires_at <= now.
func (s *Service) PruneOnce(ctx context.Context) {
	if s.h == nil {
		return
	}
	st := s.h.OfflineCacheStore()
	if st == nil {
		return
	}
	n, err := st.PruneExpiredHealthOfflineSnapshots(ctx, s.currentTime())
	if err != nil {
		s.logf("health offline cache: prune failed: %v", err)
		return
	}
	if n > 0 {
		s.logf("health offline cache: pruned %d expired snapshot(s)", n)
	}
}

// hashCred returns a short irreversible digest for safe metadata logging (never logs raw health data or raw tokens).
func hashCred(credentialID string) string {
	sum := sha256.Sum256([]byte(credentialID))
	return hex.EncodeToString(sum[:6])
}
