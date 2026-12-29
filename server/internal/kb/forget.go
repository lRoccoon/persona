package kb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Forgotten names removed entities so callers can delete their index rows too.
type Forgotten struct {
	Chats, People, Projects []string // Projects: changed associations, marked dirty
	Posts                   []string
	Items                   map[string][]string // kind -> ids
}

// ForgetSource removes a connector's archived entities and their associations.
// archiveSources contains only legacy source names unambiguously owned by this
// connector. Explicit ownership takes precedence over names and ID prefixes.
// Callers stop collection first, including any in-flight source reads.
func (e *Engine) ForgetSource(source string, archiveSources ...string) (Forgotten, error) {
	return e.ForgetSourceWithIndex(source, archiveSources, nil)
}

// ForgetSourceWithIndex removes derived index rows while the canonical files
// still identify them, so a failed index write can be retried.
func (e *Engine) ForgetSourceWithIndex(source string, archiveSources []string, unindex func(string, []string) error) (Forgotten, error) {
	return e.forgetSourceWithIndex(source, archiveSources, unindex, nil, false)
}

// PurgeSourceWithPrepare invalidates mixed-source derived material before removing its associations, so the next
// cognition pass uses live sources. prepare saves the connector's chat selection before any local file is removed.
func (e *Engine) PurgeSourceWithPrepare(source string, archiveSources []string, unindex func(string, []string) error, prepare func([]*Chat) error) (Forgotten, error) {
	return e.forgetSourceWithIndex(source, archiveSources, unindex, prepare, true)
}

func (e *Engine) forgetSourceWithIndex(source string, archiveSources []string, unindex func(string, []string) error, prepare func([]*Chat) error, purge bool) (Forgotten, error) {
	if e.Store.ReadOnly() {
		return Forgotten{}, ErrReadOnly
	}
	sources := append([]string{source}, archiveSources...)
	for _, name := range sources {
		if name == "" || SafeID(name) != name {
			return Forgotten{}, fmt.Errorf("invalid archive source %q", name)
		}
	}
	e.Store.purgeEpoch.Add(1)
	defer e.Store.bumpMutationVersion()
	defer e.Store.bumpCountsVersion()
	defer e.Store.SearchIndexPurge() // what is forgotten leaves the search index at its next update
	e.Store.applyMu.Lock()
	defer e.Store.applyMu.Unlock()
	e.Store.ingestMu.Lock()
	defer e.Store.ingestMu.Unlock()
	e.Store.chatMu.Lock()
	defer e.Store.chatMu.Unlock()
	if err := e.Store.recoverIngests(); err != nil {
		return Forgotten{}, err
	}
	out := Forgotten{Items: map[string][]string{}}
	owned := func(owner, name, id string) bool { return sourceOwns(source, sources, owner, name, id) }
	names := map[string]bool{}
	var chats []*Chat
	if prepare == nil {
		chats = e.Store.Chats()
	} else {
		var err error
		chats, err = e.Store.chatsForPurge()
		if err != nil {
			return out, err
		}
	}
	var selected []*Chat
	for _, c := range chats {
		if owned(c.Connector, c.Source, c.ID) {
			selected = append(selected, c)
			out.Chats = append(out.Chats, c.ID)
			names[c.Name], names[LogSourcePart(c.Name)] = true, true // as written before and since LogSourcePart
		}
	}
	if prepare != nil {
		if err := prepare(selected); err != nil {
			return out, err
		}
	}
	// Old timeline lines carry a display name rather than a chat ID. A shared
	// name cannot safely identify the connector that wrote the line.
	for _, c := range chats {
		if !purge && !slices.Contains(out.Chats, c.ID) {
			delete(names, c.Name)
			delete(names, LogSourcePart(c.Name))
		}
	}
	people := e.Store.People()
	for _, p := range people {
		if owned(p.Connector, p.Source, p.ID) {
			out.People = append(out.People, p.ID)
		} else if !purge {
			_, _, err := e.Store.updatePerson(p.ID, true, nil, func(p *Person) bool {
				kept := slices.DeleteFunc(slices.Clone(p.Chats), func(id string) bool { return slices.Contains(out.Chats, id) })
				removed := len(p.Excluded["chats"])
				taggingInclude(&p.Tagging, "chats", out.Chats...) // the chats the user had removed go with them
				if len(kept) == len(p.Chats) && len(p.Excluded["chats"]) == removed {
					return false
				}
				p.Chats = kept
				return true
			})
			if err != nil {
				return out, err
			}
		}
	}
	for _, c := range chats {
		if slices.Contains(out.Chats, c.ID) {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(c.People), func(id string) bool { return slices.Contains(out.People, id) })
		removed := len(c.Excluded["people"])
		taggingInclude(&c.Tagging, "people", out.People...)
		if len(kept) != len(c.People) || len(c.Excluded["people"]) != removed {
			c.People = kept
			if err := e.Store.putEntity(KindChat, c.ID, c, &c.Tagging, true); err != nil {
				return out, err
			}
		}
	}
	itemKeys := map[string]bool{}
	liveRefs := map[string]bool{}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		for _, it := range e.Store.Items(kind) {
			if it.Source == source || (it.Source == "" && slices.Contains(out.Chats, it.Where)) {
				out.Items[kind] = append(out.Items[kind], it.ID)
				itemKeys[kind+"/"+SafeID(it.ID)] = true
			} else {
				if purge {
					liveRefs[kind+"/"+SafeID(it.ID)] = true
				}
				if slices.Contains(out.Chats, it.Where) {
					it.Where = ""
					if err := e.Store.PutItem(it); err != nil {
						return out, err
					}
				}
			}
		}
	}
	for _, post := range e.Store.MomentPosts() {
		if post.Source == source {
			out.Posts = append(out.Posts, post.ID)
		}
	}
	if purge {
		deletedRefs := maps.Clone(itemKeys)
		linkedPeople := map[string]bool{}
		for _, c := range chats {
			if slices.Contains(out.Chats, c.ID) {
				deletedRefs[KindChat+"/"+c.ID] = true
				for _, id := range append(slices.Clone(c.People), c.Excluded["people"]...) {
					linkedPeople[id] = true
				}
			} else {
				liveRefs[KindChat+"/"+c.ID] = true
			}
		}
		for _, id := range out.People {
			deletedRefs[KindPerson+"/"+id] = true
		}
		for _, id := range out.Posts {
			deletedRefs["moments/"+SafeID(id)] = true
		}
		for _, p := range people {
			if slices.Contains(out.People, p.ID) {
				continue
			}
			if err := e.purgePersonSources(p.ID, source, out.Chats, linkedPeople[p.ID], deletedRefs, liveRefs, unindex); err != nil {
				return out, err
			}
		}
	}
	goneMoment := func(m ProjectMoment) bool { return slices.Contains(out.Posts, m.ID) }
	var cut []string // projects whose timeline lost lines
	var changedProjects []*Project
	for _, p := range e.Store.Projects() {
		before := entityMap(p)
		p.Chats = slices.DeleteFunc(slices.Clone(p.Chats), func(id string) bool { return slices.Contains(out.Chats, id) })
		p.People = slices.DeleteFunc(slices.Clone(p.People), func(id string) bool { return slices.Contains(out.People, id) })
		p.Items = slices.DeleteFunc(slices.Clone(p.Items), func(id string) bool { return itemKeys[id] })
		taggingInclude(&p.Tagging, "chats", out.Chats...)
		taggingInclude(&p.Tagging, "people", out.People...)
		taggingInclude(&p.Tagging, "items", slices.Collect(maps.Keys(itemKeys))...)
		p.Moments = slices.DeleteFunc(slices.Clone(p.Moments), goneMoment)
		if m := p.Merge; m != nil {
			m.Chats = slices.DeleteFunc(m.Chats, func(id string) bool { return slices.Contains(out.Chats, id) })
			m.People = slices.DeleteFunc(m.People, func(id string) bool { return slices.Contains(out.People, id) })
			m.Items = slices.DeleteFunc(m.Items, func(id string) bool { return itemKeys[id] })
			m.Moments = slices.DeleteFunc(m.Moments, func(id string) bool { return slices.Contains(out.Posts, id) })
			m.Evicted = slices.DeleteFunc(m.Evicted, goneMoment)
			m.Moved = slices.DeleteFunc(m.Moved, func(key string) bool {
				k, id, _ := strings.Cut(key, "/")
				return itemKeys[key] || k == KindChat && slices.Contains(out.Chats, id) || k == KindPerson && slices.Contains(out.People, id)
			})
		}
		judged := e.Store.judged(p.Slug)
		judgedChanged := false
		for _, id := range out.Posts {
			if _, ok := judged[id]; ok {
				delete(judged, id)
				judgedChanged = true
			}
		}
		if judgedChanged {
			if err := writeJSON(e.Store.judgedPath(p.Slug), judged); err != nil {
				return out, err
			}
		}
		if reflect.DeepEqual(before, entityMap(p)) {
			continue
		}
		if purge || slices.ContainsFunc(e.Store.timeline(p.Slug), func(line string) bool { return forgottenLogLine(line, names) }) {
			cut = append(cut, p.Slug)
		}
		changedProjects = append(changedProjects, p)
	}
	if err := e.forgetTrash(out.Chats, out.People, out.Posts, itemKeys, names); err != nil {
		return out, err
	}
	// Knowledge points from the forgotten chats, or from timeline lines that were theirs, go too (topics.go).
	topics, err := e.forgetTopicSourcesWithPurge(out.Chats, cut, unindex, purge)
	if len(topics) > 0 {
		out.Items[KindTopic] = topics
	}
	if err != nil {
		return out, err
	}
	for _, p := range changedProjects {
		// Keep the associations until their dependent timeline and topic
		// work is done. A retry can then still find an unfinished project.
		if err := e.Store.dropLogLines(p.Slug, names); err != nil {
			return out, err
		}
		if purge {
			if err := e.invalidateProjectDerivatives(p, unindex); err != nil {
				return out, err
			}
		}
		// Forgetting is the owner's request: the summary that may still hold what was forgotten is rewritten at the
		// next round, not at the end of the rewrite cooldown (pacing.go).
		p.askRewrite()
		var overlay func(map[string]json.RawMessage, map[string]json.RawMessage)
		if purge {
			overlay = func(incoming, _ map[string]json.RawMessage) {
				// Ordinary writers preserve these digest-owned fields.
				// The purge invalidates their supporting evidence.
				if !taggingFieldLocked(&p.Tagging, "one_line") {
					delete(incoming, "one_line")
					delete(incoming, "one_line_needs_summary_review")
				}
				delete(incoming, "field_coverage")
			}
		}
		if err := e.Store.putEntityOverlay(KindProject, p.Slug, p, &p.Tagging, true, overlay); err != nil {
			return out, err
		}
		out.Projects = append(out.Projects, p.Slug)
	}
	if unindex != nil {
		for _, entry := range []struct {
			kind string
			ids  []string
		}{{KindChat, out.Chats}, {KindPerson, out.People}} {
			if err := unindex(entry.kind, entry.ids); err != nil {
				return out, err
			}
		}
		for kind, ids := range out.Items {
			if kind != KindTopic {
				if err := unindex(kind, ids); err != nil {
					return out, err
				}
			}
		}
	}
	var forgottenChats, forgottenPeople []string
	var syncIndex bool
	defer func() {
		for _, id := range forgottenChats {
			e.Store.noteCommunicationStyle(KindChat, id, false)
		}
		for _, id := range forgottenPeople {
			e.Store.noteCommunicationStyle(KindPerson, id, false)
		}
		if syncIndex {
			e.Store.syncIndexIfExists()
		}
	}()
	if len(out.Posts) > 0 {
		defer e.Store.invalidatePrompt()
	}
	e.Store.metaMu.Lock()
	defer e.Store.metaMu.Unlock()
	for _, id := range out.Chats {
		if err := removeForgottenFile(e.Store.historyStatePath(id)); err != nil {
			return out, err
		}
		if err := os.RemoveAll(e.Store.path(KindChat, id)); err != nil {
			return out, err
		}
		e.Store.invalidatePrompt()
		e.Store.meta.drop(e.Store.path(KindChat, id, "meta.json"))
		e.Store.chatFactsIdx.drop(e.Store.path(KindChat, id, "meta.json"))
		e.Store.bumpMutationVersion() // under metaMu, like the write path: no reader sees the removal under the old version
		e.Store.bumpCountsVersion()
		forgottenChats = append(forgottenChats, id)
	}
	for _, id := range out.People {
		if err := os.RemoveAll(e.Store.path(KindPerson, id)); err != nil {
			return out, err
		}
		forgottenPeople = append(forgottenPeople, id)
	}
	for kind, ids := range out.Items {
		for _, id := range ids {
			path := e.Store.entityPath(kind, id)
			if err := removeForgottenFile(path); err != nil {
				return out, err
			}
			if kind == KindDoc || kind == KindMeeting || kind == KindEvent {
				e.Store.itemMeta.drop(path)
				if err := e.Store.withdrawPrivateSummaryLocked(kind, id); err != nil {
					return out, err
				}
			}
		}
	}
	for _, id := range out.Posts {
		for _, ext := range []string{".md", ".json"} {
			if err := removeForgottenFile(filepath.Join(e.Store.momentsDir(), SafeID(id)+ext)); err != nil {
				return out, err
			}
		}
	}
	if _, err := os.Stat(e.Store.momentsDir()); err == nil {
		// Rebuild on retries too: post files may already be gone after an
		// earlier attempt failed while replacing the index.
		if _, err := e.Store.WriteMomentIndex(); err != nil {
			return out, err
		}
	}
	for _, name := range sources {
		if err := removeForgottenFile(filepath.Join(e.Store.Dir, "cursors", name+".json")); err != nil {
			return out, err
		}
		// Preserve import states for explicitly owned chats of another connector.
		remaining := false
		for _, c := range chats {
			if c.Source == name && !slices.Contains(out.Chats, c.ID) {
				remaining = true
				break
			}
		}
		if !remaining {
			if err := e.Store.forgetHistory(name); err != nil {
				return out, err
			}
		}
	}
	if err := e.Store.forgetSelect(source); err != nil {
		return out, err
	}
	_, skipped, relationErr := e.Store.RemoveRelationsBySourceRecover(true, sources...)
	e.noteRelationRecovery(skipped, relationErr)
	relationRefs := make([]string, 0, len(out.People)+len(out.Items[KindTopic]))
	for _, id := range out.People {
		relationRefs = append(relationRefs, KindPerson+"/"+id)
	}
	for _, id := range out.Items[KindTopic] {
		relationRefs = append(relationRefs, KindTopic+"/"+id)
	}
	_, skipped, relationErr = e.Store.RemoveEntityRelationsRecover(relationRefs, true)
	e.noteRelationRecovery(skipped, relationErr)
	if len(out.Chats) > 0 {
		e.Store.sweepAttachmentPoolFromAllChatsLocked()
	}
	if len(out.Chats) > 0 || len(out.Projects) > 0 || len(out.Items[KindTopic]) > 0 {
		syncIndex = true
	}
	return out, nil
}

func (s *Store) chatsForPurge() ([]*Chat, error) {
	ids, err := s.entityIDs(KindChat)
	if err != nil {
		return nil, err
	}
	chats := make([]*Chat, 0, len(ids))
	for _, id := range ids {
		chat, found, err := s.ChatStrict(id)
		if err != nil {
			return nil, err
		}
		if found {
			chats = append(chats, chat)
		}
	}
	return chats, nil
}

func sourceOwns(source string, sources []string, owner, name, id string) bool {
	if owner != "" {
		return owner == source
	}
	return slices.Contains(sources, name) && strings.HasPrefix(id, name+"-")
}

// VerifyForgottenSource reads the canonical metadata again, propagating
// failed reads instead of treating them as an empty archive.
func (e *Engine) VerifyForgottenSource(ctx context.Context, source string, aliases []string) error {
	sources := append([]string{source}, aliases...)
	remaining := errors.New("purge source still present in archive")
	chats, err := e.Store.ChatsContext(ctx)
	if err != nil {
		return err
	}
	for _, c := range chats {
		if sourceOwns(source, sources, c.Connector, c.Source, c.ID) {
			return remaining
		}
	}
	people, err := e.Store.PeopleContext(ctx)
	if err != nil {
		return err
	}
	for _, p := range people {
		if sourceOwns(source, sources, p.Connector, p.Source, p.ID) {
			return remaining
		}
	}
	for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
		items, err := e.Store.ItemsContext(ctx, kind)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.Source == source {
				return remaining
			}
		}
	}
	for _, p := range e.Store.MomentPosts() {
		if p.Source == source {
			return remaining
		}
	}
	return nil
}

func (e *Engine) invalidateProjectDerivatives(p *Project, unindex func(string, []string) error) error {
	// A mixed summary has no claim-level lineage. Remove its generated
	// text immediately and rebuild it from the remaining evidence.
	if p.SummaryOrigin != OriginHuman && !taggingFieldLocked(&p.Tagging, "summary") {
		if err := removeForgottenFile(e.Store.path(KindProject, p.Slug, "summary.md")); err != nil {
			return err
		}
		p.SummaryOrigin = ""
	}
	if !taggingFieldLocked(&p.Tagging, "one_line") {
		p.OneLine = ""
	}
	if !taggingFieldLocked(&p.Tagging, "goal") {
		p.Goal = ""
	}
	if !taggingFieldLocked(&p.Tagging, "my_role") {
		p.MyRole = ""
	}
	if !taggingFieldLocked(&p.Tagging, "keywords") {
		p.Keywords = nil
	}
	if !taggingFieldLocked(&p.Tagging, "tags") {
		p.Tags = nil
	}
	p.FieldCoverage = nil
	if unindex != nil {
		return unindex(KindProject, []string{p.Slug})
	}
	return nil
}

func removeForgottenFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func forgottenLogLine(line string, names map[string]bool) bool {
	rest, ok := strings.CutPrefix(line, "- ")
	if !ok {
		return false
	}
	parts := strings.SplitN(rest, " · ", 3)
	return len(parts) == 3 && names[parts[1]]
}

// dropLogLines rewrites a project's archive shards and active log.md without the lines from forgotten sources.
// Shards left without timeline entries are removed; read-only or symlinked shards fail closed.
func (s *Store) dropLogLines(slug string, names map[string]bool) (err error) {
	if !validProjectSlug(slug) {
		return fmt.Errorf("invalid project slug %q", slug)
	}
	s.lockArchive()
	defer func() {
		s.unlockArchive()
		if err == nil {
			s.notify(KindProject, slug, "log")
		}
	}()
	if _, err := s.settleLogLocked(slug); err != nil {
		return err
	}
	shards, err := s.projectLogShardPaths(slug)
	if err != nil {
		return err
	}
	type shardRewrite struct {
		path   string
		data   []byte
		remove bool
	}
	var rewrites []shardRewrite
	for _, shardPath := range shards {
		info, err := os.Lstat(shardPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return &fs.PathError{Op: "write", Path: shardPath, Err: errors.New("not a regular file")}
		}
		raw, ok, err := readRegularFileStrict(shardPath)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		lines := strings.SplitAfter(string(raw), "\n")
		kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return forgottenLogLine(line, names) })
		if len(kept) == len(lines) {
			continue
		}
		if info.Mode().Perm()&0o200 == 0 {
			return &fs.PathError{Op: "write", Path: shardPath, Err: fs.ErrPermission}
		}
		if !slices.ContainsFunc(kept, func(line string) bool { return strings.HasPrefix(line, "- ") }) {
			rewrites = append(rewrites, shardRewrite{path: shardPath, remove: true})
		} else {
			rewrites = append(rewrites, shardRewrite{path: shardPath, data: []byte(strings.Join(kept, ""))})
		}
	}
	for _, rw := range rewrites {
		if rw.remove {
			if err := os.Remove(rw.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		} else if err := archiveWrite(rw.path, rw.data); err != nil {
			return err
		}
	}
	p := s.path(KindProject, slug, "log.md")
	raw, ok, err := readRegularFileStrict(p)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	lines := strings.SplitAfter(string(raw), "\n")
	kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return forgottenLogLine(line, names) })
	if len(kept) == len(lines) {
		return nil
	}
	return archiveWrite(p, []byte(strings.Join(kept, "")))
}

// ArchiveExclusion uses the same ownership rules as physical deletion.
type ArchiveExclusion struct {
	source  string
	aliases []string
}

func ExcludeArchive(source string, aliases []string) ArchiveExclusion {
	return ArchiveExclusion{source, slices.Clone(aliases)}
}

func (e *Engine) archiveSkip(skip func(string) bool) func(string) bool {
	if e.ArchiveFence == nil || len(e.ArchiveFence()) == 0 {
		return skip
	}
	return func(rel string) bool {
		kind, id, ok := entryOf(rel)
		return ok && e.ArchiveHidden(kind, id) || skip != nil && skip(rel)
	}
}

// ArchiveHidden applies the physical deletion ownership rules before a read.
// Derived summaries cannot be separated by line until cleanup recomputes them.
func (e *Engine) ArchiveHidden(kind, id string) bool {
	if e == nil || e.ArchiveFence == nil {
		return false
	}
	exclusions := e.ArchiveFence()
	if len(exclusions) == 0 {
		return false
	}
	hiddenChat := func(id string) bool { return e.ArchiveHidden(KindChat, id) }
	var owner, source, chat string
	switch kind {
	case KindChat:
		c, ok, err := e.Store.ChatStrict(id)
		if err != nil || !ok {
			return true
		}
		owner, source = c.Connector, c.Source
	case KindPerson:
		p, ok, err := e.Store.PersonStrict(id)
		if err != nil || !ok {
			return true
		}
		if slices.ContainsFunc(p.Chats, hiddenChat) {
			return true
		}
		owner, source = p.Connector, p.Source
	case KindProject:
		p, found, err := e.Store.ProjectStrict(id)
		if err != nil || !found || slices.ContainsFunc(p.Chats, hiddenChat) {
			return true
		}
		for _, ref := range p.Items {
			k, key, ok := strings.Cut(ref, "/")
			if ok && (k == KindDoc || k == KindMeeting || k == KindEvent) && e.ArchiveHidden(k, key) {
				return true
			}
		}
		return false
	case KindTopic:
		t, found := e.Store.Topic(id)
		return !found || slices.ContainsFunc(t.Chats, hiddenChat) || slices.ContainsFunc(t.Projects, func(project string) bool { return e.ArchiveHidden(KindProject, project) })
	case KindDoc, KindMeeting, KindEvent:
		item, ok, err := e.Store.ItemStrict(kind, id)
		if err != nil || !ok {
			return true
		}
		owner, chat = item.Source, item.Where
	default:
		return false
	}
	for _, x := range exclusions {
		if x.source == "" || sourceOwns(x.source, append([]string{x.source}, x.aliases...), owner, source, id) {
			return true
		}
	}
	return owner == "" && chat != "" && e.ArchiveHidden(KindChat, chat)
}
