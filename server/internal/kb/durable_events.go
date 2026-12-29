package kb

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const sourceEventReceipts = ".source-event-receipts"

// sourceEventJournal indexes the immutable receipt files in the KB directory.
// The receipts bridge file commits and Postgres and supply exact replay after
// a lost append. Only the active KB writer creates receipts. The DB relay
// reads them in bounded pages and never carries this lock into a DB call.
type sourceEventJournal struct {
	chatIndex chatEpochIndex

	mu     sync.Mutex
	files  []string
	byID   map[kbwire.SourceEventID]kbwire.EventPosition
	stream kbwire.EventStreamID
	// The latest receipt per private summary, rebuilt lazily after restart.
	privateThrough kbwire.EventPosition
	privateLatest  map[kbwire.SourceID]kbwire.DurableSourceRef
}

func sourceDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ChatRetainSourceID is the durable source coordinate sent to the memory engine.
func ChatRetainSourceID(c *Chat) kbwire.SourceID {
	// ChatID sanitizes its inputs for a path; the exact pair is the identity.
	raw, _ := json.Marshal([]string{c.Source, c.SourceID})
	return kbwire.SourceID(sourceDigest(raw))
}

func chatSourceDigest(c *Chat) string {
	return sourceDigest(chatSourceBytes(c))
}

func chatSourceBytes(c *Chat) []byte {
	// The source owns these fields. Compression, tags and links are derived.
	raw, _ := json.Marshal([]string{c.State, c.StateAt.UTC().Format(time.RFC3339Nano), c.SourceURL})
	return raw
}

func sourceEventID(ref kbwire.DurableSourceRef) kbwire.SourceEventID {
	if ref.Kind == kbwire.SourceRemember {
		raw, _ := json.Marshal([]string{ref.Kind, string(ref.DocID), string(ref.SourceEpoch), string(ref.SourceRevision), ref.ObservedAt.UTC().Format(time.RFC3339Nano)})
		return kbwire.SourceEventID(sourceDigest(raw))
	}
	// Keep the original chat identity byte-for-byte: existing receipts and source epochs survive an upgrade.
	raw, _ := json.Marshal([]string{string(ref.SourceID), string(ref.SourceEpoch), string(ref.SourceRevision)})
	return kbwire.SourceEventID(sourceDigest(raw))
}

func (s *Store) recordEvents() bool { return s.RecordSourceEvents != nil && s.RecordSourceEvents() }

// prepareSourceEvent runs before the ingest intent is installed, under the
// archive locks. Every recovery reuses the intent's revision and references.
func (s *Store) prepareSourceEvent(in *ingestIntent) error {
	var next, before Chat
	if err := json.Unmarshal(in.Meta, &next); err != nil {
		return err
	}
	if next.Source == "" || next.SourceID == "" || ChatID(next.Source, next.SourceID) != next.ID {
		// Legacy files without an exact source identity cannot prove a revision.
		return nil
	}
	exists, err := readJSON(s.entityPath(KindChat, next.ID), &before)
	if err != nil {
		return err
	}
	metadataChanged := chatSourceDigest(&before) != chatSourceDigest(&next)
	if !metadataChanged && len(in.Days) == 0 {
		return nil
	}
	epoch := before.SourceEpoch
	// First enrollment of a pre-existing archive must not opt its history
	// into backfill. A recreated chat starts with a complete new snapshot.
	prior := before.SourceRevision != ""
	if epoch == "" && exists && before.SourceRevision == "" {
		epoch, prior, err = s.recoverChatEpoch(&before)
		if err != nil {
			return err
		}
	}
	replacement := epoch == "" && (prior || !exists)
	if replacement {
		if err := s.includeEpochDays(in); err != nil {
			return err
		}
	}
	var days []string
	for day := range in.Days {
		days = append(days, day)
	}
	slices.Sort(days)
	at := time.Now().In(s.zoneLocked())
	var refs []kbwire.DurableSourceRef
	if metadataChanged {
		refs = append(refs, kbwire.DurableSourceRef{Digest: chatSourceDigest(&next)})
	}
	for _, day := range days {
		// An ingest/repair only names day snapshots which it is about to replace.
		refs = append(refs, kbwire.DurableSourceRef{Day: day, Digest: sourceDigest(in.Days[day])})
	}
	if epoch == "" {
		epoch = kbwire.SourceEpoch(rand.Text())
	}
	revision := kbwire.SourceRevision(rand.Text())
	for i := range refs {
		refs[i].EpochStart = replacement
		refs[i].SourceID = ChatRetainSourceID(&next)
		refs[i].SourceEpoch = epoch
		refs[i].SourceRevision = revision
		refs[i].ChatID = kbwire.ArchiveChatID(next.ID)
		refs[i].ObservedAt = at
	}
	kind := kbwire.SourceCommitted
	if exists {
		kind = kbwire.SourceUpdated
	}
	event := kbwire.DurableEvent{EventID: sourceEventID(refs[0]), Kind: kind, SourceRefs: refs, ObservedAt: at}
	// Keep the existing protected metadata, including fields this build does
	// not own. Both revision fields are archive-owned.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(in.Meta, &fields); err != nil {
		return err
	}
	fields["source_revision"], _ = json.Marshal(revision)
	fields["source_epoch"], _ = json.Marshal(epoch)
	in.Meta, err = json.MarshalIndent(fields, "", "  ")
	in.Event = &event
	return err
}

// The intent is the proof of these references even if recovery takes place
// after a restart. Reject a damaged or mismatched event before changing files.
func (in *ingestIntent) validSourceEvent(c *Chat) bool {
	if in.Event == nil {
		return true // old intents remain recoverable
	}
	event := in.Event
	if event.StreamID != "" || event.Position != 0 || len(event.SourceRefs) == 0 || event.EventID != sourceEventID(event.SourceRefs[0]) ||
		(event.Kind != kbwire.SourceCommitted && event.Kind != kbwire.SourceUpdated) || event.ObservedAt.IsZero() {
		return false
	}
	for _, ref := range event.SourceRefs {
		if ref.ChatID != kbwire.ArchiveChatID(c.ID) || ref.SourceID != ChatRetainSourceID(c) || ref.SourceEpoch != c.SourceEpoch || ref.SourceRevision != c.SourceRevision ||
			ref.SourceEpoch == "" || ref.SourceRevision == "" || !event.ObservedAt.Equal(ref.ObservedAt) {
			return false
		}
		digest := chatSourceDigest(c)
		if ref.Day != "" {
			raw, ok := in.Days[ref.Day]
			if !ok {
				return false
			}
			digest = sourceDigest(raw)
		}
		if digest != ref.Digest {
			return false
		}
	}
	return true
}

func (s *Store) sourceEventPath() string {
	return filepath.Join(s.Dir, sourceEventReceipts)
}

func validSourceEventID(id string) bool {
	if len(id) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *Store) loadSourceEventsLocked() error {
	j := &s.sourceEvents
	if j.byID != nil {
		return nil
	}
	dir, err := os.ReadDir(s.sourceEventPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	files := make([]string, 0, len(dir))
	byID := make(map[kbwire.SourceEventID]kbwire.EventPosition, len(dir))
	for _, entry := range dir {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue // an interrupted atomic write leaves only its temporary file
		}
		prefix, id, ok := strings.Cut(strings.TrimSuffix(name, ".json"), "-")
		position, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil || !ok || position != int64(len(files)+1) || !validSourceEventID(id) || entry.IsDir() {
			return errors.New("invalid source event receipt sequence")
		}
		key := kbwire.SourceEventID(id)
		if _, dup := byID[key]; dup {
			return errors.New("duplicate source event receipt identity")
		}
		byID[key] = kbwire.EventPosition(position)
		files = append(files, name)
		if position == 1 {
			j.stream = kbwire.EventStreamID(key)
		}
	}
	j.chatIndex = chatEpochIndex{}
	j.files, j.byID = files, byID
	return nil
}

// publishSourceEvent writes the minimal commit receipt before retiring the
// file intent. Postgres can be down, or every consumer can be stopped, without
// delaying the raw archive or its old cursor. A replay is keyed by EventID.
func (s *Store) publishSourceEvent(event kbwire.DurableEvent) error {
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return err
	}
	if !validSourceEventID(string(event.EventID)) || len(event.SourceRefs) == 0 {
		return errors.New("invalid source event receipt")
	}
	if _, ok := j.byID[event.EventID]; ok {
		stored, err := s.readSourceEventLocked(j.byID[event.EventID])
		if err != nil {
			return err
		}
		if stored.Kind != event.Kind || !stored.ObservedAt.Equal(event.ObservedAt) || !slices.EqualFunc(stored.SourceRefs, event.SourceRefs, sameSourceRef) {
			return errors.New("conflicting source event receipt")
		}
		return nil
	}
	if j.stream == "" {
		j.stream = kbwire.EventStreamID(event.EventID)
	}
	event.StreamID = j.stream
	event.Position = kbwire.EventPosition(len(j.files) + 1)
	name := fmt.Sprintf("%020d-%s.json", event.Position, event.EventID)
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := s.writeIngest(filepath.Join(s.sourceEventPath(), name), raw); err != nil {
		// Either the old directory or the newly installed file may be visible.
		// Rebuild the index on retry before assigning another position.
		j.byID, j.files, j.stream = nil, nil, ""
		j.privateThrough, j.privateLatest = 0, nil
		return err
	}
	if len(j.files) == 0 {
		// The first receipt also creates its directory under the KB root.
		if d, err := os.Open(s.Dir); err == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	}
	j.files = append(j.files, name)
	j.byID[event.EventID] = event.Position
	return nil
}

// SourceEventHead identifies this archive's stream and its last committed
// receipt. A different KB directory starts its own stream and checkpoints.
func (s *Store) SourceEventHead() (kbwire.EventStreamID, kbwire.EventPosition, error) {
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return "", 0, err
	}
	return j.stream, kbwire.EventPosition(len(j.files)), nil
}

func (s *Store) readSourceEventLocked(position kbwire.EventPosition) (kbwire.DurableEvent, error) {
	j := &s.sourceEvents
	var event kbwire.DurableEvent
	ok, err := readRegularJSONStrict(filepath.Join(s.sourceEventPath(), j.files[position-1]), &event)
	if err != nil {
		return event, err
	}
	if !ok || event.StreamID != j.stream || event.Position != position || j.byID[event.EventID] != position {
		return event, errors.New("missing or invalid source event receipt")
	}
	return event, nil
}

func sameSourceRef(a, b kbwire.DurableSourceRef) bool {
	return a.Equal(b)
}

// SourceEventReceipts reads a bounded page of committed receipts. The DB
// outbox uses these exact positions, including when reconciling a missing row.
func (s *Store) SourceEventReceipts(after kbwire.EventPosition, limit int) ([]kbwire.DurableEvent, error) {
	if after < 0 || limit <= 0 || limit > kbwire.SourceEventPageMost {
		return nil, errors.New("invalid source event page")
	}
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return nil, err
	}
	var events []kbwire.DurableEvent
	for i := int64(after); i < int64(len(j.files)) && len(events) < limit; i++ {
		event, err := s.readSourceEventLocked(kbwire.EventPosition(i + 1))
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}

func (s *Store) hasSourceRef(ref kbwire.DurableSourceRef) (bool, error) {
	return s.matchSourceRef(ref, false)
}

func (s *Store) matchSourceRef(ref kbwire.DurableSourceRef, logLine bool) (bool, error) {
	j := &s.sourceEvents
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := s.loadSourceEventsLocked(); err != nil {
		return false, err
	}
	position, ok := j.byID[sourceEventID(ref)]
	if !ok && ref.Kind == kbwire.SourceRemember {
		// Older writers keyed a remember event by revision alone. Still verify the full reference below.
		raw, _ := json.Marshal([]string{ref.Kind, string(ref.DocID), string(ref.SourceEpoch), string(ref.SourceRevision)})
		position, ok = j.byID[kbwire.SourceEventID(sourceDigest(raw))]
	}
	if !ok {
		return false, nil
	}
	event, err := s.readSourceEventLocked(position)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(event.SourceRefs, func(stored kbwire.DurableSourceRef) bool {
		// Only a locally reconstructed log row may reuse its published time.
		if logLine && ref.Kind == kbwire.SourceSummary && strings.HasPrefix(string(ref.SourceRevision), "log-") {
			ref.ObservedAt = stored.ObservedAt
		}
		return sameSourceRef(ref, stored)
	}), nil
}

// ReadSourceRef takes the source metadata and the retained bytes under the
// same archive lock as verification. The caller must apply its current
// authorization before delivering any material outside the archive.
func (s *Store) ReadSourceRef(ref kbwire.DurableSourceRef) (*Chat, []byte, kbwire.SourceAvailability, error) {
	id := string(ref.ChatID)
	if ref.SourceID == "" || ref.SourceRevision == "" || ref.SourceEpoch == "" || ref.Digest == "" || id == "" || SafeID(id) != id {
		return nil, nil, kbwire.SourceUnverified, nil
	}
	s.lockArchive()
	defer s.unlockArchive()
	if known, err := s.hasSourceRef(ref); !known || err != nil {
		return nil, nil, kbwire.SourceUnverified, err
	}
	if err := s.pendingIngestLocked(id); err != nil {
		return nil, nil, kbwire.SourceUnavailable, err
	}
	c, ok, err := s.ChatStrict(id)
	if err != nil || !ok {
		return nil, nil, kbwire.SourceUnavailable, err
	}
	if ChatRetainSourceID(c) != ref.SourceID || c.SourceEpoch != ref.SourceEpoch {
		return nil, nil, kbwire.SourceUnavailable, nil
	}
	raw := chatSourceBytes(c)
	if ref.Day != "" {
		if _, err := time.Parse(time.DateOnly, ref.Day); err != nil {
			return nil, nil, kbwire.SourceUnverified, nil
		}
		raw, ok, err = readRegularFileStrict(s.path(KindChat, c.ID, "messages", ref.Day+".md"))
		if err != nil || !ok {
			return nil, nil, kbwire.SourceUnavailable, err
		}
	}
	if sourceDigest(raw) != ref.Digest {
		return c, raw, kbwire.SourceSuperseded, nil
	}
	return c, raw, kbwire.SourceAvailable, nil
}
