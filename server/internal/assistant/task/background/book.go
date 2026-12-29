// Package background owns the background supervisor's in-memory record: its round/fork/breaker state, the retired
// reviewer ids and the single cold-start flight. The assistant root gathers device, session, settings and task
// facts and drives the supervisor use cases; this package owns the maps, locks and the rules that change them.
//
//persona:layer application
package background

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// Book is the background supervisor record: the independent reviewer and the legacy notices it may finish share one
// built-in conversation. The zero value is ready to use.
type Book struct {
	// mu serializes start admission with a reviewer check, which may retire the reviewer.
	mu       sync.Mutex
	reviewer supervisequeue.Reviewer
	rounds   rounds
}

// ResolveReviewer returns the registered reviewer when its probe passes, or joins or runs the one shared start. An
// empty id without an error means a recent failure still forbids another start. snapshot runs under the book's lock;
// the probe it returns and start run outside it.
func (b *Book) ResolveReviewer(ctx context.Context, cooldown time.Duration, snapshot func() (string, func() bool), start func(old string) (string, error)) (string, error) {
	return b.reviewer.Resolve(ctx, &b.mu, cooldown, snapshot, start)
}

// CheckReviewer runs check while no start can be admitted, so a reviewer is not replaced while check decides whether
// it can go on. check must not call ResolveReviewer or CheckReviewer.
func (b *Book) CheckReviewer(check func() (id, gone string)) (id, gone string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return check()
}

// MarkRetired records id as a concretely retired or replaced reviewer; check may call it.
func (b *Book) MarkRetired(id string) { b.reviewer.Retire(id) }

// RetiredIDs returns a sorted snapshot of the evidenced retired ids.
func (b *Book) RetiredIDs() []string { return b.reviewer.Retired() }
