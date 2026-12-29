// Package kbtools is the assistant's tools on its own knowledge base (prompts/mcp/kb): kb_search, kb_list, kb_get and
// kb_update, their arguments, their rules and what the model reads of them. The knowledge base itself is the knowledge
// component's (internal/assistant/knowledge); this package only reads and writes it the way the tools do. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through Tool. The component holds no state, so
// the root makes it at each call.
//
//persona:layer application
package kbtools

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// Host is what the kb tools take from the rest of the assistant (docs/server/architecture.md "The assistant root
// package"): the platform.Base methods they use (Lang, Location), named here rather than embedding the whole base, the
// open knowledge base, who is reading, the check of what a kb_update writes, what a meeting's minutes and a day's recap
// led to, and kb_list's rank of an entry. The root's tools_apps.go implements it (kbToolsHost).
type Host interface {
	// Lang is the user's language (platform.Base's).
	Lang(ctx context.Context) i18n.Lang
	// Location is the user's time zone, else this machine's (platform.Base's).
	Location(ctx context.Context) *time.Location

	// Knowledge is the knowledge base, open now; an error when it is off or cannot be opened.
	Knowledge(ctx context.Context) (*kb.Engine, error)
	// OutwardReader is whether ctx is that of a tool call from a conversation that writes to other people, which reads
	// no sensitive document and no private part of a profile.
	OutwardReader(ctx context.Context) bool
	// CheckWrite is the conversation's check of the words kb_update args write; nil when they may be written, or when
	// the conversation has no check.
	CheckWrite(ctx context.Context, args json.RawMessage) error
	// MinutesActionLines is what kb_get adds to minutes m of recording id: each action item with what became of it.
	MinutesActionLines(ctx context.Context, id string, m *kb.Minutes) string
	// RecapActionLines is what kb_get adds to recap rc of day recording id: each suggested to-do with what became of it.
	RecapActionLines(ctx context.Context, id string, rc *kb.DayRecap) string
	// ListRank is how kb_list shows an entry's importance and relevance, between brackets.
	ListRank(importance string, relevance int) string
}

// Option configures explicit collaborator ports on a Component.
type Option func(*Component)

// WithCallerAuthority wires the caller-authority fact reader used by retire_memory authorization.
func WithCallerAuthority(authority CallerAuthority) Option {
	return func(c *Component) { c.callerAuthority = authority }
}

// WithLogger wires the assistant root's log sink for automatic-injection
// reason lines. Without it those lines fall back to the standard logger.
func WithLogger(logf func(string, ...any)) Option {
	return func(c *Component) { c.logf = logf }
}

// Component is the kb tools on a Host. It holds no state.
type Component struct {
	host            Host
	syncSource      syncReader
	memorySource    any
	callerAuthority CallerAuthority
	logf            func(string, ...any)
}

// New is the kb tools on h with any explicit collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
