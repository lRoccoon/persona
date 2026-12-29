package claude

import (
	"cmp"
	"context"
	"sync"
	"sync/atomic"
	"time"
)

var globalVersionEpoch atomic.Uint64

// InvalidateAllVersionCaches drops cached Claude Code versions across all VersionCache
// instances in this process (for example, right after an allowlisted Claude Code install).
func InvalidateAllVersionCaches() { globalVersionEpoch.Add(1) }

const (
	// versionFor is how long a version is used before it is read again.
	versionFor = 10 * time.Minute
	// versionRetry is how soon a read that found no version is tried again. Not at the next call: one start asks
	// several times, and with no version known each of them would wait for a login shell of its own.
	versionRetry = time.Minute
)

// VersionCache is the version of an installed Claude Code as last read. A start must not wait for the login shell it is
// read in: Get returns a version that is out of date at once and reads it again in the background, like Codex's
// (codexdiscovery.VersionSWR). Fresh waits for that read, for what cannot be undone if the version turns out another.
// Callers share one read, and one that finds no version leaves the one known. The zero VersionCache knows none.
type VersionCache struct {
	mu      sync.Mutex // not held while a read runs
	version string
	epoch   uint64
	until   time.Time    // version is current until then
	retry   time.Time    // Get starts no read before this
	reading *versionRead // the read under way; nil without one, or once Set has a newer version
}

// versionRead is one read, for the callers that wait for it.
type versionRead struct {
	done    chan struct{} // closed when it has ended
	version string        // what it found, set before that
}

// Set keeps v, which the caller has just read ("" when it found none), and returns it.
func (c *VersionCache) Set(v string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v != "" {
		c.reading = nil
	}
	c.keepLocked(v)
	return v
}

func (c *VersionCache) keepLocked(v string) {
	c.epoch = globalVersionEpoch.Load()
	if v == "" {
		c.retry = time.Now().Add(versionRetry)
		return
	}
	c.version, c.until = v, time.Now().Add(versionFor)
	c.retry = c.until
}

// Cached is the version known, however old, "" for none. It never waits for a read.
func (c *VersionCache) Cached() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

// Get is the version known, read again in the background when it is out of date. Only a first version is waited for.
func (c *VersionCache) Get(ctx context.Context, read func(context.Context) string) string {
	return c.get(ctx, read, false)
}

// Fresh is Get, but waits for the read under way, or a new one when the version is out of date, and returns what that
// read found. If it found none, that is the version known.
func (c *VersionCache) Fresh(ctx context.Context, read func(context.Context) string) string {
	return c.get(ctx, read, true)
}

// get does not end the read with ctx, which bounds only the wait ("" when it ends first): read bounds itself.
func (c *VersionCache) get(ctx context.Context, read func(context.Context) string, fresh bool) string {
	c.mu.Lock()
	curEpoch := globalVersionEpoch.Load()
	if c.epoch != curEpoch {
		c.until, c.retry = time.Time{}, time.Time{}
	}
	version, due := c.version, c.retry
	if fresh {
		due = c.until
	}
	if !time.Now().After(due) && (c.reading == nil || version != "" && !fresh) {
		c.mu.Unlock()
		return version
	}
	if c.reading == nil {
		if read == nil {
			c.mu.Unlock()
			return version
		}
		c.reading = &versionRead{done: make(chan struct{})}
		go c.run(context.WithoutCancel(ctx), read, c.reading)
	}
	r := c.reading
	c.mu.Unlock()
	if version != "" && !fresh {
		return version
	}
	select {
	case <-r.done:
		return cmp.Or(r.version, c.Cached())
	case <-ctx.Done():
		return ""
	}
}

func (c *VersionCache) run(ctx context.Context, read func(context.Context) string, r *versionRead) {
	completed := false
	defer func() {
		if completed {
			return
		}
		c.mu.Lock()
		if c.reading == r {
			c.reading = nil
			c.keepLocked("")
		}
		c.mu.Unlock()
		close(r.done)
	}()
	r.version = read(ctx)
	c.mu.Lock()
	if c.reading == r {
		c.reading = nil
		c.keepLocked(r.version)
	}
	c.mu.Unlock()
	close(r.done)
	completed = true
}
