// Node program leases share one deadline boundary across calls, renewal, status and the periodic sweeper.
package program

import (
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/node/localext/pluginlease"
	"github.com/nwverse/persona/server/internal/proto"
)

// leaseDefault is the lease when the hub names none; the hub renews it well before this.
const leaseDefault = 30 * time.Minute

// leaseClock uses the host clock when tests supply one and the wall clock otherwise.
func leaseClock(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}

// leaseDeadline is the end of a lease started or renewed at now. Non-positive seconds select the default.
func leaseDeadline(seconds int, now time.Time) time.Time {
	d := time.Duration(seconds) * time.Second
	if d <= 0 {
		d = leaseDefault
	}
	return now.Add(d)
}

// leaseAlive reports whether a run is within its lease at now. The deadline itself is expired, a leased run
// without a deadline fails closed, and an always-on run has no time boundary.
func leaseAlive(expired, always bool, until, now time.Time) bool {
	if expired {
		return false
	}
	if always {
		return true
	}
	return !until.IsZero() && now.Before(until)
}

// leaseExpire marks the first transition past the deadline and reports whether this caller owns the shutdown.
// The caller holds the registry lock and stops the process after unlocking.
func leaseExpire(expired *bool, always bool, until, now time.Time) bool {
	if *expired || leaseAlive(false, always, until, now) {
		return false
	}
	*expired = true
	return true
}

// leaseRenew extends a live lease. A late renewal cannot revive it; only a newly started run gets a deadline.
func leaseRenew(expired *bool, always bool, until time.Time, seconds int, now time.Time) (time.Time, bool) {
	if leaseExpire(expired, always, until, now) || *expired {
		return time.Time{}, false
	}
	return leaseDeadline(seconds, now), true
}

func (h *Host) renewLease(r *run, seconds int, now time.Time) {
	r.spec.LeaseSeconds = seconds
	r.leaseUntil = leaseDeadline(seconds, now)
}

func (h *Host) expireLocked(r *run, now time.Time) bool {
	return r != nil && leaseExpire(&r.expired, r.spec.Keep == extension.KeepAlways, r.leaseUntil, now)
}

// stopProgram stops the child process once; replacement starts wait through stop.
func (r *run) stopProgram() {
	r.stopOnce.Do(func() {
		if r.proc != nil {
			r.proc.Stop()
		}
	})
}

// reapExpired starts first-owner process shutdown off the caller's goroutine; the notice is bound to r and
// serialized with replacement by the lifecycle lock.
func (h *Host) reapExpired(due []*run) {
	for _, r := range due {
		if h.logf != nil {
			h.logf("plugin %s: the hub did not renew its lease; stopped until it is back", r.spec.ID)
		}
		go func(r *run) {
			r.stopProgram()
			pluginlease.Notice(&h.lifecycle, func() (func(string, any), bool) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.notify, pluginlease.Current(h.running[r.spec.ID.String()], r, r.expired)
			}, "plugin.node.state", proto.PluginNodeState{ID: r.spec.ID, Version: r.spec.Version, Revision: r.spec.Revision, State: StateLeaseExpired})
		}(r)
	}
}

// leaseCurrent snapshots id under h.mu and reaps a newly expired run after unlocking; r, when supplied, must
// still be registered.
func (h *Host) leaseCurrent(id string, r *run) (*run, bool) {
	now := leaseClock(h.now)
	h.mu.Lock()
	if r == nil {
		r = h.running[id]
	}
	var due []*run
	if h.expireLocked(r, now) {
		due = append(due, r)
	}
	live := r != nil && !r.expired && h.running[id] == r
	h.mu.Unlock()
	h.reapExpired(due)
	return r, live
}
