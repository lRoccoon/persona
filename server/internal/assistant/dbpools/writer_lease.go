package dbpools

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// WriterLeaseSlowThreshold is half the renewal interval, bounded to keep lease delays visible.
func WriterLeaseSlowThreshold(ttl time.Duration) time.Duration {
	return min(max(ttl/6, 25*time.Millisecond), time.Second)
}

func writerLeasePoolName(role db.PoolRole) string {
	if role == db.PoolPrimary {
		return "primary"
	}
	return role.String()
}

// WriterLeaseDiag formats the failed phase or the slower measured phase of a lease operation.
func WriterLeaseDiag(timing *db.WriterLeaseTiming, err error, total time.Duration) string {
	var phase string
	var leaseErr *db.WriterLeaseError
	switch {
	case errors.As(err, &leaseErr):
		phase = leaseErr.Phase
		timing = &db.WriterLeaseTiming{PoolRole: leaseErr.PoolRole, AcquireDur: leaseErr.AcquireDur, ExecDur: leaseErr.ExecDur}
	case timing != nil && *timing != (db.WriterLeaseTiming{}):
		phase = db.WriterLeasePhasePoolAcquire
		if timing.ExecDur > timing.AcquireDur {
			phase = db.WriterLeasePhaseSQLExec
		}
	case errors.Is(err, db.ErrPoolSaturated):
		return fmt.Sprintf("phase=%s total=%s", db.WriterLeasePhasePoolAcquire, total.Round(time.Millisecond))
	default:
		return fmt.Sprintf("phase=unknown total=%s", total.Round(time.Millisecond))
	}
	return fmt.Sprintf("phase=%s pool=%s acquire=%s sql_exec=%s total=%s",
		phase, writerLeasePoolName(timing.PoolRole), timing.AcquireDur.Round(time.Millisecond),
		timing.ExecDur.Round(time.Millisecond), total.Round(time.Millisecond))
}

// AcquireWriterLease retries a lease acquisition until it succeeds or ctx is canceled.
func AcquireWriterLease(ctx context.Context, acquire func(context.Context, string, time.Duration) (*db.ManagerWriterLease, error), holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	slow := WriterLeaseSlowThreshold(ttl)
	loggedWait := false
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		var timing db.WriterLeaseTiming
		start := time.Now()
		lease, err := acquire(db.WithWriterLeaseTiming(ctx, &timing), holder, ttl)
		total := time.Since(start)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			logf("writer lease acquire failed (retrying, %s): %v", WriterLeaseDiag(&timing, err, total), err)
		case lease != nil:
			if total >= slow {
				logf("writer lease acquire slow (epoch %d, %s)", lease.Epoch, WriterLeaseDiag(&timing, nil, total))
			}
			return lease, nil
		default:
			if total >= slow {
				logf("writer lease acquire probe slow (%s)", WriterLeaseDiag(&timing, nil, total))
			}
			if !loggedWait {
				loggedWait = true
				logf("writer lease held by another active manager; waiting for release or expiry")
			}
		}
		if ticker == nil {
			ticker = time.NewTicker(retry)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
