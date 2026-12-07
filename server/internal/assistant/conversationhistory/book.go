package conversationhistory

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// BookRefresh is how long a Book reuses the conversations it read from the manager's books.
const BookRefresh = 10 * time.Minute

// BookStore is what a Book reads of the manager's database: the origin book (every conversation the manager's
// assistant started, settings assistant.origins), the titles and the spaces it noted.
type BookStore interface {
	ConversationOrigins(ctx context.Context) (map[string]db.ConversationOrigin, error)
	ConversationTitles(ctx context.Context) (map[string]string, error)
	ConversationSpaces(ctx context.Context, sessions []string) (map[string]string, error)
	SearchLastActivity(ctx context.Context) (map[string]time.Time, error)
}

// Book is the chat search index's list past the live one (#24999, #25046): every conversation of the manager's own,
// by its origin book. A computer's live list keeps only a week of quiet conversations, and its history scan
// (sessions.history) is no list of the manager's: on the hub it lists only the transcripts the node has a launch record
// of, and on another computer it lists that computer's Agent sessions. The rows are read again at most every
// BookRefresh; T is what the deletion ledger answers. Its zero value is empty and ready.
type Book[T any] struct {
	mu   sync.Mutex
	at   time.Time
	rows []proto.Session
}

// Sessions are live, then a row for each conversation of the origin book live lacks: its computer and id, the title
// and origin the manager keeps, its latest message the index holds as UpdatedAt (none until it is read: a reader
// filtering by activity reads it), offline, not deleted (deleted, the manager's ledger) and never noted in a space of
// its own (the health space's stays out, as from the live list). st nil, or a book that cannot be read, adds nothing.
func (b *Book[T]) Sessions(ctx context.Context, st BookStore, live []proto.Session, deleted func(ctx context.Context, machine, id string) (T, bool, error)) []proto.Session {
	rows := b.read(ctx, st, deleted)
	listed := make(map[string]bool, len(live))
	for _, c := range live {
		listed[c.SessionID] = true
	}
	out := slices.Clone(live)
	for _, c := range rows {
		if !listed[c.SessionID] {
			out = append(out, c)
		}
	}
	return out
}

func (b *Book[T]) read(ctx context.Context, st BookStore, deleted func(ctx context.Context, machine, id string) (T, bool, error)) []proto.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st == nil || b.rows != nil && time.Since(b.at) < BookRefresh {
		return b.rows
	}
	origins, err := st.ConversationOrigins(ctx)
	if err != nil {
		return b.rows
	}
	ids := make([]string, 0, len(origins))
	for id, o := range origins {
		if o.MachineID != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	spaces, err := st.ConversationSpaces(ctx, ids)
	if err != nil {
		return b.rows
	}
	titles, err := st.ConversationTitles(ctx)
	if err != nil {
		return b.rows
	}
	last, err := st.SearchLastActivity(ctx)
	if err != nil {
		return b.rows
	}
	rows := make([]proto.Session, 0, len(ids))
	for _, id := range ids {
		o := origins[id]
		if o.Origin == "subagent" || spaces[id] != "" {
			continue
		}
		if _, gone, err := deleted(ctx, o.MachineID, id); err != nil || gone {
			continue
		}
		rows = append(rows, proto.Session{MachineID: o.MachineID, SessionID: id, Assistant: true, Title: titles[id],
			Origin: o.Origin, OpenedBy: o.Ext, Status: proto.StatusOffline, UpdatedAt: last[id]})
	}
	b.at, b.rows = time.Now(), rows
	return rows
}

// Missing says a computer has no transcript to read for a conversation (session.items answered not_found): a booked
// conversation whose file is gone, which the index marks read until it changes instead of asking again every minute.
func Missing(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "not_found"
}
