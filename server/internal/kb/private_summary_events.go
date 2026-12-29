package kb

import (
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Private entities use the existing summary stream, including when their
// authoritative text lives in an item JSON file instead of summary.md.
func privateSummaryKind(prefix string) string {
	kind := prefix + "s"
	switch kind {
	case KindTopic, KindDoc, KindMeeting, KindEvent, KindRecording:
		return kind
	}
	return ""
}

// Only the owner retain path may publish direct edits. A replay must still
// match the fields the owner submitted, even after a later edit.
func (s *Store) publishPrivateEdit(kind, id string, u UserUpdate) error {
	if !s.recordEvents() {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	var current struct {
		Name string
		Note string
	}
	ok, err := readRegularJSONStrict(s.entityPath(kind, id), &current)
	if err != nil || !ok || (u.Note != "" && current.Note != oneLine(u.Note)) || (kind == KindTopic && u.Name != "" && current.Name != oneLine(u.Name)) {
		return err
	}
	if u.LocalOnly {
		return s.withdrawPrivateSummaryLocked(kind, id)
	}
	return s.publishPrivateSummaryLocked(kind, id)
}

func (s *Store) publishPrivateSummary(kind, id string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.publishPrivateSummaryLocked(kind, id)
}

func (s *Store) publishPrivateSummaryLocked(kind, id string) error {
	if !s.recordEvents() {
		return nil
	}
	prefix := strings.TrimSuffix(kind, "s")
	if privateSummaryKind(prefix) != kind {
		return nil
	}
	source := prefix + ":" + SafeID(id)
	m, err := s.readSummaryLocked(source)
	if err != nil {
		return err
	}
	if m.Ref.SourceID == "" {
		return s.withdrawPrivateSummaryLocked(kind, id)
	}
	return s.publishSummaryRef(m.Ref)
}

// Recheck linked project policy on publication, on reload and immediately
// before dispatch. A link never confers the project's sharing grant.
func (s *Store) privateSummaryProjects(projects []string) (bool, error) {
	for _, slug := range projects {
		p, ok, err := s.ProjectStrict(slug)
		if err != nil || !ok || p.Slug != slug || !p.Live() || p.LocalOnly || p.referenceOnly() || p.Status == "ignored" || len(p.SensitiveCategories) > 0 {
			return false, err
		}
	}
	return true, nil
}

func (s *Store) privateSummaryLocked(kind, id string, ref kbwire.DurableSourceRef) (kbwire.RetainMaterial, error) {
	var empty kbwire.RetainMaterial
	var projects []string
	var title, label, content string
	var stamp time.Time
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		it, ok, err := s.ItemStrict(kind, id)
		if err != nil || !ok || it.Kind != kind || SafeID(it.ID) != id || IsUserRemember(it) || len(it.SensitiveCategories) > 0 || DocSensitive(SensitivityOfItem(it)) {
			return empty, err
		}
		projects, title = it.Projects, it.Title
		label = map[string]string{KindDoc: "Document", KindMeeting: "Meeting", KindEvent: "Event"}[kind]
		var parts []string
		for _, part := range []string{it.Summary, it.Content, it.Note} {
			if strings.TrimSpace(part) != "" && !slices.Contains(parts, part) {
				parts = append(parts, part)
			}
		}
		content = strings.Join(parts, "\n\n")
		if content == "" && kind == KindDoc {
			content = title
		}
		info, err := os.Stat(s.entityPath(kind, id))
		if err != nil {
			return empty, err
		}
		stamp = info.ModTime()
	case KindTopic:
		var t Topic
		ok, err := readRegularJSONStrict(s.entityPath(kind, id), &t)
		if err != nil || !ok || t.Slug != id || len(t.SensitiveCategories) > 0 {
			return empty, err
		}
		projects, title, label = t.Projects, t.Name, "Topic summary"
		// The metadata lists only the most frequent links. All points
		// contribute to the summary, including those beyond that limit.
		var points topicFile
		if _, err := readRegularJSONStrict(s.path(kind, id, topicPointsFile), &points); err != nil {
			return empty, err
		}
		for _, point := range points.Points {
			for _, src := range point.Sources {
				switch src.Kind {
				case KindProject:
					projects = addUnique(projects, src.ID)
				case KindChat:
					t.Chats = addUnique(t.Chats, src.ID)
				}
			}
		}
		for _, chatID := range t.Chats {
			chat, found, err := s.ChatStrict(chatID)
			if err != nil || !found || chat.ID != chatID || len(chat.SensitiveCategories) > 0 {
				return empty, err
			}
		}
		content, stamp, err = s.privateSummaryFiles(kind, id, []string{"summary.md"})
		if err != nil {
			return empty, err
		}
	case KindRecording:
		for _, journal := range []string{recordingJournal, kbdocCommitJournalFile} {
			if _, err := os.Lstat(s.path(kind, id, journal)); !os.IsNotExist(err) {
				return empty, err
			}
		}
		var r Recording
		ok, err := readRegularJSONStrict(s.entityPath(kind, id), &r)
		if err != nil || !ok || string(r.ID) != id || !r.Complete || r.Trimmed() || len(r.SensitiveCategories) > 0 {
			return empty, err
		}
		projects, title, label = r.Projects, r.Name, "Recording"
		// The transcript is local input to summarization. Never load it into
		// a retain request, even when no summary or minutes exist yet.
		files := []string{"summary.md"}
		if r.MinutesRev != 0 && r.MinutesRev == r.Revision {
			files = append(files, "minutes.md")
		}
		content, stamp, err = s.privateSummaryFiles(kind, id, files)
		if err != nil {
			return empty, err
		}
	default:
		return empty, nil
	}
	if len(content) > kbwire.RetainContentMost || !utf8.ValidString(content) || strings.ContainsRune(content, 0) || strings.TrimSpace(content) == "" {
		return empty, nil
	}
	if allowed, err := s.privateSummaryProjects(projects); err != nil || !allowed {
		return empty, err
	}
	ref.ChatID = kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(ref.SourceID)))
	ref.ObservedAt = stamp.UTC()
	return summaryRevision(kbwire.RetainMaterial{ArchiveSource: kbwire.SourceSummary, Context: kbwire.RetainContext(label, title)}, ref, []byte(content)), nil
}

func (s *Store) privateSummaryFiles(kind, id string, files []string) (string, time.Time, error) {
	var parts []string
	var stamp time.Time
	for _, name := range files {
		path := s.path(kind, id, name)
		raw, ok, err := readRegularFileStrict(path)
		if err != nil {
			return "", stamp, err
		}
		if !ok || strings.TrimSpace(string(raw)) == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", stamp, err
		}
		if info.ModTime().After(stamp) {
			stamp = info.ModTime()
		}
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n\n"), stamp, nil
}

// An empty or restricted first write must not expose a new coordinate.
// Retire only a previously published source, once per prior revision. Use
// the same epoch and a new journal position so late retries cannot withdraw
// a newer replacement. The caller serializes this with writes under metaMu.
func (s *Store) withdrawPrivateSummaryLocked(kind, id string) error {
	prefix := strings.TrimSuffix(kind, "s")
	if privateSummaryKind(prefix) != kind || !s.recordEvents() {
		return nil
	}
	ref, err := s.lastPrivateSummary(kbwire.SourceID(prefix + ":" + SafeID(id)))
	if err != nil || ref.SourceID == "" || strings.HasPrefix(string(ref.SourceRevision), "withdraw-") {
		return err
	}
	ref.SourceRevision = kbwire.SourceRevision("withdraw-" + string(sourceEventID(ref)))
	ref.Digest = sourceDigest(nil)
	return s.publishSummaryRef(ref)
}

func (s *Store) lastPrivateSummary(source kbwire.SourceID) (kbwire.DurableSourceRef, error) {
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return kbwire.DurableSourceRef{}, err
	}
	if j.privateLatest == nil {
		j.privateLatest = make(map[kbwire.SourceID]kbwire.DurableSourceRef)
	}
	for j.privateThrough < kbwire.EventPosition(len(j.files)) {
		event, err := s.readSourceEventLocked(j.privateThrough + 1)
		if err != nil {
			return kbwire.DurableSourceRef{}, err
		}
		for _, ref := range event.SourceRefs {
			if ref.Kind != kbwire.SourceSummary {
				continue
			}
			prefix, _, _ := strings.Cut(string(ref.SourceID), ":")
			if privateSummaryKind(prefix) != "" {
				j.privateLatest[ref.SourceID] = ref
			}
		}
		j.privateThrough = event.Position
	}
	return j.privateLatest[source], nil
}
