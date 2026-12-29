package assistant

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Memory-extension source (#13586): extmgr reads memory_sources, memoryapp validates and merges the pages, and the cache serves standing, dispatch, Inbox and recall assemblies.

// memorySourceReader is the extensions' manager as the memory source reads it.
type memorySourceReader interface {
	MemorySourceReads(ctx context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

var _ memorySourceReader = (*extmgr.Manager)(nil)

const (
	// memoryRecallMax is the most bytes of the memory extension's entries one recall returns, the most important first; memoryInboxMax the most the Inbox's helper is given, as much as an extension's Inbox context was.
	memoryRecallMax = memoryapp.RecallBytes
	memoryInboxMax  = memoryapp.InboxBytes
)

// memoryExtensionCache is the memoryExtensionSource of the extensions' manager, delegating stale-while-revalidate caching and bounded retry backoff (10s -> 20s -> 30s, 15m stale cap) to memrecall.BatchCache.
type memoryExtensionCache struct {
	r    memorySourceReader
	now  func() time.Time
	logf func(string, ...any)
	once sync.Once
	bc   *memrecall.BatchCache[memoryExtensionBatch]
}

// A timed-out cold read continues for the next assembly.
var errMemorySourcesSlow = errors.New("the memory sources did not answer in time")

// setMemorySources makes the extensions' manager e the memory extension's source when it reads memory sources.
func (s *Service) setMemorySources(e any) {
	if r, ok := e.(memorySourceReader); ok {
		c := &memoryExtensionCache{r: r, logf: s.logf}
		s.memoryExtension = c
		if n, ok := e.(interface{ OnMemorySourcesChanged(func(context.Context)) }); ok {
			n.OnMemorySourcesChanged(func(ctx context.Context) { c.cache().NotifyChange(ctx) })
		}
	}
}

func (c *memoryExtensionCache) cache() *memrecall.BatchCache[memoryExtensionBatch] {
	c.once.Do(func() {
		c.bc = memrecall.NewBatchCache(
			func(ctx context.Context) (memoryExtensionBatch, memrecall.ReadOutcome) {
				reason, generation := memrecall.CacheRefreshReasonFromContext(ctx), c.r.MemorySourcesGeneration()
				reads := c.r.MemorySourceReads(ctx, extmgr.DefaultMemoryReadBounds())
				b, outcome, dropped := memoryExtensionMergeReported(reads)
				failed := kbtools.FailedSourceReads(reads)
				if generation != c.r.MemorySourcesGeneration() {
					kbtools.ObserveRefresh(c.logf, reason, generation, len(b.Entries), len(reads), failed, true)
					return memoryExtensionBatch{}, memrecall.ReadOutcome{}.WithSource(true)
				}
				b.SourceGeneration = &generation
				if len(dropped) > 0 && c.logf != nil {
					c.logf("memory: ignored invalid applicability dimensions (entries kept): %s", memoryapp.FormatDrops(dropped))
				}
				kbtools.ObserveRefresh(c.logf, reason, generation, len(b.Entries), len(reads), failed, false)
				return b, outcome
			},
			c.r.MemorySourcesGeneration,
			func(b memoryExtensionBatch) bool { return len(b.Entries) > 0 },
			c.now,
		)
	})
	return c.bc
}

// MemoryExtensionEntries is the merged batch for the current generation, waiting at most three seconds on cold start.
func (c *memoryExtensionCache) MemoryExtensionEntries(ctx context.Context, _ bool) (memoryExtensionBatch, error) {
	if c.MemorySceneConfigured() {
		return memoryExtensionBatch{}, nil
	}
	return c.cache().Get(ctx, 3*time.Second, errMemorySourcesSlow)
}

// CachedMemoryExtensionEntries returns the current generation's cached batch without waiting (principle 7).
func (c *memoryExtensionCache) CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch {
	if c.MemorySceneConfigured() {
		return memoryExtensionBatch{}
	}
	return c.cache().Cached(ctx)
}

func (c *memoryExtensionCache) MemorySceneConfigured() bool {
	return memoryapp.SceneConfigured(c.r)
}

// memoryExtensionMerge merges sources' reads, dropping duplicate ids (the first wins). A failed source contributes no entries and marks failed; an untagged source's entries move to entryTrackUnknown.
func memoryExtensionMerge(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool) {
	b, outcome, _ := memoryExtensionMergeReported(reads)
	return b, outcome.NeedsRetry()
}

// memoryExtensionMergeReported also returns source-prefixed semantic drops for the summary log; wire JSON drops were logged by extmgr.
func memoryExtensionMergeReported(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, memrecall.ReadOutcome, map[string]int) {
	m := kbtools.MergeProviderReads(reads)
	return extensionBatch(m), m.Outcome(), m.SemanticDrops()
}

// standingOnly is b with its standing entries only: only those are meant for a standing channel; the others come in by relevance in a recall, a hand-off or the Inbox.
func (b memoryExtensionBatch) standingOnly() memoryExtensionBatch {
	b.Entries = memoryapp.StandingOnly(b.Entries)
	return b
}

// assembleExtension assembles only b's extension entries under f; the ledger is assembled separately.
func (s *Service) assembleExtension(ctx context.Context, f assembleFor, b memoryExtensionBatch) assembled {
	if f.Role == memoryapp.RoleStanding {
		b = b.standingOnly()
	}
	all, info := s.memorySources(ctx, nil, b, f)
	if len(all) == 0 {
		return assembled{}
	}
	f.ExtensionStanding = b.standingBudget(s.memoryExtensionStandingBytes(ctx))
	if f.handoffRules {
		return assembleHandoffChannels(s.logf, all, f, info, b)
	}
	return assembleEntries(all, f, info)
}

// extensionMemoryBatch is the memory extension's entries for one of the owner's own assemblies; none without a source. The callers check the receiver may see personal entries before any of them goes anywhere.
func (s *Service) extensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if s.memoryExtension == nil {
		return memoryExtensionBatch{}
	}
	return s.memoryExtensionEntries(ctx, true)
}

// memoryExtensionCached is a source that can hand over what it has without waiting (memoryExtensionCache).
type memoryExtensionCached interface {
	CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch
}

// cachedExtensionMemoryBatch is extensionMemoryBatch without waiting for a read, for the standing context of an owner's message: what the source keeps for the current generation, or none until its read is done. A source that keeps nothing (a test's) answers at once anyway.
func (s *Service) cachedExtensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if c, ok := s.memoryExtension.(memoryExtensionCached); ok {
		return c.CachedMemoryExtensionEntries(ctx)
	}
	return s.extensionMemoryBatch(ctx)
}

// Scene reads are bounded separately from the asynchronous full pool refresh.
func (s *Service) sceneBatch(ctx context.Context, scene memoryapp.Scene, auto bool, pool memoryExtensionBatch) memoryExtensionBatch {
	c, ok := s.memoryExtension.(*memoryExtensionCache)
	if !ok {
		pool.Entries = scene.FilterEntries(pool.Entries)
		return pool
	}
	cached := memoryapp.CachedPool(pool.Entries, pool.Tagged, pool.Names, pool.StandingBytes, pool.Drops, pool.SourceGeneration)
	return extensionBatch(kbtools.ReadScene(ctx, c.r, scene, auto, cached))
}

func (s *Service) memoryRecallCaller() memrecall.RecallCaller {
	if c, ok := s.memoryExtension.(memrecall.RecallCaller); ok {
		return c
	}
	if cache, ok := s.memoryExtension.(*memoryExtensionCache); ok {
		if c, ok := cache.r.(memrecall.RecallCaller); ok {
			return c
		}
	}
	return nil
}

func (s *Service) recallOwnership(ctx context.Context, machine, session string, f assembleFor) memrecall.SpaceOwnership {
	return memrecall.NewSpaceOwnership(f.Space, f.Scene.Domain()).
		WithOwnerPersonal(s.ownersPersonal(ctx, machine, session)).
		WithSpaceKnown(f.SpaceKnown).
		WithRole(f.MemoryRole).
		WithVisitor(s.visitor(ctx, machine, session) != "").
		WithBackground(s.isBackgroundSession(ctx, session) || s.isInboxSession(ctx, session)).
		WithScheduled(s.runsScheduledTask(ctx, session) || s.schedule().CleanRoundSession(session)).
		WithOutward(isOutwardReader(ctx) || s.outwardReader(memoryapp.WithTrustedStartContext(ctx), machine, session))
}

func (s *Service) unifiedRecallForTurn(ctx context.Context, machine, session, query string, f assembleFor, dedup *memrecall.TurnDedup) memrecall.UnifiedRecallOutcome {
	own, turnQuery := memoryapp.ApplyTurnProvenance(s.recallOwnership(ctx, machine, session, f), query)
	if !kbtools.SceneQueryAllowed(turnQuery, f.Space) {
		return memrecall.UnifiedRecallOutcome{}
	}
	in := memrecall.NewUnifiedRecallInput(memrecall.MemoryRecallEnabled(os.Getenv), wire.MemoryBriefSessionID(session), turnQuery, own).
		WithProjects(f.Scene.Projects())
	return memrecall.ExecuteUnifiedRecall(ctx, s.memoryRecallCaller(), &s.live.turnRecall, dedup, in, func(err error) bool {
		return errors.Is(err, extmgr.ErrMemoryMethodUndeclared) || errors.Is(err, extmgr.ErrMemoryMethodUnknown)
	}, normalizeMemoryLine)
}

func (s *Service) handleToolErrorRecall(ctx context.Context, machine string, q assistantwire.ToolErrorRecallQuery) assistantwire.ToolErrorRecallReply {
	if !memrecall.MemoryRecallEnabled(os.Getenv) || q.SessionID == "" || !s.canReadPersonalMemory(ctx, machine, string(q.SessionID)) {
		return assistantwire.ToolErrorRecallReply{}
	}
	f := s.assembleForConversation(ctx, string(q.SessionID), memoryapp.RoleRecall)
	in := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID(q.SessionID), q.ToolScope, q.ErrorSig, s.recallOwnership(ctx, machine, string(q.SessionID), f)).
		WithProjects(f.Scene.Projects())
	return memrecall.ExecuteToolErrorRecall(ctx, s.memoryRecallCaller(), &s.live.turnRecall, in)
}

// ownersPersonal says whether session on machine is the owner's own non-guest conversation.
func (s *Service) ownersPersonal(ctx context.Context, machine, session string) bool {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return false
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest
}

func (s *Service) canReadPersonalMemory(ctx context.Context, machine, session string) bool {
	return !isOutwardReader(ctx) && s.ownersPersonal(ctx, machine, session) && !s.outwardReader(memoryapp.WithTrustedStartContext(ctx), machine, session)
}

// standingMemorySection renders session's standing extension entries, or "" when none/owner-personal is not allowed.
func (s *Service) standingMemorySection(ctx context.Context, machine, session string) string {
	return s.standingMemorySectionWith(ctx, machine, session, nil, s.canReadPersonalMemory(ctx, machine, session))
}

func (s *Service) standingMemorySectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup, personal bool) string {
	// The cheap checks first: a guest's conversation or a work computer never takes the batch.
	if !personal {
		return memrecall.ReportStanding(ctx, "", true)
	}
	b := s.cachedExtensionMemoryBatch(ctx)
	version := s.live.standing.Open(machine, session, "")
	b.Entries = version.Select(b.Entries)
	f := s.assembleForConversation(ctx, session, memoryapp.RoleStanding)
	if len(b.Entries) == 0 {
		return memrecall.ReportStandingFromCache(ctx, "", f.Scene.StandingScopeKey(f.MemoryRole, f.MemoryLang, f.SpaceKnown, f.MemoryCheck), s.memoryExtension == nil)
	}
	f.renderStanding = true
	a := s.assembleExtension(ctx, f, b)
	section, entries := memoryapp.StandingAll(a.Entries, f.MemoryLang)
	kbtools.ObserveStanding(s.logf, f.MemoryRole, string(f.Scene.CallerScene()), entries, section)
	version.Remember(b.Entries, entries)
	s.journalMemory(ctx, session, "", "standing", entries)
	for _, e := range entries {
		dedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return memrecall.ReportStandingFromCache(ctx, section, f.Scene.StandingScopeKey(f.MemoryRole, f.MemoryLang, f.SpaceKnown, f.MemoryCheck), s.memoryExtension == nil)
}

// withStandingMemory is snapshot with the standing memory section after it (standingMemorySection).
func (s *Service) withStandingMemory(ctx context.Context, machine, session, snapshot string) string {
	return s.withStandingMemoryWith(ctx, machine, session, snapshot, nil, s.canReadPersonalMemory(ctx, machine, session))
}

func (s *Service) withStandingMemoryWith(ctx context.Context, machine, session, snapshot string, dedup *memrecall.TurnDedup, personal bool) string {
	snapshot = appendSnapshotSection(snapshot, s.standingMemorySectionWith(ctx, machine, session, dedup, personal))
	// Space contexts return before the direction snapshot adds its rulebooks.
	if seat, _ := s.activeSupervisor(ctx, session); seat.IsSpace() {
		snapshot = appendSnapshotSection(snapshot, s.rulebooks().LeaderSection(ctx, machine, session, dedup, s.ownersPersonal, normalizeMemoryLine))
	}
	return snapshot
}

// agentStartMemory is the memory block for an Agent started outside a plan: general query-selected entries on the owner's computer, never sensitive ones.
func (s *Service) agentStartMemory(ctx context.Context, machine, query string) string {
	if machine == "" || machine != s.settings(ctx).MachineID || s.visitorTodo(ctx, "") != "" {
		return ""
	}
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return ""
	}
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "worker", "")
	f.handoffRules = memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	a := s.assembleExtension(ctx, f, b)
	if len(a.Entries) == 0 {
		return ""
	}
	s.journalMemory(ctx, "", "worker", "agent_start", a.Entries)
	return memoryapp.RenderEntries(a.Entries, answerLanguage(s.hello(ctx).Locale))
}

// inboxMemoryContext is the Inbox helper's background block of the memory extension's entries for the item query (scene 5): general entries the item bears on, never a sensitive one, the most important within memoryInboxMax.
func (s *Service) inboxMemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return nil
	}
	f := assembleFor{Role: memoryapp.RoleInbox, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	a := s.assembleExtension(ctx, f, b)
	entries := memoryapp.MostImportantWithin(a.Entries, memoryInboxMax)
	if len(entries) == 0 {
		return nil
	}
	s.journalMemory(ctx, "", "background", "inbox", entries)
	return memoryapp.RenderInboxContext(entries, b.Names)
}

// recalledMemory is one of the memory extension's entries as a recall returns it.
type recalledMemory struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Extension is assembly-only provenance for the delivery journal, never rendered.
	Extension string `json:"-"`
}

// resolveRecallProject determines the effective project filter for a recall call: explicitProject always wins; leaders fall back to their bound project; non-leader sessions auto-fill only when bindings or the turn message uniquely hit one known project.
func (s *Service) resolveRecallProject(ctx context.Context, machine, session, explicitProject, tag string) (string, string) {
	isLeader := s.supervisionRoleOf(ctx, session).IsLeader()
	if isLeader || memrecall.NormalizeProject(explicitProject) != "" || memrecall.IsExplicitGlobalProject(explicitProject) {
		var boundSlug, boundName string
		if isLeader {
			boundSlug, boundName = s.leaderBoundProject(ctx, session)
		}
		return memrecall.ResolveProject(explicitProject, isLeader, boundSlug, boundName)
	}
	return memrecall.ResolveProjectWithContext("", false, "", "", s.nonLeaderProjectContext(ctx, machine, session, tag))
}

func (s *Service) nonLeaderProjectContext(ctx context.Context, machine, session, tag string) memrecall.ProjectContext {
	var bound, catalog []memrecall.KnownProject
	addKB := func(dst *[]memrecall.KnownProject, ps []*kb.Project) {
		for _, p := range ps {
			if p != nil && p.Live() && p.Status != "ignored" {
				*dst = append(*dst, memrecall.NewKnownProject(p.Slug, oneLine(p.Name), p.Aliases...))
			}
		}
	}
	canon := s.canonical(machine)
	if parent, side, _, _ := s.asideParent(ctx, canon, session); side && s.supervisionRoleOf(ctx, parent).IsLeader() {
		if slug, name := s.leaderBoundProject(ctx, parent); slug != "" || name != "" {
			bound = append(bound, memrecall.NewKnownProject(slug, name))
		}
	}
	query, cwd := s.live.turnRecall.TurnContext(session)
	e, _ := s.knowledge.Get(ctx)
	if blocks, end := compat.FindLeadingContextBlocks(query); len(blocks) > 0 {
		for _, blk := range blocks {
			if a := contextAttrs(blk.Attrs()); a["kind"] == "workspace" && e != nil && strings.TrimSpace(a["cwd"]) != "" {
				addKB(&bound, e.ProjectsForWork(s.canonical(strings.TrimSpace(a["machine"])), strings.TrimSpace(a["cwd"])))
			}
		}
		query = strings.TrimSpace(query[end:])
	} else if strings.HasPrefix(strings.TrimSpace(query), "<") && contextTagRe.MatchString(query) {
		query = ""
	}
	if e != nil {
		if cwd == "" {
			if ss, ok := s.nodeSession(canon, session); ok {
				cwd = sessionDir(ss)
			}
		}
		if cwd != "" {
			addKB(&bound, e.ProjectsForWork(canon, cwd))
		}
		if !s.isMain(ctx, session) {
			if t, ok := s.taskOf(ctx, canon, session); ok {
				addKB(&bound, s.projectsForTask(ctx, e, t, canon, ""))
			}
		}
		addKB(&catalog, e.Store.Projects())
	}
	return memrecall.NewProjectContext(bound, query, tag, catalog)
}

// recallExtensionMemory recalls extension memory entries for session with an optional explicit project slug.
func (s *Service) recallExtensionMemory(ctx context.Context, session, tag, project string) []recalledMemory {
	return s.recallExtensionMemoryFor(ctx, session, memrecall.Automatic(tag), project, "")
}

// recallExtensionMemoryFor recalls extension memory entries for session (scene 2), applying visibility checks, unchanged memoryRecallMax byte budget, and thin delegation to memrecall (legacy linear scoring by default, or tiered SNR/quota selection when PERSONA_MEMRECALL_SNR is enabled).
func (s *Service) recallExtensionMemoryFor(ctx context.Context, session string, q memrecall.Query, projectSlug, projectName string) []recalledMemory {
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	if !f.Scene.NarrowRecall(q, projectSlug) {
		return nil
	}
	f.Scene = f.Scene.WithQuery(q.Tag())
	if slug := memrecall.NormalizeProject(projectSlug); slug != "" {
		f.MemoryPlace[memoryapp.PlaceProject] = slug
	}
	b := s.extensionMemoryBatch(ctx)
	if f.Scene.InSpace() || len(q.Layers()) > 0 || q.Domain() != "" || memoryapp.SceneConfigured(s.memoryExtension) {
		b = s.sceneBatch(ctx, f.Scene, false, b)
	}
	a := s.assembleExtension(ctx, f, b)
	if len(a.Entries) == 0 {
		return nil
	}
	candidates := memoryapp.RecallCandidates(b.Entries, a.Entries)
	picked := q.InSpace(f.Space, f.SpaceKnown, candidates).Select(
		memrecall.RecallSNREnabled(os.Getenv), candidates, projectSlug, projectName,
		&s.live.turnRecall, session, memoryRecallMax, normalizeMemoryLine,
	)
	var out []recalledMemory
	for _, p := range picked {
		out = append(out, recalledMemory{ID: p.ID(), Text: p.Text(), Extension: p.Extension()})
	}
	return out
}

func (s *Service) recallExtensionMemoryByQuery(ctx context.Context, machine, session, project string, q memrecall.Query) ([]proto.AssistantEntry, string) {
	if !s.canReadPersonalMemory(ctx, machine, session) {
		return nil, ""
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	return memoryapp.RecallByQuery(ctx, memrecall.ActiveRecallEnabled(os.Getenv), s.memoryRecallCaller(), &s.live.turnRecall, f.Scene, session, project, q, s.recallOwnership(ctx, machine, session, f), func(err error) bool {
		return errors.Is(err, extmgr.ErrMemoryMethodUndeclared) || errors.Is(err, extmgr.ErrMemoryMethodUnknown) || errors.Is(err, extmgr.ErrMemoryProviderMissing)
	}, normalizeMemoryLine)
}
