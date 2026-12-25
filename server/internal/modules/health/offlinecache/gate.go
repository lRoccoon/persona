package offlinecache

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
)

// CallerAllowed enforces all 8 fail-closed caller isolation gates before any cached health summary may be read.
// Only explicit SpaceHealth assistant conversations (including Health scheduled tasks) are admitted.
func CallerAllowed(c assistantwire.HealthOfflineCaller) bool {
	if !c.Assistant {
		return false
	}
	if c.GuestErr || c.Guest {
		return false
	}
	if strings.TrimSpace(c.Visitor) != "" {
		return false
	}
	if c.Room {
		return false
	}
	if c.InboxModelCall || c.WebBundleReview {
		return false
	}
	if c.PageRoutine {
		return false
	}
	if c.Aside {
		return false
	}
	if c.OfflineLogicalFallback {
		return false
	}
	if !c.CallerSpaceKnown || c.CallerSpace != identity.SpaceHealth {
		return false
	}
	return true
}

// FailureKindAllowed reports whether meta represents an unreachable/timeout failure eligible for offline cache fallback,
// and returns the primary credential constraint ("" for Automatic mode).
// Failures like not_offered, no_ios_device, disabled, or missing metadata are always fail-closed.
func FailureKindAllowed(meta *assistantwire.PhoneFallbackMeta) (primaryCred string, ok bool) {
	if meta == nil {
		return "", false
	}
	switch meta.FailureKind {
	case assistantwire.PhoneFallbackOffline:
		return "", true
	case assistantwire.PhoneFallbackPrimaryOffline:
		if strings.TrimSpace(meta.PrimaryCred) == "" {
			return "", false
		}
		return strings.TrimSpace(meta.PrimaryCred), true
	case assistantwire.PhoneFallbackTimeout:
		return strings.TrimSpace(meta.PrimaryCred), true
	default:
		return "", false
	}
}

// HasAllowedCred reports whether primaryCred (or any cred when primaryCred == "") is present in allowCreds.
func HasAllowedCred(primaryCred string, allowCreds []string) bool {
	if len(allowCreds) == 0 {
		return false
	}
	if primaryCred != "" {
		return slices.Contains(allowCreds, primaryCred)
	}
	for _, c := range allowCreds {
		if strings.TrimSpace(c) != "" {
			return true
		}
	}
	return false
}
