package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Hollow alias duplicates: an early chat-link stub can keep the ID that a canonical item later lists as an alias.
// Canonical ingestion used to update only the record found by the incoming ID, leaving that stub beside the full
// item. The stub has no body, so bodyless completion kept fetching it. The helpers here merge only such hollow
// records (and records carrying the same canonical key) into one canonical survivor. A record with a body or a
// different non-empty canonical key is never removed.

const itemAliasReconcileInterval = 6 * time.Hour

const itemAliasLookupTTL = 5 * time.Minute

const (
	defaultItemAliasCacheBytes = int64(4 << 20)
	itemAliasCacheEnvBytes     = "KB_ITEM_ALIAS_CACHE_BYTES"
	itemAliasEntryFixedBytes   = int64(96)
)

// itemAliasIndex maps every name of a stored canonical item to its ID. An empty target means that name is
// ambiguous (several canonical records); callers then do not suppress a legacy write. Snapshots are built outside
// every index and store lock and published atomically: invalidation never waits for a scan and a scan never blocks
// the store's metadata lock. A generation check discards a snapshot published just before an invalidation.
type itemAliasIndex struct {
	generation [3]atomic.Uint64
	snapshot   [3]atomic.Pointer[itemAliasSnapshot]
	// mu serializes publication and invalidation so the three kinds share one byte budget. maxBytes is read under
	// it and configured before use; zero uses defaultItemAliasCacheBytes.
	mu       sync.Mutex
	maxBytes int64
}

type itemAliasSnapshot struct {
	at         time.Time
	generation uint64
	names      map[string]string
	bytes      int64
}

func (a *itemAliasIndex) configureFromEnv() {
	a.mu.Lock()
	a.maxBytes = itemMetaEnvLimit(itemAliasCacheEnvBytes, defaultItemAliasCacheBytes)
	a.mu.Unlock()
}

func itemAliasNamesBytes(names map[string]string) int64 {
	n := int64(0)
	for name, target := range names {
		n += itemAliasEntryFixedBytes + int64(len(name)+len(target))
	}
	return n
}

// publish retains names only while all three kinds' snapshots fit their shared byte budget. An oversized or stale
// result is still returned to the current caller but is not kept, so a large corpus cannot pin it in memory.
func (a *itemAliasIndex) publish(kind int, generation uint64, names map[string]string) {
	size := itemAliasNamesBytes(names)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.generation[kind].Load() != generation {
		return
	}
	limit := a.maxBytes
	if limit <= 0 {
		limit = defaultItemAliasCacheBytes
	}
	now := time.Now()
	var total int64
	for i := range a.snapshot {
		if i == kind {
			continue
		}
		snap := a.snapshot[i].Load()
		if snap == nil {
			continue
		}
		if now.Sub(snap.at) >= itemAliasLookupTTL {
			// Invalidation and publication share a.mu, so clearing under it cannot race a newer build's publish.
			a.snapshot[i].Store(nil)
			continue
		}
		total += snap.bytes
	}
	if total+size > limit {
		a.snapshot[kind].Store(nil)
		return
	}
	a.snapshot[kind].Store(&itemAliasSnapshot{at: time.Now(), generation: generation, names: names, bytes: size})
}

func itemAliasKindIndex(kind string) int {
	switch kind {
	case KindDoc:
		return 0
	case KindMeeting:
		return 1
	case KindEvent:
		return 2
	default:
		return -1
	}
}

func (s *Store) invalidateItemAliases(kind string) {
	if s == nil {
		return
	}
	if i := itemAliasKindIndex(kind); i >= 0 {
		s.itemAliases.mu.Lock()
		s.itemAliases.generation[i].Add(1)
		s.itemAliases.snapshot[i].Store(nil)
		s.itemAliases.mu.Unlock()
	}
}

func (s *Store) canonicalAliasTargets(kind string) map[string]string {
	i := itemAliasKindIndex(kind)
	if s == nil || i < 0 {
		return nil
	}
	generation := s.itemAliases.generation[i].Load()
	if snap := s.itemAliases.snapshot[i].Load(); snap != nil && snap.generation == generation &&
		time.Since(snap.at) < itemAliasLookupTTL {
		return snap.names
	}
	// Deliberately no index mutex and no metaMu around this scan. Concurrent rebuilds are harmless; publication is
	// atomic and the generation above prevents an old snapshot from surviving a canonical write.
	idx := map[string]string{}
	for _, it := range s.Items(kind) {
		if it.CanonicalKey == "" {
			continue
		}
		for name := range itemNameSet(it) {
			if previous, exists := idx[name]; exists && previous != it.ID {
				idx[name] = "" // ambiguous: never choose one document on this name alone
			} else if !exists {
				idx[name] = it.ID
			}
		}
	}
	if s.itemAliases.generation[i].Load() == generation {
		s.itemAliases.publish(i, generation, idx)
	}
	return idx
}

// canonicalItemByName resolves an old alias/link ID to one canonical item using metadata only. A stale mapping is
// rebuilt once.
func (s *Store) canonicalItemByName(kind, id string) (*Item, bool) {
	name := SafeID(id)
	if s == nil || name == "" {
		return nil, false
	}
	for attempt := 0; attempt < 2; attempt++ {
		target := s.canonicalAliasTargets(kind)[name]
		if target == "" {
			return nil, false
		}
		it, ok, err := s.itemMetadata(context.Background(), kind, target)
		if err == nil && ok && it.CanonicalKey != "" && itemNameSet(it)[name] {
			return it, true
		}
		s.invalidateItemAliases(kind)
	}
	return nil, false
}

// itemHasBody reports substantive stored text, not a fetch marker. A body hash, byte count or pending state can
// survive a failed or incomplete fetch while Content is empty; such a record is still a hollow shell and can be
// merged. The metadata-cache form knows whether its streamed Content had a non-whitespace decoded string.
func itemHasBody(it *Item) bool {
	if it == nil {
		return false
	}
	if it.contentOmitted {
		return it.contentNonBlank
	}
	return strings.TrimSpace(it.Content) != ""
}

func itemIsHollow(it *Item) bool { return !itemHasBody(it) }

func itemNameSet(it *Item) map[string]bool {
	out := map[string]bool{}
	for _, name := range itemLookupNames(it) {
		if name = SafeID(name); name != "" {
			out[name] = true
		}
	}
	return out
}

func itemNamesIntersect(a, b *Item) bool {
	names := itemNameSet(a)
	for name := range itemNameSet(b) {
		if names[name] {
			return true
		}
	}
	return false
}

// canonicalPairCompatible is the identity gate. Two different canonical keys are independent documents even when
// a stale alias or link token makes them look related. With one canonical key and one legacy record, a shared ID,
// alias, link token or key token is required; a shared key alone suffices when both carry it.
func canonicalPairCompatible(a, b *Item) bool {
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	if a.CanonicalKey != "" && b.CanonicalKey != "" {
		return a.CanonicalKey == b.CanonicalKey
	}
	if a.CanonicalKey == "" && b.CanonicalKey == "" {
		return false
	}
	return itemNamesIntersect(a, b)
}

func preferCanonicalSurvivor(a, b *Item) bool {
	if itemHasBody(a) != itemHasBody(b) {
		return itemHasBody(a)
	}
	if a.Revision != b.Revision {
		return a.Revision > b.Revision
	}
	if a.BodyBytes != b.BodyBytes {
		return a.BodyBytes > b.BodyBytes
	}
	return a.ID < b.ID
}

func differentNonEmpty(a, b string) bool { return a != "" && b != "" && a != b }

// extraHollowAliases returns the lookup names from src that dst must retain in Aliases so
// removing src never loses an ID, alias, or distinct URL link token.
func extraHollowAliases(dst, src *Item) []string {
	add := append(slices.Clone(src.Aliases), src.ID)
	if tok := linkToken(src.URL); tok != "" && SafeID(tok) != SafeID(linkToken(dst.URL)) {
		add = append(add, tok)
	}
	return add
}

// mergeHollowMetadata unions everything a stub can carry into the survivor. It returns safe=false without mutating
// dst when the two records hold different user-authored single-value fields that cannot both fit. Callers then
// leave both files alone.
func (e *Engine) mergeHollowMetadata(dst, src *Item, full bool) (changed, safe bool) {
	if dst == nil || src == nil {
		return false, false
	}
	if dst.CanonicalKey != "" && src.CanonicalKey != "" && dst.CanonicalKey != src.CanonicalKey {
		return false, false
	}
	if itemHasBody(src) {
		return false, false
	}
	before := cloneItemMetadata(*dst)
	if !full {
		// A sighting that has no stored stub behind it may add only what canonical merging allows from another
		// source: where the content was seen, its other names, signals and monotonic sensitivity. Tags, projects,
		// importance, notes, links and ownership annotations stay with the item's owner.
		dst.Aliases = mergeAliases(dst.ID, dst.Aliases, extraHollowAliases(dst, src))
		dst.Signals = kbwire.CanonicalSignals(append(slices.Clone(dst.Signals), src.Signals...))
		dst.Sources = larksyncwire.MergeSources(dst.Sources, e.hollowItemSources(src))
		mergeItemSensitivity(dst, src)
		return !reflect.DeepEqual(before, *dst), true
	}
	if differentNonEmpty(dst.Note, src.Note) && !strings.HasPrefix(src.Note, "unreadable:") {
		return false, false
	}
	if differentNonEmpty(dst.Pinned, src.Pinned) || differentNonEmpty(dst.Summary, src.Summary) {
		return false, false
	}
	if dst.Writer != nil && src.Writer != nil && (dst.Writer.By != src.Writer.By || dst.Writer.Sum != src.Writer.Sum) {
		return false, false
	}
	if dst.Title == "" {
		dst.Title = src.Title
	}
	if dst.URL == "" {
		dst.URL = src.URL
	}
	if dst.Where == "" {
		dst.Where = src.Where
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.At.IsZero() {
		dst.At = src.At
	}
	if dst.Seen.IsZero() {
		dst.Seen = src.Seen
	}
	if dst.ModifiedAt.IsZero() {
		dst.ModifiedAt = src.ModifiedAt
	}
	if dst.Note == "" && !strings.HasPrefix(src.Note, "unreadable:") {
		dst.Note = src.Note
	}
	if dst.Summary == "" {
		dst.Summary = src.Summary
	}
	if dst.Writer == nil && src.Writer != nil {
		w := *src.Writer
		dst.Writer = &w
	}
	if dst.CanonicalKey == "" {
		dst.CanonicalKey = src.CanonicalKey
	}
	if dst.Category == "" && src.Category != "" {
		if sensitive, category := SensitivityOfItem(dst); !sensitive || category != "" {
			dst.Category = src.Category
		}
	}
	if !itemHasBody(dst) && dst.BodyState == "" && src.BodyState != "" && kbwire.ValidBodyState(src.BodyState) {
		dst.BodyState = src.BodyState
	}
	if dst.Importance == "" || importanceRank(src.Importance) < importanceRank(dst.Importance) {
		if src.Importance != "" {
			dst.Importance = src.Importance
		}
	}
	dst.Relevance = max(dst.Relevance, src.Relevance)
	if src.Pinned != "" {
		dst.Pinned = src.Pinned
	}
	dst.Locked = dst.Locked || src.Locked

	dst.Projects = addUnique(dst.Projects, src.Projects...)
	dst.Tags = addUnique(dst.Tags, src.Tags...)
	dst.LockedFields = addUnique(dst.LockedFields, src.LockedFields...)
	dst.Aliases = mergeAliases(dst.ID, dst.Aliases, extraHollowAliases(dst, src))
	dst.Signals = kbwire.CanonicalSignals(append(slices.Clone(dst.Signals), src.Signals...))
	dst.Sources = larksyncwire.MergeSources(dst.Sources, e.hollowItemSources(src))
	if len(src.Provenance) > 0 {
		if dst.Provenance == nil {
			dst.Provenance = map[string]Provenance{}
		}
		for field, provenance := range src.Provenance {
			if _, exists := dst.Provenance[field]; !exists {
				dst.Provenance[field] = provenance
			}
		}
	}
	if len(src.Excluded) > 0 {
		if dst.Excluded == nil {
			dst.Excluded = map[string][]string{}
		}
		for list, ids := range src.Excluded {
			dst.Excluded[list] = addUnique(dst.Excluded[list], ids...)
		}
	}
	mergeItemSensitivity(dst, src)
	return !reflect.DeepEqual(before, *dst), true
}

// overlayMergedItemFields writes the union a hollow merge produced after protectedEntity has restored the
// survivor's locked values. Lists and add-only maps are explicit supersets of the current record; scalar fields
// only fill a value the current record did not have, so a non-empty current fact is never replaced.
func overlayMergedItemFields(incoming, current map[string]json.RawMessage, next *Item) {
	var before Item
	if raw, err := json.Marshal(current); err == nil {
		_ = json.Unmarshal(raw, &before)
	}
	next.Locked = next.Locked || before.Locked
	next.LockedFields = addUnique(before.LockedFields, next.LockedFields...)
	next.Tags = addUnique(before.Tags, next.Tags...)
	next.Projects = addUnique(before.Projects, next.Projects...)
	next.Aliases = mergeAliases(next.ID, next.Aliases, before.Aliases)
	next.Signals = kbwire.CanonicalSignals(append(slices.Clone(before.Signals), next.Signals...))
	next.Sources = larksyncwire.MergeSources(before.Sources, next.Sources)
	next.SensitiveCategories = mergeSensitiveCategories(before.SensitiveCategories, next.SensitiveCategories)
	if before.Pinned != "" {
		next.Pinned = before.Pinned
	}
	if importanceRank(before.Importance) < importanceRank(next.Importance) {
		next.Importance = before.Importance
	}
	next.Relevance = max(next.Relevance, before.Relevance)
	if next.Provenance == nil && len(before.Provenance) > 0 {
		next.Provenance = map[string]Provenance{}
	}
	for field, provenance := range before.Provenance {
		if _, exists := next.Provenance[field]; !exists {
			next.Provenance[field] = provenance
		}
	}
	if next.Excluded == nil && len(before.Excluded) > 0 {
		next.Excluded = map[string][]string{}
	}
	for list, ids := range before.Excluded {
		next.Excluded[list] = addUnique(next.Excluded[list], ids...)
	}
	mergeItemSensitivity(next, &before)
	if excluded := next.Excluded["projects"]; len(excluded) > 0 {
		next.Projects = removeStrings(next.Projects, excluded)
	}

	merged := entityMap(next)
	for _, key := range []string{
		"canonical_key", "aliases", "sources", "signals", "projects", "tags", "importance", "relevance",
		"pinned", "locked", "locked_fields", "provenance", "excluded", "sensitive", "category",
		"sensitive_categories",
	} {
		if raw, ok := merged[key]; ok {
			incoming[key] = raw
		}
	}
	// Fill only absent scalar annotations; existing values were either kept by protectedEntity or are identical
	// because the safety gate refused conflicting non-empty values.
	if len(next.Projects) == 0 {
		delete(incoming, "projects")
	}
	if next.Category == "" {
		delete(incoming, "category")
	}
	for _, key := range []string{"title", "url", "where", "source", "at", "seen", "modified_at", "note", "summary", "writer"} {
		if !rawJSONEmpty(current[key]) || rawJSONEmpty(merged[key]) {
			continue
		}
		incoming[key] = merged[key]
	}
}

func rawJSONEmpty(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case float64:
		return v == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

func (e *Engine) restrictedSightingChanges(dst, src *Item) bool {
	if dst == nil || src == nil {
		return true
	}
	probe := cloneItemMetadata(*dst)
	changed, _ := e.mergeHollowMetadata(&probe, src, false)
	return changed
}

func importanceRank(importance string) int {
	switch importance {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P2":
		return 2
	case "P3":
		return 3
	default:
		return 4
	}
}

func (e *Engine) hollowItemSources(it *Item) []kbwire.SourceRef {
	if len(it.Sources) > 0 {
		return it.Sources
	}
	owner := e.itemSource(it)
	if owner == "" {
		return nil
	}
	entry := sourceEntry
	if owner == gatewaySource {
		entry = larksyncwire.EntryGateway
	}
	return []kbwire.SourceRef{{Channel: owner, Entry: entry}}
}

// convergeHollowPair merges hollowID into canonicalID and removes the hollow file. extra carries an incoming
// connector value that has no file yet (the reverse arrival order). The metadata lock is held across the final
// reread, survivor write and stub removal, so a body or different key written concurrently prevents deletion.
// A nil result means the pair did not pass the safety gates and nothing was written.
func (e *Engine) convergeHollowPair(kind, canonicalID, hollowID string, extra ...*Item) (*Item, bool, error) {
	st := e.Store
	if st == nil || st.ReadOnly() {
		return nil, false, nil
	}
	if hollowID == "" && len(extra) > 0 {
		// Repeated link sightings usually add nothing. Decide that from cached metadata before taking metaMu or
		// rereading the canonical body and stub.
		if meta, ok, err := st.itemMetadata(context.Background(), kind, canonicalID); err == nil && ok {
			anyChange := false
			for _, incoming := range extra {
				if e.restrictedSightingChanges(meta, incoming) {
					anyChange = true
					break
				}
			}
			if !anyChange {
				// Non-nil metadata tells the caller that the canonical match was handled and it must not fall
				// through to PutItem and recreate the absent stub.
				return meta, false, nil
			}
		}
	}
	type commit struct {
		next    *Item
		wrote   bool
		removed bool
	}
	res, err := func() (commit, error) {
		st.metaMu.Lock()
		defer st.metaMu.Unlock()

		canonical, ok := st.Item(kind, canonicalID)
		if !ok || canonical.CanonicalKey == "" {
			return commit{}, nil
		}
		var hollow *Item
		if hollowID != "" && hollowID != canonical.ID {
			hollow, ok = st.Item(canonical.Kind, hollowID)
			if !ok {
				hollow = nil // another writer removed it; only the incoming value remains to merge
			} else {
				if !canonicalPairCompatible(canonical, hollow) || itemHasBody(hollow) {
					return commit{}, nil
				}
			}
		}
		next := *canonical
		changed := false
		if hollow != nil {
			merged, safe := e.mergeHollowMetadata(&next, hollow, true)
			if !safe {
				return commit{}, nil
			}
			changed = merged
		}
		for _, incoming := range extra {
			if incoming == nil || incoming.ID == canonical.ID {
				continue
			}
			if !canonicalPairCompatible(canonical, incoming) && incoming.CanonicalKey == "" {
				// An incoming ID/alias is exactly how a legacy stub names the canonical item; its lookup already
				// established the relationship, so allow it when the caller found this survivor through that name.
				if !slices.Contains(incoming.Aliases, canonical.ID) && incoming.ID != hollowID {
					continue
				}
			}
			if incoming.CanonicalKey != "" && incoming.CanonicalKey != canonical.CanonicalKey {
				continue
			}
			if itemHasBody(incoming) {
				continue
			}
			merged, safe := e.mergeHollowMetadata(&next, incoming, false)
			if !safe {
				return commit{}, nil
			}
			changed = merged || changed
		}
		if hollow == nil && len(extra) == 0 {
			return commit{}, nil
		}

		path := st.entityPath(next.Kind, next.ID)
		current := map[string]json.RawMessage{}
		exists, err := readJSON(path, &current)
		if err != nil {
			return commit{}, err
		}
		if !exists {
			return commit{}, nil
		}
		incoming := protectedEntity(&next, &next.Tagging, current, false)
		overlayMergedItemFields(incoming, current, &next)
		before, _ := json.Marshal(current)
		after, _ := json.Marshal(incoming)
		wrote := !bytes.Equal(before, after)
		if wrote {
			if err := writeJSON(path, incoming); err != nil {
				return commit{}, err
			}
			st.itemMeta.drop(path)
			if entityUpdateAffectsCounts(next.Kind, current, incoming) {
				st.bumpCountsVersion()
			}
			st.invalidateItemAliases(next.Kind)
		}
		restoreWrittenEntity(after, &next)
		if err := st.publishPrivateSummaryLocked(next.Kind, next.ID); err != nil {
			return commit{}, err
		}
		removed := false
		if hollow != nil {
			pathHollow := st.entityPath(hollow.Kind, hollow.ID)
			if err := os.Remove(pathHollow); err != nil && !os.IsNotExist(err) {
				return commit{}, err
			}
			st.itemMeta.drop(pathHollow)
			if err := st.withdrawPrivateSummaryLocked(hollow.Kind, hollow.ID); err != nil {
				return commit{}, err
			}
			st.bumpCountsVersion()
			// Always invalidate after removing the hollow file, even when wrote is true:
			// a concurrent canonicalAliasTargets scan runs without metaMu and may have
			// observed both files between writeJSON and os.Remove at the post-write generation.
			st.invalidateItemAliases(next.Kind)
			removed = true
		}
		return commit{next: &next, wrote: wrote, removed: removed || hollow != nil}, nil
	}()
	if err != nil {
		return nil, false, err
	}
	if res.next == nil {
		return nil, false, nil
	}
	if res.wrote {
		st.notify(res.next.Kind, res.next.ID, "metadata")
	}
	if res.removed && hollowID != "" {
		st.notify(res.next.Kind, hollowID, "metadata")
		st.SearchIndexPurge()
		e.unindex(res.next.Kind, []string{hollowID})
	}
	// Project links are retargeted by the caller after all redirects in the batch are known, and before
	// ensureProjectItemLinks runs, so a migrated exclusion cannot be immediately undone.
	return res.next, res.removed, nil
}

// convergeCanonicalNeighbors checks the IDs and aliases a just-written canonical item knows. These direct file
// lookups cover the usual duplicate without scanning the whole archive on every connector batch.
func (e *Engine) convergeCanonicalNeighbors(canonical *Item, extraNames []string) (*Item, int, error) {
	if canonical == nil || canonical.CanonicalKey == "" {
		return canonical, 0, nil
	}
	next := canonical
	removed := 0
	seen := map[string]bool{}
	var merges []itemRedirect
	defer func() { e.finishItemMerges(merges) }()
	names := append(slices.Clone(next.Aliases), extraNames...)
	for _, name := range names {
		id := SafeID(name)
		if id == "" || id == next.ID || seen[id] {
			continue
		}
		seen[id] = true
		hollow, ok := e.Store.Item(next.Kind, id)
		if !ok || itemHasBody(hollow) || !canonicalPairCompatible(next, hollow) {
			continue
		}
		merged, didRemove, err := e.convergeHollowPair(next.Kind, next.ID, hollow.ID)
		if err != nil {
			return next, removed, err
		}
		if merged != nil {
			next = merged
		}
		if didRemove {
			removed++
			merges = append(merges, itemRedirect{kind: next.Kind, from: hollow.ID, to: next.ID, survivor: merged})
		}
	}
	return next, removed, nil
}

// ReconcileItemAliases scans the three item kinds once and merges every safely hollow alias duplicate it finds.
// It is the offline/stock path: Prune calls it at most once every few hours, and operators/tests can call it
// directly after restoring an archive. List reads never invoke it.
func (e *Engine) ReconcileItemAliases() (int, error) {
	st := e.Store
	if st == nil || st.ReadOnly() {
		return 0, ErrReadOnly
	}
	removed := 0
	var merges []itemRedirect
	defer func() { e.finishItemMerges(merges) }()
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		items := st.Items(kind)
		byID := map[string]*Item{}
		byKey := map[string][]*Item{}
		byName := map[string][]*Item{}
		for _, it := range items {
			byID[it.ID] = it
			if it.CanonicalKey == "" {
				continue
			}
			byKey[it.CanonicalKey] = append(byKey[it.CanonicalKey], it)
			for name := range itemNameSet(it) {
				byName[name] = append(byName[name], it)
			}
		}
		removedIDs := map[string]bool{}
		redirectedTo := map[string]string{}
		resolveTarget := func(id string) *Item {
			seen := map[string]bool{}
			for {
				next, ok := redirectedTo[id]
				if !ok || seen[next] {
					break
				}
				seen[id] = true
				id = next
			}
			if removedIDs[id] {
				return nil
			}
			return byID[id]
		}

		// Converge hollow canonical duplicates first so legacy stubs resolve directly to the live survivor.
		var hollowCanon, hollowLegacy []*Item
		for _, it := range items {
			if !itemIsHollow(it) {
				continue
			}
			if it.CanonicalKey != "" {
				hollowCanon = append(hollowCanon, it)
			} else {
				hollowLegacy = append(hollowLegacy, it)
			}
		}

		reconcileOne := func(hollow *Item) error {
			if removedIDs[hollow.ID] {
				return nil
			}
			var matches []*Item
			if hollow.CanonicalKey != "" {
				matches = byKey[hollow.CanonicalKey]
			} else {
				seen := map[string]bool{}
				for name := range itemNameSet(hollow) {
					for _, canonical := range byName[name] {
						if seen[canonical.ID] {
							continue
						}
						seen[canonical.ID] = true
						matches = append(matches, canonical)
					}
				}
			}
			var candidates []*Item
			seenCand := map[string]bool{}
			keys := map[string]bool{}
			for _, canonical := range matches {
				if canonical.ID == hollow.ID || canonical.CanonicalKey == "" {
					continue
				}
				live := resolveTarget(canonical.ID)
				if live == nil || live.ID == hollow.ID || live.CanonicalKey == "" {
					continue
				}
				if !canonicalPairCompatible(live, hollow) && !canonicalPairCompatible(canonical, hollow) {
					continue
				}
				keys[live.CanonicalKey] = true
				keys[canonical.CanonicalKey] = true
				if !seenCand[live.ID] {
					seenCand[live.ID] = true
					candidates = append(candidates, live)
				}
			}
			if len(candidates) == 0 || len(keys) != 1 {
				return nil // no match, or an ambiguous alias pointing at different canonical entities
			}
			slices.SortStableFunc(candidates, func(a, b *Item) int {
				if preferCanonicalSurvivor(a, b) {
					return -1
				}
				if preferCanonicalSurvivor(b, a) {
					return 1
				}
				return 0
			})
			target := candidates[0]
			if hollow.CanonicalKey != "" && !preferCanonicalSurvivor(target, hollow) {
				return nil // hollow is itself the preferred survivor for this canonical key
			}
			merged, didRemove, err := e.convergeHollowPair(hollow.Kind, target.ID, hollow.ID)
			if err != nil {
				return err
			}
			if didRemove {
				removed++
				removedIDs[hollow.ID] = true
				redirectedTo[hollow.ID] = target.ID
				if merged != nil {
					byID[target.ID] = merged
					for name := range itemNameSet(merged) {
						byName[name] = append(byName[name], merged)
					}
				}
				merges = append(merges, itemRedirect{kind: hollow.Kind, from: hollow.ID, to: target.ID, survivor: merged})
			}
			return nil
		}

		for _, hollow := range hollowCanon {
			if err := reconcileOne(hollow); err != nil {
				return removed, err
			}
		}
		for _, hollow := range hollowLegacy {
			if err := reconcileOne(hollow); err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

func (e *Engine) reconcileHollowItemsDue(now time.Time) int {
	if e.Store == nil || e.Store.ReadOnly() {
		return 0
	}
	e.itemAliasScanMu.Lock()
	if now.Before(e.itemAliasScanNext) {
		e.itemAliasScanMu.Unlock()
		return 0
	}
	e.itemAliasScanNext = now.Add(itemAliasReconcileInterval)
	e.itemAliasScanMu.Unlock()

	removed, err := e.ReconcileItemAliases()
	if err != nil {
		e.logf("canonical alias reconciliation: %v", err)
		e.itemAliasScanMu.Lock()
		e.itemAliasScanNext = time.Time{}
		e.itemAliasScanMu.Unlock()
		return 0
	}
	return removed
}

// itemRedirect is one removed stub and the canonical ID that received its metadata.
type itemRedirect struct {
	kind, from, to string
	survivor       *Item
}

// flattenItemRedirects collapses chained redirects (a -> b, b -> c) into direct links to the final survivor
// so project retargeting and link restoration never point at a removed intermediate ID.
func flattenItemRedirects(merges []itemRedirect) []itemRedirect {
	if len(merges) == 0 {
		return nil
	}
	nextOf := make(map[string]itemRedirect, len(merges))
	for _, m := range merges {
		nextOf[m.kind+"/"+SafeID(m.from)] = m
	}
	out := make([]itemRedirect, 0, len(merges))
	for _, m := range merges {
		cur := m
		seen := map[string]bool{cur.kind + "/" + SafeID(cur.from): true}
		for {
			toKey := cur.kind + "/" + SafeID(cur.to)
			if seen[toKey] {
				break
			}
			nxt, ok := nextOf[toKey]
			if !ok {
				break
			}
			seen[toKey] = true
			cur.to = nxt.to
			if nxt.survivor != nil {
				cur.survivor = nxt.survivor
			}
		}
		if SafeID(cur.from) != SafeID(cur.to) {
			out = append(out, cur)
		}
	}
	return out
}

// finishItemMerges migrates all project references in one pass and only then restores missing project links.
// The order matters: a migrated exclusion must be visible before ensureProjectItemLinks can add the survivor.
func (e *Engine) finishItemMerges(merges []itemRedirect) {
	flat := flattenItemRedirects(merges)
	if len(flat) == 0 {
		return
	}
	e.retargetMergedItemReferencesBatch(flat)
	latest := map[string]*Item{}
	for _, merge := range flat {
		if merge.survivor != nil {
			latest[merge.kind+"/"+merge.to] = merge.survivor
		}
	}
	for _, survivor := range latest {
		e.ensureProjectItemLinks(survivor)
	}
}

// ensureProjectItemLinks restores the kind/id link on every project the survivor is linked to. Explicit user
// exclusions stay off the list.
func (e *Engine) ensureProjectItemLinks(it *Item) {
	if it == nil || len(it.Projects) == 0 {
		return
	}
	key := it.Kind + "/" + SafeID(it.ID)
	for _, slug := range it.Projects {
		if taggingExcludes(&it.Tagging, "projects", slug) {
			continue
		}
		p, ok := e.Store.Project(slug)
		if !ok || slices.Contains(p.Items, key) || taggingExcludes(&p.Tagging, "items", key) {
			continue
		}
		p.Items = addUnique(p.Items, key)
		_ = e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false)
	}
}

// retargetMergedItemReferencesBatch applies every removed item key to survivor key in one read/write pass over
// projects. Exclusions move with the link, so removing a stub from a project cannot become permission to add the
// survivor automatically.
func (e *Engine) retargetMergedItemReferencesBatch(merges []itemRedirect) {
	if len(merges) == 0 {
		return
	}
	byFrom := map[string]itemRedirect{}
	for _, merge := range merges {
		byFrom[merge.kind+"/"+SafeID(merge.from)] = merge
	}
	for _, p := range e.Store.Projects() {
		changed := false
		excluded := cloneStringSliceMap(p.Excluded)
		for from := range byFrom {
			if !slices.Contains(excluded["items"], from) {
				continue
			}
			merge := byFrom[from]
			to := merge.kind + "/" + SafeID(merge.to)
			excluded["items"] = removeStrings(excluded["items"], []string{from})
			excluded["items"] = addUnique(excluded["items"], to)
			changed = true
		}
		items := slices.Clone(p.Items)
		for _, key := range p.Items {
			merge, ok := byFrom[key]
			if !ok {
				continue
			}
			to := merge.kind + "/" + SafeID(merge.to)
			items = slices.DeleteFunc(items, func(v string) bool { return v == key })
			if !slices.Contains(excluded["items"], to) {
				items = addUnique(items, to)
			}
			changed = true
		}
		if ids := excluded["items"]; len(ids) == 0 {
			delete(excluded, "items")
		}
		if !changed {
			continue
		}
		p.Items = items
		p.Excluded = excluded
		_ = e.Store.putEntityOverlay(KindProject, p.Slug, p, &p.Tagging, false,
			func(incoming, current map[string]json.RawMessage) {
				overlayProjectItemLinks(incoming, current, p.Items, merges)
			})
	}
}

// overlayProjectItemLinks keeps concurrent project edits and the current exclusion set while applying the same
// from→to migration. protectedEntity normally restores excluded and any locked items list; this overlay puts the
// explicit migration back without dropping a newer exclusion.
func overlayProjectItemLinks(incoming, current map[string]json.RawMessage, desiredItems []string, merges []itemRedirect) {
	var before Project
	if raw, err := json.Marshal(current); err == nil {
		_ = json.Unmarshal(raw, &before)
	}
	excluded := cloneStringSliceMap(before.Excluded)
	for _, merge := range merges {
		from := merge.kind + "/" + SafeID(merge.from)
		to := merge.kind + "/" + SafeID(merge.to)
		if slices.Contains(excluded["items"], from) {
			excluded["items"] = removeStrings(excluded["items"], []string{from})
			excluded["items"] = addUnique(excluded["items"], to)
		}
	}
	if ids := excluded["items"]; len(ids) == 0 {
		delete(excluded, "items")
	}
	items := addUnique(slices.Clone(before.Items), desiredItems...)
	for _, merge := range merges {
		from := merge.kind + "/" + SafeID(merge.from)
		to := merge.kind + "/" + SafeID(merge.to)
		if !slices.Contains(items, from) {
			continue
		}
		items = removeStrings(items, []string{from})
		if !slices.Contains(excluded["items"], to) {
			items = addUnique(items, to)
		}
	}
	items = removeStrings(items, excluded["items"])
	if len(items) == 0 {
		delete(incoming, "items")
	} else if raw, err := json.Marshal(items); err == nil {
		incoming["items"] = raw
	}
	if len(excluded) == 0 {
		delete(incoming, "excluded")
	} else if raw, err := json.Marshal(excluded); err == nil {
		incoming["excluded"] = raw
	}
}
