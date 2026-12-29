package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// This file holds the Antigravity pane conversation/history/watch algorithm
// extracted from the node kernel. The node package owns every state table and
// lock (reports, cleared conversations, bindings, watch registrations, tool
// views and peers); paneFSMDeps binds those root helpers and live fields as
// closures so the moved bodies keep their exact lock order and disk probes.
// The execution-domain typed-payload rule keeps untyped maps out of this
// package: the node shim assembles the wire maps through WrapPage and
// NotifySessionItems.

const (
	paneAgent        = "agy"
	paneCodeNotFound = "not_found" // mirrors the node root's codeNotFound wire code
)

// paneFSMDeps supplies node-local state and helpers the pane state machine
// needs. Every field is bound by the node shim; the core never imports the
// node root package.
type paneFSMDeps struct {
	// Conversation resolves the active parent conversation (n.agyConversation).
	Conversation func(id, pane string) string
	// Look and Settle are the two ends of a look at a pane's reports: what they mean is read on disk in between.
	Look   func(id, pane string) (look panes.AgyLook, known string, ok bool)
	Settle func(id, pane string, look panes.AgyLook, next panes.AgyBinding) panes.AgySettled
	// ReconcileReports runs the off-lock panebind reconciliation via the
	// node's environment (subagent disk probes, brain opener).
	ReconcileReports func(rep panebind.RawReports, bound panebind.Binding, cleared map[string]bool) (panebind.Binding, string, bool)

	// RootFor maps a conversation to its brain root directory.
	RootFor func(conversation string) string
	// Brain opens a conversation's brain directory.
	Brain func(dir, conversation string) (*os.Root, error)
	// Read performs the striped, cached transcript read.
	Read func(root *os.Root, key, conversation string, previous *agytranscript.PaneFiles) (agytranscript.AgyHistory, *agytranscript.PaneFiles, error)
	// StepsHistory builds the empty steps-context history used before a read.
	StepsHistory func(conversation string) agytranscript.AgyHistory

	// EchoItems tags transcript items with pending echo matches.
	EchoItems func(id string, items []proto.Item) []proto.Item

	// BaselineFor/BaselineRecord keep the watch step-hash baseline LRU with
	// its original check-and-update locking inside the node closure.
	BaselineFor    func(id string) (history string, hashes map[int][32]byte, fromWatch, ok bool)
	BaselineRecord func(id, history string, hashes map[int][32]byte, fromWatch bool)

	// Peer is the connected hub peer, or nil when none is attached.
	Peer func() paneNotifier
	// NotifySessionItems assembles and sends one session.items span payload.
	NotifySessionItems func(ctx context.Context, id string, items []proto.Item, span transcript.Span) error
	// AttachUses/AttachUsesLazy attach out-of-band tool views onto pages and
	// watch pushes through the node's tool-view tracker.
	AttachUses     func(id string, items []proto.Item, allowBind bool, uses map[string]proto.Item) bool
	AttachUsesLazy func(id string, items []proto.Item, allowBind bool, uses func() map[string]proto.Item) bool
	// ItemSize sizes an item for the inline-bind and bounded-turn heuristics.
	ItemSize func(it proto.Item) int

	// WatchAgy registers a session.watch (the node owns the watch registry).
	WatchAgy func(ctx context.Context, id, pane, fixedConv string, since int, clientHistory string)
	// OKResult wraps the generic RPC ok result.
	OKResult func(err error) any

	// MediaImage reads an item's media from the brain root.
	MediaImage func(media agytranscript.AgyMedia, root *os.Root) (*proto.Image, error)
	// ReadVisualization reads a visualization file through the node's gate.
	ReadVisualization func(agyRoot, conversation, path string) (string, error)
	// ReadFile/ReadToolOutput read and project tool output files.
	ReadFile        func(root *os.Root, path string) ([]byte, error)
	ToolOutput      func(text string) string
	ServeNavigation func(ctx context.Context, h agytranscript.AgyHistory, method string, raw json.RawMessage) (any, error)
	// WrapPage assembles the untyped map payload for a history page in root.
	WrapPage func(page panePage) any

	// Parent-subagent cache and extraction, bound because the extraction lives
	// with the node's agysubagent adapter and root parser.
	ParentSubsGet          func(key string) (paneParentSubagentInfo, bool)
	ParentSubsPut          func(key string, info paneParentSubagentInfo)
	ExtractParentSubagents func(root *os.Root, raw []byte, parent string) (bool, map[string]bool)
	ValidUUID              func(value string) bool
	SameFile               func(a, b os.FileInfo) bool
}

// PaneFSMDeps is the exported alias the node shim uses to name the port.
type PaneFSMDeps = paneFSMDeps

// panePage is the typed result of an agy history page before the node wraps
// it in a span payload (untyped maps stay in the node root package). Result
// carries the user-input index replies, which are returned verbatim.
type panePage struct {
	Result    any
	Items     []proto.Item
	Span      transcript.Span
	Continues bool
	More      *bool
	HasMore   *bool
	MoreAfter *bool
}

// PanePage aliases the typed history-page result.
type PanePage = panePage

// panePageParams carries the session.items parameters the history pager reads.
type panePageParams struct {
	ItemID            string   `json:"item_id"`
	History           string   `json:"history,omitempty"`
	SinceSeq          int      `json:"since_seq"`
	BeforeSeq         int      `json:"before_seq"`
	AfterSeq          *int     `json:"after_seq"`
	Limit             int      `json:"limit"`
	Turns             int      `json:"turns"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs    []string `json:"starred_item_ids,omitempty"`
	FoldWork          bool     `json:"fold_work"`
}

// PanePageParams aliases the history pager request parameters; the node root
// keeps the same name via its own alias and the identical JSON tags.
type PanePageParams = panePageParams

// paneWatchState is the per-watch mutable agy state the node keeps in its
// unexported agyWatch record. The poll copies it in and writes it back.
type paneWatchState struct {
	Pane          string
	FixedConv     string
	ClientHistory string
	Since         int
	History       string
	Conversation  string
	File          *agytranscript.PaneFiles
	StepHashes    map[int][32]byte
}

// PaneWatchState aliases the watch state record.
type PaneWatchState = paneWatchState

// paneEchoBase is the resolved transcript position before a send is typed.
type paneEchoBase struct {
	Seq     int
	History string
}

// PaneEchoBase aliases the echo-base result.
type PaneEchoBase = paneEchoBase

// paneParentSubagentInfo is the cached parent-to-subagent detection result.
type paneParentSubagentInfo struct {
	File      os.FileInfo
	Path      string
	HasInvoke bool
	Children  map[string]bool
}

// PaneParentSubagentInfo aliases the cached subagent info record.
type PaneParentSubagentInfo = paneParentSubagentInfo

// paneNotifier is the subset of the hub peer the watch pushes through.
type paneNotifier interface {
	NotifyContext(ctx context.Context, method string, params any) error
}

// PaneNotifier aliases the notifier port for the node adapter.
type PaneNotifier = paneNotifier

// PaneNotice is a pane's history while its conversation is not known: one
// notice, in the node's own language like its other lines (one watch serves
// every client of the session); the hub says it in each client's
// (transcript_text.go).
func PaneNotice(id string) agytranscript.AgyHistory {
	return *agytranscript.NewAgyHistory().SetToken("agy-pane:" + id).SetSeq(1).SetItems([]proto.Item{{
		ID: "agy#0", Seq: 1, Role: "system", Kind: "notice", Text: i18n.T(i18n.Default, "node-engine.agy_pane_integration"), TS: time.Now().UTC(),
	}})
}

// PaneLightItems strips heavy fields from items for wire pages.
func PaneLightItems(items []proto.Item) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		out = append(out, transcript.LightItem(it))
	}
	return out
}

// PaneCopyStepHashes keeps only hashes at or below maxSeq.
func PaneCopyStepHashes(src map[int][32]byte, maxSeq int) map[int][32]byte {
	if len(src) == 0 {
		return nil
	}
	hashes := make(map[int][32]byte, len(src))
	for seq, sum := range src {
		if seq <= maxSeq {
			hashes[seq] = sum
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	return hashes
}

// PaneHistoryWithOutputFullSizes fills in a tool result's full output size
// from the brain's output.txt files when the transcript did not carry it.
func PaneHistoryWithOutputFullSizes(h agytranscript.AgyHistory, root *os.Root, items []proto.Item) {
	if root == nil || len(h.Outputs()) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != proto.KindToolResult {
			continue
		}
		step, ok := h.Outputs()[it.ID]
		if !ok {
			continue
		}
		path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
		if info, err := root.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if size := int(info.Size()); size > it.FullSize {
				it.FullSize = size
			}
		}
	}
}

// PaneHistoryAfter returns the page after since, capped to whole native steps.
func PaneHistoryAfter(h agytranscript.AgyHistory, since int) (items []proto.Item, span transcript.Span, more bool) {
	items = h.Items()[panebind.After(h.Items(), since):]
	span = transcript.Span{History: h.Token(), From: since, To: max(since, h.Seq())}
	if len(items) > 500 {
		// Keep every item from the same native step on the same page.
		end := panebind.After(items, items[499].Seq)
		more = end < len(items)
		items = items[:end]
		if more {
			span.To = items[end-1].Seq
		}
	}
	return PaneLightItems(items), span, more
}

// PaneHistoryToolUses maps tool use ids to their items for lazy view attach.
func PaneHistoryToolUses(h agytranscript.AgyHistory) map[string]proto.Item {
	var uses map[string]proto.Item
	for _, it := range h.Items() {
		if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
			if uses == nil {
				uses = map[string]proto.Item{}
			}
			uses[it.ToolUseID] = it
		}
	}
	return uses
}

// PaneHistoryPage runs the session.items pager for an agy history. The node
// shim assembles the returned typed page into its untyped wire payload.
func PaneHistoryPage(d paneFSMDeps, h agytranscript.AgyHistory, root *os.Root, p panePageParams, id string) panePage {
	if p.UserInputs {
		items := h.Items()
		if p.BeforeSeq > 0 {
			items = items[:panebind.Index(items, p.BeforeSeq)]
		}
		if p.Highlights {
			inputs := transcript.UserInputPositionsWithHighlights(items, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs)
			return panePage{Result: proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}}
		}
		if p.MetaOnly {
			var compact transcript.CompactInputIndex
			compact.Add(items)
			return panePage{Result: compact.Index(h.Token())}
		}
		inputs := transcript.UserInputPositions(items)
		return panePage{Result: proto.UserInputIndex{History: h.Token(), Inputs: inputs, Total: len(inputs)}}
	}
	items := h.Items()
	if p.ThroughSeq > 0 {
		from, to := panebind.Index(items, p.FromSeq), panebind.After(items, p.ThroughSeq)
		items = items[min(from, to):to]
		more := false
		if len(items) > 1000 {
			end := panebind.After(items, items[999].Seq)
			more = end < len(items)
			items = items[:end]
		}
		light := PaneLightItems(items)
		PaneHistoryWithOutputFullSizes(h, root, light)
		d.AttachUses(id, light, false, nil)
		spanFrom := max(0, p.FromSeq-1)
		spanTo := min(h.Seq(), p.ThroughSeq)
		if more && len(items) > 0 {
			spanTo = items[len(items)-1].Seq
		} else if len(items) > 0 {
			spanTo = max(spanTo, items[len(items)-1].Seq)
		}
		if spanTo < spanFrom {
			spanFrom = spanTo
		}
		span := transcript.Span{History: h.Token(), From: spanFrom, To: spanTo}
		morePtr := more
		return panePage{Items: light, Span: span, Continues: true, More: &morePtr}
	}
	if p.AfterSeq != nil {
		page, span, more := PaneHistoryAfter(h, *p.AfterSeq)
		PaneHistoryWithOutputFullSizes(h, root, page)
		d.AttachUsesLazy(id, page, true, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
		hasMore := false
		moreAfter := more
		return panePage{Items: page, Span: span, Continues: true, HasMore: &hasMore, MoreAfter: &moreAfter}
	}
	span := transcript.Span{History: h.Token(), To: h.Seq()}
	if p.BeforeSeq > 0 {
		items = items[:panebind.Index(items, p.BeforeSeq)]
		span.To = 0
		if len(items) > 0 {
			span.To = items[len(items)-1].Seq
		}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 80
	}
	start := max(0, len(items)-min(limit, 500))
	if p.Turns > 0 {
		turns := min(p.Turns, 10)
		start = max(0, len(items)-2000)
		lastSeq := -1
		for i := len(items) - 1; i >= start; i-- {
			if panebind.UserInput(items[i]) && items[i].Seq != lastSeq {
				lastSeq = items[i].Seq
				turns--
				if turns == 0 {
					start = i
					break
				}
			}
		}
	}
	if start > 0 {
		start = panebind.Index(items, items[start].Seq)
	}
	items = PaneLightItems(items[start:])
	PaneHistoryWithOutputFullSizes(h, root, items)
	d.AttachUsesLazy(id, items, p.BeforeSeq == 0, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
	if p.FoldWork && p.BeforeSeq == 0 {
		items = transcript.FoldWorkLatest(items)
	} else if p.FoldWork {
		items = transcript.FoldWork(items)
	}
	hasMore := start > 0
	return panePage{Items: items, Span: span, HasMore: &hasMore}
}

// PaneResolveEchoBase resolves the current agy pane transcript sequence
// before a send is typed so echo matching only claims USER_INPUT records
// written after this send.
func PaneResolveEchoBase(d paneFSMDeps, id, pane string) paneEchoBase {
	conversation := d.Conversation(id, pane)
	if conversation == "" {
		return paneEchoBase{}
	}
	if d.Conversation(id, pane) != conversation {
		return paneEchoBase{}
	}
	dir := d.RootFor(conversation)
	root, err := d.Brain(dir, conversation)
	if err != nil {
		return paneEchoBase{}
	}
	defer root.Close()
	h, _, err := d.Read(root, filepath.Join(dir, conversation), conversation, nil)
	if err != nil {
		return paneEchoBase{}
	}
	return paneEchoBase{Seq: h.Seq(), History: h.Token()}
}

// PaneConversation resolves the pane's active parent agy conversation while
// ignoring built-in subagent conversation IDs reported via inherited
// HERDR_PANE_ID hooks (#13336, #32816).
func PaneConversation(d paneFSMDeps, id, pane string) string {
	for range 3 {
		look, known, ok := d.Look(id, pane)
		if !ok || known != "" {
			return known
		}
		bound := look.Bound()
		next, result, keepBound := d.ReconcileReports(rawReports(look.Pair()),
			panebind.NewBinding(bound.Conversation(), bound.Verified(), rawReports(bound.VerifiedFor())), look.Cleared())
		verifiedFor := panes.NewAgyPair(next.VerifiedFor().Herdr(), next.VerifiedFor().Hook())
		switch d.Settle(id, pane, look, panes.NewAgyBinding(next.Conversation(), next.Verified(), verifiedFor)) {
		case panes.AgyTaken:
			return result
		case panes.AgyLeft:
			return ""
		case panes.AgyContested:
			if !keepBound {
				return ""
			}
		}
	}
	return ""
}

func rawReports(p panes.AgyPair) panebind.RawReports {
	return panebind.NewRawReports(p.Herdr(), p.Hook())
}

// PaneLastTurnItems bounds a cold-rebuild reconciliation page to the last
// turn by wire size.
func PaneLastTurnItems(items []proto.Item, size func(proto.Item) int) []proto.Item {
	return panebind.LastTurnItems(items, func(it proto.Item) int { return size(transcript.LightItem(it)) })
}

// PaneCanInlineInitialBind reports whether a tiny brand-new conversation's
// initial items fit the inline first-bind push.
func PaneCanInlineInitialBind(items []proto.Item, size func(proto.Item) int) bool {
	return panebind.CanInlineInitialBind(items, func(it proto.Item) int { return size(transcript.LightItem(it)) })
}

// PanePollWatch performs one agy watcher read/push tick. The caller must hold
// the per-id output lock (node pushLock) for the whole call, including the
// state copy the node adapter makes before and after it; the node also owns
// the watch registration.
func PanePollWatch(d paneFSMDeps, id string, ctx context.Context, a *paneWatchState) {
	if ctx.Err() != nil {
		return
	}
	convNow := func() string {
		if a.FixedConv != "" {
			return a.FixedConv
		}
		return d.Conversation(id, a.Pane)
	}
	h := PaneNotice(id)
	conversation := convNow()
	var info *agytranscript.PaneFiles
	var brainRoot *os.Root
	if conversation != "" {
		h = d.StepsHistory(conversation)
		dir := d.RootFor(conversation)
		root, err := d.Brain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			var previous *agytranscript.PaneFiles
			if a.Conversation == conversation {
				previous = a.File
			}
			h, info, err = d.Read(root, filepath.Join(dir, conversation), conversation, previous)
		}
		if err != nil && (!errors.Is(err, os.ErrNotExist) || a.File != nil && a.Conversation == conversation) {
			return
		}
		if h.Token() == "" || convNow() != conversation {
			return
		}
		h.SetItems(d.EchoItems(id, d.EchoItems(paneAgent+"-"+conversation, h.Items())))
	}
	since := a.Since
	initial := a.History == ""
	clientSince := initial && since > 0
	if initial && since == 0 {
		a.Since = h.Seq() // the first page is the subscriber's backlog
		since = h.Seq()
	}
	var baselineHistory string
	var baselineHashes map[int][32]byte
	hasBaseline := false
	if clientSince {
		baselineHistory, baselineHashes, _, hasBaseline = d.BaselineFor(id)
	}
	clientHistoryMismatch := initial && a.ClientHistory != "" && a.ClientHistory != h.Token()
	reset := a.History != "" && a.History != h.Token() || since > h.Seq() ||
		clientHistoryMismatch ||
		(clientSince && hasBaseline && baselineHistory != "" && baselineHistory != h.Token())
	if reset {
		a.StepHashes = nil
		if convNow() != conversation {
			return
		}
		if !clientHistoryMismatch && a.Conversation == "" && conversation != "" && !hasBaseline && PaneCanInlineInitialBind(h.Items(), d.ItemSize) {
			// First bind from the placeholder notice to a tiny brand-new conversation:
			// push its initial items once so echo-tagged first prompts land immediately.
			if d.Peer() != nil {
				items := PaneLightItems(h.Items())
				PaneHistoryWithOutputFullSizes(h, brainRoot, items)
				span := transcript.Span{History: h.Token(), From: 0, To: h.Seq()}
				d.AttachUsesLazy(id, items, true, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
				err := d.NotifySessionItems(ctx, id, items, span)
				if err != nil {
					return
				}
			}
		} else if d.Peer() != nil {
			// Never replay the entire unfolded history from seq 0 over the watch stream:
			// emit a single lightweight history-reset span at the new tip so subscribed
			// clients reload only the folded latest window on demand.
			span := transcript.Span{History: h.Token(), From: h.Seq(), To: h.Seq()}
			err := d.NotifySessionItems(ctx, id, []proto.Item{}, span)
			if err != nil {
				return
			}
		}
		a.Since, since = h.Seq(), h.Seq()
		a.History = h.Token()
	} else if len(h.StepHashes()) > 0 {
		var updated []proto.Item
		var compare map[int][32]byte
		if !initial && len(a.StepHashes) > 0 {
			compare = a.StepHashes
		} else if clientSince && hasBaseline && len(baselineHashes) > 0 {
			compare = baselineHashes
		}
		if len(compare) > 0 {
			// Push in-place updates for steps at or before `since` (such as a RUNNING step
			// finishing with new content) without bumping the history token or resetting the watcher.
			for _, it := range h.Items() {
				if it.Seq > since {
					break
				}
				curHash, ok := h.StepHashes()[it.Seq]
				if !ok {
					continue
				}
				if prevHash, seen := compare[it.Seq]; !seen || prevHash != curHash {
					updated = append(updated, it)
				}
			}
		} else if clientSince && !hasBaseline {
			// Cold watch rebuild with client since > 0 and no prior step-hash baseline
			// (for example after a node restart): push a bounded trailing turn at seq <= since
			// so any in-place completion written while unwatched is reconciled.
			updated = PaneLastTurnItems(h.Items()[:panebind.After(h.Items(), since)], d.ItemSize)
		}
		if len(updated) > 0 {
			if convNow() != conversation {
				return
			}
			if d.Peer() != nil {
				span := transcript.Span{History: h.Token(), From: since, To: since}
				light := PaneLightItems(updated)
				PaneHistoryWithOutputFullSizes(h, brainRoot, light)
				d.AttachUsesLazy(id, light, true, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
				err := d.NotifySessionItems(ctx, id, light, span)
				if err != nil {
					return
				}
			}
		}
	}
	for since < h.Seq() {
		items, span, more := PaneHistoryAfter(h, since)
		PaneHistoryWithOutputFullSizes(h, brainRoot, items)
		if convNow() != conversation {
			return
		}
		if d.Peer() != nil {
			d.AttachUsesLazy(id, items, true, func() map[string]proto.Item { return PaneHistoryToolUses(h) })
			err := d.NotifySessionItems(ctx, id, items, span)
			if err != nil {
				return
			}
		}
		a.Since, since = span.To, span.To
		a.History = h.Token()
		if !more {
			break
		}
	}
	a.StepHashes = PaneCopyStepHashes(h.StepHashes(), a.Since)
	a.History, a.File, a.Conversation = h.Token(), info, conversation
	if len(a.StepHashes) > 0 {
		d.BaselineRecord(id, h.Token(), a.StepHashes, true)
	}
}

// PaneServeConversation serves an agy pane RPC (items, item, image,
// visualization, watch, navigation and the items window) for one pane.
func PaneServeConversation(d paneFSMDeps, ctx context.Context, method, id, pane, fixedConv string, raw json.RawMessage) (any, error, bool) {
	var p panePageParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err, true
	}
	if method == "session.watch" {
		d.WatchAgy(ctx, id, pane, fixedConv, p.SinceSeq, p.History)
		return d.OKResult(nil), nil, true
	}
	convNow := func() string {
		if fixedConv != "" {
			return fixedConv
		}
		return d.Conversation(id, pane)
	}
	var brainRoot *os.Root
	h := PaneNotice(id)
	conversation := convNow()
	if conversation != "" {
		h = d.StepsHistory(conversation)
		dir := d.RootFor(conversation)
		root, err := d.Brain(dir, conversation)
		if err == nil {
			brainRoot = root
			defer root.Close()
			h, _, err = d.Read(root, filepath.Join(dir, conversation), conversation, nil)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Antigravity transcript: %w", err), true
		}
		if err == nil && convNow() == conversation {
			h.SetItems(d.EchoItems(id, d.EchoItems(paneAgent+"-"+conversation, h.Items())))
		}
		if method == "session.image" {
			media, found := h.Media()[p.ItemID]
			if found && convNow() == conversation {
				image, err := d.MediaImage(media, root)
				if convNow() == conversation {
					return image, err, true
				}
			}
		}
		if method == "session.visualization" {
			for _, it := range h.Items() {
				if it.ID == p.ItemID && it.Visualization != nil && convNow() == conversation {
					html, err := d.ReadVisualization(dir, conversation, it.Visualization.Path)
					if convNow() == conversation {
						return html, err, true
					}
					break
				}
			}
		}
		if method == "session.item" {
			for _, it := range h.Items() {
				if it.ID != p.ItemID {
					continue
				}
				if step, ok := h.Outputs()[it.ID]; ok {
					path := filepath.Join(".system_generated", "steps", fmt.Sprint(step), "output.txt")
					if output, err := d.ReadFile(root, path); err == nil {
						it.Text = d.ToolOutput(string(output))
					}
				}
				if convNow() == conversation {
					one := []proto.Item{it}
					d.AttachUses(id, one, false, nil)
					return one[0], nil, true
				}
				break
			}
		}
		if convNow() != conversation {
			h = PaneNotice(id)
		}
	}
	if method == "session.item" {
		return nil, &rpc.Error{Code: paneCodeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	}
	if method == "session.image" || method == "session.visualization" {
		return nil, &rpc.Error{Code: paneCodeNotFound, Message: "no " + strings.TrimPrefix(method, "session.")}, true
	}
	if method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow {
		res, err := d.ServeNavigation(ctx, h, method, raw)
		return res, err, true
	}
	if method == "session.items" && conversation != "" && p.BeforeSeq == 0 && p.AfterSeq == nil && p.ThroughSeq == 0 && !p.UserInputs && len(h.StepHashes()) > 0 {
		d.BaselineRecord(id, h.Token(), PaneCopyStepHashes(h.StepHashes(), h.Seq()), false)
	}
	return d.WrapPage(PaneHistoryPage(d, h, brainRoot, p, id)), nil, true
}

// PaneParentSubagents stats and reads the parent transcript to detect
// invoke_subagent/send_message/manage_subagents calls, caching the result in
// the node-owned LRU.
func PaneParentSubagents(d paneFSMDeps, dir, parent string) paneParentSubagentInfo {
	if dir == "" || parent == "" || !d.ValidUUID(parent) {
		return paneParentSubagentInfo{}
	}
	root, err := d.Brain(dir, parent)
	if err != nil {
		return paneParentSubagentInfo{}
	}
	defer root.Close()

	rel := agytranscript.TranscriptPath
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		rel = agytranscript.FullTranscriptPath
		info, err = root.Stat(rel)
		if err != nil || !info.Mode().IsRegular() {
			return paneParentSubagentInfo{}
		}
	}

	key := filepath.Join(dir, parent)
	if cached, ok := d.ParentSubsGet(key); ok && cached.Path == rel && d.SameFile(info, cached.File) && time.Since(info.ModTime()) > time.Second {
		return cached
	}

	raw, err := root.ReadFile(rel)
	if err != nil {
		return paneParentSubagentInfo{}
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	hasInvoke, children := d.ExtractParentSubagents(root, raw, parent)
	entry := paneParentSubagentInfo{File: info, Path: rel, HasInvoke: hasInvoke, Children: children}
	d.ParentSubsPut(key, entry)
	return entry
}
