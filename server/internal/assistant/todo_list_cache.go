package assistant

import (
	"bytes"
	"context"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	todoListCacheEntries = 8
	todoListCacheBytes   = 16 << 20
)

type todoListQuery struct {
	closedLimit, limit int
	paged              bool
	fields             string
	after              todoPageCursor
	conversation       string
	waitingKind        string
	language           i18n.Lang
}

type todoListSourceStore interface {
	TodoListSourceVersion(context.Context) (string, error)
}

type todoListVersion struct {
	revision todoListRevision
	view     uint64
	store    string
}

type todoListInputsKey struct{}

type todoListInputs struct {
	checks      []func(context.Context) bool
	incomplete  bool
	validating  bool
	at, expires time.Time
}

func observeTodoListInput[Value any](ctx context.Context, observed Value, read func(context.Context) Value) {
	if inputs, ok := ctx.Value(todoListInputsKey{}).(*todoListInputs); ok && !inputs.validating {
		inputs.checks = append(inputs.checks, func(ctx context.Context) bool {
			return reflect.DeepEqual(observed, read(ctx))
		})
	}
}

func rejectTodoListCache(ctx context.Context) {
	if inputs, ok := ctx.Value(todoListInputsKey{}).(*todoListInputs); ok {
		inputs.incomplete = true
	}
}

func (inputs *todoListInputs) currentAt(now time.Time) bool {
	return !now.Before(inputs.at) && (inputs.expires.IsZero() || now.Before(inputs.expires))
}

func (inputs *todoListInputs) deadline(at time.Time) {
	if at.After(inputs.at) && (inputs.expires.IsZero() || at.Before(inputs.expires)) {
		inputs.expires = at
	}
}

func (s *Service) observeTodoDirectionAliases(ctx context.Context, rows []listedTodo) {
	if _, ok := ctx.Value(todoListInputsKey{}).(*todoListInputs); !ok {
		return
	}
	aliases := make(map[string]string)
	for _, row := range rows {
		if row.directionStored || row.DirectionID != "" || row.Supervision == nil {
			continue
		}
		if machine, _, ok := parseLeaderRef(row.Supervision.Supervisor); ok {
			aliases[machine] = s.canonical(machine)
		}
	}
	if len(aliases) != 0 {
		observeTodoListInput(ctx, aliases, func(context.Context) map[string]string {
			current := make(map[string]string, len(aliases))
			for machine := range aliases {
				current[machine] = s.canonical(machine)
			}
			return current
		})
	}
}

type todoListReply struct {
	version todoListVersion
	inputs  *todoListInputs
	status  int
	header  http.Header
	body    []byte
}

type todoListCapture struct {
	parent http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (capture *todoListCapture) Header() http.Header         { return capture.header }
func (capture *todoListCapture) Unwrap() http.ResponseWriter { return capture.parent }
func (capture *todoListCapture) WriteHeader(status int)      { capture.status = status }
func (capture *todoListCapture) Write(body []byte) (int, error) {
	return capture.body.Write(body)
}

type todoListResponseCache struct {
	mu      sync.Mutex
	entries map[todoListQuery]*todoListReply
	order   []todoListQuery
	size    int
	active  map[todoListQuery]chan struct{}
}

func (cache *todoListResponseCache) begin(ctx context.Context, key todoListQuery) (*todoListReply, func(*todoListReply)) {
	for ctx.Err() == nil {
		cache.mu.Lock()
		if ready := cache.active[key]; ready != nil {
			cache.mu.Unlock()
			select {
			case <-ready:
			case <-ctx.Done():
			}
			continue
		}
		if cache.active == nil {
			cache.active = make(map[todoListQuery]chan struct{})
		}
		ready := make(chan struct{})
		cache.active[key] = ready
		entry := cache.entries[key]
		cache.mu.Unlock()
		return entry, func(reply *todoListReply) {
			cache.mu.Lock()
			defer cache.mu.Unlock()
			if reply != entry {
				cache.replace(key, reply)
			}
			delete(cache.active, key)
			close(ready)
		}
	}
	return nil, nil
}

func (cache *todoListResponseCache) replace(key todoListQuery, reply *todoListReply) {
	if previous := cache.entries[key]; previous != nil {
		for index, item := range cache.order {
			if item == key {
				copy(cache.order[index:], cache.order[index+1:])
				cache.order = cache.order[:len(cache.order)-1]
				break
			}
		}
		cache.size -= len(previous.body)
		delete(cache.entries, key)
	}
	if reply == nil {
		return
	}
	for len(cache.order) >= todoListCacheEntries || cache.size+len(reply.body) > todoListCacheBytes {
		oldest := cache.order[0]
		cache.order = cache.order[1:]
		cache.size -= len(cache.entries[oldest].body)
		delete(cache.entries, oldest)
	}
	if cache.entries == nil {
		cache.entries = make(map[todoListQuery]*todoListReply)
	}
	cache.entries[key] = reply
	cache.order = append(cache.order, key)
	cache.size += len(reply.body)
}

func (s *Service) todoListVersion(ctx context.Context, store todoListSourceStore) (todoListVersion, error) {
	version := todoListVersion{revision: s.trevision.listRevision(), view: s.todoViewGen()}
	storeVersion, err := store.TodoListSourceVersion(ctx)
	version.store = storeVersion
	return version, err
}

func (s *Service) cachedTodoListCurrent(ctx context.Context, store todoListSourceStore, cached *todoListReply) bool {
	if cached == nil || cached.version.revision != s.trevision.listRevision() || cached.version.view != s.todoViewGen() ||
		!cached.inputs.currentAt(s.todoViewNow()) {
		return false
	}
	validation := &todoListInputs{validating: true}
	checkCtx := context.WithValue(ctx, todoListInputsKey{}, validation)
	for _, check := range cached.inputs.checks {
		if !check(checkCtx) || validation.incomplete {
			return false
		}
	}
	current, err := s.todoListVersion(ctx, store)
	return err == nil && cached.version == current && ctx.Err() == nil && cached.inputs.currentAt(s.todoViewNow()) &&
		current.revision == s.trevision.listRevision() && current.view == s.todoViewGen()
}

func (s *Service) serveCachedTodoList(w http.ResponseWriter, r *http.Request, key todoListQuery, build func(http.ResponseWriter, context.Context)) {
	ctx := r.Context()
	store, versioned := s.store().(todoListSourceStore)
	if _, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant); scoped || !fullRole(r) || !versioned {
		build(w, ctx)
		return
	}
	key.language = i18n.From(ctx)
	cached, finish := s.todoListResponses.begin(ctx, key)
	if finish == nil {
		return
	}
	var keep, response *todoListReply
	defer func() {
		if finish != nil {
			finish(keep)
		}
		if response != nil {
			todolist.WriteResponse(w, r, response.header, response.status, response.body)
		}
	}()
	if s.cachedTodoListCurrent(ctx, store, cached) {
		keep, response = cached, cached
		return
	}
	version, err := s.todoListVersion(ctx, store)
	if err != nil {
		finish(nil)
		finish = nil
		build(w, ctx)
		return
	}
	inputs := &todoListInputs{}
	capture := &todoListCapture{parent: w, header: make(http.Header)}
	build(capture, context.WithValue(ctx, todoListInputsKey{}, inputs))
	reply := &todoListReply{version: version, inputs: inputs, status: capture.status, header: capture.header, body: capture.body.Bytes()}
	if (reply.status == 0 || reply.status == http.StatusOK) && len(reply.body) != 0 && len(reply.body) <= todoListCacheBytes &&
		!inputs.incomplete && ctx.Err() == nil {
		if after, err := s.todoListVersion(ctx, store); err == nil && version == after && inputs.currentAt(s.todoViewNow()) {
			if !key.paged {
				reply.header.Set("ETag", todolist.ETag(reply.body))
			}
			keep = reply
		}
	}
	response = reply
}
