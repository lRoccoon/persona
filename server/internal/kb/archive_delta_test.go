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

func writeDeltaFixture(t *testing.T, path string, gen uint64, entries any) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Gen     uint64 `json:"gen"`
		Entries any    `json:"entries"`
	}{gen, entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// moveReceiptToDelta leaves the day file alone and makes ref available only through the receipt log.
func moveReceiptToDelta(t *testing.T, s *Store, id, ref string) uint64 {
	t.Helper()
	path := s.path(KindChat, id, ingestReceipts)
	r, ok, err := s.readReceipts(id)
	if err != nil || !ok {
		t.Fatalf("read receipt fixture: %v, %v", ok, err)
	}
	at, hasID := r.IDs[ref]
	line, hasLine := r.Lines[ref]
	if !hasID || !hasLine {
		t.Fatalf("receipt fixture lacks %q: %+v", ref, r)
	}
	delete(r.IDs, ref)
	delete(r.Lines, ref)
	if err := writeJSON(path, r); err != nil {
		t.Fatal(err)
	}
	writeDeltaFixture(t, s.path(KindChat, id, ingestReceiptLog), r.Gen, messageReceiptEntries{
		IDs: map[string]time.Time{ref: at}, Lines: map[string]messageReceiptLine{ref: line},
	})
	return r.Gen
}

func assertDeltaRemoved(t *testing.T, s *Store, id, name string) {
	t.Helper()
	if _, err := os.Stat(s.path(KindChat, id, name)); !os.IsNotExist(err) {
		t.Fatalf("delta log %s still present: %v", name, err)
	}
}

func TestReceiptDeltaReplay(t *testing.T) {
	s, _ := replayStore(t)
	const id = "example-thread"
	if err := writeJSON(s.path(KindChat, id, ingestReceipts), messageReceipts{
		Source: "example", Chat: "thread", IDs: map[string]time.Time{"base": {}},
	}); err != nil {
		t.Fatal(err)
	}
	path := s.path(KindChat, id, ingestReceiptLog)
	first := `{"gen":0,"entries":{"ids":{"base":"2026-12-01T00:00:01Z","new":"2026-12-01T00:00:02Z"},"lines":{"base":{"hash":"first","mine":false}}}}` + "\n"
	last := `{"gen":0,"entries":{"ids":{"base":"2026-12-01T00:00:03Z"},"lines":{"base":{"hash":"last","mine":true}}}}` + "\n"
	stale := `{"gen":3,"entries":{"ids":{"stale":"2026-12-01T00:00:04Z"}}}` + "\n"
	if err := os.WriteFile(path, []byte(first+last), 0o600); err != nil {
		t.Fatal(err)
	}
	once, err := s.receipts("example", "thread", id)
	if err != nil || once.Gen != 0 || len(once.IDs) != 2 || len(once.Lines) != 1 ||
		!once.IDs["base"].Equal(time.Date(2026, 12, 1, 0, 0, 3, 0, time.UTC)) ||
		once.IDs["new"].IsZero() || once.Lines["base"] != (messageReceiptLine{Hash: "last", Mine: true}) {
		t.Fatalf("receipt replay: %+v, %v", once, err)
	}
	if err := os.WriteFile(path, []byte(first+last+stale+last+`{"gen":0,"entries":{"ids":`), 0o600); err != nil {
		t.Fatal(err)
	}
	twice, err := s.receipts("example", "thread", id)
	if err != nil || !maps.Equal(once.IDs, twice.IDs) || !maps.Equal(once.Lines, twice.Lines) {
		t.Fatalf("duplicate, foreign generation or torn record changed receipts: %+v, %v", twice, err)
	}
}

func TestRetentionDeltaReplay(t *testing.T) {
	s, _ := replayStore(t)
	const id, day = "example-thread", "2026-12-01"
	if err := writeJSON(s.ledgerPath(id), retentionLedger{
		Version: 1, Gen: 4, Rule: RuleGroup, Lines: map[string]map[string]string{day: {"base": RuleMine}},
	}); err != nil {
		t.Fatal(err)
	}
	path := s.path(KindChat, id, retentionLog)
	first := `{"gen":4,"entries":{"2026-12-01":{"base":"mentions","new":"mentions"}}}` + "\n"
	last := `{"gen":4,"entries":{"2026-12-01":{"base":"mine"}}}` + "\n"
	stale := `{"gen":3,"entries":{"2026-12-01":{"old":"mentions"}}}` + "\n"
	if err := os.WriteFile(path, []byte(first+last), 0o600); err != nil {
		t.Fatal(err)
	}
	once, ok, err := s.readLedger(id)
	if err != nil || !ok || once.Gen != 4 || once.Rule != RuleGroup || len(once.Lines) != 1 ||
		!maps.Equal(once.Lines[day], map[string]string{"base": RuleMine, "new": RuleMentions}) {
		t.Fatalf("ledger replay: %+v, present %v, %v", once, ok, err)
	}
	if err := os.WriteFile(path, []byte(first+last+stale+last+`{"gen":4,"entries":`), 0o600); err != nil {
		t.Fatal(err)
	}
	twice, ok, err := s.readLedger(id)
	if err != nil || !ok || len(twice.Lines) != 1 || !maps.Equal(once.Lines[day], twice.Lines[day]) {
		t.Fatalf("duplicate, stale or torn record changed ledger: %+v, present %v, %v", twice, ok, err)
	}
}

func TestArchiveDeltaPruneReplacesBaselines(t *testing.T) {
	s, e := replayStore(t)
	const id = "example-thread"
	now := time.Now()
	old := now.AddDate(0, 0, -4000)
	msg := SourceMessage{ID: "keep", At: now.Add(-time.Hour), SenderName: "Example", Text: "Keep this message"}
	ingestMessages(t, e, "example", "thread", 1, msg)
	r, err := s.receipts("example", "thread", id)
	if err != nil {
		t.Fatal(err)
	}
	receiptPath := s.path(KindChat, id, ingestReceiptLog)
	writeDeltaFixture(t, receiptPath, r.Gen, messageReceiptEntries{
		IDs:   map[string]time.Time{"gone": old, "keep": msg.At},
		Lines: map[string]messageReceiptLine{"gone": {Hash: "gone"}, "keep": {Hash: "replacement"}},
	})
	if err := writeJSON(s.ledgerPath(id), retentionLedger{Version: 1, Gen: 4, Rule: RuleGroup}); err != nil {
		t.Fatal(err)
	}
	oldDay, keptDay := old.In(s.Zone()).Format("2006-01-02"), msg.At.In(s.Zone()).Format("2006-01-02")
	ledgerPath := s.path(KindChat, id, retentionLog)
	writeDeltaFixture(t, ledgerPath, 4, map[string]map[string]string{
		oldDay: {"gone": RuleMentions}, keptDay: {"keep": RuleMentions},
	})
	selection := Defaults()
	s.PruneSelected(now, &selection, Retention{TextDays: 365, AttachmentDays: 30})
	assertDeltaRemoved(t, s, id, ingestReceiptLog)
	assertDeltaRemoved(t, s, id, retentionLog)
	got, err := s.receipts("example", "thread", id)
	if err != nil || got.Gen != r.Gen+1 || len(got.IDs) != 1 || len(got.Lines) != 1 || got.Lines["keep"].Hash != "replacement" {
		t.Fatalf("pruned receipts: %+v, %v", got, err)
	}
	l, ok, err := s.readLedger(id)
	if err != nil || !ok || l.Gen != 5 || len(l.Lines) != 1 || l.Lines[keptDay]["keep"] != RuleMentions {
		t.Fatalf("pruned ledger: %+v, present %v, %v", l, ok, err)
	}
}

func TestArchiveDeltaLedgerMergeAndRezone(t *testing.T) {
	s, _ := replayStore(t)
	if _, err := s.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	c := &Chat{ID: "example-thread", Source: "example", SourceID: "thread", Kind: "group", Name: "Example"}
	if err := s.PutChat(c); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 23, 30, 0, 0, time.UTC)
	first := Line{At: at, Sender: "Example", Text: "First message"}
	second := Line{At: at.Add(time.Minute), Sender: "Example", Text: "Second message"}
	if err := s.AppendMessages(c, []Line{first}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(s.ledgerPath(c.ID), retentionLedger{Version: 1, Gen: 6, Rule: RuleGroup}); err != nil {
		t.Fatal(err)
	}
	key := func(l Line, zone *time.Location) string { return lineKey(strings.TrimSuffix(l.Format(zone), "\n")) }
	day := at.Format("2006-01-02")
	logPath := s.path(KindChat, c.ID, retentionLog)
	writeDeltaFixture(t, logPath, 6, map[string]map[string]string{day: {key(first, time.UTC): RuleMentions}})
	if n, err := s.mergeMessages(c, []ingestLine{{Line: second, rule: RuleMine}}, true, RuleGroup); n != 1 || err != nil {
		t.Fatalf("history merge: %d, %v", n, err)
	}
	assertDeltaRemoved(t, s, c.ID, retentionLog)
	l, ok, err := s.readLedger(c.ID)
	if err != nil || !ok || l.Gen != 7 || l.Lines[day][key(first, time.UTC)] != RuleMentions || l.Lines[day][key(second, time.UTC)] != RuleMine {
		t.Fatalf("merged ledger: %+v, present %v, %v", l, ok, err)
	}
	writeDeltaFixture(t, logPath, 7, map[string]map[string]string{day: {key(first, time.UTC): RuleMine}})
	zone := mergeZone(t)
	if _, err := s.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	assertDeltaRemoved(t, s, c.ID, retentionLog)
	movedDay := at.In(zone).Format("2006-01-02")
	l, ok, err = s.readLedger(c.ID)
	if err != nil || !ok || l.Gen != 9 || len(l.Lines) != 1 || l.Lines[movedDay][key(first, zone)] != RuleMine || l.Lines[movedDay][key(second, zone)] != RuleMine {
		t.Fatalf("rezoned ledger: %+v, present %v, %v", l, ok, err)
	}
}

func TestArchiveDeltaIngestReplayAndRecovery(t *testing.T) {
	s, e := replayStore(t)
	const id = "example-thread"
	at := time.Now().Add(-time.Hour)
	first := SourceMessage{ID: "first", At: at, SenderName: "Example", Text: "First message"}
	second := SourceMessage{ID: "second", At: at.Add(time.Second), SenderName: "Example", Text: "Second message"}
	ingestMessages(t, e, "example", "thread", 1, first)
	gen := moveReceiptToDelta(t, s, id, first.ID)
	ingestMessages(t, e, "example", "thread", 0, first)
	assertArchiveCounts(t, s, id, 1, 1)
	day := first.At.In(s.Zone()).Format("2006-01-02")
	lines, _, _, identity, err := e.DayWithIdentity(id, day)
	if err != nil || len(lines) != 1 || identity.Messages[lines[0].N].Ref != first.ID {
		t.Fatalf("day identity from delta: %+v, %v", identity.Messages, err)
	}

	padArchiveDelta(t, s.path(KindChat, id, ingestReceiptLog))
	interrupted := errors.New("synthetic interruption after receipt baseline rename")
	s.ingestWrite = func(path string, raw []byte) error {
		if err := archiveWrite(path, raw); err != nil {
			return err
		}
		if path == s.path(KindChat, id, ingestReceipts) {
			return interrupted
		}
		return nil
	}
	if _, err := e.Ingest(context.Background(), named("example"), SourceChat{ID: "thread"}, []SourceMessage{second}); !errors.Is(err, interrupted) {
		t.Fatalf("interruption not exercised: %v", err)
	}
	if _, err := os.Stat(s.path(KindChat, id, ingestReceiptLog)); err != nil {
		t.Fatalf("the interrupted write lost the old delta log: %v", err)
	}
	reopened, err := NewStore(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	assertDeltaRemoved(t, reopened, id, ingestReceiptLog)
	r, err := reopened.receipts("example", "thread", id)
	if err != nil || r.Gen != gen+1 || len(r.IDs) != 2 || r.IDs[first.ID].IsZero() || r.IDs[second.ID].IsZero() {
		t.Fatalf("recovered receipts: %+v, %v", r, err)
	}
	ingestMessages(t, &Engine{Store: reopened}, "example", "thread", 0, first, second)
	assertArchiveCounts(t, reopened, id, 2, 2)
}

// Fill the log to the floor with valid JSON whitespace. One real append crosses it.
func padArchiveDelta(t *testing.T, path string) {
	t.Helper()
	raw := readArchiveFile(t, path)
	if len(raw) >= archiveDeltaMinBytes || !bytes.HasSuffix(raw, []byte{'\n'}) {
		t.Fatalf("cannot pad archive log of %d bytes", len(raw))
	}
	padded := append(raw[:len(raw)-1], bytes.Repeat([]byte{' '}, archiveDeltaMinBytes-len(raw))...)
	if err := os.WriteFile(path, append(padded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readArchiveFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGatewayAlignerReadsReceiptDeltaAfterCachingDay(t *testing.T) {
	s, e := replayStore(t)
	msg := SourceMessage{ID: "gateway", At: alignAt(), SenderName: "Example", Text: "Gateway message"}
	ingestMessages(t, e, "lark", "gateway", 1, msg)
	day := msg.At.In(s.Zone()).Format("2006-01-02")
	a := &gatewayAligner{s: s, now: time.Now, days: map[string]gatewayDay{}}
	if lines := a.day("lark-gateway", day); len(lines) != 1 || !lines[0].exact.Equal(msg.At) {
		t.Fatalf("gateway day before delta: %+v", lines)
	}
	r, err := s.receipts("lark", "gateway", "lark-gateway")
	if err != nil {
		t.Fatal(err)
	}
	updated := msg.At.Add(8 * time.Second)
	writeDeltaFixture(t, s.path(KindChat, "lark-gateway", ingestReceiptLog), r.Gen, messageReceiptEntries{
		IDs: map[string]time.Time{msg.ID: updated}, Lines: r.Lines,
	})
	e.Align = a.align
	duplicate := msg
	duplicate.ID, duplicate.At = "sync-copy", updated
	ingestMessages(t, e, "larksync", "sync", 0, duplicate)
	ingestMessages(t, e, "larksync", "sync", 0, duplicate)
	if lines := a.day("lark-gateway", day); len(lines) != 1 || !lines[0].exact.Equal(updated) {
		t.Fatalf("cached day missed the new exact time: %+v", lines)
	}
}

func TestSettleSupersededReadsReceiptDelta(t *testing.T) {
	s, e := replayStore(t)
	at := alignAt()
	short := SourceMessage{ID: "short", At: at, SenderName: "Example", Text: "Original title"}
	full := SourceMessage{ID: "full", At: at, SenderName: "Example", Text: "Original title and details"}
	ingestMessages(t, e, "lark", "gateway", 1, short)
	ingestMessages(t, e, "larksync", "sync", 1, full)
	moveReceiptToDelta(t, s, "larksync-sync", full.ID)
	day := at.In(s.Zone()).Format("2006-01-02")
	key := at.In(s.Zone()).Format("15:04 ") + receiptBodyHash(short.SenderName+": "+short.Text)
	s.superseded = map[string]map[string]gatewayDrop{"larksync-sync": {full.ID: {chat: "lark-gateway", day: day, key: key}}}
	ingestMessages(t, e, "larksync", "sync", 0, full)
	assertArchiveCounts(t, s, "larksync-sync", 1, 1)
	if text := s.Since("lark-gateway", time.Time{}, 1<<20); strings.Contains(text, short.Text) {
		t.Fatalf("gateway kept the superseded line: %q", text)
	}
	ingestMessages(t, e, "lark", "gateway", 0, short)
	assertArchiveCounts(t, s, "lark-gateway", 0, 0)
}
