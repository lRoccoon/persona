package kb

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

type archiveDelta[T any] struct {
	Gen     uint64 `json:"gen"`
	Entries T      `json:"entries"`
}

// The floor avoids frequent rewrites of small archives. For large archives the
// relative limit lets the log cover enough new data to amortize a baseline write.
const archiveDeltaMinBytes = 256 << 10
const archiveDeltaBaselineDivisor = 10

// replayArchiveDeltas applies newline-terminated JSON records of the baseline's generation in file order.
// A partial tail is uncommitted. An invalid complete record must surface as a read error.
func replayArchiveDeltas[T any](path string, gen uint64, apply func(T)) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		var row struct {
			Gen     *uint64         `json:"gen"`
			Entries json.RawMessage `json:"entries"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		if row.Gen == nil {
			return fmt.Errorf("%s line %d: missing generation", path, n)
		}
		if *row.Gen != gen {
			continue
		}
		var entries T
		if err := json.Unmarshal(row.Entries, &entries); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		apply(entries)
	}
}

func appendArchiveDelta(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := trimArchiveDeltaTail(f); err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return err
	}
	// The journal and the log share a directory. Removing the journal also syncs
	// that directory, including the name of a newly created log.
	return f.Sync()
}

// A retry drops only an unterminated tail before appending. Otherwise the new
// record would turn that tail into a corrupt complete record.
func trimArchiveDeltaTail(f *os.File) error {
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return err
	}
	end := st.Size()
	var last [1]byte
	if _, err := f.ReadAt(last[:], end-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	var buf [4096]byte
	for pos := end - 1; pos > 0; {
		start := max(0, pos-int64(len(buf)))
		chunk := buf[:pos-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return f.Truncate(start + int64(i) + 1)
		}
		pos = start
	}
	return f.Truncate(0)
}

func archiveLogSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func archiveDeltaDue(path, logPath string, force bool) (bool, error) {
	size, err := archiveLogSize(logPath)
	if err != nil || force {
		return size > 0, err
	}
	if size <= archiveDeltaMinBytes {
		return false, nil
	}
	baseline, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return size > baseline.Size()/archiveDeltaBaselineDivisor, nil
}

func (s *Store) finishReceiptDelta(in *ingestIntent, c *Chat, recovering bool) error {
	delta := in.ReceiptDelta
	path := s.path(KindChat, in.ChatID, ingestReceipts)
	logPath := s.path(KindChat, in.ChatID, ingestReceiptLog)
	return finishArchiveDelta(path, logPath, delta, len(delta.Entries.IDs)+len(delta.Entries.Lines) > 0, recovering,
		func() error {
			raw, err := json.Marshal(messageReceipts{Source: c.Source, Chat: c.SourceID, IDs: map[string]time.Time{}})
			if err != nil {
				return err
			}
			return s.writeIngest(path, raw)
		}, s.appendIngestDelta)
}

func (s *Store) finishLedgerDelta(in *ingestIntent, recovering bool) error {
	delta := in.RetentionDelta
	path := s.ledgerPath(in.ChatID)
	logPath := s.path(KindChat, in.ChatID, retentionLog)
	return finishArchiveDelta(path, logPath, delta, len(delta.Entries) > 0, recovering,
		func() error {
			if in.RetentionRule == nil {
				return fmt.Errorf("missing archive baseline: %s", path)
			}
			raw, err := json.Marshal(retentionLedger{Version: 1, Rule: *in.RetentionRule})
			if err != nil {
				return err
			}
			return s.writeIngest(path, raw)
		}, s.appendIngestDelta)
}

// The commit holds the archive locks from reading the generation through installing
// the intent. Only recovery needs to reread the header: a previous attempt may
// have compacted this log before it got to remove the journal.
func finishArchiveDelta[T any](path, logPath string, delta *archiveDelta[T], hasEntries, recovering bool,
	init func() error, appendRow func(string, []byte) error) error {
	if recovering {
		var baseline struct {
			Gen uint64 `json:"gen"`
		}
		ok, err := readJSON(path, &baseline)
		switch {
		case err != nil:
			return err
		case ok && baseline.Gen == delta.Gen+1:
			return removeArchiveDelta(logPath)
		case baseline.Gen != delta.Gen:
			return fmt.Errorf("archive generation mismatch for %s", path)
		}
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && delta.Gen == 0 {
		if err := init(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if !hasEntries {
		return nil
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return err
	}
	return appendRow(logPath, raw)
}

func (s *Store) appendIngestDelta(path string, raw []byte) error {
	if s.ingestAppend != nil {
		return s.ingestAppend(path, raw)
	}
	return appendArchiveDelta(path, raw)
}

func (s *Store) compactReceiptDelta(id string, force bool) error {
	due, err := archiveDeltaDue(s.path(KindChat, id, ingestReceipts), s.path(KindChat, id, ingestReceiptLog), force)
	if err != nil || !due {
		return err
	}
	r, ok, err := s.readReceipts(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("missing receipt baseline for %s", id)
	}
	return s.writeReceiptBaseline(id, r)
}

func (s *Store) compactLedgerDelta(id string, force bool) error {
	due, err := archiveDeltaDue(s.ledgerPath(id), s.path(KindChat, id, retentionLog), force)
	if err != nil || !due {
		return err
	}
	l, ok, err := s.readLedger(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("missing retention baseline for %s", id)
	}
	raw, err := marshalLedgerBaseline(l)
	if err != nil {
		return err
	}
	return s.replaceLedgerBaseline(id, raw, s.writeIngest)
}

var errArchiveClosed = errors.New("archive ingestion is closed")

// CloseArchive folds settled chat deltas before the manager releases its data directory lock.
// An unfinished intent keeps its logs for the next writer to recover.
func (s *Store) CloseArchive() error {
	if s.readOnly {
		return nil
	}
	s.chatMu.Lock()
	defer s.chatMu.Unlock()
	s.lockArchive()
	defer s.unlockArchive()
	if s.archiveClosed {
		return nil
	}
	s.archiveClosed = true
	var errs []error
	for _, id := range s.IDs(KindChat) {
		err := s.pendingIngestLocked(id)
		if err == nil {
			err = errors.Join(s.compactReceiptDelta(id, true), s.compactLedgerDelta(id, true))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("compact archive %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// replaceArchiveBaseline publishes the durable snapshot before removing the old delta file. The snapshot's new
// generation makes any surviving records harmless if the process stops between these operations.
func replaceArchiveBaseline(path, logPath string, raw []byte, write func(string, []byte) error) error {
	if err := write(path, raw); err != nil {
		return err
	}
	return removeArchiveDelta(logPath)
}

func removeArchiveDelta(logPath string) error {
	if err := os.Remove(logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
