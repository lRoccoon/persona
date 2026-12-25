package assistantwire

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// HealthOfflineCacheSettingKey is the Manager settings key storing the opt-in toggle and optimistic revision.
const HealthOfflineCacheSettingKey = "health.offline_cache"

// HealthOfflineCacheKindSummary is the snapshot kind for 90-day daily health summaries.
const HealthOfflineCacheKindSummary = "summary"

// HealthOfflineCacheTTLHours is the hard expiration window in hours for cached health summaries.
const HealthOfflineCacheTTLHours = 48

// HealthOfflineCacheTTL is the hard expiration window for cached health summaries.
const HealthOfflineCacheTTL = HealthOfflineCacheTTLHours * time.Hour

const (
	RouteHealthOfflineCacheSettings = "/api/v1/assistant/health/offline-cache/settings"
	RouteHealthOfflineCacheSummary  = "/api/v1/assistant/health/offline-cache/summary"
	RouteHealthOfflineCache         = "/api/v1/assistant/health/offline-cache"
)

var (
	// ErrHealthAuthorityClosed reports a write after the legacy store was frozen or claimed.
	ErrHealthAuthorityClosed = errors.New("health legacy writes are closed by authority")
	// ErrHealthAuthorityUnavailable reports that the host could not verify write authority.
	ErrHealthAuthorityUnavailable = errors.New("health authority is unavailable")
	// ErrHealthOfflineCacheConflict reports a stale revision on settings update.
	ErrHealthOfflineCacheConflict = errors.New("health offline cache: revision conflict")
	// ErrHealthOfflineCacheDisabled reports a snapshot write while the opt-in switch is off.
	ErrHealthOfflineCacheDisabled = errors.New("health offline cache: disabled")
)

func init() {
	Routes = append(Routes,
		"GET "+RouteHealthOfflineCacheSettings,
		"PUT "+RouteHealthOfflineCacheSettings,
		"PUT "+RouteHealthOfflineCacheSummary,
		"DELETE "+RouteHealthOfflineCache,
	)
}

// HealthOfflineCacheSettings is the persisted opt-in switch and optimistic concurrency revision.
type HealthOfflineCacheSettings struct {
	Enabled  bool  `json:"enabled"`
	Revision int64 `json:"revision"`
}

// HealthOfflineCacheDeviceMeta is non-sensitive metadata for one cached device snapshot (never includes health values).
type HealthOfflineCacheDeviceMeta struct {
	CredentialID wireids.DeviceID `json:"credential_id"`
	DeviceName   string           `json:"device_name"`
	AsOf         time.Time        `json:"as_of"`
	ExpiresAt    time.Time        `json:"expires_at"`
	MetricsCount int              `json:"metrics_count"`
	PayloadBytes int              `json:"payload_bytes"`
}

// HealthOfflineSnapshotRecord is one persisted offline health snapshot row keyed by (credential_id, kind).
type HealthOfflineSnapshotRecord struct {
	CredentialID  wireids.DeviceID `json:"credential_id"`
	Kind          string           `json:"kind"`
	DeviceName    string           `json:"device_name"`
	ClientHint    string           `json:"client_hint"`
	AsOf          time.Time        `json:"as_of"`
	ExpiresAt     time.Time        `json:"expires_at"`
	TimeZone      string           `json:"time_zone"`
	WindowDays    int              `json:"window_days"`
	Metrics       []string         `json:"metrics"`
	RowsJSON      json.RawMessage  `json:"rows_json"`
	PayloadBytes  int              `json:"payload_bytes"`
	ContentSHA256 []byte           `json:"content_sha256,omitempty"`
	UpdatedAt     time.Time        `json:"updated_at"`
}

// HealthOfflineCaller captures the caller-isolation facts checked fail-closed before serving cached health summaries.
type HealthOfflineCaller struct {
	Assistant              bool
	Guest                  bool
	GuestErr               bool
	Visitor                string
	Room                   bool
	InboxModelCall         bool
	WebBundleReview        bool
	PageRoutine            bool
	Aside                  bool
	CallerSpace            string
	CallerSpaceKnown       bool
	OfflineLogicalFallback bool
}

// HealthOfflineFallbackRequest passes an offline phone_health_summary failure from core to the Health module.
type HealthOfflineFallbackRequest struct {
	Tool     string
	Args     json.RawMessage
	Fallback *PhoneFallbackMeta
	Caller   HealthOfflineCaller
}
