package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Methods is a connection's RPC table. Assemble it before serving. The zero value is empty.
type Methods struct {
	handlers map[methodName]methodHandler
	sessions map[methodName]sessionHandler
	prefixes []prefixHandler
}

type prefixHandler struct {
	prefix string
	handle func(context.Context, string, json.RawMessage) (any, error)
}

type methodName string
type methodHandler func(context.Context, json.RawMessage) (any, error)
type sessionHandler func(context.Context, Admission, json.RawMessage) (any, error)

// Admission identifies the call that passed session middleware. Only the session
// dispatcher supplies it. Its zero value matches no registered method.
type Admission struct {
	lease     sessionexec.Admission
	method    methodName
	sessionID string
}

func (a Admission) Check() error { return a.lease.Check() }

// SessionID is the resolved target, including any alias or thread mapping.

func (a Admission) SessionID() string { return a.sessionID }

// Bind registers a handler that needs no session. The handler owns its dependencies.
func Bind[P, R any](t *Methods, name string, fn func(context.Context, P) (R, error)) {
	m := methodName(name)
	m.mustAllow(false, fn != nil)
	register(&t.handlers, m, func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := methodParams[P](m, raw)
		if err != nil {
			return nil, err
		}
		return fn(ctx, p)
	})
}

// BindSession registers a protected handler. It cannot be reached through Dispatch.
func BindSession[P, R any](t *Methods, name string, fn func(context.Context, Admission, P) (R, error)) {
	m := methodName(name)
	m.mustAllow(true, fn != nil)
	register(&t.sessions, m, func(ctx context.Context, a Admission, raw json.RawMessage) (any, error) {
		p, err := methodParams[P](m, raw)
		if err != nil {
			return nil, err
		}
		return fn(ctx, a, p)
	})
}

// Dispatch answers ordinary calls, leaving every protected name to the session layer.
func (t *Methods) Dispatch(ctx context.Context, name string, raw json.RawMessage) (any, error, bool) {
	h := t.handlers[methodName(name)]
	if h == nil {
		return nil, nil, false
	}
	out, err := h(ctx, raw)
	return out, err, true
}

// bindPrefix reserves a managed prefix for its dedicated dispatcher. The prefix must be one of
// reservedMethodPrefixes, non-empty and non-overlapping with a prefix already bound; assembly fails
// on any conflict. Prefixes are matched in binding order, and overlaps are forbidden, so a name can
// match at most one.
func (t *Methods) bindPrefix(prefix string, h func(context.Context, string, json.RawMessage) (any, error)) {
	m := methodName(prefix)
	if prefix == "" {
		m.reject(errUnnamedMethod)
	}
	if h == nil {
		m.reject(errNoHandler)
	}
	if !slices.Contains(reservedMethodPrefixes, prefix) {
		m.reject(errReservedPrefix)
	}
	for _, p := range t.prefixes {
		if strings.HasPrefix(p.prefix, prefix) || strings.HasPrefix(prefix, p.prefix) {
			m.reject(errPrefixOverlap)
		}
	}
	t.prefixes = append(t.prefixes, prefixHandler{prefix: prefix, handle: h})
}

// DispatchPrefix answers a name under a bound managed prefix, leaving other names to the rest of
// handleMethod. Exact ordinary entries keep precedence at the earlier Dispatch call.
func (t *Methods) DispatchPrefix(ctx context.Context, name string, raw json.RawMessage) (any, error, bool) {
	for _, p := range t.prefixes {
		if strings.HasPrefix(name, p.prefix) {
			out, err := p.handle(ctx, name, raw)
			return out, err, true
		}
	}
	return nil, nil, false
}

// methodParams decodes a call of method name's params into P. Fields P does not have are ignored, as the shared
// decode ignores them, so a newer manager's extra field never fails an older node; empty params leave P its zero
// value. A P of json.RawMessage is handed the params themselves, the same bytes, for a handler that decodes them its
// own way or clears them after reading (secret.run, model.run): a copy would leave the original uncleared.
func methodParams[P any](name methodName, raw json.RawMessage) (P, error) {
	var p P
	if same, ok := any(&p).(*json.RawMessage); ok {
		*same = raw
		return p, nil
	}
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		var zero P
		return zero, paramsError{name, err}
	}
	return p, nil
}

// A paramsError is a call whose params do not decode into its method's type. Its text is "bad <method> params", as the
// node's own handlers answer (machine.ports, node.doctor), without the decoder's words, which may quote the params; the
// decoder's error is its cause.
type paramsError struct {
	method methodName
	cause  error
}

func (e paramsError) Error() string { return "bad " + string(e.method) + " params" }
func (e paramsError) Unwrap() error { return e.cause }

func register[H any](table *map[methodName]H, name methodName, h H) {
	if _, exists := (*table)[name]; exists {
		name.reject(errRegisteredTwice)
	}
	if *table == nil {
		*table = make(map[methodName]H)
	}
	(*table)[name] = h
}

func (m methodName) reject(err error) {
	panic(fmt.Sprintf("node method %q: %s; see docs/server/architecture.md \"The node's method table\"", m, err))
}

func (m methodName) mustAllow(session, hasHandler bool) {
	if err := m.tableRefusal(session); err != nil {
		m.reject(err)
	}
	if !hasHandler {
		m.reject(errNoHandler)
	}
}

var (
	errUnnamedMethod   = errors.New("a method in the table needs a name")
	errNoHandler       = errors.New("a method in the table needs a handler")
	errRegisteredTwice = errors.New("registered twice")
	errReservedPrefix  = errors.New("reserved for a dedicated dispatcher")
	errPrefixOverlap   = errors.New("prefix overlaps an existing binding")
	errDeliveryAlias   = errors.New("delivery aliases cannot be registered")
	errSessionBound    = errors.New("bound to a session: use BindSession")
	errNotSessionBound = errors.New("not bound to a session: use Bind")
)

func (m methodName) tableRefusal(session bool) error {
	hasPrefix := func(prefix string) bool { return strings.HasPrefix(string(m), prefix) }
	switch {
	case m == "":
		return errUnnamedMethod
	case slices.Contains(deliveryAliases, m):
		return errDeliveryAlias
	case slices.ContainsFunc(reservedMethodPrefixes, hasPrefix):
		return errReservedPrefix
	case slices.Contains(sessionMethods, m) || slices.ContainsFunc(sessionMethodPrefixes, hasPrefix):
		if !session {
			return errSessionBound
		}
	case session:
		return errNotSessionBound
	}
	return nil
}

// The boundary between ordinary, protected and dedicated dispatch. server/internal/archguard/central_lists_test.go reads these
// literals, so its freeze of handleMethod's labels leaves out the same names: keep them literals or constants.
var (
	// sessionMethodPrefixes and sessionMethods are bound to a session: handleMethod runs the shared decode and the
	// session middleware before consulting the protected table.
	sessionMethodPrefixes = []string{"session.", "terminal."}
	sessionMethods        = []methodName{"assistant.send", assistantwire.DeviceAssistantAnswerAgain, assistantwire.DeviceAssistantResumeTurn, "assistant.permissions.reset", "codex.answer"}

	// deliveryAliases are rewritten by handleMethod, before the table, to the session method each delivers (session.send,
	// session.interrupt, codex.answer), with the context marked by who delivered it.
	deliveryAliases = []methodName{nodeproto.SourceSend, nodeproto.OwnerInterrupt, nodeproto.OwnerCardAnswer}

	// reservedMethodPrefixes are the namespaces handleMethod hands to a dispatcher of their own (assistantSegment,
	// backendGit, handleUpdate, taskWorkspace, or a prefix bound with bindPrefix), before the table or after it: a table
	// entry under one would never be reached, or would take the method from its dispatcher.
	reservedMethodPrefixes = []string{"agentbot.", "assistant.segment.", methodGitBackendPrefix, "node.update.", "task.workspace.", "plugin.node."}
)
