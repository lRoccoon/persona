package offlinecache

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Fallback resolves an offline phone_health_summary call from the transient Manager cache when
// all 8 caller isolation gates, Hub failure classification, active iOS allowlist, and 48h TTL pass.
// Any failure or unmet condition fails closed and returns (ToolResult{}, false).
func (s *Service) Fallback(ctx context.Context, req assistantwire.HealthOfflineFallbackRequest) (proto.ToolResult, bool) {
	if req.Tool != "phone_health_summary" || req.Fallback == nil {
		return proto.ToolResult{}, false
	}
	if !CallerAllowed(req.Caller) {
		return proto.ToolResult{}, false
	}
	primaryCred, failureOK := FailureKindAllowed(req.Fallback)
	if !failureOK {
		return proto.ToolResult{}, false
	}
	if s.h == nil {
		return proto.ToolResult{}, false
	}
	st := s.h.OfflineCacheStore()
	if st == nil {
		return proto.ToolResult{}, false
	}

	now := s.currentTime()
	allowCreds := req.Fallback.ActiveIOSFallbackCreds
	if !HasAllowedCred(primaryCred, allowCreds) && !req.Fallback.ActiveIOSCredsAuthoritative {
		return proto.ToolResult{}, false
	}

	rec, unauthorizedCreds, hasExpired, err := st.SelectHealthOfflineSummary(ctx, assistantwire.HealthOfflineCacheKindSummary, primaryCred, allowCreds, now)
	if err != nil {
		s.logf("health offline cache: fallback select failed: %v", err)
		return proto.ToolResult{}, false
	}

	if (req.Fallback.ActiveIOSCredsAuthoritative && len(unauthorizedCreds) > 0) || hasExpired {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		if req.Fallback.ActiveIOSCredsAuthoritative {
			for _, cred := range unauthorizedCreds {
				if n, delErr := st.DeleteHealthOfflineSnapshots(cleanupCtx, cred); delErr != nil {
					s.logf("health offline cache: lazy cleanup cred=%s failed: %v", hashCred(cred), delErr)
				} else if n > 0 {
					s.logf("health offline cache: lazy cleanup cred=%s deleted=%d", hashCred(cred), n)
				}
			}
		}
		if hasExpired {
			if n, pruneErr := st.PruneExpiredHealthOfflineSnapshots(cleanupCtx, now); pruneErr != nil {
				s.logf("health offline cache: expired prune failed: %v", pruneErr)
			} else if n > 0 {
				s.logf("health offline cache: pruned %d expired snapshot(s) on fallback", n)
			}
		}
		cancel()
	}

	if !HasAllowedCred(primaryCred, allowCreds) || rec == nil {
		return proto.ToolResult{}, false
	}

	projected, ok := ProjectSummary(rec, req.Args, now)
	if !ok {
		return proto.ToolResult{}, false
	}
	annotated := compat.AnnotateHealthSnapshot(req.Tool, projected)
	s.logf("health offline cache: fallback hit cred=%s metrics=%d bytes=%d", hashCred(string(rec.CredentialID)), len(rec.Metrics), rec.PayloadBytes)
	return annotated, true
}
