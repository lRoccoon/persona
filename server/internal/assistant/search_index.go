package assistant

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The chat search index (#6282, docs/design/proposals/assistant-search.md "Keeping it current"): every assistant
// conversation's messages (searchConversations), read after each one's cursor into db.SearchItemRow. A sweep reads the
// ones whose rev moved (a working one at most every searchWorkingEvery, new ones newest first); a rewritten transcript
// is read from the start, a failed read waits searchRetryAfter, one gone for searchGoneAfter leaves, a reset rereads.

// searchStore is what the index keeps in the database; a store without it has no index (search answers titles only).
type searchStore interface {
	SearchCursors(ctx context.Context) ([]db.SearchCursorRow, error)
	PutSearchItems(ctx context.Context, machine, session, history string, afterSeq int, items []db.SearchItemRow, reset bool) error
	DropSearchConversation(ctx context.Context, machine, session string) error
	SearchAssistantItems(ctx context.Context, machines, sessions, words []string, perConversation int) ([]db.SearchHitRow, error)
	SearchReset(ctx context.Context) (int64, error)
	PurgeSearch(ctx context.Context) error
}

var _ searchStore = (*db.DB)(nil)

const (
	searchIdle         = 30 * time.Second // the sweep without a wake-up
	searchMinGap       = time.Second      // between two sweeps, however often woken
	searchWorkingEvery = 5 * time.Second  // a working conversation is read at most this often
	searchBackfillGap  = 200 * time.Millisecond
	searchRetryAfter   = time.Minute    // a conversation whose read failed (its computer offline) waits this long
	searchGoneAfter    = 24 * time.Hour // a conversation absent from the list this long leaves the index
	searchPagesPerRun  = 400            // pages of about 500 items one read takes at most before the next sweep
	searchCallTimeout  = 30 * time.Second
)

type searchKey struct{ machine, session string }

type searchCursor struct {
	history  string
	afterSeq int
}

// searchPage is a session.items answer read after a seq.
type searchPage struct {
	Items     []proto.Item `json:"items"`
	MoreAfter bool         `json:"more_after"`
	History   string       `json:"history"`
}

type searchIndex struct {
	mu      sync.Mutex
	loaded  bool
	reset   int64 // the resets' count its cursors are from (db.SearchReset)
	cursors map[searchKey]searchCursor
	readRev map[searchKey]int64                           // each conversation's searchVersion when it was last read through
	readAt  map[searchKey]time.Time                       // when it was last read
	retry   map[searchKey]time.Time                       // a failed read waits until then
	gone    map[searchKey]time.Time                       // since when it has been missing from the list
	book    conversationhistory.Book[deletedConversation] // the manager's own past the live list's week (#25046)
	wake    chan struct{}
	// For tests: the page reader and the store, instead of the node and the database.
	fetch func(ctx context.Context, machine, session string, afterSeq int) (searchPage, error)
	store searchStore
}

func (x *searchIndex) init() {
	if x.cursors == nil {
		x.cursors, x.readRev, x.readAt = map[searchKey]searchCursor{}, map[searchKey]int64{}, map[searchKey]time.Time{}
		x.retry, x.gone = map[searchKey]time.Time{}, map[searchKey]time.Time{}
	}
	if x.wake == nil {
		x.wake = make(chan struct{}, 1)
	}
}

// searchDB is the index's store, nil when there is none.
func (s *Service) searchDB() searchStore {
	if s.search.store != nil {
		return s.search.store
	}
	if s.todoDB() == nil {
		return nil
	}
	st, _ := s.store().(searchStore)
	return st
}

// searchWake asks for a sweep (the nodes' session lists changed); it never blocks.
func (s *Service) searchWake() {
	s.search.mu.Lock()
	s.search.init()
	wake := s.search.wake
	s.search.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// searchLoop keeps the index current until ctx ends.
func (s *Service) searchLoop(ctx context.Context) {
	if s.searchDB() == nil {
		return
	}
	s.search.mu.Lock()
	s.search.init()
	wake := s.search.wake
	s.search.mu.Unlock()
	for {
		next := s.searchSweep(ctx)
		t := time.NewTimer(min(next, searchIdle))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
		select { // at most one sweep a second, however busy the lists are
		case <-ctx.Done():
			return
		case <-time.After(searchMinGap):
		}
	}
}

// searchLoad reads the cursors once, and after that the resets' count at each sweep: when the index was reset under
// it, it lets go of what it holds and reads every conversation again from the start. False while the database cannot
// be read.
func (s *Service) searchLoad(ctx context.Context, st searchStore) bool {
	// The count before the cursors: a reset between the two is seen at the next sweep.
	reset, err := st.SearchReset(ctx)
	if err != nil {
		s.logf("assistant: search index: read the resets: %v", err)
		return false
	}
	s.search.mu.Lock()
	loaded, was := s.search.loaded, s.search.reset
	s.search.mu.Unlock()
	if loaded && reset == was {
		return true
	}
	if loaded {
		// What it wrote since the reset went on from cursors from before it: that goes too, or those conversations
		// would keep a cursor past messages the index no longer has.
		if err := st.PurgeSearch(ctx); err != nil {
			s.logf("assistant: search index: empty it after a reset: %v", err)
			return false
		}
		s.logf("assistant: search index: emptied (search-reindex): reading every conversation again")
	}
	rows, err := st.SearchCursors(ctx) // none after a reset
	if err != nil {
		s.logf("assistant: search index: read cursors: %v", err)
		return false
	}
	for _, r := range rows {
		_, deleted, err := s.deletedConversation(ctx, r.MachineID, r.SessionID)
		if err != nil {
			return false
		}
		if deleted {
			if err := s.dropSearchIndex(ctx, st, r.MachineID, r.SessionID); err != nil {
				return false
			}
		}
	}
	s.conversationWrites.RLock()
	defer s.conversationWrites.RUnlock()
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	s.search.cursors, s.search.readRev, s.search.readAt, s.search.retry, s.search.gone = nil, nil, nil, nil, nil
	s.search.init()
	for _, r := range rows {
		if s.conversationAvailable(ctx, r.MachineID, r.SessionID) != nil {
			continue
		}
		s.search.cursors[searchKey{r.MachineID, r.SessionID}] = searchCursor{history: r.History, afterSeq: r.AfterSeq}
	}
	s.search.loaded, s.search.reset = true, reset
	return true
}

// searchSweep reads the conversations that changed and says how soon to look again.
func (s *Service) searchSweep(ctx context.Context) time.Duration {
	st := s.searchDB()
	if st == nil || !s.searchLoad(ctx, st) {
		return searchRetryAfter
	}
	list, _ := s.searchConversations(ctx)
	now := time.Now()
	type due struct {
		c      proto.Session
		cur    searchCursor
		backup bool // not read yet: the backfill
	}
	var todo []due
	next := searchIdle
	s.search.mu.Lock()
	s.search.init()
	listed := map[searchKey]bool{}
	for _, c := range list {
		k := searchKey{c.MachineID, c.SessionID}
		listed[k] = true
		delete(s.search.gone, k)
		cur, read := s.search.cursors[k]
		if read && s.search.readRev[k] == searchVersion(c) {
			continue
		}
		if at, ok := s.search.retry[k]; ok && now.Before(at) {
			next = min(next, at.Sub(now))
			continue
		}
		if c.Status == proto.StatusWorking {
			if wait := searchWorkingEvery - now.Sub(s.search.readAt[k]); wait > 0 {
				next = min(next, wait)
				continue
			}
		}
		todo = append(todo, due{c: c, cur: cur, backup: !read})
	}
	cursorKeys := make([]searchKey, 0, len(s.search.cursors))
	for k := range s.search.cursors {
		cursorKeys = append(cursorKeys, k)
	}
	s.search.mu.Unlock()

	deletedKeys := s.deletedSearchKeys(ctx, cursorKeys)

	// Permanent deletions leave immediately, even with an empty inventory.
	// Ordinary missing chats keep the grace period: the computer may be offline.
	var drop []searchKey
	if len(cursorKeys) > 0 {
		s.search.mu.Lock()
		for _, k := range cursorKeys {
			if _, ok := s.search.cursors[k]; !ok {
				continue
			}
			if deletedKeys[k] {
				drop = append(drop, k)
				continue
			}
			if len(list) == 0 || listed[k] {
				continue
			}
			since, ok := s.search.gone[k]
			if !ok {
				s.search.gone[k] = now
			} else if now.Sub(since) >= searchGoneAfter {
				drop = append(drop, k)
			}
		}
		s.search.mu.Unlock()
	}

	for _, k := range drop {
		if err := s.dropSearchIndex(ctx, st, k.machine, k.session); err != nil {
			s.logf("assistant: search index: drop a conversation: %v", err)
			continue
		}
	}
	// what changed first (new messages in a chat already read), then the backfill, the latest updated first
	sort.SliceStable(todo, func(i, j int) bool {
		if todo[i].backup != todo[j].backup {
			return !todo[i].backup
		}
		return todo[i].c.UpdatedAt.After(todo[j].c.UpdatedAt)
	})
	for _, d := range todo {
		if ctx.Err() != nil {
			return next
		}
		k := searchKey{d.c.MachineID, d.c.SessionID}
		cur, done, err := s.searchRead(ctx, st, d.c, d.cur, d.backup)
		s.conversationWrites.RLock()
		if s.conversationAvailable(ctx, k.machine, k.session) != nil {
			s.conversationWrites.RUnlock()
			continue
		}
		s.search.mu.Lock()
		if cur != d.cur {
			s.search.cursors[k] = cur
		}
		if conversationhistory.Missing(err) { // no transcript to read: not again until it changes
			s.search.cursors[k], s.search.readRev[k] = cur, searchVersion(d.c)
		} else if err != nil {
			s.search.retry[k] = time.Now().Add(searchRetryAfter)
			s.logf("assistant: search index: read a conversation on %s: %v", d.c.MachineID, err)
		} else {
			delete(s.search.retry, k)
			s.search.readAt[k] = time.Now()
			if done {
				s.search.readRev[k] = searchVersion(d.c)
			}
		}
		s.search.mu.Unlock()
		s.conversationWrites.RUnlock()
		if err == nil && !done {
			next = 0 // more to read: come back at once
		}
	}
	return next
}

// deletedSearchKeys resolves which snapshot cursor keys appear in the cached
// deletion ledger without holding s.search.mu or issuing per-cursor DB queries.
func (s *Service) deletedSearchKeys(ctx context.Context, keys []searchKey) map[searchKey]bool {
	if len(keys) == 0 {
		return nil
	}
	rows, err := s.deletedConversationsSnapshot(ctx)
	if err != nil || len(rows) == 0 {
		return nil
	}
	aliasesByMachine := map[string][]string{}
	var deleted map[searchKey]bool
	for _, k := range keys {
		aliases, ok := aliasesByMachine[k.machine]
		if !ok {
			aliases = s.physicalAliases(k.machine)
			aliasesByMachine[k.machine] = aliases
		}
		for _, alias := range aliases {
			if _, found := lookupRuntimeListID(rows, alias, k.session); found {
				if deleted == nil {
					deleted = map[searchKey]bool{}
				}
				deleted[k] = true
				break
			}
		}
	}
	return deleted
}

// searchRead reads a conversation's messages after its cursor into the index, page by page; done: it reached the end.
func (s *Service) searchRead(ctx context.Context, st searchStore, c proto.Session, cur searchCursor, backfill bool) (searchCursor, bool, error) {
	reset := false
	for range searchPagesPerRun {
		if err := s.conversationAvailable(ctx, c.MachineID, c.SessionID); err != nil {
			return cur, false, err
		}
		page, err := s.searchFetch(ctx, c.MachineID, c.SessionID, cur.afterSeq)
		if err != nil {
			if errors.Is(err, db.ErrConversationHistoryChanged) {
				// The history moved under every try of the read, so the cursor may be from its earlier numbering.
				// The next read starts over; the page that brings the new history clears the old one's rows.
				cur.afterSeq = 0
			}
			return cur, false, err
		}
		if !reset && cur.history != "" && page.History != "" && page.History != cur.history {
			// the transcript was replaced or rewritten: its seqs start over, and so does the index of it
			cur, reset = searchCursor{history: page.History}, true
			continue
		}
		rows, last := searchRows(page.Items)
		after := max(cur.afterSeq, last)
		history := page.History
		if history == "" {
			history = cur.history
		}
		s.conversationWrites.RLock()
		err = s.conversationAvailable(ctx, c.MachineID, c.SessionID)
		if err == nil {
			writeCtx, cancel := context.WithTimeout(ctx, searchCallTimeout)
			if err = st.PutSearchItems(writeCtx, c.MachineID, c.SessionID, history, after, rows, reset); err == nil { // the owner's lines join their queue under the same fence
				s.ownerWords().ConversationLines(writeCtx, c, func() string { return conversationName(c, s.settings(writeCtx).Main) }, rows, page.Items, time.Now().Add(-workKeep))
			}
			cancel()
		}
		s.conversationWrites.RUnlock()
		if err != nil {
			return cur, false, err
		}
		cur, reset = searchCursor{history: history, afterSeq: after}, false
		if !page.MoreAfter || len(page.Items) == 0 {
			return cur, true, nil
		}
		if backfill {
			select {
			case <-ctx.Done():
				return cur, false, ctx.Err()
			case <-time.After(searchBackfillGap):
			}
		}
	}
	return cur, false, nil
}

// searchFetch is one page of a conversation's items after a seq: unfolded, without image data.
func (s *Service) searchFetch(ctx context.Context, machine, session string, afterSeq int) (searchPage, error) {
	if f := s.search.fetch; f != nil {
		return f(ctx, machine, session, afterSeq)
	}
	ctx, cancel := context.WithTimeout(ctx, searchCallTimeout)
	defer cancel()
	var p searchPage
	err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "after_seq": afterSeq, "lazy_images": true}, &p)
	return p, err
}

func searchVersion(c proto.Session) int64 { return aisearch.SessionVersion(c) }

func searchRows(items []proto.Item) ([]db.SearchItemRow, int) { return aisearch.IndexRows(items) }

// searchConversations: what the index reads and a search looks in, "All chats" and the manager's older ones (#25046).
func (s *Service) searchConversations(ctx context.Context) ([]proto.Session, string) {
	list, main := s.conversations(ctx, true, "")
	aisearch.FillMachineID(list, s.settings(ctx).MachineID)
	st, _ := s.store().(conversationhistory.BookStore)
	return s.search.book.Sessions(ctx, st, list, s.deletedConversation), main
}

// searchProgress is how many of list are indexed (read at least once).
func (s *Service) searchProgress(list []proto.Session) int {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	n := 0
	for _, c := range list {
		if _, ok := s.search.cursors[searchKey{c.MachineID, c.SessionID}]; ok {
			n++
		}
	}
	return n
}
