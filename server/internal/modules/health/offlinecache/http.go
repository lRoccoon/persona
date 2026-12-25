package offlinecache

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) storeOr503(w http.ResponseWriter) Store {
	if s.h == nil {
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return nil
	}
	st := s.h.OfflineCacheStore()
	if st == nil {
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return nil
	}
	return st
}

func requireFullRole(w http.ResponseWriter, r *http.Request) bool {
	role, present, valid := assistantwire.SingleRoleHeader(r)
	if !valid {
		writeOfflineCacheErr(w, http.StatusForbidden, "permission_denied", "Full device role is required.")
		return false
	}
	if len(r.Header.Values(assistantwire.ExtensionHeader)) > 0 {
		writeOfflineCacheErr(w, http.StatusForbidden, "permission_denied", "Extensions cannot access the Health offline cache.")
		return false
	}
	if !present {
		if _, relayed := assistantwire.HTTPRelayPrincipalFromContext(r.Context()); relayed {
			writeOfflineCacheErr(w, http.StatusForbidden, "permission_denied", "Full device role is required.")
			return false
		}
		return true
	}
	if role != "full" {
		writeOfflineCacheErr(w, http.StatusForbidden, "permission_denied", "Full device role is required.")
		return false
	}
	return true
}

// verifiedDeviceID extracts the Hub-verified paired device credential ID.
// For relayed requests, only assistantwire.DeviceIDHeader (stripped & set by the Hub) is trusted,
// so a master token cannot spoof X-Persona-Device.
func verifiedDeviceID(r *http.Request) (string, bool) {
	_, relayed := assistantwire.HTTPRelayPrincipalFromContext(r.Context())
	idVals := r.Header.Values(assistantwire.DeviceIDHeader)
	if len(idVals) > 1 {
		return "", false
	}
	var dev string
	if len(idVals) == 1 {
		dev = strings.TrimSpace(idVals[0])
	}
	if dev == "" && !relayed {
		extVals := r.Header.Values(extwire.HeaderDevice)
		if len(extVals) > 1 {
			return "", false
		}
		if len(extVals) == 1 {
			dev = strings.TrimSpace(extVals[0])
		}
	}
	if dev == "" || len(dev) > 128 || strings.HasPrefix(dev, "extension:") || strings.Contains(dev, ",") {
		return "", false
	}
	return dev, true
}

func verifiedSingleHeader(r *http.Request, key string) string {
	vals := r.Header.Values(key)
	if len(vals) != 1 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

// platformRejected reports whether a Hub-forwarded client or UI platform header explicitly identifies
// a non-iPhone platform. Empty headers are allowed so older iOS builds are not rejected here
// (Hub's ActiveIOSFallbackCreds enforces the iPhone-only boundary at read time).
func platformRejected(r *http.Request) bool {
	for _, raw := range []string{
		verifiedSingleHeader(r, assistantwire.ClientHeader),
		verifiedSingleHeader(r, extwire.HeaderUIPlatform),
	} {
		if raw == "" {
			continue
		}
		token := strings.ToLower(strings.TrimSpace(raw))
		if before, _, ok := strings.Cut(token, "/"); ok {
			token = before
		}
		switch {
		case strings.Contains(token, "ipad"),
			strings.Contains(token, "android"),
			strings.Contains(token, "macos"),
			token == "mac",
			strings.HasPrefix(token, "mac-"),
			token == "web",
			strings.HasPrefix(token, "web-"),
			strings.Contains(token, "windows"),
			strings.Contains(token, "linux"),
			strings.Contains(token, "watchos"),
			strings.Contains(token, "visionos"):
			return true
		}
	}
	return false
}

func writeOfflineCacheErr(w http.ResponseWriter, status int, code, msg string) {
	apierr.WriteCode(w, status, code, errors.New(msg))
}

func writeOfflineCacheJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) getSettings(w http.ResponseWriter, r *http.Request) {
	if !requireFullRole(w, r) {
		return
	}
	st := s.storeOr503(w)
	if st == nil {
		return
	}
	settings, devices, err := st.GetHealthOfflineCacheSettings(r.Context())
	if err != nil {
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return
	}
	if devices == nil {
		devices = []assistantwire.HealthOfflineCacheDeviceMeta{}
	}
	writeOfflineCacheJSON(w, struct {
		Enabled  bool                                         `json:"enabled"`
		Revision int64                                        `json:"revision"`
		TTLHours int                                          `json:"ttl_hours"`
		Devices  []assistantwire.HealthOfflineCacheDeviceMeta `json:"devices"`
	}{
		Enabled:  settings.Enabled,
		Revision: settings.Revision,
		TTLHours: assistantwire.HealthOfflineCacheTTLHours,
		Devices:  devices,
	})
}

func (s *Service) putSettings(w http.ResponseWriter, r *http.Request) {
	if !requireFullRole(w, r) {
		return
	}
	var payload *struct {
		Enabled  *bool  `json:"enabled"`
		Revision *int64 `json:"revision"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil || payload == nil || payload.Enabled == nil || payload.Revision == nil || *payload.Revision < 0 {
		writeOfflineCacheErr(w, http.StatusBadRequest, "invalid_offline_cache_settings", "enabled and non-negative revision are required.")
		return
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeOfflineCacheErr(w, http.StatusBadRequest, "invalid_offline_cache_settings", "Invalid settings payload.")
		return
	}
	st := s.storeOr503(w)
	if st == nil {
		return
	}
	cur, purged, err := st.SetHealthOfflineCacheSettings(r.Context(), *payload.Enabled, *payload.Revision)
	if errors.Is(err, assistantwire.ErrHealthOfflineCacheConflict) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(struct {
			Error    string                                   `json:"error"`
			Code     string                                   `json:"code"`
			Settings assistantwire.HealthOfflineCacheSettings `json:"settings"`
		}{
			Error:    "Health offline cache settings changed concurrently.",
			Code:     "revision_conflict",
			Settings: cur,
		})
		return
	}
	if err != nil {
		if errors.Is(err, db.ErrHealthAuthorityClosed) || errors.Is(err, db.ErrHealthAuthorityUnavailable) {
			writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache writes are closed.")
			return
		}
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return
	}
	s.logf("health offline cache: settings enabled=%v revision=%d purged=%d", cur.Enabled, cur.Revision, purged)
	writeOfflineCacheJSON(w, struct {
		Enabled  bool  `json:"enabled"`
		Revision int64 `json:"revision"`
		TTLHours int   `json:"ttl_hours"`
		Purged   int64 `json:"purged"`
	}{
		Enabled:  cur.Enabled,
		Revision: cur.Revision,
		TTLHours: assistantwire.HealthOfflineCacheTTLHours,
		Purged:   purged,
	})
}

func (s *Service) putSummary(w http.ResponseWriter, r *http.Request) {
	if !requireFullRole(w, r) {
		return
	}
	deviceID, ok := verifiedDeviceID(r)
	if !ok {
		writeOfflineCacheErr(w, http.StatusForbidden, "paired_device_required", "A paired full-role device credential is required.")
		return
	}
	if platformRejected(r) {
		writeOfflineCacheErr(w, http.StatusForbidden, "unsupported_platform", "Only iPhone clients may upload Health offline summary snapshots.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxSummaryPayloadBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOfflineCacheErr(w, http.StatusRequestEntityTooLarge, "payload_too_large", "Health offline summary snapshot exceeds 256 KB limit.")
			return
		}
		writeOfflineCacheErr(w, http.StatusBadRequest, "invalid_offline_cache_summary", "Failed to read request body.")
		return
	}
	now := s.currentTime()
	val, err := validateSummaryUpload(body, now)
	if err != nil {
		writeOfflineCacheErr(w, http.StatusBadRequest, "invalid_offline_cache_summary", err.Error())
		return
	}
	st := s.storeOr503(w)
	if st == nil {
		return
	}
	rec := assistantwire.HealthOfflineSnapshotRecord{
		CredentialID:  wireids.DeviceID(deviceID),
		Kind:          assistantwire.HealthOfflineCacheKindSummary,
		DeviceName:    sanitizeDeviceName(verifiedSingleHeader(r, assistantwire.DeviceNameHeader)),
		ClientHint:    verifiedSingleHeader(r, assistantwire.ClientHeader),
		AsOf:          val.AsOf,
		ExpiresAt:     val.ExpiresAt,
		TimeZone:      val.TimeZone,
		WindowDays:    val.WindowDays,
		Metrics:       val.Metrics,
		RowsJSON:      val.RowsJSON,
		PayloadBytes:  val.PayloadBytes,
		ContentSHA256: val.ContentSHA256,
		UpdatedAt:     now,
	}
	unchanged, err := st.UpsertHealthOfflineSnapshot(r.Context(), rec)
	if errors.Is(err, assistantwire.ErrHealthOfflineCacheDisabled) {
		writeOfflineCacheErr(w, http.StatusConflict, "offline_cache_disabled", "Health offline cache is disabled.")
		return
	}
	if err != nil {
		s.logf("health offline cache: upsert cred=%s metrics=%d bytes=%d failed: %v", hashCred(deviceID), len(val.Metrics), val.PayloadBytes, err)
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return
	}
	s.logf("health offline cache: upsert cred=%s metrics=%d bytes=%d unchanged=%v", hashCred(deviceID), len(val.Metrics), val.PayloadBytes, unchanged)
	writeOfflineCacheJSON(w, struct {
		Unchanged    bool   `json:"unchanged"`
		AsOf         string `json:"as_of"`
		ExpiresAt    string `json:"expires_at"`
		MetricsCount int    `json:"metrics_count"`
		PayloadBytes int    `json:"payload_bytes"`
	}{
		Unchanged:    unchanged,
		AsOf:         val.AsOf.Format(timeRFC3339),
		ExpiresAt:    val.ExpiresAt.Format(timeRFC3339),
		MetricsCount: len(val.Metrics),
		PayloadBytes: val.PayloadBytes,
	})
}

func (s *Service) deleteSnapshots(w http.ResponseWriter, r *http.Request) {
	if !requireFullRole(w, r) {
		return
	}
	target := strings.TrimSpace(r.URL.Query().Get("credential_id"))
	if target == "self" {
		deviceID, ok := verifiedDeviceID(r)
		if !ok {
			writeOfflineCacheErr(w, http.StatusForbidden, "paired_device_required", "credential_id=self requires a paired device credential.")
			return
		}
		target = deviceID
	} else if len(target) > 128 {
		writeOfflineCacheErr(w, http.StatusBadRequest, "invalid_credential_id", "credential_id is too long.")
		return
	}
	st := s.storeOr503(w)
	if st == nil {
		return
	}
	deleted, err := st.DeleteHealthOfflineSnapshots(r.Context(), target)
	if err != nil {
		writeOfflineCacheErr(w, http.StatusServiceUnavailable, "offline_cache_unavailable", "Health offline cache is unavailable.")
		return
	}
	if target == "" {
		s.logf("health offline cache: cleared all snapshots (deleted=%d)", deleted)
	} else {
		s.logf("health offline cache: cleared cred=%s (deleted=%d)", hashCred(target), deleted)
	}
	writeOfflineCacheJSON(w, struct {
		Deleted int64 `json:"deleted"`
	}{Deleted: deleted})
}
