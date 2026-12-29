package kb

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// chatEpochIndex is protected by sourceEventJournal.mu.
type chatEpochIndex struct {
	latest  map[kbwire.SourceID]kbwire.DurableSourceRef
	indexed int
}

// A downgraded PutChat wrote the old typed Chat back to meta.json,
// dropping both revision fields. Recover only from the latest receipt for
// the exact source, never from an earlier incarnation of a recreated chat.
// Build the repair index lazily, only when an existing chat lost its fields.
// The boolean distinguishes a replacement from first enrollment.
func (s *Store) recoverChatEpoch(c *Chat) (kbwire.SourceEpoch, bool, error) {
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return "", false, err
	}
	idx := &j.chatIndex
	if idx.latest == nil {
		idx.latest = make(map[kbwire.SourceID]kbwire.DurableSourceRef)
	}
	for idx.indexed < len(j.files) {
		event, err := s.readSourceEventLocked(kbwire.EventPosition(idx.indexed + 1))
		if err != nil {
			return "", false, err
		}
		for _, ref := range event.SourceRefs {
			if ref.Kind == "" && (ref.Day != "" || idx.latest[ref.SourceID].SourceEpoch != ref.SourceEpoch) {
				idx.latest[ref.SourceID] = ref
			}
		}
		idx.indexed++
	}
	ref, ok := idx.latest[ChatRetainSourceID(c)]
	if !ok || string(ref.ChatID) != c.ID || c.Created.IsZero() || c.Created.After(ref.ObservedAt) || ref.Day == "" {
		return "", ok, nil
	}
	raw, found, err := s.chatDaySnapshot(c.ID, ref.Day)
	if err != nil || !found || sourceDigest(raw) != ref.Digest {
		return "", true, err
	}
	return ref.SourceEpoch, true, nil
}

func (s *Store) chatDaySnapshot(id, day string) ([]byte, bool, error) {
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return nil, false, err
	}
	return readRegularFileStrict(s.path(KindChat, id, "messages", day+".md"))
}

// Freeze the complete replacement in the existing replayable intent.
// The incoming day wins over its old on-disk bytes.
func (s *Store) includeEpochDays(in *ingestIntent) error {
	days, err := s.messageDays(in.ChatID)
	if err != nil {
		return err
	}
	for _, day := range days {
		if _, ok := in.Days[day]; ok {
			continue
		}
		raw, found, err := s.chatDaySnapshot(in.ChatID, day)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("missing chat day during epoch replacement")
		}
		if in.Days == nil {
			in.Days = map[string][]byte{}
		}
		in.Days[day] = raw
	}
	return nil
}
