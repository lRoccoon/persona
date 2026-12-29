package assistant

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The unified inbox (docs/assistant/inbox.md) is the manager's: Feishu messages, mail and the connectors' threads in one list,
// one row per "thing" — the new messages in a chat, a mail thread — not per message and not per chat. The hub reads
// the sources when a round is due and hands what it read over (InboxCollected); the inbox keeps the items in Postgres
// (table inbox_items, only it reads and writes it) with their AI triage (inbox_triage.go) and whether the user has
// dealt with them, answers the /api/v1/inbox… routes the hub relays, and tells the apps {"type":"inbox"} (through the
// hub, assistantwire.EventInboxChanged) when the list changes.

const (
	inboxWindow = 7 * 24 * time.Hour // older unread chats / mail are history, not inbox
	inboxText   = 600                // characters of one message kept for triage
)

// Item kinds; mail's is package record's.
const (
	KindDM      = "dm"      // a person wrote to me
	KindMention = "mention" // @me / @all in a group
	KindGroup   = "group"   // new messages in a group I follow (not muted)
	KindBot     = "bot"     // a bot or app chat
)

const TierNoise = record.TierNoise // "Noise"; the other triage tiers are package record's (inbox_triage.go)

// InboxTranslation is one translated field of an inbox item, in the wire's shape.
type InboxTranslation = assistantwire.InboxTranslation

type InboxLark = assistantwire.InboxLark

// Values of InboxLark.ThreadKind.
const (
	LarkThreadTopic  = "topic"
	LarkThreadThread = "thread"
)

// MailAddress is a mail's sender or recipient.
type MailAddress = assistantwire.MailAddress

// ownCopy is a copy of *p of its own; nil for nil.
func ownCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// inboxBook is the Inbox's items with what the flows around them keep. The items, their lock, the saves and the user's
// rules are the ledger's; what is declared here is guarded as each field says ("under mu" is the ledger's hold), and
// leaves with the flow that uses it (#43790).
type inboxBook struct {
	*ledger.Book
	timings               inboxreconcile.Sessions
	larkAccount           atomic.Int64    // lark.account (InboxConfig.LarkAccount); zero is primary account 1
	scopes                inboxScopeCache // the extensions' scopes and what each covers, as last read (inbox_scope.go)
	triaging              sync.Mutex      // one triage pass at a time (inbox_triage.go)
	titling               sync.WaitGroup  // merged rows' titles being written (inbox_merge_title.go; tests wait for it)
	handing               sync.Mutex      // one judge / agent pass at a time (inbox_agent.go)
	handAgain             atomic.Bool     // a pass is asked for: the goroutine holding handing runs it (handInbox)
	passHook, trHook      func()          // tests: pass start; translation pause before commit
	waitHook              func()          // tests: replaces the poll sleep while suggestFrom waits for startup
	workbenchDraftHook    func()          // tests: runs after Workbench generation and before its card item is reloaded
	onDemandDraftSaveHook func()          // tests: runs after an on-demand draft save attempt, before its failure tombstone
	translating           sync.Mutex      // one translation pass at a time (inbox_collect.go)
	replies               sync.Map        // item id -> *inboxReply: replies to one item, one at a time (inbox_triage.go)
	handingOff            sync.Map        // item id -> *sync.Mutex: hand-offs of one item, one at a time (inbox_handoff.go)
	botHandoff            sync.Mutex      // one pass forwarding explicit owner bot mentions to the main conversation
	telling               sync.Map        // item id -> *sync.Mutex: deliveries to one item's conversation, one at a time (deliverNotes)
	watchWakes            sync.Map        // session id -> externalWatchWakeMark: active same-chat or dedicated external watch wake (inbox_external_watch.go)
	foldering             sync.Mutex      // one folder pass at a time
	cardSends             cardLocks       // a message card's id → the lock its "Send" holds (sendFromCard)
	// translation is the translation component (internal/assistant/inboxtranslate), with the translations made and the
	// replies being translated: inboxtranslate() reads it and makes it at its first use (inbox_hub.go).
	translation atomic.Pointer[inboxtranslate.Component]

	// What the rounds and the hub's settings said of the sources (under srcMu, which is taken after mu when both
	// are): the plugins' connectors (their new items are triaged before they enter; InboxConfig.Extensions names them
	// from the start), the built-in ones a round read, how they describe their kinds, every connector's name.
	srcMu      sync.RWMutex
	extensions map[string]bool
	builtin    map[string]bool
	kinds      map[string]string // "<connector>/<kind>" → words
	names      map[string]string
	vias       map[string]inboxVia // a subscription's, by its id (#6222)

	// admitting is one triage of a round's new plugin items at a time (admitInbox): a round meanwhile does not start
	// them again.
	admitting sync.Mutex
	recon     entityReconCtx       // the running round's, under mu
	held      map[string]inboxHeld // by source: the new items its last collection held back (inbox_admit.go)
	// readErrs: the sources the last round could not read, by id, as a short code (assistantwire.ReadFailed…): the
	// apps say which one is behind (InboxTriage.Sources). mailReadErrs: the same of the mail accounts the last mail
	// round could not read, by account id, after the transient-failure grace rounds. Memory only.
	readErrs         map[string]string
	mailReadErrs     map[string]assistantwire.InboxMailFailed
	mailReadFailures map[string]int // consecutive failed mail rounds, capped at mailNoticeFailures
	grouping         inboxGrouping  // the batches being related to events (inbox_group.go)
	// mailAsked: when the mail of an open mail item off its account's page was last looked up (inbox_mail_off_page.go),
	// by item id, under mu: the lookups take the longest unasked first. Memory only.
	mailAsked map[string]time.Time
	// retriaged: the stale "Needs you" items sorted again this run (retriageStale), tried once each. settling: one
	// handled-elsewhere pass at a time; settleAsked: when each item was last looked at by one (inbox_settle.go). Memory
	// only, under mu.
	retriaged     map[string]bool
	settling      sync.Mutex
	settleAsked   map[string]time.Time
	settleSeen    map[string]string // the newest later position the settle model said "open" to, by item
	settleNoGroup map[string]bool   // connector ids known to lack group.tool / messages_around support
	settleGrouped map[string]bool   // connector ids last seen with Group capability enabled
	settlePass    time.Time         // when the last handled-elsewhere pass started
	// pace: when the triage model may be asked again (triagepace): cooldowns, the rule-tiered retries, failed asks.
	pace triagepace.Book
	// mailBaselines: by mail folder key, the baseline, UIDVALIDITY and generation (inbox_mail.go mailBaseline),
	// stored (inboxMailBaselinesKey) when dirty. Under mu.
	mailBaselines      map[string]uint32
	mailBaselinesDirty bool

	cfgMu    sync.Mutex
	cfg      assistantwire.InboxConfig // the hub's (InboxConfigMethod), as last read
	cfgAt    time.Time
	cfgEpoch uint64 // Only a settings notification fences an outstanding fresh read.

	taskLinkCache taskapp.InboxTaskLinkCache // parsed item references for task routing, under mu

	// Scoped routing receives source arrivals under mu and wakes the outbox worker after persistence.
	externalCapture bool
	externalTriage  externalInboxTriager
	externalWake    chan struct{}

	// Deterministic PR/Issue to-do auto-forwarding state (inbox_forward.go).
	forwarding         sync.Mutex
	forwardAgain       atomic.Bool
	forwardStoreMu     sync.Mutex // serializes ledger DB load and save (lock order: forwardStoreMu -> forwardMu)
	forwardMu          sync.Mutex
	forwardLoaded      bool
	forwardGen         uint64
	forwardLedger      map[string]inboxTodoForwardRecord
	forwardPending     map[string]inboxTodoForwardRecord
	forwardInFlight    map[string]bool
	taskTerm           taskapp.TerminalQueue
	debounceWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when chat debounce elapses
	autoStartWake      inboxautoagent.WakeAlarm         // single coalesced timer waking checkInboxAutoAgents for sub-minute delays
	deliveryWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when deliveryAfter backoff elapses
	activeChats        inboxautoagent.ActiveChatTracker // recent owner direct replies per chat for active-chat cooldown
	hardBrakes         inboxautoagent.HardBrakeQueue    // post-commit interrupt / auto-agent stop queue & approval suppression
	sessionReuses      inboxautoagent.ChatSessionReuseTracker
	draftAgentStarting inboxcontext.DraftAgentTracker
}

// inboxVia is what the last round said a subscription reads (the connector's id and the source's name), for the AI
// twin, and the knowledge-base chat of each of its rows' threads while its knowledge base is on (#6222). Memory only:
// every round says it again before any item of it is handled.
type inboxVia struct {
	connector, source string
	chats             map[string]string
}

// assemble gives the book its ledger and its empty records, once: a second module of the same Service keeps them.
func (b *inboxBook) assemble(host inboxHost) {
	if b.Book != nil {
		return
	}
	b.Book = ledger.New(host, host, host, &b.hardBrakes, new(taskapp.MainHandoffTitleState), host, host)
	b.Book.SetThreadTargets(host)
	b.externalWake = make(chan struct{}, 1)
	b.extensions, b.builtin, b.kinds, b.names = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]string{}
	b.vias = map[string]inboxVia{}
	b.retriaged, b.settleAsked, b.settleSeen = map[string]bool{}, map[string]time.Time{}, map[string]string{}
	b.settleNoGroup, b.settleGrouped = map[string]bool{}, map[string]bool{}
}

// forgotten clears what the flows keep of an item the ledger dropped; the ledger holds the items.
func (b *inboxBook) forgotten(id string) {
	b.draftAgentStarting.Drop(id)
	b.replies.Delete(id)
	b.telling.Delete(id)
	b.handingOff.Delete(id)
	b.pace.Forget(id)
}

// fromExtension says whether a connector (an item's source) is a plugin's, as the rounds said: its new items are
// triaged before they enter (inbox_admit.go).
func (b *inboxBook) fromExtension(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.extensions[source]
}

// builtinSource says whether a connector is one of the hub's own, as a round said. A connector's item from a source
// neither a round nor the settings named (the manager just started) has no fallback tier: never noise by default.
func (b *inboxBook) builtinSource(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.builtin[source] && !b.extensions[source]
}

// knowExtensions takes the plugins' connectors the hub's settings name (InboxConfig.Extensions).
func (b *inboxBook) knowExtensions(ids []string) {
	b.srcMu.Lock()
	defer b.srcMu.Unlock()
	for _, id := range ids {
		b.extensions[id] = true
	}
}

// kindWords is how a plugin's connector describes one of its kinds of things ("" when it does not).
func (b *inboxBook) kindWords(source, kind string) string {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.kinds[source+"/"+kind]
}

// byRules is an item's reason when its rules, not the model, filed it.
func (b *inboxBook) byRules() string { return i18n.T(b.UserLang(), "assistant-inbox.by_rules") }

// sourceName is an inbox source for people: Lark (Feishu), mail, a connector's name as the hub last said it.
func (b *inboxBook) sourceName(source string) string {
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	return inboxcontext.CleanSourceName(b.UserLang(), source, name)
}

// ---- helpers ----

// Hold new candidates until the route is known. Only plugin items need model
// admission. An urgent signal must be visible even during a slow route lookup.
func (b *inboxBook) add(from string, it *InboxItem) {
	if r := b.Held().Round(); r != nil && !it.Urgent {
		if r.Scoped() || !b.fromExtension(from) {
			from = ""
		}
		if from != "" || it.CheckingRoute() {
			r.Stage(it, from)
			return
		}
	}
	b.Publish(it.ID, it)
}

// What the Inbox tells a scheduled briefing's preflight (schedule_briefing_preflight.go) and web_publish origin checks,
// read under the book's own lock so callers outside the Inbox never reach s.inbox directly.

// inboxBookLoaded says whether what the database keeps has been read into the Inbox yet.
func (s *Service) inboxBookLoaded() bool { return s.inbox.Loaded() }

// followingInboxItems returns deep copies of open inbox matters waiting on follow-up without mutating state.
func (s *Service) followingInboxItems(ctx context.Context) []InboxItem {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	return s.inbox.FollowingItems()
}

// inboxSessionLinked reports whether (machine, session) is linked to any Inbox item; fails closed on error.
func (s *Service) inboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error) {
	if session == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	return s.inbox.SessionLinked(machine, session, assistant), nil
}

// What the rest of the assistant asks the Inbox. TestInboxBookStaysInTheInbox keeps its book out of their files.

// inboxChatTitle is the best known title of a chat from its items, "" when none has one.
func (s *Service) inboxChatTitle(feed string) string { return s.inbox.ChatTitle(feed) }

// inboxOriginAgentCopies are copies of the loaded items bound to Agent sessions, by session.
func (s *Service) inboxOriginAgentCopies() map[string]*InboxItem { return s.inbox.OriginAgentCopies() }

// inboxItemCopy is a copy of the item id from memory.
func (s *Service) inboxItemCopy(id string) (InboxItem, bool) { return s.inbox.ItemCopy(id) }

// inboxItemHandled says whether the item was dealt with, or is gone.
func (s *Service) inboxItemHandled(id string) bool { return s.inbox.ItemHandled(id) }

// inboxHasBriefingUpdates says whether an open item needs action or changed since since.
func (s *Service) inboxHasBriefingUpdates(since time.Time) bool {
	return s.inbox.HasBriefingUpdates(since)
}

// inboxSessionOwnership says how a session the Inbox started relates to the loaded items.
func (s *Service) inboxSessionOwnership(machine, sid, ref string) (hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) {
	return s.inbox.SessionOwnership(machine, sid, ref)
}

// addInboxMute mutes what m names and files what it covers.
func (s *Service) addInboxMute(ctx context.Context, m InboxMute) (InboxMute, int, error) {
	return s.inbox.AddMute(ctx, m)
}

// inboxLastMessage is what the item's newest message is called, "" for one the inbox does not have.
func (s *Service) inboxLastMessage(id string) string { return s.inbox.LastMessage(id) }
