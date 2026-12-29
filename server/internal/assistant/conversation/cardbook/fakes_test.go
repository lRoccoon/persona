package cardbook

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var errStore = errors.New("store down")

// sessionList is a session list with a lock of its own, as the root's is.
type sessionList struct {
	mu     sync.Mutex
	state  map[string]string
	turn   map[string]bool
	mode   string
	inside func() // runs while a card is being decided with the list held
}

func (l *sessionList) Read(fn func(SessionStates)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inside != nil {
		l.inside()
	}
	fn(l)
}
func (l *sessionList) Published(_, session string) (string, time.Time, bool) {
	s, ok := l.state[session]
	return s, time.Time{}, ok
}
func (l *sessionList) OnTurn(_, session string) bool           { return l.turn[session] }
func (l *sessionList) PlanState(string, string) (bool, string) { return false, l.mode }

// nativeStore records what was saved, and what the book still held when it was.
type nativeStore struct {
	fail   error
	saved  []string
	onSave func()
}

func (s *nativeStore) save(what string) error {
	if s.onSave != nil {
		s.onSave()
	}
	if s.fail == nil {
		s.saved = append(s.saved, what)
	}
	return s.fail
}
func (s *nativeStore) SaveIntent(context.Context, proto.Interaction, *db.CodexQuestionIntent) error {
	return s.save("intent")
}
func (s *nativeStore) SaveSkip(context.Context, proto.Interaction, proto.Resolution, string, ...chan struct{}) error {
	return s.save("skip")
}
func (s *nativeStore) SaveEnd(proto.Interaction, codexq.Outcome) error { return s.save("end") }

var start = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func permission(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "run", Kind: proto.IxPermission, CreatedAt: start, ExpiresAt: time.Now().Add(time.Hour)}
}

func question(id string) proto.Interaction {
	ix := permission(id)
	ix.Kind, ix.Questions = proto.IxQuestion, []proto.Question{{Question: "which?", Options: []proto.QuestionOption{{Label: "a"}, {Label: "b"}}}}
	return ix
}

func put(b *Book, ix proto.Interaction) *Card {
	return b.Register(NewDraft(ix, start), nil).Card()
}

func anyone(proto.Interaction) bool { return true }

func allow(yes bool) proto.Resolution { return proto.Resolution{Allow: &yes} }

func answer(b *Book, id string, r proto.Resolution) Answered {
	return b.Answer(context.Background(), id, r, NewAnswerer("device", anyone), &sessionList{}, &nativeStore{})
}

func putApproval(b *Book, ix proto.Interaction, caller context.Context, op approvalops.Operation) *Card {
	ix.CanClarify = true
	return b.Register(NewDraft(ix, start).Prepared(NewPrepared(caller, op, false)), nil).Card()
}

func windows(first time.Duration) Windows {
	none := func(*Card) {}
	return NewWindows(first, time.Hour, time.Hour, time.Hour, func(*Card, uint64) {}, none, none)
}

func wantAt(t *testing.T, b *Book, id, conversation string) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if got := b.cards[id].route.At(); got != conversation {
		t.Fatalf("card %s waits with %q, want %q", id, got, conversation)
	}
}
