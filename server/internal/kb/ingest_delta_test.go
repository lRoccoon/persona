package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
)

const deltaChat = "example-thread"

func deltaIngestStore(t *testing.T) (*Store, *Engine, SourceMessage) {
	t.Helper()
	s, e := selEngine(t, sel(func(s *Selection) {
		setRule(s, RuleGroup, func(r *MessageRule) { r.On = true })
	}))
	m := SourceMessage{ID: "first", Text: "First message", SenderName: "Example",
		At: time.Now().Add(-time.Hour).Truncate(time.Minute), Mentioned: true}
	return s, e, m
}

func TestIngestV2AppendsOnlyChangedEntries(t *testing.T) {
	s, e, first := deltaIngestStore(t)
	ingestMessages(t, e, "example", "thread", 1, first)
	receipt, ledger := s.path(KindChat, deltaChat, ingestReceipts), s.ledgerPath(deltaChat)
	receiptLog, ledgerLog := s.path(KindChat, deltaChat, ingestReceiptLog), s.path(KindChat, deltaChat, retentionLog)
	receiptBase, ledgerBase := readArchiveFile(t, receipt), readArchiveFile(t, ledger)
	receiptBefore, ledgerBefore := readArchiveFile(t, receiptLog), readArchiveFile(t, ledgerLog)
	var intent ingestIntent
	s.ingestWrite = func(path string, raw []byte) error {
		if path == s.path(KindChat, deltaChat, ingestJournal) {
			if err := json.Unmarshal(raw, &intent); err != nil {
				return err
			}
		}
		return archiveWrite(path, raw)
	}
	second := first
	second.ID, second.Mentioned = "second", false // same rendered line, another deciding rule
	ingestMessages(t, e, "example", "thread", 1, second)
	day := second.At.In(s.Zone()).Format("2006-01-02")
	key := lineKey(strings.TrimSuffix((Line{At: second.At, Sender: second.SenderName, Text: second.Text}).Format(s.Zone()), "\n"))
	if intent.Version != 2 || intent.Receipts != nil || len(intent.Retention) != 0 ||
		intent.ReceiptDelta == nil || intent.RetentionDelta == nil || intent.RetentionRule != nil {
		t.Fatalf("expected a delta-only intent: %+v", intent)
	}
	if r := intent.ReceiptDelta.Entries; len(r.IDs) != 1 || !r.IDs[second.ID].Equal(second.At) || len(r.Lines) != 1 {
		t.Fatalf("receipt delta: %+v", r)
	}
	if l := intent.RetentionDelta.Entries; len(l) != 1 || !maps.Equal(l[day], map[string]string{key: "group+mentions"}) {
		t.Fatalf("retention delta: %+v", l)
	}
	if !bytes.Equal(receiptBase, readArchiveFile(t, receipt)) || !bytes.Equal(ledgerBase, readArchiveFile(t, ledger)) {
		t.Fatal("appending changed a baseline")
	}
	for path, before := range map[string][]byte{receiptLog: receiptBefore, ledgerLog: ledgerBefore} {
		after := readArchiveFile(t, path)
		if !bytes.HasPrefix(after, before) || bytes.Count(after[len(before):], []byte{'\n'}) != 1 {
			t.Fatalf("expected one new record in %s", path)
		}
	}
	lastLedger := readArchiveFile(t, ledgerLog)
	second.ID, second.Text = "usual", "An ordinary group message"
	intent = ingestIntent{}
	ingestMessages(t, e, "example", "thread", 1, second)
	if intent.RetentionDelta != nil || !bytes.Equal(lastLedger, readArchiveFile(t, ledgerLog)) {
		t.Fatal("a new line under the ledger's default rule wrote a ledger delta")
	}
}

func TestIngestV2RecoversDeltaAppends(t *testing.T) {
	for _, logName := range []string{ingestReceiptLog, retentionLog} {
		for _, stop := range []string{"before", "torn", "after"} {
			t.Run(logName+"/"+stop, func(t *testing.T) {
				s, e, first := deltaIngestStore(t)
				ingestMessages(t, e, "example", "thread", 1, first)
				second := first
				second.ID, second.Text = "second", "Second message"
				target := s.path(KindChat, deltaChat, logName)
				old := readArchiveFile(t, target)
				injected := errors.New("synthetic append interruption")
				s.ingestAppend = func(path string, raw []byte) error {
					if path != target {
						return appendArchiveDelta(path, raw)
					}
					switch stop {
					case "torn":
						if err := os.WriteFile(path, append(bytes.Clone(old), raw[:len(raw)/2]...), 0o600); err != nil {
							return err
						}
					case "after":
						if err := appendArchiveDelta(path, raw); err != nil {
							return err
						}
					}
					return injected
				}
				_, err := e.Ingest(context.Background(), named("example"), SourceChat{ID: "thread", Kind: "group"}, []SourceMessage{second})
				if !errors.Is(err, injected) {
					t.Fatalf("interruption not exercised: %v", err)
				}
				reopened, err := NewStore(s.Dir)
				if err != nil {
					t.Fatal(err)
				}
				ingestMessages(t, &Engine{Store: reopened}, "example", "thread", 0, first, second)
				assertArchiveCounts(t, reopened, deltaChat, 2, 2)
				assertDeltaIngestState(t, reopened, 0, first, second)
				assertDeltaRemoved(t, reopened, deltaChat, ingestJournal)
			})
		}
	}
}

func TestIngestV2CompactsBothLogs(t *testing.T) {
	for _, interruptedBase := range []string{"", ingestReceipts, retentionFile} {
		t.Run("interrupt-"+interruptedBase, func(t *testing.T) {
			s, e, first := deltaIngestStore(t)
			ingestMessages(t, e, "example", "thread", 1, first)
			second := first
			second.ID, second.Text = "second", "Second message"
			ingestMessages(t, e, "example", "thread", 1, second)
			for _, name := range []string{ingestReceiptLog, retentionLog} {
				padArchiveDelta(t, s.path(KindChat, deltaChat, name))
			}
			third := first
			third.ID, third.Text = "third", "Third message"
			injected := errors.New("synthetic interruption after replacing a baseline")
			if interruptedBase == "" {
				ingestMessages(t, e, "example", "thread", 1, third)
			} else {
				s.ingestWrite = func(path string, raw []byte) error {
					if err := archiveWrite(path, raw); err != nil {
						return err
					}
					if path == s.path(KindChat, deltaChat, interruptedBase) {
						return injected
					}
					return nil
				}
				if _, err := e.Ingest(context.Background(), named("example"), SourceChat{ID: "thread", Kind: "group"}, []SourceMessage{third}); !errors.Is(err, injected) {
					t.Fatalf("interruption not exercised: %v", err)
				}
				logName := ingestReceiptLog
				if interruptedBase == retentionFile {
					logName = retentionLog
				}
				_ = readArchiveFile(t, s.path(KindChat, deltaChat, logName))
				reopened, err := NewStore(s.Dir)
				if err != nil {
					t.Fatal(err)
				}
				s = reopened
			}
			assertDeltaRemoved(t, s, deltaChat, ingestReceiptLog)
			assertDeltaRemoved(t, s, deltaChat, retentionLog)
			assertDeltaRemoved(t, s, deltaChat, ingestJournal)
			assertDeltaIngestState(t, s, 1, first, second, third)
			ingestMessages(t, &Engine{Store: s}, "example", "thread", 0, first, second, third)
			assertArchiveCounts(t, s, deltaChat, 3, 3)
		})
	}
}

// Compare with the complete receipt and ledger assignments for all committed lines.
func assertDeltaIngestState(t *testing.T, s *Store, gen uint64, msgs ...SourceMessage) {
	t.Helper()
	ids := map[string]time.Time{}
	lines := map[string]messageReceiptLine{}
	rules := map[string]string{}
	zone := s.Zone()
	day := msgs[0].At.In(zone).Format("2006-01-02")
	for _, m := range msgs {
		line := Line{At: m.At, Sender: m.SenderName, Text: m.Text}
		ids[m.ID] = m.At
		lines[m.ID] = messageReceiptLine{Hash: receiptLineHash(line)}
		rules[lineKey(strings.TrimSuffix(line.Format(zone), "\n"))] = RuleMentions
	}
	r, err := s.receipts("example", "thread", deltaChat)
	if err != nil || r.Gen != gen || !maps.EqualFunc(r.IDs, ids, time.Time.Equal) || !maps.Equal(r.Lines, lines) {
		t.Fatalf("receipts after ingestion: %+v, %v", r, err)
	}
	l, ok, err := s.readLedger(deltaChat)
	if err != nil || !ok || l.Gen != gen || l.Rule != RuleGroup || len(l.Lines) != 1 || !maps.Equal(l.Lines[day], rules) {
		t.Fatalf("retention ledger after ingestion: %+v, present %v, %v", l, ok, err)
	}
}

func TestIngestRecoversLegacyV1Intent(t *testing.T) {
	s, _, m := deltaIngestStore(t)
	c := Chat{ID: deltaChat, Source: "example", SourceID: "thread", Kind: "group", Messages: 1, Pending: 1}
	day := m.At.In(s.Zone()).Format("2006-01-02")
	rendered := (Line{At: m.At, Sender: m.SenderName, Text: m.Text}).Format(s.Zone())
	// Literal v1 field names and a baseline without a generation match pre-delta journals.
	in := map[string]any{
		"version": 1, "chat_id": c.ID, "meta": c, "days": map[string][]byte{day: []byte(rendered)},
		"receipts": map[string]any{"source": c.Source, "chat": c.SourceID, "ids": map[string]time.Time{m.ID: m.At}},
		"retention": map[string]any{"version": 1, "rule": RuleGroup,
			"lines": map[string]map[string]string{day: {lineKey(strings.TrimSuffix(rendered, "\n")): RuleMentions}}},
	}
	if err := writeJSON(s.path(KindChat, c.ID, ingestJournal), in); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewStore(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	ingestMessages(t, &Engine{Store: reopened}, "example", "thread", 0, m)
	assertArchiveCounts(t, reopened, c.ID, 1, 1)
	assertDeltaRemoved(t, reopened, c.ID, ingestJournal)
	l, ok, err := reopened.readLedger(c.ID)
	if err != nil || !ok || l.Rule != RuleGroup || l.Lines[day][lineKey(strings.TrimSuffix(rendered, "\n"))] != RuleMentions {
		t.Fatalf("v1 ledger recovery: %+v, present %v, %v", l, ok, err)
	}
}

func TestIngestV2PruneCompactsRetainedDeltas(t *testing.T) {
	s, e, m := deltaIngestStore(t)
	ingestMessages(t, e, "example", "thread", 1, m)
	assertDeltaIngestState(t, s, 0, m)
	if n := e.Prune(time.Now()); n != 0 {
		t.Fatalf("pruned retained data: %d", n)
	}
	assertDeltaRemoved(t, s, deltaChat, ingestReceiptLog)
	assertDeltaRemoved(t, s, deltaChat, retentionLog)
	assertDeltaIngestState(t, s, 1, m)
}

func TestArchiveDeltaThresholdTracksLargeBaselines(t *testing.T) {
	s, _, _ := deltaIngestStore(t)
	base := s.path(KindChat, deltaChat, ingestReceipts)
	log := s.path(KindChat, deltaChat, ingestReceiptLog)
	for _, path := range []string{base, log} {
		if err := archiveWrite(path, nil); err != nil {
			t.Fatal(err)
		}
	}
	const limit = 2 * archiveDeltaMinBytes
	if err := os.Truncate(base, limit*10); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{archiveDeltaMinBytes + 1, limit, limit + 1} {
		if err := os.Truncate(log, size); err != nil {
			t.Fatal(err)
		}
		if due, err := archiveDeltaDue(base, log, false); err != nil || due != (size > limit) {
			t.Fatalf("log size %d: due %t, error %v", size, due, err)
		}
	}
}
