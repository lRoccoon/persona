package kb

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
)

const (
	ingestJournal    = ".ingest.json"
	ingestReceipts   = ".receipts.json"
	ingestReceiptLog = ".receipts.log"
)

// Receipts belong to the exact source/chat pair, not its sanitized directory name.
// At bounds their lifetime by text retention, including after a timezone change.
type messageReceipts struct {
	Gen    uint64               `json:"gen,omitempty"`
	Source string               `json:"source"`
	Chat   string               `json:"chat"`
	IDs    map[string]time.Time `json:"ids"`
	// Lines binds a receipt to the rendered speaker and body, without keeping another copy of the text.
	Lines map[string]messageReceiptLine `json:"lines,omitempty"`
}

type messageReceiptLine struct {
	Hash string `json:"hash"`
	Mine bool   `json:"mine"`
}

type messageReceiptEntries struct {
	IDs   map[string]time.Time          `json:"ids,omitempty"`
	Lines map[string]messageReceiptLine `json:"lines,omitempty"`
}

// An intent is installed before changing the archive. Replaying it repeats the day and
// metadata replacements and the same receipt and ledger assignments.
// Only one writer owns a Store directory; chatMu, mu and metaMu serialize its callers.
type ingestIntent struct {
	Version int               `json:"version"`
	ChatID  string            `json:"chat_id"`
	Days    map[string][]byte `json:"days"`
	Meta    json.RawMessage   `json:"meta"`

	// Version 1 also serves whole-file repairs that delete or replace existing entries.
	Receipts  *messageReceipts `json:"receipts,omitempty"`
	Retention json.RawMessage  `json:"retention,omitempty"`

	ReceiptDelta   *archiveDelta[messageReceiptEntries]        `json:"receipt_delta,omitempty"`
	RetentionDelta *archiveDelta[map[string]map[string]string] `json:"retention_delta,omitempty"`
	RetentionRule  *string                                     `json:"retention_rule,omitempty"` // default rule when creating a ledger, including ""
}

// ingestLine is a line Ingest writes, with its deciding rule (the ledger's) and whether it is late: older than lines
// written before it (the mine rule's context, stored once the owner's message came), so it goes in at its time
// instead of at the end.
type ingestLine struct {
	Line
	rule string
	late bool
}

func archiveWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(path, data, 0o600)
}

func (s *Store) writeIngest(path string, data []byte) error {
	if s.ingestWrite != nil {
		return s.ingestWrite(path, data)
	}
	return archiveWrite(path, data)
}

func (s *Store) receipts(source, chat, id string) (messageReceipts, error) {
	r, ok, err := s.readReceipts(id)
	if err != nil {
		return r, err
	}
	if !ok {
		return messageReceipts{Source: source, Chat: chat, IDs: map[string]time.Time{}}, nil
	}
	if r.Source != source || r.Chat != chat {
		return r, fmt.Errorf("archive identity mismatch for %s", id)
	}
	return r, nil
}

// readReceipts loads the baseline and replays its log. The baseline owns the source and chat identity.
func (s *Store) readReceipts(id string) (messageReceipts, bool, error) {
	var r messageReceipts
	ok, err := readJSON(s.path(KindChat, id, ingestReceipts), &r)
	if err != nil || !ok {
		return messageReceipts{}, false, err
	}
	if r.IDs == nil {
		return messageReceipts{}, false, fmt.Errorf("archive identity mismatch for %s", id)
	}
	if err := replayArchiveDeltas(s.path(KindChat, id, ingestReceiptLog), r.Gen, func(entries messageReceiptEntries) {
		maps.Copy(r.IDs, entries.IDs)
		if len(entries.Lines) > 0 && r.Lines == nil {
			r.Lines = make(map[string]messageReceiptLine)
		}
		maps.Copy(r.Lines, entries.Lines)
	}); err != nil {
		return messageReceipts{}, false, err
	}
	return r, true, nil
}

// ingestState runs under chatMu. Live ingestion and alignment repairs also hold ingestMu;
// cleanup may retire receipts while attachment downloads are in progress.
func (s *Store) ingestState(source string, sc SourceChat, cut time.Time) (*Chat, bool, messageReceipts, error) {
	id := ChatID(source, sc.ID)
	if err := s.recoverIngest(id); err != nil {
		return nil, false, messageReceipts{}, err
	}
	r, err := s.receipts(source, sc.ID, id)
	if err != nil {
		return nil, false, r, err
	}
	var c Chat
	exists, err := readJSON(s.entityPath(KindChat, id), &c)
	if err != nil {
		return nil, false, r, err
	}
	if exists && (c.Source != source || c.SourceID != sc.ID) {
		return nil, false, r, fmt.Errorf("archive identity mismatch for %s", id)
	}
	if !exists {
		c = Chat{ID: id, Source: source, SourceID: sc.ID, Kind: sc.Kind, Name: sc.Name, Created: time.Now().UTC()}
	}
	// A failed receipt cleanup must not suppress a reused ID once its retained
	// text has gone. Pruning folds these deletions into the baseline.
	zone := s.Zone()
	for key, at := range r.IDs {
		if at.Before(cut) {
			_, err := os.Stat(s.path(KindChat, id, "messages", at.In(zone).Format("2006-01-02")+".md"))
			if os.IsNotExist(err) {
				delete(r.IDs, key)
				delete(r.Lines, key)
			}
		}
	}
	return &c, exists, r, nil
}

// pendingIngestLocked prevents a later write from invalidating an unfinished
// intent's snapshots. Readers may see a partial write until retry or writable open
// recovers it; a failed recovery never admits another mutation of that chat.
func (s *Store) pendingIngestLocked(id string) error {
	_, err := os.Stat(s.path(KindChat, id, ingestJournal))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("archive recovery required for %s", id)
}

// recoverIngest is called under chatMu before a pipeline caller reads counters.
func (s *Store) recoverIngest(id string) error {
	s.lockArchive()
	defer s.unlockArchive()
	if s.archiveClosed {
		return errArchiveClosed
	}
	return s.recoverIngestLocked(id)
}

// SettleIngest completes a previously installed intent for a source chat.
// A caller holding a source commit reservation must settle failed writes before
// releasing that reservation, because recovery itself can publish messages.
func (s *Store) SettleIngest(source, chat string) error {
	if s.ReadOnly() {
		return ErrReadOnly
	}
	id := ChatID(source, chat)
	recovered := false
	err := func() error {
		s.ingestMu.Lock()
		defer s.ingestMu.Unlock()
		s.chatMu.Lock()
		defer s.chatMu.Unlock()
		if _, err := os.Stat(s.path(KindChat, id, ingestJournal)); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if err := s.recoverIngest(id); err != nil {
			return err
		}
		recovered = true
		return nil
	}()
	if err == nil && recovered {
		s.notify(KindChat, id, "messages")
		s.notify(KindChat, id, "metadata")
	}
	return err
}

func (s *Store) recoverIngestLocked(id string) error {
	var in ingestIntent
	ok, err := readJSON(s.path(KindChat, id, ingestJournal), &in)
	if err != nil || !ok {
		return err
	}
	if s.archiveClosed {
		return errArchiveClosed
	}
	var c Chat
	if err := json.Unmarshal(in.Meta, &c); err != nil {
		return err
	}
	if in.ChatID != id || c.ID != id || !in.validFor(&c) {
		return fmt.Errorf("invalid archive recovery for %s", id)
	}
	for day := range in.Days {
		if _, err := time.Parse("2006-01-02", day); err != nil {
			return fmt.Errorf("invalid archive day %q", day)
		}
	}
	return s.finishIngestLocked(&in, &c, true)
}

func (in *ingestIntent) validFor(c *Chat) bool {
	switch in.Version {
	case 1:
		return in.Receipts != nil && in.Receipts.IDs != nil &&
			c.Source == in.Receipts.Source && c.SourceID == in.Receipts.Chat
	case 2:
		return ChatID(c.Source, c.SourceID) == c.ID && in.ReceiptDelta != nil &&
			in.Receipts == nil && len(in.Retention) == 0 &&
			(in.RetentionRule == nil || in.RetentionDelta != nil)
	default:
		return false
	}
}

func (s *Store) finishIngestLocked(in *ingestIntent, c *Chat, recovering bool) error {
	days := make([]string, 0, len(in.Days))
	for d := range in.Days {
		days = append(days, d)
	}
	sort.Strings(days)
	// The ledger first: one ahead of its lines only names lines that are not there (harmless), one behind would
	// leave lines of a longer rule judged by a shorter one.
	if len(in.Retention) > 0 {
		if err := s.replaceLedgerBaseline(in.ChatID, in.Retention, s.writeIngest); err != nil {
			return err
		}
	} else if in.RetentionDelta != nil {
		if err := s.finishLedgerDelta(in, recovering); err != nil {
			return err
		}
	}
	for _, d := range days {
		if err := s.writeIngest(s.path(KindChat, in.ChatID, "messages", d+".md"), in.Days[d]); err != nil {
			return err
		}
	}
	if in.Version == 1 {
		raw, err := json.Marshal(in.Receipts)
		if err != nil {
			return err
		}
		if err := s.replaceReceiptBaseline(in.ChatID, raw); err != nil {
			return err
		}
	} else if err := s.finishReceiptDelta(in, c, recovering); err != nil {
		return err
	}
	if err := s.writeIngest(s.path(KindChat, in.ChatID, "meta.json"), in.Meta); err != nil {
		return err
	}
	if in.Version == 2 {
		if err := s.compactReceiptDelta(in.ChatID, false); err != nil {
			return err
		}
		if in.RetentionDelta != nil {
			if err := s.compactLedgerDelta(in.ChatID, false); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(s.path(KindChat, in.ChatID, ingestJournal)); err != nil {
		return err
	}
	// Like WriteFileAtomic, persist the directory change where directory syncing
	// is supported, so a power cut does not resurrect a completed intent.
	if d, err := os.Open(s.path(KindChat, in.ChatID)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// installIngestLocked fixes the generation used by writes and recovery.
func (s *Store) installIngestLocked(in *ingestIntent, c *Chat) error {
	if s.archiveClosed {
		return errArchiveClosed
	}
	if in.Version == 1 {
		in.Receipts.Gen++
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if err := s.writeIngest(s.path(KindChat, in.ChatID, ingestJournal), raw); err != nil {
		return err
	}
	return s.finishIngestLocked(in, c, false)
}

func (s *Store) replaceReceiptBaseline(id string, raw []byte) error {
	return replaceArchiveBaseline(s.path(KindChat, id, ingestReceipts), s.path(KindChat, id, ingestReceiptLog), raw, s.writeIngest)
}

// commitIngest holds the day and metadata locks from snapshot through commit. The
// existing protected-field merge also applies here, so manual edits remain intact.
// The caller holds chatMu and has filtered identities before building attachments. selected: the lines went through
// the selection, and the chat's retention ledger (begun with usual) records those another rule decided.
func (s *Store) commitIngest(c *Chat, lines []ingestLine, receipts archiveDelta[messageReceiptEntries], selected bool, usual string) (err error) {
	s.lockArchive()
	defer func() {
		s.unlockArchive()
		if err == nil {
			s.notify(KindChat, c.ID, "messages")
			s.notify(KindChat, c.ID, "metadata")
		}
	}()
	if s.archiveClosed {
		return errArchiveClosed
	}
	if err := s.pendingIngestLocked(c.ID); err != nil {
		return err
	}
	if _, err := s.settleChatLocked(c.ID); err != nil {
		return err
	}
	in := ingestIntent{Version: 2, ChatID: c.ID, ReceiptDelta: &receipts, Days: map[string][]byte{}}
	zone := s.zoneLocked()
	keys := map[string]map[string]bool{} // the line keys of each day, for the ledger
	var notes []ledgerNote
	for _, l := range lines {
		d := l.At.In(zone).Format("2006-01-02")
		if _, ok := in.Days[d]; !ok {
			raw, err := os.ReadFile(s.path(KindChat, c.ID, "messages", d+".md"))
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if len(raw) == 0 {
				raw = fmt.Appendf(nil, "# %s · %s\n\n", c.Name, d)
			}
			in.Days[d] = raw
			if selected {
				keys[d] = map[string]bool{}
				_, _, have := dayLines(string(raw))
				for _, h := range have {
					keys[d][h.key] = true
				}
			}
		}
		if l.late {
			out, _ := mergeDayLines(string(in.Days[d]), []Line{l.Line}, zone, false)
			in.Days[d] = []byte(out)
		} else {
			in.Days[d] = append(in.Days[d], l.Format(zone)...)
		}
		if selected {
			key := lineKey(strings.TrimSuffix(l.Format(zone), "\n"))
			notes = append(notes, ledgerNote{day: d, key: key, rule: l.rule, existed: keys[d][key]})
			keys[d][key] = true
		}
	}
	if selected {
		if update := s.applyLedger(c.ID, usual, notes); update != nil {
			in.RetentionDelta = &update.delta
			if update.create {
				in.RetentionRule = &update.ledger.Rule
			}
		}
	}
	current := map[string]json.RawMessage{}
	if _, err := readJSON(s.entityPath(KindChat, c.ID), &current); err != nil {
		return err
	}
	incoming := protectedEntity(c, &c.Tagging, current, false)
	in.Meta, err = json.MarshalIndent(incoming, "", "  ")
	if err != nil {
		return err
	}
	if err := s.installIngestLocked(&in, c); err != nil {
		return err
	}
	*c = Chat{}
	if err := json.Unmarshal(in.Meta, c); err != nil {
		return err
	}
	c.Persisted = true
	return nil
}

// lockArchive follows the existing project commit order: projectInput reads Log
// while metadata is frozen, so no path may hold mu while waiting for metaMu.
func (s *Store) lockArchive() {
	s.metaMu.Lock()
	s.mu.Lock()
}

func (s *Store) unlockArchive() {
	s.mu.Unlock()
	s.metaMu.Unlock()
}

func (s *Store) recoverIngests() error {
	s.lockArchive()
	defer s.unlockArchive()
	return s.recoverIngestsLocked()
}

// recoverIngestsLocked requires both persistence locks, in metadata/day order.
func (s *Store) recoverIngestsLocked() error {
	for _, id := range s.IDs(KindChat) {
		if err := s.recoverIngestLocked(id); err != nil {
			return fmt.Errorf("recover archive %s: %w", id, err)
		}
	}
	return nil
}

// pruneReceipts runs only after the corresponding text day was removed. If its
// write fails the caller keeps retrying on later cleanup, without deleting text
// for any retained receipt. The original timestamp also works across Rezone.
func (s *Store) pruneReceipts(id, cut string, zone *time.Location) error {
	r, ok, err := s.readReceipts(id)
	if err != nil || !ok {
		return err
	}
	changed := false
	for key, at := range r.IDs {
		if at.In(zone).Format("2006-01-02") < cut {
			// Never retire an identity while its day still exists (failed removal).
			_, err := os.Stat(s.path(KindChat, id, "messages", at.In(zone).Format("2006-01-02")+".md"))
			if errors.Is(err, os.ErrNotExist) {
				delete(r.IDs, key)
				delete(r.Lines, key)
				changed = true
			}
		}
	}
	logSize, err := archiveLogSize(s.path(KindChat, id, ingestReceiptLog))
	if err != nil {
		return err
	}
	if !changed && logSize == 0 {
		return nil
	}
	return s.writeReceiptBaseline(id, r)
}

func (s *Store) writeReceiptBaseline(id string, r messageReceipts) error {
	r.Gen++
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.replaceReceiptBaseline(id, raw)
}
