package kb

import (
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// ReserveRetainDispatch rechecks the source under the metadata write lock.
// The caller releases it when the request frame is sent or the call fails.
func (s *Store) ReserveRetainDispatch(material kbwire.RetainMaterial) (func(), error) {
	s.metaMu.Lock()
	categories, current, err := s.retainClassification(material)
	if err == nil && (!current || slices.ContainsFunc(categories, func(cat string) bool {
		return !kbwire.IsSensitiveCategory(strings.ToLower(strings.TrimSpace(cat)))
	}) || !slices.Equal(normalizeSensitiveCategories(categories), material.Categories)) {
		err = kbwire.ErrRetainClassificationChanged
	}
	if err != nil {
		s.metaMu.Unlock()
		return nil, err
	}
	return sync.OnceFunc(s.metaMu.Unlock), nil
}

func (s *Store) retainClassification(material kbwire.RetainMaterial) ([]string, bool, error) {
	ref := material.Ref
	switch ref.Kind {
	case kbwire.SourceRemember:
		item, found, err := s.ItemStrict(KindDoc, string(ref.DocID))
		if err != nil || !found || !IsUserRemember(item) {
			return nil, false, err
		}
		if material.SharedWithWorkers && (len(item.Projects) > 0 || material.Project != "") {
			if len(item.Projects) != 1 || material.Project == "" || item.Projects[0] != material.Project {
				return nil, false, nil
			}
			p, found, err := s.ProjectStrict(material.Project)
			if err != nil || !found || p.Slug != material.Project || p.LocalOnly || !p.Live() || p.Status == "ignored" || len(p.SensitiveCategories) > 0 {
				return nil, false, err
			}
		}
		return item.SensitiveCategories, material.SharedWithWorkers == SharedRemember(item) && RememberSource(item) == string(ref.SourceID) && item.Revision == ref.Revision && sourceDigest([]byte(item.Content)) == ref.Digest, nil
	case kbwire.SourceSummary:
		kind, id, ok := SummarySourceEntity(string(ref.SourceID))
		switch kind {
		case KindDoc, KindMeeting, KindEvent, KindTopic, KindRecording:
			current, err := s.currentSummaryLocked(ref)
			return current.Categories, current.Ref.Equal(ref) && current.ArchiveSource == material.ArchiveSource && current.Connector == material.Connector && !material.SharedWithWorkers && material.Project == "", err
		}
		if !ok {
			return nil, false, nil
		}
		if kind == KindPerson || kind == KindChat {
			current, err := s.currentSummaryLocked(ref)
			return current.Categories, current.Ref.Equal(ref) && current.Connector == material.Connector && current.ArchiveSource == material.ArchiveSource && !material.SharedWithWorkers, err
		}
		if kind == KindProject {
			p, found, err := s.ProjectStrict(id)
			if err != nil || !found || !p.Live() || p.Status == "ignored" || p.referenceOnly() {
				return nil, false, err
			}
			current, err := s.currentSummaryLocked(ref)
			return p.SensitiveCategories, current.Ref.Equal(ref) && !p.LocalOnly, err
		}
	}
	chat, found, err := s.ChatStrict(string(ref.ChatID))
	if err != nil || !found || chat.Source != material.ArchiveSource || chat.Connector != material.Connector {
		return nil, false, err
	}
	return chat.SensitiveCategories, chat.SourceEpoch == ref.SourceEpoch && ChatRetainSourceID(chat) == ref.SourceID, nil
}
