package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReceiptBeginReplaysCommittedResultAfterRestart(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	result := sessionResult("sess-replay")
	wantResult := marshalValue(t, result)

	replay, finish, err := (&Store{}).Begin(ctx, dir, key)
	if err != nil || replay != nil || finish == nil {
		t.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
	}
	if outErr := finishOK(t, finish, result, nil); outErr != nil {
		t.Fatalf("finish left error %v", outErr)
	}

	path := ordinaryReceiptPath(dir, key)
	body := readBytes(t, path)
	if !json.Valid(body) {
		t.Fatalf("stored receipt is not JSON: %s", body)
	}
	stored := decodeStoredReceipt(t, body)
	if stored.ResumeTarget != "" || stored.ResumePhase != "" || stored.Error != nil {
		t.Fatalf("unexpected stored metadata: %+v", stored)
	}
	if string(stored.Result) != string(wantResult) {
		t.Fatalf("stored result = %s, want %s", stored.Result, wantResult)
	}
	if got := entryNames(t, receiptDir(dir)); len(got) != 1 || got[0] != string(key) {
		t.Fatalf("receipt directory entries = %v, want only the key", got)
	}
	requireNoTempReceipts(t, receiptDir(dir))
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(receiptDir(dir))
		if err != nil || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("receipt directory mode = %v, err=%v", dirInfo, err)
		}
		fileInfo, err := os.Stat(path)
		if err != nil || fileInfo.Mode().Perm() != 0o600 {
			t.Fatalf("receipt file mode = %v, err=%v", fileInfo, err)
		}
	}

	for range 2 {
		replay, finish, err := (&Store{}).Begin(ctx, dir, key)
		if err != nil || finish != nil {
			t.Fatalf("restart replay: finish=%v err=%v", finish != nil, err)
		}
		if string(replay) != string(wantResult) {
			t.Fatalf("restart replay = %s, want %s", replay, wantResult)
		}
	}
	status, err := (&Store{}).Status(ctx, dir, key, nil)
	if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "sess-replay" {
		t.Fatalf("status after restart = %+v, err=%v", status, err)
	}

	otherKey := proto.NewStartIdempotencyKey(time.Now())
	if _, otherFinish, err := (&Store{}).Begin(ctx, dir, otherKey); err != nil || otherFinish == nil {
		t.Fatalf("independent key did not get a fresh start: finish=%v err=%v", otherFinish != nil, err)
	} else if outErr := finishOK(t, otherFinish, sessionResult("sess-other"), nil); outErr != nil {
		t.Fatalf("finish other key: %v", outErr)
	}
	replay, finish, err = (&Store{}).Begin(ctx, dir, key)
	if err != nil || finish != nil || string(replay) != string(wantResult) {
		t.Fatalf("original key changed after another key: replay=%s finish=%v err=%v", replay, finish != nil, err)
	}
}

func TestReceiptBeginRejectsInvalidInputsWithoutWriting(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	valid := proto.NewStartIdempotencyKey(time.Now())
	invalid := []proto.StartIdempotencyKey{
		"",
		"abc",
		"../../escape",
		valid + "x",
		proto.StartIdempotencyKey("0-" + strings.Repeat("A", 26)),
		proto.StartIdempotencyKey("1-" + strings.Repeat("a", 26)),
		proto.StartIdempotencyKey("1-" + strings.Repeat("A", 25)),
		proto.StartIdempotencyKey("1-" + strings.Repeat("A", 27)),
		proto.StartIdempotencyKey("1-" + strings.Repeat("A", 25) + "1"),
	}
	for _, key := range invalid {
		replay, finish, err := (&Store{}).Begin(ctx, dir, key)
		if finish != nil || replay != nil {
			t.Errorf("key %q: replay=%s finish=%v", key, replay, finish != nil)
		}
		requireRPCCode(t, err, "invalid_params")
		if _, statusErr := (&Store{}).Status(ctx, dir, key, nil); statusErr == nil {
			t.Errorf("key %q: status accepted invalid key", key)
		} else {
			requireRPCCode(t, statusErr, "invalid_params")
		}
	}
	if names := entryNames(t, dir); len(names) != 0 {
		t.Fatalf("invalid keys created entries: %v", names)
	}

	if _, finish, err := (&Store{}).Begin(ctx, "", valid); err == nil || finish != nil {
		t.Fatalf("empty dataDir: finish=%v err=%v", finish != nil, err)
	}
	if _, err := (&Store{}).Status(ctx, "", valid, nil); err == nil {
		t.Fatal("Status accepted empty dataDir")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, finish, err := (&Store{}).Begin(canceled, dir, valid); !errors.Is(err, context.Canceled) || finish != nil {
		t.Fatalf("canceled context: finish=%v err=%v", finish != nil, err)
	}

	expired := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Minute))
	if _, finish, err := (&Store{}).Begin(ctx, dir, expired); finish != nil {
		t.Fatalf("expired key got finish")
	} else {
		requireRPCCode(t, err, proto.CodeStartIdempotencyExpired)
	}
	future := proto.NewStartIdempotencyKey(time.Now().Add(10 * time.Minute))
	if _, finish, err := (&Store{}).Begin(ctx, dir, future); finish != nil {
		t.Fatalf("far-future key got finish")
	} else {
		requireRPCCode(t, err, proto.CodeStartIdempotencyExpired)
	}
	if names := entryNames(t, dir); len(names) != 0 {
		t.Fatalf("rejected keys created entries: %v", names)
	}
}

func TestReceiptDamagedFilesFailClosed(t *testing.T) {
	oversized := `{"result":"` + strings.Repeat("a", maxStartReceiptBytes) + `"}`
	ordinaryCases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"empty_object", "{}"},
		{"null", "null"},
		{"array", "[]"},
		{"invalid_json", "not json"},
		{"truncated", `{"result":{"session":{"session_id":"s"}}`},
		{"target_only", `{"resume_target":"sess"}`},
		{"prepared_on_ordinary_path", `{"resume_target":"sess","resume_phase":"prepared"}`},
		{"dispatching", `{"resume_target":"sess","resume_phase":"dispatching"}`},
		{"unknown_phase", `{"resume_phase":"mystery","result":{"session":{"session_id":"s"}}}`},
		{"oversized", oversized},
	}
	for _, tc := range ordinaryCases {
		t.Run("ordinary/"+tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			key := proto.NewStartIdempotencyKey(time.Now())
			path := ordinaryReceiptPath(dir, key)
			writeBytes(t, path, []byte(tc.body))
			before := readBytes(t, path)

			replay, finish, err := (&Store{}).Begin(ctx, dir, key)
			if finish != nil || replay != nil {
				t.Fatalf("begin accepted damaged receipt: replay=%s finish=%v", replay, finish != nil)
			}
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)

			if _, err := (&Store{}).Status(ctx, dir, key, nil); err == nil {
				t.Fatal("status accepted damaged receipt")
			} else {
				requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
			}
			if after := readBytes(t, path); string(after) != string(before) {
				t.Fatalf("damaged receipt was rewritten: before=%q after=%q", before, after)
			}
			if got := entryNames(t, receiptDir(dir)); len(got) != 1 || got[0] != string(key) {
				t.Fatalf("unexpected entries after damaged read: %v", got)
			}
		})
	}

	resumeCases := []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"empty_object", "{}"},
		{"null", "null"},
		{"array", "[]"},
		{"target_only", `{"resume_target":"sess"}`},
		{"truncated", `{"resume_target":"sess","result":{"session":{"session_id":"s"}}`},
		{"dispatching", `{"resume_target":"sess","resume_phase":"dispatching"}`},
		{"unknown_phase", `{"resume_target":"sess","resume_phase":"mystery"}`},
		{"prepared_with_result", `{"resume_target":"sess","resume_phase":"prepared","result":{}}`},
		{"prepared_with_error", `{"resume_target":"sess","resume_phase":"prepared","error":{"message":"x"}}`},
		{"prepared_without_target", `{"resume_phase":"prepared"}`},
		{"oversized", oversized},
	}
	for _, tc := range resumeCases {
		t.Run("resume/"+tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			key := proto.NewStartIdempotencyKey(time.Now())
			path := resumeReceiptPath(dir, key)
			writeBytes(t, path, []byte(tc.body))
			before := readBytes(t, path)

			launched := false
			_, err := (&Store{}).Resume(ctx, dir, resumeRequest(t, key, "sess"), func(json.RawMessage) (any, error) {
				launched = true
				return sessionResult("sess"), nil
			})
			if launched {
				t.Fatal("resume dispatched a damaged receipt")
			}
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
			if after := readBytes(t, path); string(after) != string(before) {
				t.Fatalf("damaged resume receipt was rewritten: before=%q after=%q", before, after)
			}
		})
	}
}

func TestReceiptReadStartReceiptAcceptsDefinitiveOutcomes(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(receiptDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	resultBody := `{"result":{"session":{"session_id":"sess-ok"}}}`
	resultPath := filepath.Join(receiptDir(dir), "result")
	writeBytes(t, resultPath, []byte(resultBody))
	receipt, err := readStartReceipt(resultPath)
	if err != nil || string(receipt.Result) != `{"session":{"session_id":"sess-ok"}}` || receipt.Error != nil {
		t.Fatalf("valid result receipt = %+v, err=%v", receipt, err)
	}

	errorBody := `{"error":{"code":"engine_failed","message":"boom"}}`
	errorPath := filepath.Join(receiptDir(dir), "error")
	writeBytes(t, errorPath, []byte(errorBody))
	receipt, err = readStartReceipt(errorPath)
	if err != nil || receipt.Error == nil || receipt.Error.Code != "engine_failed" || receipt.Error.Message != "boom" {
		t.Fatalf("valid error receipt = %+v, err=%v", receipt, err)
	}

	preparedBody := `{"resume_target":"sess-1","resume_phase":"prepared"}`
	preparedResumePath := filepath.Join(receiptDir(dir), resumePrefix+"prepared")
	writeBytes(t, preparedResumePath, []byte(preparedBody))
	receipt, err = readStartReceipt(preparedResumePath)
	if err != nil || receipt.ResumePhase != resumePrepared || receipt.ResumeTarget != "sess-1" {
		t.Fatalf("prepared resume receipt = %+v, err=%v", receipt, err)
	}

	preparedOrdinaryPath := filepath.Join(receiptDir(dir), "prepared-ordinary")
	writeBytes(t, preparedOrdinaryPath, []byte(preparedBody))
	if _, err := readStartReceipt(preparedOrdinaryPath); err == nil {
		t.Fatal("prepared phase accepted on an ordinary receipt path")
	} else {
		requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
	}
}

func TestReceiptWriteReceiptPublishesAtomicallyWithinSizeLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "receipt")
	first := startRequestReceipt{Result: json.RawMessage(`{"session":{"session_id":"first"}}`)}
	if err := writeReceipt(path, first, os.Rename); err != nil {
		t.Fatalf("write first: %v", err)
	}
	stored := decodeStoredReceipt(t, readBytes(t, path))
	if string(stored.Result) != string(first.Result) {
		t.Fatalf("stored result = %s, want %s", stored.Result, first.Result)
	}
	requireNoTempReceipts(t, dir)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("receipt mode = %v, err=%v", info, err)
		}
	}

	second := startRequestReceipt{Result: json.RawMessage(`{"session":{"session_id":"second"}}`)}
	if err := writeReceipt(path, second, os.Rename); err != nil {
		t.Fatalf("replace receipt: %v", err)
	}
	if stored := decodeStoredReceipt(t, readBytes(t, path)); string(stored.Result) != string(second.Result) {
		t.Fatalf("replacement result = %s, want %s", stored.Result, second.Result)
	}
	requireNoTempReceipts(t, dir)

	before := readBytes(t, path)
	if err := writeReceipt(path, first, os.Link); err == nil {
		t.Fatal("link publish overwrote an existing receipt")
	}
	if after := readBytes(t, path); string(after) != string(before) {
		t.Fatalf("failed link publish changed receipt: before=%s after=%s", before, after)
	}
	requireNoTempReceipts(t, dir)

	dirTarget := filepath.Join(dir, "directory-target")
	if err := os.Mkdir(dirTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(dirTarget, first, os.Rename); err == nil {
		t.Fatal("rename publish replaced a directory")
	}
	requireNoTempReceipts(t, dir)

	rawString := func(n int) json.RawMessage {
		return json.RawMessage(`"` + strings.Repeat("a", n) + `"`)
	}
	bodyLen := func(n int) int {
		body, err := json.Marshal(startRequestReceipt{Result: rawString(n)})
		if err != nil {
			t.Fatal(err)
		}
		return len(body)
	}
	maxPayload := maxStartReceiptBytes - bodyLen(0)
	if got := bodyLen(maxPayload); got != maxStartReceiptBytes {
		t.Fatalf("boundary payload length = %d, want %d", got, maxStartReceiptBytes)
	}
	if got := bodyLen(maxPayload + 1); got != maxStartReceiptBytes+1 {
		t.Fatalf("oversized payload length = %d, want %d", got, maxStartReceiptBytes+1)
	}

	exactPath := filepath.Join(dir, "exact")
	if err := writeReceipt(exactPath, startRequestReceipt{Result: rawString(maxPayload)}, os.Rename); err != nil {
		t.Fatalf("write exact-size receipt: %v", err)
	}
	if info, err := os.Stat(exactPath); err != nil || info.Size() != maxStartReceiptBytes {
		t.Fatalf("exact receipt size = %v, err=%v", info, err)
	}
	receipt, err := readStartReceipt(exactPath)
	if err != nil || string(receipt.Result) != string(rawString(maxPayload)) {
		t.Fatalf("exact-size receipt read = %+v, err=%v", receipt, err)
	}

	tooBigPath := filepath.Join(dir, "too-big")
	if err := writeReceipt(tooBigPath, startRequestReceipt{Result: rawString(maxPayload + 1)}, os.Rename); err == nil {
		t.Fatal("wrote a receipt above the size limit")
	}
	if _, err := os.Stat(tooBigPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized receipt exists: %v", err)
	}
	requireNoTempReceipts(t, dir)

	oversizedFile := filepath.Join(dir, "oversized-file")
	writeBytes(t, oversizedFile, []byte(`{"result":"`+strings.Repeat("a", maxStartReceiptBytes)+`"}`))
	if _, err := readStartReceipt(oversizedFile); err == nil {
		t.Fatal("read an oversized receipt")
	} else {
		requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
	}
}

func TestReceiptPruneRemovesExpiredAndPreservesFresh(t *testing.T) {
	now := time.Now()
	dataDir := t.TempDir()
	dir := receiptDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mkKey := func(age time.Duration) proto.StartIdempotencyKey {
		return proto.NewStartIdempotencyKey(now.Add(-age))
	}
	expiredNew := mkKey(proto.StartIdempotencyKeep + time.Hour)
	expiredOld := mkKey(proto.StartIdempotencyKeep + 2*time.Hour)
	expiredRunning := mkKey(proto.StartIdempotencyKeep + 3*time.Hour)
	expiredResume := mkKey(proto.StartIdempotencyKeep + 90*time.Minute)
	fresh := mkKey(time.Hour)
	freshResume := mkKey(2 * time.Hour)

	writeBytes(t, ordinaryReceiptPath(dataDir, expiredNew), []byte(`{"result":{"session":{"session_id":"old-new"}}}`))
	writeBytes(t, ordinaryReceiptPath(dataDir, expiredOld), []byte(`{"result":{"session":{"session_id":"old-old"}}}`))
	writeBytes(t, ordinaryReceiptPath(dataDir, expiredRunning), []byte(`{"result":{"session":{"session_id":"running"}}}`))
	writeBytes(t, ordinaryReceiptPath(dataDir, fresh), []byte(`{"result":{"session":{"session_id":"fresh-session"}}}`))
	writeBytes(t, resumeReceiptPath(dataDir, expiredResume), []byte(`{"resume_target":"s","resume_phase":"prepared"}`))
	writeBytes(t, resumeReceiptPath(dataDir, freshResume), []byte(`{"resume_target":"s","resume_phase":"prepared"}`))
	tempExpired := ".receipt-" + string(expiredNew) + ".abc123"
	tempFresh := ".receipt-" + string(fresh) + ".abc124"
	writeBytes(t, filepath.Join(dir, tempExpired), []byte("temp"))
	writeBytes(t, filepath.Join(dir, tempFresh), []byte("temp"))
	writeBytes(t, filepath.Join(dir, resumeDispatchLock), nil)

	oldMarkerStamp := now.Add(-proto.StartIdempotencyKeep - 4*time.Hour).Unix()
	midMarkerStamp := now.Add(-proto.StartIdempotencyKeep - 150*time.Minute).Unix()
	oldMarker := startPrunedPrefix + strconv.FormatInt(oldMarkerStamp, 16)
	midMarker := startPrunedPrefix + strconv.FormatInt(midMarkerStamp, 16)
	writeBytes(t, filepath.Join(dir, oldMarker), nil)
	writeBytes(t, filepath.Join(dir, midMarker), nil)

	store := &Store{running: map[string]chan struct{}{string(expiredRunning): make(chan struct{})}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := store.pruneStartRequests(dir, entries, now)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if kept != 4 {
		t.Fatalf("kept = %d, want 4 (fresh ordinary, fresh resume, fresh temp, running expired)", kept)
	}
	boundaryIssued, err := expiredNew.IssuedAt()
	if err != nil {
		t.Fatal(err)
	}
	wantMarker := startPrunedPrefix + strconv.FormatInt(boundaryIssued.Unix(), 16)
	expected := []string{
		string(expiredRunning),
		string(fresh),
		resumePrefix + string(freshResume),
		tempFresh,
		resumeDispatchLock,
		wantMarker,
	}
	sort.Strings(expected)
	if got := entryNames(t, dir); strings.Join(got, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("entries after prune = %v, want %v", got, expected)
	}

	replay, finish, err := (&Store{}).Begin(t.Context(), dataDir, fresh)
	if err != nil || finish != nil || !strings.Contains(string(replay), "fresh-session") {
		t.Fatalf("fresh receipt after prune: replay=%s finish=%v err=%v", replay, finish != nil, err)
	}
	if _, err := (&Store{}).Status(t.Context(), dataDir, expiredNew, nil); err == nil {
		t.Fatal("pruned key status returned no error")
	} else {
		requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
	}
	if _, err := (&Store{}).Status(t.Context(), dataDir, expiredOld, nil); err == nil {
		t.Fatal("older pruned key status returned no error")
	} else {
		requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
	}
	unseenOld := mkKey(proto.StartIdempotencyKeep + 2*time.Hour + 30*time.Minute)
	if _, err := (&Store{}).Status(t.Context(), dataDir, unseenOld, nil); err == nil {
		t.Fatal("unseen key older than the pruning boundary returned no error")
	} else {
		requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
	}
	unseenExpiredNewer := mkKey(proto.StartIdempotencyKeep + 30*time.Minute)
	status, err := (&Store{}).Status(t.Context(), dataDir, unseenExpiredNewer, nil)
	if err != nil || status.State != proto.StartStatusUnknown || !status.RetrySafe {
		t.Fatalf("unseen expired key newer than boundary = %+v, err=%v", status, err)
	}
	unseenFresh := mkKey(time.Minute)
	status, err = (&Store{}).Status(t.Context(), dataDir, unseenFresh, nil)
	if err != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
		t.Fatalf("unseen fresh key = %+v, err=%v", status, err)
	}

	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	keptAgain, err := store.pruneStartRequests(dir, entries, now)
	if err != nil || keptAgain != kept {
		t.Fatalf("second prune kept=%d err=%v, want %d", keptAgain, err, kept)
	}
	if got := entryNames(t, dir); strings.Join(got, "\n") != strings.Join(expected, "\n") {
		t.Fatalf("entries after second prune = %v, want %v", got, expected)
	}
}

func TestReceiptPruneKeepsHigherBoundary(t *testing.T) {
	now := time.Now()
	dataDir := t.TempDir()
	dir := receiptDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	highStamp := now.Add(-proto.StartIdempotencyKeep - 5*time.Hour).Unix()
	lowStamp := now.Add(-proto.StartIdempotencyKeep - 6*time.Hour).Unix()
	highMarker := startPrunedPrefix + strconv.FormatInt(highStamp, 16)
	lowMarker := startPrunedPrefix + strconv.FormatInt(lowStamp, 16)
	writeBytes(t, filepath.Join(dir, highMarker), nil)
	writeBytes(t, filepath.Join(dir, lowMarker), nil)

	older := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - 7*time.Hour))
	writeBytes(t, ordinaryReceiptPath(dataDir, older), []byte(`{"result":{"session":{"session_id":"older"}}}`))
	store := &Store{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := store.pruneStartRequests(dir, entries, now)
	if err != nil || kept != 0 {
		t.Fatalf("prune with higher boundary: kept=%d err=%v", kept, err)
	}
	if got := entryNames(t, dir); len(got) != 1 || got[0] != highMarker {
		t.Fatalf("markers after prune = %v, want only %s", got, highMarker)
	}

	newer := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - 4*time.Hour))
	writeBytes(t, ordinaryReceiptPath(dataDir, newer), []byte(`{"result":{"session":{"session_id":"newer"}}}`))
	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := store.pruneStartRequests(dir, entries, now); err != nil || kept != 0 {
		t.Fatalf("prune with newer expired: kept=%d err=%v", kept, err)
	}
	newerIssued, err := newer.IssuedAt()
	if err != nil {
		t.Fatal(err)
	}
	newMarker := startPrunedPrefix + strconv.FormatInt(newerIssued.Unix(), 16)
	if got := entryNames(t, dir); len(got) != 1 || got[0] != newMarker {
		t.Fatalf("markers after newer prune = %v, want only %s", got, newMarker)
	}
}

func TestReceiptCapacityLimitCountsKeptEntries(t *testing.T) {
	now := time.Now()
	dataDir := t.TempDir()
	dir := receiptDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var firstKey proto.StartIdempotencyKey
	for i := range maxStartRequests {
		key := proto.NewStartIdempotencyKey(now.Add(-time.Duration(i) * time.Second))
		if i == 0 {
			firstKey = key
		}
		writeBytes(t, ordinaryReceiptPath(dataDir, key), nil)
	}
	writeBytes(t, filepath.Join(dir, resumeDispatchLock), nil)
	marker := startPrunedPrefix + strconv.FormatInt(now.Add(-time.Hour).Unix(), 16)
	writeBytes(t, filepath.Join(dir, marker), nil)

	newKey := proto.NewStartIdempotencyKey(now)
	_, finish, err := (&Store{}).Begin(t.Context(), dataDir, newKey)
	if finish != nil {
		t.Fatalf("begin at capacity returned finish")
	}
	requireRPCCode(t, err, "start_idempotency_full")
	if _, statErr := os.Stat(ordinaryReceiptPath(dataDir, newKey)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rejected key left a file: %v", statErr)
	}

	if err := os.Remove(ordinaryReceiptPath(dataDir, firstKey)); err != nil {
		t.Fatal(err)
	}
	_, finish, err = (&Store{}).Begin(t.Context(), dataDir, newKey)
	if err != nil || finish == nil {
		t.Fatalf("begin after freeing capacity: finish=%v err=%v", finish != nil, err)
	}
	if outErr := finishOK(t, finish, sessionResult("fits"), nil); outErr != nil {
		t.Fatalf("finish at capacity boundary: %v", outErr)
	}
	replay, replayFinish, err := (&Store{}).Begin(t.Context(), dataDir, newKey)
	if err != nil || replayFinish != nil || !strings.Contains(string(replay), "fits") {
		t.Fatalf("replay after capacity boundary: replay=%s finish=%v err=%v", replay, replayFinish != nil, err)
	}
}

func TestReceiptStatusStatesAndOpenedFallback(t *testing.T) {
	ctx := t.Context()
	openedErr := errors.New("opened load failed")
	openedResult := func(sid string, opens bool, err error, calls *int) func(context.Context) (string, bool, error) {
		return func(context.Context) (string, bool, error) {
			*calls = *calls + 1
			return sid, opens, err
		}
	}

	t.Run("running_is_pending", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		store := &Store{}
		_, finish, err := store.Begin(ctx, dir, key)
		if err != nil || finish == nil {
			t.Fatalf("begin: finish=%v err=%v", finish != nil, err)
		}
		calls := 0
		status, err := store.Status(ctx, dir, key, openedResult("opened", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusPending || calls != 0 {
			t.Fatalf("running status = %+v err=%v openedCalls=%d", status, err, calls)
		}
		if outErr := finishOK(t, finish, sessionResult("sess-done"), nil); outErr != nil {
			t.Fatalf("finish: %v", outErr)
		}
		status, err = store.Status(ctx, dir, key, openedResult("opened", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "sess-done" || calls != 0 {
			t.Fatalf("finished status = %+v err=%v openedCalls=%d", status, err, calls)
		}
	})

	t.Run("result_without_session", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		writeBytes(t, ordinaryReceiptPath(dir, key), []byte(`{"result":{"ok":true}}`))
		if _, err := (&Store{}).Status(ctx, dir, key, nil); err == nil {
			t.Fatal("result without session returned no error")
		} else {
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
		}
		calls := 0
		if _, err := (&Store{}).Status(ctx, dir, key, openedResult("", false, nil, &calls)); err == nil {
			t.Fatal("closed session returned no error")
		} else {
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
		}
		if calls != 1 {
			t.Fatalf("opened calls = %d, want 1", calls)
		}
		status, err := (&Store{}).Status(ctx, dir, key, openedResult("opened-sess", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "opened-sess" {
			t.Fatalf("opened session status = %+v err=%v", status, err)
		}
		if _, err := (&Store{}).Status(ctx, dir, key, openedResult("", false, openedErr, &calls)); !errors.Is(err, openedErr) {
			t.Fatalf("opened error = %v, want %v", err, openedErr)
		}
	})

	t.Run("recorded_error", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		writeBytes(t, ordinaryReceiptPath(dir, key), []byte(`{"error":{"code":"engine_failed","message":"boom"}}`))
		status, err := (&Store{}).Status(ctx, dir, key, nil)
		if err != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
			t.Fatalf("fresh error receipt status = %+v err=%v", status, err)
		}
		expired := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))
		writeBytes(t, ordinaryReceiptPath(dir, expired), []byte(`{"error":{"code":"engine_failed","message":"boom"}}`))
		status, err = (&Store{}).Status(ctx, dir, expired, nil)
		if err != nil || status.State != proto.StartStatusUnknown || !status.RetrySafe {
			t.Fatalf("expired error receipt status = %+v err=%v", status, err)
		}
		calls := 0
		status, err = (&Store{}).Status(ctx, dir, key, openedResult("opened-sess", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "opened-sess" || calls != 1 {
			t.Fatalf("error receipt opened status = %+v err=%v calls=%d", status, err, calls)
		}
	})

	t.Run("missing_keys", func(t *testing.T) {
		dir := t.TempDir()
		fresh := proto.NewStartIdempotencyKey(time.Now())
		status, err := (&Store{}).Status(ctx, dir, fresh, nil)
		if err != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
			t.Fatalf("missing fresh = %+v err=%v", status, err)
		}
		expired := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))
		status, err = (&Store{}).Status(ctx, dir, expired, nil)
		if err != nil || status.State != proto.StartStatusUnknown || !status.RetrySafe {
			t.Fatalf("missing expired = %+v err=%v", status, err)
		}
		calls := 0
		status, err = (&Store{}).Status(ctx, dir, fresh, openedResult("opened-sess", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "opened-sess" || calls != 1 {
			t.Fatalf("missing opened = %+v err=%v calls=%d", status, err, calls)
		}
		if _, err := (&Store{}).Status(ctx, dir, fresh, openedResult("", false, openedErr, &calls)); !errors.Is(err, openedErr) {
			t.Fatalf("missing opened error = %v", err)
		}
	})

	t.Run("pruned_markers", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		issued, err := key.IssuedAt()
		if err != nil {
			t.Fatal(err)
		}
		marker := startPrunedPrefix + strconv.FormatInt(issued.Unix(), 16)
		writeBytes(t, filepath.Join(receiptDir(dir), marker), nil)
		if _, err := (&Store{}).Status(ctx, dir, key, nil); err == nil {
			t.Fatal("marker at issue time returned no error")
		} else {
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
		}
		calls := 0
		status, err := (&Store{}).Status(ctx, dir, key, openedResult("opened-sess", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "opened-sess" || calls != 1 {
			t.Fatalf("marker with opened = %+v err=%v calls=%d", status, err, calls)
		}
		lowerKey := proto.NewStartIdempotencyKey(time.Unix(issued.Unix()+1, 0))
		status, err = (&Store{}).Status(ctx, dir, lowerKey, nil)
		if err != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
			t.Fatalf("marker lower than issue = %+v err=%v", status, err)
		}
	})

	t.Run("corrupt_receipt", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		writeBytes(t, ordinaryReceiptPath(dir, key), []byte("{"))
		if _, err := (&Store{}).Status(ctx, dir, key, nil); err == nil {
			t.Fatal("corrupt receipt returned no error")
		} else {
			requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
		}
		calls := 0
		status, err := (&Store{}).Status(ctx, dir, key, openedResult("opened-sess", true, nil, &calls))
		if err != nil || status.State != proto.StartStatusStarted || status.SessionID != "opened-sess" || calls != 1 {
			t.Fatalf("corrupt receipt with opened = %+v err=%v calls=%d", status, err, calls)
		}
	})

	t.Run("marker_parser", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			stamp int64
			ok    bool
		}{
			{startPrunedPrefix + "10", 16, true},
			{startPrunedPrefix + "A", 10, true},
			{startPrunedPrefix + "0", 0, false},
			{startPrunedPrefix + "zz", 0, false},
			{startPrunedPrefix + "-1", 0, false},
			{startPrunedPrefix, 0, false},
			{"notes.txt", 0, false},
			{".receipt-10", 0, false},
		} {
			stamp, ok := startPrunedThrough(tc.name)
			if ok != tc.ok || (tc.ok && stamp != tc.stamp) {
				t.Errorf("startPrunedThrough(%q) = (%d, %v), want (%d, %v)", tc.name, stamp, ok, tc.stamp, tc.ok)
			}
		}
	})
}

func TestReceiptFinishRecordsOutcomesAndRefusals(t *testing.T) {
	t.Run("success_and_replay", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		_, finish, err := (&Store{}).Begin(t.Context(), dir, key)
		if err != nil || finish == nil {
			t.Fatalf("begin: finish=%v err=%v", finish != nil, err)
		}
		result := sessionResult("sess-ok")
		if outErr := finishOK(t, finish, result, nil); outErr != nil {
			t.Fatalf("finish error = %v", outErr)
		}
		stored := decodeStoredReceipt(t, readBytes(t, ordinaryReceiptPath(dir, key)))
		if stored.Error != nil || string(stored.Result) != string(marshalValue(t, result)) {
			t.Fatalf("stored receipt = %+v", stored)
		}
		replay, again, err := (&Store{}).Begin(t.Context(), dir, key)
		if err != nil || again != nil || string(replay) != string(marshalValue(t, result)) {
			t.Fatalf("replay = %s, finish=%v, err=%v", replay, again != nil, err)
		}
	})

	t.Run("unconfirmed_outcomes", func(t *testing.T) {
		cases := []struct {
			name         string
			result       any
			cause        error
			wantSaveCode string
		}{
			{"nil_result", nil, nil, proto.CodeStartOutcomeUnknown},
			{"unmarshalable_result", func() {}, nil, ""},
			{"canceled", nil, context.Canceled, proto.CodeStartOutcomeUnknown},
			{"deadline", nil, context.DeadlineExceeded, proto.CodeStartOutcomeUnknown},
			{"closed", nil, rpc.ErrClosed, proto.CodeStartOutcomeUnknown},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				key := proto.NewStartIdempotencyKey(time.Now())
				_, finish, err := (&Store{}).Begin(t.Context(), dir, key)
				if err != nil || finish == nil {
					t.Fatalf("begin: finish=%v err=%v", finish != nil, err)
				}
				saveErr, _ := callFinish(finish, tc.result, tc.cause)
				if saveErr == nil {
					t.Fatal("finish returned nil error")
				}
				if tc.wantSaveCode != "" {
					requireRPCCode(t, saveErr, tc.wantSaveCode)
				} else if _, coded := errors.AsType[*rpc.Error](saveErr); coded {
					t.Fatalf("marshal failure returned rpc error: %v", saveErr)
				}
				_, again, err := (&Store{}).Begin(t.Context(), dir, key)
				if again != nil || err == nil {
					t.Fatalf("unconfirmed receipt replay: finish=%v err=%v", again != nil, err)
				}
				requireRPCCode(t, err, proto.CodeStartOutcomeUnknown)
			})
		}
	})

	t.Run("recorded_errors", func(t *testing.T) {
		cases := []struct {
			name       string
			cause      error
			wantCode   string
			wantData   string
			wantMarker bool
		}{
			{"non_coded", errors.New("boom"), "", "", true},
			{"coded_with_data", &rpc.Error{Code: "engine_failed", Message: "failed", Data: json.RawMessage(`{"delivered":"none","detail":"kept"}`)}, "engine_failed", `"kept"`, true},
			{"coded_without_data", &rpc.Error{Code: "engine_failed", Message: "failed"}, "engine_failed", "", true},
			{"coded_non_object_data", &rpc.Error{Code: "engine_failed", Message: "failed", Data: json.RawMessage(`[1,2]`)}, "engine_failed", `[1,2]`, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				key := proto.NewStartIdempotencyKey(time.Now())
				_, finish, err := (&Store{}).Begin(t.Context(), dir, key)
				if err != nil || finish == nil {
					t.Fatalf("begin: finish=%v err=%v", finish != nil, err)
				}
				saveErr, outErr := callFinish(finish, nil, tc.cause)
				if saveErr != nil {
					t.Fatalf("finish returned %v", saveErr)
				}
				coded, ok := errors.AsType[*rpc.Error](outErr)
				if !ok || coded.Code != tc.wantCode || coded.Message == "" {
					t.Fatalf("finish error = %v, want code %q", outErr, tc.wantCode)
				}
				stored := decodeStoredReceipt(t, readBytes(t, ordinaryReceiptPath(dir, key)))
				if stored.Error == nil || stored.Error.Code != tc.wantCode {
					t.Fatalf("stored error = %+v", stored.Error)
				}
				if tc.wantMarker {
					values := errorDataMap(t, stored.Error.Data)
					if values["idempotency_recorded"] != true {
						t.Fatalf("stored error data missing replay marker: %s", stored.Error.Data)
					}
					if tc.wantData != "" && !strings.Contains(string(stored.Error.Data), tc.wantData) {
						t.Fatalf("stored error data = %s, want %s", stored.Error.Data, tc.wantData)
					}
				} else if string(stored.Error.Data) != tc.wantData {
					t.Fatalf("stored error data = %s, want %s", stored.Error.Data, tc.wantData)
				}
				replay, again, err := (&Store{}).Begin(t.Context(), dir, key)
				if replay != nil || again != nil || err == nil {
					t.Fatalf("error replay = %s, finish=%v, err=%v", replay, again != nil, err)
				}
				replayed, ok := errors.AsType[*rpc.Error](err)
				if !ok || replayed.Code != tc.wantCode {
					t.Fatalf("replayed error = %v, want code %q", err, tc.wantCode)
				}
			})
		}
	})

	t.Run("pre_dispatch_deletes_receipt", func(t *testing.T) {
		for _, code := range []string{
			proto.CodeStartGoalUnsupported,
			proto.CodeCodexEffortTerminal,
			"ultracode_unsupported",
			proto.CodeStopLossBlocked,
			proto.CodeAgyCompanionOffline,
		} {
			t.Run(code, func(t *testing.T) {
				dir := t.TempDir()
				key := proto.NewStartIdempotencyKey(time.Now())
				_, finish, err := (&Store{}).Begin(t.Context(), dir, key)
				if err != nil || finish == nil {
					t.Fatalf("begin: finish=%v err=%v", finish != nil, err)
				}
				cause := error(&rpc.Error{Code: code, Message: "refused", Data: json.RawMessage(`{"delivered":"none"}`)})
				if outErr := finishOK(t, finish, nil, cause); outErr != cause {
					t.Fatalf("pre-dispatch error rewritten to %v", outErr)
				}
				if _, err := os.Stat(ordinaryReceiptPath(dir, key)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("receipt still exists: %v", err)
				}
				_, retryFinish, err := (&Store{}).Begin(t.Context(), dir, key)
				if err != nil || retryFinish == nil {
					t.Fatalf("retry after delete: finish=%v err=%v", retryFinish != nil, err)
				}
			})
		}
	})

	t.Run("resume_target_finish", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(receiptDir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		key := proto.NewStartIdempotencyKey(time.Now())
		path := resumeReceiptPath(dir, key)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, cause := range []*rpc.Error{
			{Code: proto.CodeStaleRoute, Message: "stale", Data: json.RawMessage(`{"delivered":"none"}`)},
			{Code: proto.CodeAgyPoolFull, Message: "full", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
		} {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			var startErr error = cause
			if err := finishRequest(path, "sess-1", nil, &startErr); err != nil {
				t.Fatalf("finish resume refusal: %v", err)
			}
			receipt, err := readStartReceipt(path)
			if err != nil || receipt.ResumePhase != resumePrepared || receipt.ResumeTarget != "sess-1" {
				t.Fatalf("prepared resume receipt = %+v, err=%v", receipt, err)
			}
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		permanent := error(&rpc.Error{Code: "resume_not_allowed", Message: "no", Data: json.RawMessage(`{"delivered":"none"}`)})
		if err := finishRequest(path, "sess-1", nil, &permanent); err != nil {
			t.Fatalf("finish permanent resume error: %v", err)
		}
		receipt, err := readStartReceipt(path)
		if err != nil || receipt.Error == nil || receipt.Error.Code != "resume_not_allowed" || receipt.ResumeTarget != "sess-1" {
			t.Fatalf("recorded resume error = %+v, err=%v", receipt, err)
		}
		if values := errorDataMap(t, receipt.Error.Data); values["idempotency_recorded"] != true {
			t.Fatalf("recorded resume error missing marker: %s", receipt.Error.Data)
		}
	})
}

func TestReceiptKeyValidationNeverWritesOutsideDirectory(t *testing.T) {
	base := t.TempDir()
	valid := proto.NewStartIdempotencyKey(time.Now())
	keys := []string{
		"",
		"abc",
		"../../escape",
		"/tmp/escape",
		"0-" + strings.Repeat("A", 26),
		"1-" + strings.Repeat("a", 26),
		"1-" + strings.Repeat("A", 25),
		"1-" + strings.Repeat("A", 27),
		"zz-" + strings.Repeat("A", 26),
		"1-" + strings.Repeat("A", 25) + "1",
		string(valid) + "/../escape",
		string(valid) + "x",
	}
	for i, rawKey := range keys {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			workspace := filepath.Join(base, fmt.Sprintf("w%d", i))
			dataDir := filepath.Join(workspace, "data")
			if err := os.MkdirAll(dataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(workspace, "sentinel")
			if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			key := proto.StartIdempotencyKey(rawKey)
			_, finish, err := (&Store{}).Begin(t.Context(), dataDir, key)
			if finish != nil {
				t.Fatalf("invalid key %q got finish", rawKey)
			}
			requireRPCCode(t, err, "invalid_params")
			if names := entryNames(t, receiptDir(dataDir)); len(names) != 0 {
				t.Fatalf("invalid key %q created entries: %v", rawKey, names)
			}
			if got := entryNames(t, workspace); len(got) != 2 || got[0] != "data" || got[1] != "sentinel" {
				t.Fatalf("invalid key %q changed workspace entries: %v", rawKey, got)
			}
			if string(readBytes(t, sentinel)) != "keep" {
				t.Fatalf("sentinel changed for key %q", rawKey)
			}
		})
	}

	// A valid key still creates its receipt only under the receipt directory.
	workspace := filepath.Join(base, "valid")
	dataDir := filepath.Join(workspace, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, finish, err := (&Store{}).Begin(t.Context(), dataDir, valid)
	if err != nil || finish == nil {
		t.Fatalf("valid key begin: finish=%v err=%v", finish != nil, err)
	}
	if outErr := finishOK(t, finish, sessionResult("valid"), nil); outErr != nil {
		t.Fatalf("finish valid key: %v", outErr)
	}
	path := ordinaryReceiptPath(dataDir, valid)
	if filepath.Dir(path) != receiptDir(dataDir) {
		t.Fatalf("valid key path escaped receipt directory: %s", path)
	}
	if got := entryNames(t, workspace); len(got) != 1 || got[0] != "data" {
		t.Fatalf("valid key changed workspace entries: %v", got)
	}
	if got := entryNames(t, receiptDir(dataDir)); len(got) != 1 || got[0] != string(valid) {
		t.Fatalf("valid key entries = %v", got)
	}
}
