package sessionexec

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Admission retains the original fence key even when dispatch resolves a
// terminal or app-server alias to a different target.
type Admission struct {
	connection *Binding[context.Context]
	routes     *Routes
	session    string
	route      proto.SessionRouteRef
	epoch      proto.SessionRouteEpoch
}

func (f *Routes) Admit(id string, route proto.SessionRouteRef, epoch proto.SessionRouteEpoch) (Admission, error) {
	a := Admission{routes: f, session: id, route: route, epoch: epoch}
	if err := a.Check(); err != nil {
		return Admission{}, err
	}
	return a, nil
}

// On binds an operation to one logical connection. Standalone callers can
// use the route lease alone.
func (a Admission) On(b *Binding[context.Context]) Admission { a.connection = b; return a }

// Check is also used at the commit boundary after waiting for an adapter.
func (a Admission) Check() error {
	if b := a.connection; b != nil && (!b.Current() || b.Value().Err() != nil) {
		return context.Canceled
	}
	if a.epoch == "" {
		return nil
	}
	return a.routes.check(a.session, a.route, a.epoch)
}

func StaleRoute(got, current proto.SessionRouteEpoch, route proto.SessionRouteRef) error {
	data := struct {
		Delivered string                  `json:"delivered"`
		Epoch     proto.SessionRouteEpoch `json:"route_epoch,omitempty"`
		Current   proto.SessionRouteEpoch `json:"current_epoch,omitempty"`
		Route     *proto.SessionRouteRef  `json:"route,omitempty"`
	}{Delivered: DeliveredNone, Epoch: got, Current: current}
	if route.Valid() {
		data.Route = &route
	}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: proto.CodeStaleRoute, Message: "session route lease epoch is stale", Data: b}
}

type routeFenceEntry struct {
	prefix string
	seq    uint64
	route  proto.SessionRouteRef
	closed bool // lease ended (dropped to single-route); no write carrying <= seq may proceed
}

func (e routeFenceEntry) epoch() proto.SessionRouteEpoch {
	if e.prefix == "" || e.seq == 0 {
		return ""
	}
	return proto.SessionRouteEpoch(fmt.Sprintf("%s:%d", e.prefix, e.seq))
}

// Routes tracks the active manager process prefix and per-session high-water route lease epochs on the node
// so delayed writes carrying a stale epoch are refused with stale_route and delivered:"none" before dispatch (#12604).
type Routes struct {
	mu            sync.Mutex
	activePrefix  string
	retiredPrefix map[string]struct{}
	sessions      map[string]routeFenceEntry
}

func parseRouteEpoch(raw proto.SessionRouteEpoch) (prefix string, seq uint64, ok bool) {
	s := string(raw)
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || i == len(s)-1 {
		return "", 0, false
	}
	prefix = s[:i]
	v, err := strconv.ParseUint(s[i+1:], 10, 64)
	if err != nil || v == 0 {
		return "", 0, false
	}
	return prefix, v, true
}

func (f *Routes) NotePrefix(prefix string) {
	if prefix == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.activePrefix != "" && f.activePrefix != prefix {
		if f.retiredPrefix == nil {
			f.retiredPrefix = map[string]struct{}{}
		}
		f.retiredPrefix[f.activePrefix] = struct{}{}
	}
	f.activePrefix = prefix
}

func (f *Routes) Advance(sessionID string, route proto.SessionRouteRef, epoch proto.SessionRouteEpoch) {
	prefix, seq, ok := parseRouteEpoch(epoch)
	if !ok || sessionID == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.activePrefix != "" && prefix != f.activePrefix {
		return
	}
	if _, retired := f.retiredPrefix[prefix]; retired {
		return
	}
	if f.sessions == nil {
		f.sessions = map[string]routeFenceEntry{}
	}
	if cur, exists := f.sessions[sessionID]; exists && cur.prefix == prefix && seq <= cur.seq {
		return
	} else if exists && cur.prefix != prefix {
		if f.retiredPrefix == nil {
			f.retiredPrefix = map[string]struct{}{}
		}
		f.retiredPrefix[cur.prefix] = struct{}{}
	}
	f.sessions[sessionID] = routeFenceEntry{
		prefix: prefix,
		seq:    seq,
		route:  route,
		closed: !route.Valid(),
	}
}

func (f *Routes) check(sessionID string, route proto.SessionRouteRef, epoch proto.SessionRouteEpoch) error {
	prefix, seq, ok := parseRouteEpoch(epoch)
	if !ok {
		return StaleRoute(epoch, "", route)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	cur, exists := f.sessions[sessionID]
	if f.activePrefix != "" && prefix != f.activePrefix {
		return StaleRoute(epoch, cur.epoch(), route)
	}
	if _, retired := f.retiredPrefix[prefix]; retired {
		return StaleRoute(epoch, cur.epoch(), route)
	}
	if sessionID == "" {
		return nil
	}
	if exists {
		if cur.prefix == prefix {
			switch {
			case seq < cur.seq:
				return StaleRoute(epoch, cur.epoch(), route)
			case seq == cur.seq:
				if cur.closed || (cur.route.Valid() && route.Valid() && cur.route != route) {
					return StaleRoute(epoch, cur.epoch(), route)
				}
				return nil
			}
		} else {
			if f.retiredPrefix == nil {
				f.retiredPrefix = map[string]struct{}{}
			}
			f.retiredPrefix[cur.prefix] = struct{}{}
		}
	}
	if f.sessions == nil {
		f.sessions = map[string]routeFenceEntry{}
	}
	f.sessions[sessionID] = routeFenceEntry{
		prefix: prefix,
		seq:    seq,
		route:  route,
	}
	return nil
}
