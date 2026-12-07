package conversationhistory

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CacheRefresh is how long a Cache reuses the machines' assistant history before it reads it again.
const CacheRefresh = 10 * time.Minute

// Cache keeps every machine's assistant history (no window) for a reader that merges it with the live list often:
// the chat search index's sweep, every half minute (#24999). The live list holds only the last seven days of quiet
// conversations (LiveWindow), so the index read nothing older again after a reset and let an older conversation go
// once it was off the list for a day. The history is read again at most every CacheRefresh; a machine whose read
// fails keeps the rows it had. Its zero value is empty and ready.
type Cache struct {
	mu   sync.Mutex
	at   time.Time
	rows map[string][]proto.Session // by machine, as read
}

// Keep is o with keep as its visibility rule in place of Ledgers' hidden: a history row merges only when keep says so
// (the index keeps the rows its live list's scope would list).
func (o Options) Keep(keep func(ctx context.Context, c proto.Session) bool) Options {
	o.hidden = func(ctx context.Context, c proto.Session) bool { return !keep(ctx, c) }
	return o
}

// Sessions are live, then every machine's assistant history rows that are not in it, pass o's deletion, guest,
// visibility and archive checks (historyRowAllowed: with o's includeArchived) and carry the machine's id. live is
// never modified.
func (c *Cache) Sessions(ctx context.Context, o Options, live []proto.Session) []proto.Session {
	rows := c.read(ctx, o)
	merged := append(make([]proto.Session, 0, len(live)), live...)
	seen := make(map[string]bool, len(live))
	for _, s := range merged {
		seen[canonicalKey(o.canonical, s.MachineID, s.SessionID)] = true
	}
	for _, machine := range o.machines {
		for _, s := range rows[machine] {
			key := canonicalKey(o.canonical, machine, s.SessionID)
			if seen[key] {
				continue // the decorated live row wins
			}
			if allowed, ok := historyRowAllowed(ctx, o, machine, s); ok {
				seen[key] = true
				merged = append(merged, allowed)
			}
		}
	}
	return merged
}

// read is the history by machine, read again when it is older than CacheRefresh.
func (c *Cache) read(ctx context.Context, o Options) map[string][]proto.Session {
	now := nowOr(o.now)
	c.mu.Lock()
	fresh := c.rows != nil && now.Sub(c.at) < CacheRefresh
	rows := c.rows
	c.mu.Unlock()
	if fresh || o.call == nil {
		return rows
	}
	next := make(map[string][]proto.Session, len(o.machines))
	for _, machine := range o.machines {
		got, err := FetchMachine(ctx, o.call, machine, time.Time{}, time.Time{})
		if err != nil {
			next[machine] = rows[machine] // an offline machine keeps what it had
			continue
		}
		list := make([]proto.Session, 0, len(got))
		for _, r := range got {
			s := r.Session
			s.MachineID = machine
			list = append(list, s)
		}
		next[machine] = list
	}
	c.mu.Lock()
	c.at, c.rows = now, next
	c.mu.Unlock()
	return next
}
