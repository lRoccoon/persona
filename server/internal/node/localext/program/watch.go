package program

import "time"

// watchLeases stops lease-kept programs when their lease runs out; "always" ones go on. A returning hub
// starts them again. The ticker is process-lifetime, one per host, and never recreated on reconnect.
func (h *Host) watchLeases() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		h.expireLeases()
	}
}

func (h *Host) expireLeases() {
	now := leaseClock(h.now)
	h.mu.Lock()
	var due []*run
	for _, r := range h.running {
		if h.expireLocked(r, now) {
			due = append(due, r)
		}
	}
	h.mu.Unlock()
	h.reapExpired(due)
}
