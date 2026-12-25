package assembly

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// UndeliveredPorts are the delivery, supervisor-settle and relay questions the kept owner messages ask. The exported
// alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type UndeliveredPorts = undeliveredPorts

type undeliveredPorts struct {
	AppLang                     func(ctx context.Context, lang string) i18n.Lang
	ClaimSupervisorSettleLocked func(k undelivered.KeptMessage) func(context.Context)
	Computers                   func() ports.Devices
	ConversationAvailable       func(ctx context.Context, machine string, id string) error
	ConversationDisabled        func(ctx context.Context, machine string, session string) bool
	DrainQueued                 func(machine string, id string)
	ForgetOwnerRelayLater       func(ctx context.Context, sid string, clientMsgID string)
	Hub                         func() ports.Hub
	LogicalOwnerAction          func(w http.ResponseWriter, r *http.Request, sid string, mid string, retry bool) bool
	LogicalSwitchUnderWay       func(ctx context.Context, machine string, id string) bool
	MarkSupervisorSettleKept    func(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time)
	MessageParams               func(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error)
	ReapSupervisorSettles       func(now time.Time)
	RelayLaterOwnerOutcome      func(ctx context.Context, sid string, clientMsgID string, delivered bool)
	SettleReaction              func(ctx context.Context, r assistantwire.ConversationSent)
	VoidHumanSend               func(session string, id string)
	WithOwnerRelayLater         func(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error)
}

// NewUndelivered constructs the kept owner messages on the root's narrow ports. mu is the Service's book lock, shared
// with the supervisor's settle book; a nil mu gives the component a lock of its own.
func NewUndelivered(base platform.Base, routes platform.Routes, mu *sync.Mutex, p UndeliveredPorts) *undelivered.Component {
	return undelivered.New(undeliveredHost{Base: base, Routes: routes, undeliveredPorts: p}, mu)
}

type undeliveredHost struct {
	platform.Base
	platform.Routes
	undeliveredPorts
}

var _ undelivered.Host = undeliveredHost{}

// conversationDisabledHost is undelivered's optional Health-module gate. The explicit assertion keeps this extra
// method on the assembly adapter even though undelivered.Host itself does not require it.
type conversationDisabledHost interface {
	ConversationDisabled(ctx context.Context, machine, session string) bool
}

var _ conversationDisabledHost = undeliveredHost{}

type reactionSettlerHost interface {
	SettleReaction(ctx context.Context, r assistantwire.ConversationSent)
}

var _ reactionSettlerHost = undeliveredHost{}

func (h undeliveredHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.undeliveredPorts.AppLang(ctx, lang)
}

func (h undeliveredHost) ClaimSupervisorSettleLocked(k undelivered.KeptMessage) func(context.Context) {
	return h.undeliveredPorts.ClaimSupervisorSettleLocked(k)
}

func (h undeliveredHost) Computers() ports.Devices { return h.undeliveredPorts.Computers() }

func (h undeliveredHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.undeliveredPorts.ConversationAvailable(ctx, machine, id)
}

func (h undeliveredHost) ConversationDisabled(ctx context.Context, machine string, session string) bool {
	return h.undeliveredPorts.ConversationDisabled(ctx, machine, session)
}

func (h undeliveredHost) DrainQueued(machine string, id string) {
	h.undeliveredPorts.DrainQueued(machine, id)
}

func (h undeliveredHost) ForgetOwnerRelayLater(ctx context.Context, sid string, clientMsgID string) {
	h.undeliveredPorts.ForgetOwnerRelayLater(ctx, sid, clientMsgID)
}

func (h undeliveredHost) Hub() ports.Hub { return h.undeliveredPorts.Hub() }

func (h undeliveredHost) LogicalOwnerAction(w http.ResponseWriter, r *http.Request, sid string, mid string, retry bool) bool {
	return h.undeliveredPorts.LogicalOwnerAction(w, r, sid, mid, retry)
}

func (h undeliveredHost) LogicalSwitchUnderWay(ctx context.Context, machine string, id string) bool {
	return h.undeliveredPorts.LogicalSwitchUnderWay(ctx, machine, id)
}

func (h undeliveredHost) MarkSupervisorSettleKept(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time) {
	h.undeliveredPorts.MarkSupervisorSettleKept(r, clientMsgID, keepBy)
}

func (h undeliveredHost) MessageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error) {
	return h.undeliveredPorts.MessageParams(ctx, p, owner)
}

func (h undeliveredHost) ReapSupervisorSettles(now time.Time) {
	h.undeliveredPorts.ReapSupervisorSettles(now)
}

func (h undeliveredHost) RelayLaterOwnerOutcome(ctx context.Context, sid string, clientMsgID string, delivered bool) {
	h.undeliveredPorts.RelayLaterOwnerOutcome(ctx, sid, clientMsgID, delivered)
}

func (h undeliveredHost) SettleReaction(ctx context.Context, r assistantwire.ConversationSent) {
	if h.undeliveredPorts.SettleReaction != nil {
		h.undeliveredPorts.SettleReaction(ctx, r)
	}
}

func (h undeliveredHost) VoidHumanSend(session string, id string) {
	h.undeliveredPorts.VoidHumanSend(session, id)
}

func (h undeliveredHost) WithOwnerRelayLater(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	return h.undeliveredPorts.WithOwnerRelayLater(ctx, machine, sid, clientMsgID, p, allowNewCarry)
}

// RegisterUndelivered registers the retry, delete and stop-and-send routes and the delivery loop through the kernel.
func RegisterUndelivered(reg *seam.Registry, component *undelivered.Component) {
	reg.Register(undeliveredModule{component: component})
}

type undeliveredModule struct{ component *undelivered.Component }

func (m undeliveredModule) Name() seam.ModuleName { return seam.NewModuleName("undelivered") }

func (m undeliveredModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Loop(seam.NewLoopName("undelivered"), m.component.Loop)
}
