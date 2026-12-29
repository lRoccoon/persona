package memoryapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Request returns a copy so automatic layer selection never excludes unlayered
// records in the full pool. Explicit queries use only the requested layers.
// CallerScene is always normalized (empty/unknown fails closed to work_space).
func (s Scene) Request(auto bool) wire.MemoryEntriesParams {
	p := s.params
	p.CallerScene = sceneuse.NormalizeCallerScene(p.CallerScene)
	p.AuthorizedTiers = sceneuse.NormalizeAuthorizedTiers(p.CallerScene, p.AuthorizedTiers)
	p.Projects = slices.Clone(p.Projects)
	p.Layers = slices.Clone(p.Layers)
	if auto {
		p.Layers = []string{"domain_principle", "stance"}
	}
	p.Query = TurnEntityQuery(p.Query)
	return p
}

// Combine prefers a provider's current scene records while keeping only entries
// permitted by s.Includes from both scene and pool, never mutating pool.
func (s Scene) Combine(scene, pool []Entry) []Entry {
	out := make([]Entry, 0, len(scene)+len(pool))
	seen := make(map[string]bool, len(scene))
	for _, e := range scene {
		if seen[e.record.ID] || !s.Includes(e) {
			continue
		}
		seen[e.record.ID] = true
		out = append(out, e)
	}
	for _, e := range pool {
		if seen[e.record.ID] || !s.Includes(e) {
			continue
		}
		seen[e.record.ID] = true
		out = append(out, e)
	}
	return out
}

// Combine prefers a provider's current scene records. Keep the rest of the
// pool available for entity matches, including overflow from standing.
func Combine(scene, pool []Entry) []Entry {
	if len(scene) == 0 {
		return pool
	}
	seen := make(map[string]bool, len(scene))
	for _, e := range scene {
		seen[e.ID()] = true
	}
	for _, e := range pool {
		if !seen[e.ID()] {
			scene = append(scene, e)
		}
	}
	return scene
}

func (e Entry) subjects() []string {
	if e.record.Topic == "" || slices.Contains(e.record.Subjects, e.record.Topic) {
		return e.record.Subjects
	}
	return append(slices.Clone(e.record.Subjects), e.record.Topic)
}

// ProjectHits uses normalized source text for deduplication and the validated
// subjects for the existing project matcher.
func ProjectHits(entries []Entry, slug, name string, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	return memrecall.SelectProjectEntries(entries, slug, name, dedup, func(e Entry) (string, string, []string, int) {
		return ExtensionEntryIDPrefix + e.ID(), norm(e.record.Text), e.record.Subjects, e.record.Rank
	})
}

// matches uses the same visibility-filtered pool for topic and entity hits.
// Text overlap can recover untagged entries from providers predating scenes.
func (s Scene) matches(entries []Entry, dedup *memrecall.TurnDedup, norm func(string) string) []Entry {
	q := strings.ToLower(s.params.Query)
	candidates := make([]memrecall.EntityEntry, 0, len(entries))
	var out []Entry
	seen := map[string]bool{}
	for i, e := range entries {
		if e.sceneMatched && q != "" && s.InSpace() && (e.record.Layer == "stance" || e.record.Layer == "domain_principle") {
			out = append(out, e)
			seen[e.ID()] = true
			continue
		}
		candidates = append(candidates, memrecall.NewEntityEntry(ExtensionEntryIDPrefix+e.ID(), e.record.Text, e.subjects(), e.record.Rank, i))
	}
	byRank := func(a, b Entry) int { return b.record.Rank - a.record.Rank }
	slices.SortStableFunc(out, byRank)
	for _, m := range memrecall.MatchEntityEntries(q, candidates, dedup, norm) {
		e := entries[m.Entry().Order()]
		seen[e.ID()] = true
		out = append(out, e)
	}
	if s.params.Space == "" {
		return out
	}
	terms := sceneTerms(s.params.Query)
	var extra []Entry
	for _, e := range entries {
		if seen[e.ID()] || dedup.Has(ExtensionEntryIDPrefix+e.ID(), norm(e.record.Text)) {
			continue
		}
		if bodyMatch(terms, e) {
			extra = append(extra, e)
		}
	}
	slices.SortStableFunc(extra, byRank)
	return append(out, extra...)
}

// Dynamic keeps a single per-turn budget across topic, entity and style lines.
func (s Scene) Dynamic(entries []Entry, lang string, limit int, dedup *memrecall.TurnDedup, norm func(string) string, tail func(Entry) string, styles func() []string) (string, []proto.AssistantEntry) {
	return s.DynamicWithRecall(memrecall.UnifiedRecallOutcome{}, entries, lang, limit, dedup, norm, tail, styles)
}

// ApplyTurnProvenance marks non-owner supervision, scheduled, or automated turn
// envelopes on ownership and strips leading context blocks from query so
// unified memory.recall and entity recall run only on substantive owner-authored turns.
func ApplyTurnProvenance(own memrecall.SpaceOwnership, query string) (memrecall.SpaceOwnership, string) {
	if src := prompts.DeliveredSource(query); src != nil {
		switch src.Kind {
		case proto.SourceSupervision:
			own = own.WithSupervision(true)
		case proto.SourcePatrol, proto.SourceFollowup, proto.SourceScheduledTask, proto.SourceWeeklyReview:
			own = own.WithScheduled(true)
		default:
			own = own.WithAutomated(true)
		}
		return own, ""
	}
	userAuthored := prompts.UserAuthoredContext(query)
	if !userAuthored {
		if own, ok := nonOwnerTurnOwnership(own, query); ok {
			return own, ""
		}
	}
	if blocks, end := compat.FindLeadingContextBlocks(query); len(blocks) > 0 {
		query = strings.TrimSpace(query[end:])
		if !userAuthored {
			if own, ok := nonOwnerTurnOwnership(own, query); ok {
				return own, ""
			}
		}
	}
	if !userAuthored && hasUnclosedLeadingContext(query) {
		return own.WithAutomated(true), ""
	}
	return own, strings.TrimSpace(query)
}

// TurnEntityQuery returns the stripped owner-authored text for entity and topic
// matching, removing leading Feishu/channel bot and supervision system headers.
func TurnEntityQuery(query string) string {
	_, stripped := ApplyTurnProvenance(memrecall.SpaceOwnership{}, query)
	return stripped
}

func nonOwnerTurnOwnership(own memrecall.SpaceOwnership, query string) (memrecall.SpaceOwnership, bool) {
	if in := prompts.ParseInjected(query); in != nil {
		if in.State == "supervise" {
			return own.WithSupervision(true), true
		}
		return own.WithAutomated(true), true
	}
	if isSupervisionSystemText(query) {
		return own.WithSupervision(true), true
	}
	if prompts.AutomatedDeliverySource(query) != nil || prompts.IsSideConversation(query) {
		return own.WithAutomated(true), true
	}
	return own, false
}

func isSupervisionSystemText(query string) bool {
	head := strings.TrimSpace(query)
	if head == "" {
		return false
	}
	if prompts.IsWorkerSupervise(head) {
		return true
	}
	switch {
	case strings.HasPrefix(head, "<!-- persona-supervision-policy:"):
		return true
	case strings.HasPrefix(head, "<persona-supervision"):
		return true
	case strings.HasPrefix(head, "This is Persona's progress run, not the owner's message."):
		return true
	case strings.HasPrefix(head, "（这是 Persona 发的，不是用户发的。）"): // i18n-ignore: exact hub-rendered supervision notice
		return true
	case (strings.HasPrefix(head, "Card (") || strings.HasPrefix(head, "Non-owner card (")) &&
		strings.Contains(head, ") routed to you for a decision."):
		return true
	default:
		return false
	}
}

func hasUnclosedLeadingContext(s string) bool {
	trimmed := strings.TrimSpace(s)
	for _, name := range compat.ContextNames() {
		prefix := "<" + name
		if !strings.HasPrefix(trimmed, prefix) || len(trimmed) == len(prefix) {
			continue
		}
		next := trimmed[len(prefix)]
		if next == '>' || next == ' ' || next == '\t' || next == '\n' || next == '\r' {
			return true
		}
	}
	return false
}

// DynamicWithRecall renders compact unified memory.recall lines and, unless
// unified recall returned normally (suppressing legacy backfill), merges legacy
// scene, entity and body-match entries inside one shared per-turn byte budget
// and deduplication set. Communication-style lines remain governed solely by
// Space == "" and remaining budget.
func (s Scene) DynamicWithRecall(recall memrecall.UnifiedRecallOutcome, entries []Entry, lang string, limit int, dedup *memrecall.TurnDedup, norm func(string) string, tail func(Entry) string, styles func() []string) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang}
	seen := map[string]bool{}
	add := func(raw string) bool {
		line := FactLine(raw)
		key := norm(line)
		if key == "" || seen[key] || len(line) > limit {
			return false
		}
		seen[key] = true
		limit -= len(line)
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: line})
		return true
	}
	for _, raw := range recall.Lines() {
		add(raw)
	}
	var delivered []proto.AssistantEntry
	if !recall.SuppressLegacy() {
		for _, e := range s.matches(entries, dedup, norm) {
			id := ExtensionEntryIDPrefix + e.ID()
			if !dedup.Has(id, norm(e.record.Text)) && add(e.PromptText(lang)+tail(e)) {
				dedup.Add(id, norm(e.record.Text))
				delivered = append(delivered, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
			}
		}
	}
	if limit > 0 && s.params.Space == "" && styles != nil {
		for _, style := range styles() {
			add(style)
		}
	}
	return prompts.RenderEntityMemory(d), delivered
}

// BatchOf validates and orders one source. A missing classification is
// trusted only when every page promises to supply it.
func BatchOf(pages []wire.MemoryEntriesResult) ([]Entry, bool, int, map[string]int) {
	entries, tagged, standingBytes, drops := validatedBatch(pages)
	orderEntriesForAssembly(entries)
	return entries, tagged, standingBytes, drops
}

func validatedBatch(pages []wire.MemoryEntriesResult) (entries []Entry, tagged bool, standingBytes int, drops map[string]int) {
	tagged = len(pages) > 0
	seen := map[string]bool{}
	for _, p := range pages {
		tagged = tagged && p.Tagged
		standingBytes = max(standingBytes, p.StandingBytes)
		for _, w := range p.Entries {
			e, ok, entryDrops := FromWire(w)
			drops = MergeDrops(drops, entryDrops)
			if !ok || seen[e.record.ID] {
				continue
			}
			seen[e.record.ID] = true
			entries = append(entries, e)
		}
	}
	return entries, tagged, standingBytes, drops
}

func orderEntriesForAssembly(entries []Entry) {
	memrecall.OrderForAssembly(entries, func(e Entry) bool { return e.record.Standing }, func(e Entry) int { return e.record.Rank })
}

// RecallCandidates uses the source text for relevance, and the guarded text
// for delivery. Attribution warnings must not turn into search hits.
func RecallCandidates(pool []Entry, visible []proto.AssistantEntry) []memrecall.RecallEntry {
	byID := make(map[string]Entry, len(pool))
	for _, orig := range pool {
		byID[ExtensionEntryIDPrefix+orig.ID()] = orig
	}
	candidates := make([]memrecall.RecallEntry, 0, len(visible))
	for idx, e := range visible {
		orig := byID[string(e.ID)]
		candidates = append(candidates, memrecall.NewRecallEntry(
			string(e.ID), orig.record.ID, e.Text, orig.record.Facet, orig.subjects(), orig.record.Categories, e.MemoryExtension, orig.record.Rank, idx,
		).WithMatchText(orig.record.Text).WithOrigin(orig.record.OriginSpace).WithSceneMatch(orig.sceneMatched))
	}
	return candidates
}

// FactLine keeps untrusted source markup inside a single fact.
func FactLine(text string) string {
	return strings.ReplaceAll(textfmt.OneLine(text), "<", "&lt;")
}

// MainFacts renders only policy-selected facts, in provider order. Charge
// the actual prompt including the heading and skip oversized lines whole.
func MainFacts(entries []Entry, lang string, dedup *memrecall.TurnDedup, norm func(string) string) (string, []proto.AssistantEntry) {
	section, sent, _ := MainFactsWithInjections(entries, lang, dedup, norm)
	return section, sent
}

// WithoutSnapshotFacts compares only rendered evidence, not undisclosed project records.
func WithoutSnapshotFacts(snapshot string, entries []Entry, norm func(string) string) []Entry {
	if snapshot == "" {
		return entries
	}
	static := norm(strings.NewReplacer(" -> ", " ", " (reason: ", " ", ")", " ").Replace(snapshot))
	var out []Entry
	for _, entry := range entries {
		if key := norm(entry.record.Text); key != "" && !strings.Contains(static, key) {
			out = append(out, entry)
		}
	}
	return out
}

// LeaderProjectEntries shares a single byte and deduplication budget across
// static extension blocks and the visible project pool.
func LeaderProjectEntries(slug, name, lang string, left int, extBlocks []prompts.ExtensionContext, visible []Entry, checkDedup *memrecall.TurnDedup, normalize func(string) string, tail func(Entry) string) (entries []prompts.RecoveryEntry, delivered []proto.AssistantEntry) {
	seenNorm := map[string]bool{}
	addLine := func(source, raw string, whole ...bool) bool {
		line := FactLine(raw)
		if line == "" || left <= 0 {
			return false
		}
		norm := normalize(line)
		if norm == "" || seenNorm[norm] || checkDedup.Has("", norm) {
			return false
		}
		if len(line) > left {
			if len(whole) > 0 && whole[0] || left < 32 {
				return false
			}
			line = textfmt.ClipBytes(line, left)
			if line == "" {
				return false
			}
		}
		seenNorm[norm] = true
		left -= len(line)
		entries = append(entries, prompts.RecoveryEntry{Source: source, Text: line})
		return true
	}

	// 1. Extension prompts/projects blocks.
	if len(extBlocks) > 0 {
		for _, blk := range extBlocks {
			src := "project/" + slug + "/extension"
			if blk.Name != "" {
				src += "/" + blk.Name
			}
			for _, ln := range strings.Split(strings.ReplaceAll(blk.Text, "\r\n", "\n"), "\n") {
				ln = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "- "))
				if ln == "" {
					continue
				}
				if addLine(src, ln) {
					checkDedup.Add("", normalize(ln))
				}
				if left == 0 {
					return entries, delivered
				}
			}
		}
	}

	// 2. memory_sources entries bound to this project via unified memrecall.EntryProjectMatch.
	if len(visible) == 0 || left <= 0 {
		return entries, delivered
	}
	for _, entry := range ProjectHits(visible, slug, name, checkDedup, normalize) {
		e := entry.Assistant(lang)
		text := e.Text
		if tail != nil {
			text += tail(entry)
		}
		if addLine("project/"+slug+"/memory/"+entry.ID(), text, tail != nil) {
			checkDedup.Add(string(e.ID), normalize(e.Text))
			delivered = append(delivered, proto.AssistantEntry{ID: e.ID, MemoryExtension: e.MemoryExtension})
		}
		if left == 0 {
			break
		}
	}
	return entries, delivered
}
