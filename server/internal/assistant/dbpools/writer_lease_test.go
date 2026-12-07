package dbpools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestWriterLeaseDiag(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name   string
		timing *db.WriterLeaseTiming
		err    error
		want   string
	}{
		{
			name: "wrapped acquire failure",
			err: fmt.Errorf("renew: %w", &db.WriterLeaseError{
				Phase: db.WriterLeasePhasePoolAcquire, PoolRole: db.PoolControl, AcquireDur: 35 * ms, Err: db.ErrPoolSaturated,
			}),
			want: "phase=pool_acquire pool=ctl acquire=35ms sql_exec=0s total=40ms",
		},
		{
			name:   "typed SQL failure takes precedence over timing",
			timing: &db.WriterLeaseTiming{PoolRole: db.PoolControl, AcquireDur: 35 * ms},
			err: &db.WriterLeaseError{
				Phase: db.WriterLeasePhaseSQLExec, PoolRole: db.PoolForeground, AcquireDur: 2 * ms, ExecDur: 30 * ms, Err: db.ErrWriterLeaseLost,
			},
			want: "phase=sql_exec pool=fg acquire=2ms sql_exec=30ms total=40ms",
		},
		{
			name: "slower acquire on primary", timing: &db.WriterLeaseTiming{AcquireDur: 33 * ms, ExecDur: 2 * ms},
			want: "phase=pool_acquire pool=primary acquire=33ms sql_exec=2ms total=40ms",
		},
		{
			name: "slower SQL on control pool", timing: &db.WriterLeaseTiming{PoolRole: db.PoolControl, AcquireDur: 2 * ms, ExecDur: 33 * ms},
			want: "phase=sql_exec pool=ctl acquire=2ms sql_exec=33ms total=40ms",
		},
		{name: "plain saturation", err: db.ErrPoolSaturated, want: "phase=pool_acquire total=40ms"},
		{name: "no timing", err: errors.New("store unavailable"), want: "phase=unknown total=40ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WriterLeaseDiag(tc.timing, tc.err, 40*ms); got != tc.want {
				t.Fatalf("diagnostic = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWriterLeaseSlowThreshold(t *testing.T) {
	for _, tc := range []struct{ ttl, want time.Duration }{
		{50 * time.Millisecond, 25 * time.Millisecond},
		{600 * time.Millisecond, 100 * time.Millisecond},
		{15 * time.Second, time.Second},
	} {
		if got := WriterLeaseSlowThreshold(tc.ttl); got != tc.want {
			t.Errorf("slow threshold for TTL %s = %s, want %s", tc.ttl, got, tc.want)
		}
	}
}

func TestWriterLeaseAcquireLogsRetryAndSlowSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		lease := &db.ManagerWriterLease{Epoch: 1}
		var logs []string
		var calls int
		acquire := func(ctx context.Context, _ string, _ time.Duration) (*db.ManagerWriterLease, error) {
			calls++
			if calls == 1 {
				return nil, &db.WriterLeaseError{Phase: db.WriterLeasePhasePoolAcquire, PoolRole: db.PoolControl, Err: db.ErrPoolSaturated}
			}
			timing := db.WriterLeaseTimingFromContext(ctx)
			if timing == nil {
				t.Fatal("acquire context has no timing recorder")
			}
			<-time.After(30 * time.Millisecond)
			*timing = db.WriterLeaseTiming{PoolRole: db.PoolControl, ExecDur: 30 * time.Millisecond}
			return lease, nil
		}
		got, err := AcquireWriterLease(db.Control(ctx), acquire, "manager", 150*time.Millisecond, time.Millisecond, func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		})
		if err != nil || got != lease || calls != 2 {
			t.Fatalf("acquire = (%+v, %v) after %d calls", got, err, calls)
		}
		if len(logs) != 2 || !strings.Contains(logs[0], "retrying, phase=pool_acquire pool=ctl") ||
			!strings.Contains(logs[1], "acquire slow (epoch 1, phase=sql_exec pool=ctl") {
			t.Fatalf("unexpected acquire diagnostics: %v", logs)
		}
	})
}
