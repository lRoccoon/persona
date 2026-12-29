package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newCaseDirRT(rt *rapid.T, base string) string {
	dir, err := os.MkdirTemp(base, "case-")
	if err != nil {
		rt.Fatalf("create case directory: %v", err)
	}
	return dir
}

func rtMarshal(rt *rapid.T, v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		rt.Fatalf("marshal %T: %v", v, err)
	}
	return raw
}

func requireCodeRT(rt *rapid.T, err error, code string) *rpc.Error {
	coded, ok := errors.AsType[*rpc.Error](err)
	if !ok || coded.Code != code {
		rt.Fatalf("error = %v, want rpc code %q", err, code)
	}
	return coded
}

func keyUnixRT(rt *rapid.T, key proto.StartIdempotencyKey) int64 {
	issued, err := key.IssuedAt()
	if err != nil {
		rt.Fatalf("issued at %q: %v", key, err)
	}
	return issued.Unix()
}

func readFileRT(rt *rapid.T, path string) []byte {
	body, err := os.ReadFile(path)
	if err != nil {
		rt.Fatalf("read %s: %v", path, err)
	}
	return body
}

func decodeStoredRT(rt *rapid.T, path string) storedReceipt {
	var stored storedReceipt
	body := readFileRT(rt, path)
	if err := json.Unmarshal(body, &stored); err != nil {
		rt.Fatalf("decode stored receipt %q: %v", body, err)
	}
	return stored
}

func requireNoTempRT(rt *rapid.T, dir string) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		rt.Fatalf("read directory %s: %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".receipt-") {
			rt.Fatalf("temporary receipt file left behind: %s", entry.Name())
		}
	}
}

func errorDataRT(rt *rapid.T, data json.RawMessage) map[string]any {
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		rt.Fatalf("decode error data %q: %v", data, err)
	}
	return values
}

func TestPropertyBeginFinishReceiptStateMachine(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		dataDir := newCaseDirRT(rt, base)
		key := proto.NewStartIdempotencyKey(time.Now())
		kind := rapid.SampledFrom([]string{
			"success", "coded_object_error", "coded_plain_error", "non_coded_error",
			"delete_pre_dispatch", "busy_refusal", "unknown_canceled", "unknown_nil",
		}).Draw(rt, "kind")
		sessionID := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "session")
		message := rapid.StringMatching(`[A-Za-z0-9 ._-]{1,24}`).Draw(rt, "message")
		begin := func() (json.RawMessage, func(any, *error) error, error) {
			return (&Store{}).Begin(ctx, dataDir, key)
		}

		switch kind {
		case "success":
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			result := sessionResult(sessionID)
			if saveErr, outErr := callFinish(finish, result, nil); saveErr != nil || outErr != nil {
				rt.Fatalf("finish success: save=%v out=%v", saveErr, outErr)
			}
			want := string(rtMarshal(rt, result))
			replay, finish, err = begin()
			if err != nil || finish != nil || string(replay) != want {
				rt.Fatalf("replay success: replay=%s finish=%v err=%v want=%s", replay, finish != nil, err, want)
			}
			status, err := (&Store{}).Status(ctx, dataDir, key, nil)
			if err != nil || status.State != proto.StartStatusStarted || string(status.SessionID) != sessionID {
				rt.Fatalf("status success: %+v err=%v", status, err)
			}
			stored := decodeStoredRT(rt, ordinaryReceiptPath(dataDir, key))
			if stored.Error != nil || string(stored.Result) != want {
				rt.Fatalf("stored success receipt = %+v, want result %s", stored, want)
			}

		case "coded_object_error":
			code := rapid.SampledFrom([]string{"engine_failed", proto.CodeAgyStartTimeout, "network_lost"}).Draw(rt, "code")
			data := fmt.Sprintf(`{"delivered":"none","detail":%q}`, message)
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			cause := error(&rpc.Error{Code: code, Message: message, Data: json.RawMessage(data)})
			saveErr, outErr := callFinish(finish, nil, cause)
			if saveErr != nil {
				rt.Fatalf("finish coded error: %v", saveErr)
			}
			coded, ok := errors.AsType[*rpc.Error](outErr)
			if !ok || coded.Code != code {
				rt.Fatalf("out error = %v, want code %q", outErr, code)
			}
			if values := errorDataRT(rt, coded.Data); values["idempotency_recorded"] != true || values["detail"] != message {
				rt.Fatalf("out error data = %s", coded.Data)
			}
			stored := decodeStoredRT(rt, ordinaryReceiptPath(dataDir, key))
			if stored.Error == nil || stored.Error.Code != code {
				rt.Fatalf("stored coded error = %+v", stored.Error)
			}
			if values := errorDataRT(rt, stored.Error.Data); values["idempotency_recorded"] != true || values["detail"] != message {
				rt.Fatalf("stored error data = %s", stored.Error.Data)
			}
			replay, finish, err = begin()
			if replay != nil || finish != nil || err == nil {
				rt.Fatalf("error replay: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			requireCodeRT(rt, err, code)
			status, err := (&Store{}).Status(ctx, dataDir, key, nil)
			if err != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
				rt.Fatalf("status coded error: %+v err=%v", status, err)
			}

		case "coded_plain_error":
			code := rapid.SampledFrom([]string{"engine_failed", "resume_not_allowed"}).Draw(rt, "code")
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			cause := error(&rpc.Error{Code: code, Message: message})
			saveErr, outErr := callFinish(finish, nil, cause)
			if saveErr != nil {
				rt.Fatalf("finish coded error: %v", saveErr)
			}
			if coded, ok := errors.AsType[*rpc.Error](outErr); !ok || coded.Code != code {
				rt.Fatalf("out error = %v, want code %q", outErr, code)
			}
			stored := decodeStoredRT(rt, ordinaryReceiptPath(dataDir, key))
			if stored.Error == nil || stored.Error.Code != code {
				rt.Fatalf("stored coded error = %+v", stored.Error)
			}
			if values := errorDataRT(rt, stored.Error.Data); values["idempotency_recorded"] != true {
				rt.Fatalf("stored plain error data = %s", stored.Error.Data)
			}
			replay, finish, err = begin()
			if replay != nil || finish != nil {
				rt.Fatalf("error replay: replay=%s finish=%v", replay, finish != nil)
			}
			requireCodeRT(rt, err, code)

		case "non_coded_error":
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			cause := errors.New(message)
			saveErr, outErr := callFinish(finish, nil, cause)
			if saveErr != nil {
				rt.Fatalf("finish uncoded error: %v", saveErr)
			}
			coded, ok := errors.AsType[*rpc.Error](outErr)
			if !ok || coded.Code != "" || coded.Message != message {
				rt.Fatalf("out error = %v, want message %q", outErr, message)
			}
			stored := decodeStoredRT(rt, ordinaryReceiptPath(dataDir, key))
			if stored.Error == nil || stored.Error.Code != "" || stored.Error.Message != message {
				rt.Fatalf("stored uncoded error = %+v", stored.Error)
			}
			if values := errorDataRT(rt, stored.Error.Data); values["idempotency_recorded"] != true {
				rt.Fatalf("stored uncoded error data = %s", stored.Error.Data)
			}
			replay, finish, err = begin()
			if replay != nil || finish != nil {
				rt.Fatalf("error replay: replay=%s finish=%v", replay, finish != nil)
			}
			coded, ok = errors.AsType[*rpc.Error](err)
			if !ok || coded.Code != "" || coded.Message != message {
				rt.Fatalf("replayed error = %v, want message %q", err, message)
			}

		case "delete_pre_dispatch":
			code := rapid.SampledFrom([]string{
				proto.CodeStartGoalUnsupported, proto.CodeCodexEffortTerminal,
				"ultracode_unsupported", proto.CodeStopLossBlocked, proto.CodeAgyCompanionOffline,
			}).Draw(rt, "code")
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			cause := error(&rpc.Error{Code: code, Message: message, Data: json.RawMessage(`{"delivered":"none"}`)})
			saveErr, outErr := callFinish(finish, nil, cause)
			if saveErr != nil || outErr != cause {
				rt.Fatalf("finish pre-dispatch: save=%v out=%v", saveErr, outErr)
			}
			if _, err := os.Stat(ordinaryReceiptPath(dataDir, key)); !errors.Is(err, os.ErrNotExist) {
				rt.Fatalf("pre-dispatch receipt still exists: %v", err)
			}
			replay, finish, err = begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("retry after delete: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			result := sessionResult(sessionID)
			if saveErr, outErr := callFinish(finish, result, nil); saveErr != nil || outErr != nil {
				rt.Fatalf("finish retry: save=%v out=%v", saveErr, outErr)
			}
			replay, finish, err = begin()
			if err != nil || finish != nil || string(replay) != string(rtMarshal(rt, result)) {
				rt.Fatalf("replay retry: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}

		case "busy_refusal":
			pair := rapid.SampledFrom([]struct {
				code string
				data string
			}{
				{proto.CodeAgyPoolFull, ""},
				{proto.CodeAgyUpgrading, `{"delivered":"none","retryable":true}`},
				{proto.CodeAgyColdStartTimeout, `{"delivered":"none"}`},
				{"runtime_busy", `{"delivered":"none","retryable":true}`},
				{"worker_runtime_busy", `{"delivered":"none","retryable":true}`},
			}).Draw(rt, "busy")
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			cause := error(&rpc.Error{Code: pair.code, Message: message, Data: json.RawMessage(pair.data)})
			saveErr, outErr := callFinish(finish, nil, cause)
			if saveErr != nil {
				rt.Fatalf("finish busy refusal: %v", saveErr)
			}
			if coded, ok := errors.AsType[*rpc.Error](outErr); !ok || coded.Code != pair.code {
				rt.Fatalf("busy out error = %v, want code %q", outErr, pair.code)
			}
			stored := decodeStoredRT(rt, ordinaryReceiptPath(dataDir, key))
			if stored.Error == nil || stored.Error.Code != pair.code {
				rt.Fatalf("stored busy error = %+v", stored.Error)
			}
			if values := errorDataRT(rt, stored.Error.Data); values["idempotency_recorded"] != true {
				rt.Fatalf("stored busy error data = %s", stored.Error.Data)
			}
			replay, finish, err = begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("retry after busy refusal: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			result := sessionResult(sessionID)
			if saveErr, outErr := callFinish(finish, result, nil); saveErr != nil || outErr != nil {
				rt.Fatalf("finish after busy retry: save=%v out=%v", saveErr, outErr)
			}
			replay, finish, err = begin()
			if err != nil || finish != nil || string(replay) != string(rtMarshal(rt, result)) {
				rt.Fatalf("replay after busy retry: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}

		case "unknown_canceled":
			cause := rapid.SampledFrom([]error{context.Canceled, context.DeadlineExceeded, rpc.ErrClosed}).Draw(rt, "cause")
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			saveErr, _ := callFinish(finish, nil, cause)
			requireCodeRT(rt, saveErr, proto.CodeStartOutcomeUnknown)
			if body := readFileRT(rt, ordinaryReceiptPath(dataDir, key)); len(body) != 0 {
				rt.Fatalf("unconfirmed finish wrote receipt body %q", body)
			}
			replay, finish, err = begin()
			if replay != nil || finish != nil {
				rt.Fatalf("unconfirmed replay: replay=%s finish=%v", replay, finish != nil)
			}
			requireCodeRT(rt, err, proto.CodeStartOutcomeUnknown)

		case "unknown_nil":
			replay, finish, err := begin()
			if err != nil || replay != nil || finish == nil {
				rt.Fatalf("first begin: replay=%s finish=%v err=%v", replay, finish != nil, err)
			}
			saveErr, _ := callFinish(finish, nil, nil)
			requireCodeRT(rt, saveErr, proto.CodeStartOutcomeUnknown)
			replay, finish, err = begin()
			if replay != nil || finish != nil {
				rt.Fatalf("nil result replay: replay=%s finish=%v", replay, finish != nil)
			}
			requireCodeRT(rt, err, proto.CodeStartOutcomeUnknown)
		}
		requireNoTempRT(rt, receiptDir(dataDir))
	})
}

type pruneModelEntry struct {
	kind    string
	name    string
	key     proto.StartIdempotencyKey
	expired bool
	running bool
	stamp   int64
}

func pruneModel(rt *rapid.T, entries []pruneModelEntry) (int, map[string]bool, int64) {
	boundary := int64(0)
	for _, entry := range entries {
		if entry.kind == "marker" && entry.stamp > boundary {
			boundary = entry.stamp
		}
	}
	kept := 0
	newestExpired := int64(0)
	files := map[string]bool{}
	for _, entry := range entries {
		switch entry.kind {
		case "lock":
			files[entry.name] = true
		case "marker":
		default:
			if entry.expired && !entry.running {
				if entry.kind == "ordinary" || entry.kind == "temp_ordinary" {
					if issued := keyUnixRT(rt, entry.key); issued > newestExpired {
						newestExpired = issued
					}
				}
				continue
			}
			kept++
			files[entry.name] = true
		}
	}
	if newestExpired > boundary {
		boundary = newestExpired
	}
	if boundary > 0 {
		files[startPrunedPrefix+strconv.FormatInt(boundary, 16)] = true
	}
	return kept, files, boundary
}

func TestPropertyPruneBoundedStateMachine(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now()
		dataDir := newCaseDirRT(rt, base)
		dir := receiptDir(dataDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			rt.Fatalf("create receipt directory: %v", err)
		}
		count := rapid.IntRange(0, 10).Draw(rt, "count")
		entries := make([]pruneModelEntry, 0, count)
		written := map[string]bool{}
		lockSeen := false
		for i := range count {
			kind := rapid.SampledFrom([]string{
				"ordinary", "resume", "temp_ordinary", "temp_resume", "marker", "lock", "other",
			}).Draw(rt, fmt.Sprintf("kind_%d", i))
			var entry pruneModelEntry
			entry.kind = kind
			switch kind {
			case "lock":
				if lockSeen {
					continue
				}
				lockSeen = true
				entry.name = resumeDispatchLock
			case "other":
				entry.name = fmt.Sprintf("other-%d.txt", i)
			case "marker":
				stamp := now.Unix() - int64(1000+i*10+rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("stamp_%d", i)))
				entry.stamp = stamp
				entry.name = startPrunedPrefix + strconv.FormatInt(stamp, 16)
			default:
				expired := rapid.Bool().Draw(rt, fmt.Sprintf("expired_%d", i))
				var age time.Duration
				if expired {
					age = proto.StartIdempotencyKeep + time.Duration(rapid.IntRange(1, 24*60).Draw(rt, fmt.Sprintf("expired_min_%d", i)))*time.Minute
				} else {
					age = time.Duration(rapid.IntRange(0, 47*60).Draw(rt, fmt.Sprintf("fresh_min_%d", i))) * time.Minute
				}
				entry.key = proto.NewStartIdempotencyKey(now.Add(-age))
				entry.expired = expired
				if kind == "ordinary" && expired {
					entry.running = rapid.Bool().Draw(rt, fmt.Sprintf("running_%d", i))
				}
				switch kind {
				case "ordinary":
					entry.name = string(entry.key)
				case "resume":
					entry.name = resumePrefix + string(entry.key)
				case "temp_ordinary":
					entry.name = ".receipt-" + string(entry.key) + fmt.Sprintf(".r%d", i)
				case "temp_resume":
					entry.name = ".receipt-" + resumePrefix + string(entry.key) + fmt.Sprintf(".r%d", i)
				}
			}
			if written[entry.name] {
				continue
			}
			written[entry.name] = true
			var body []byte
			if entry.kind == "ordinary" {
				body = []byte(`{"result":{"session":{"session_id":"x"}}}`)
			} else if entry.kind == "resume" || entry.kind == "temp_resume" {
				body = []byte(`{"resume_target":"sess","result":{}}`)
			} else if entry.kind == "other" || entry.kind == "temp_ordinary" {
				body = []byte("x")
			}
			if err := os.WriteFile(filepath.Join(dir, entry.name), body, 0o600); err != nil {
				rt.Fatalf("write %s: %v", entry.name, err)
			}
			entries = append(entries, entry)
		}

		store := &Store{running: map[string]chan struct{}{}}
		for _, entry := range entries {
			if entry.running {
				store.running[entry.name] = make(chan struct{})
			}
		}
		checkPrune := func(label string, list []pruneModelEntry) (int, int64) {
			wantKept, wantFiles, wantBoundary := pruneModel(rt, list)
			dirEntries, err := os.ReadDir(dir)
			if err != nil {
				rt.Fatalf("%s: read dir: %v", label, err)
			}
			kept, err := store.pruneStartRequests(dir, dirEntries, now)
			if err != nil {
				rt.Fatalf("%s: prune: %v", label, err)
			}
			if kept != wantKept {
				rt.Fatalf("%s: kept = %d, want %d", label, kept, wantKept)
			}
			wantNames := make([]string, 0, len(wantFiles))
			for name := range wantFiles {
				wantNames = append(wantNames, name)
			}
			sort.Strings(wantNames)
			gotEntries, err := os.ReadDir(dir)
			if err != nil {
				rt.Fatalf("%s: read dir after prune: %v", label, err)
			}
			gotNames := make([]string, len(gotEntries))
			for i, entry := range gotEntries {
				gotNames[i] = entry.Name()
			}
			sort.Strings(gotNames)
			if strings.Join(gotNames, "\n") != strings.Join(wantNames, "\n") {
				rt.Fatalf("%s: entries = %v, want %v", label, gotNames, wantNames)
			}
			return kept, wantBoundary
		}

		kept, boundary := checkPrune("first", entries)
		keptAgain, _ := checkPrune("second", entries)
		if keptAgain != kept {
			rt.Fatalf("second prune kept = %d, want %d", keptAgain, kept)
		}

		var addedIssued time.Time
		keepSeconds := int64(proto.StartIdempotencyKeep / time.Second)
		if boundary > 0 && boundary <= now.Unix()-keepSeconds {
			addedIssued = time.Unix(boundary-60, 0)
		} else {
			addedIssued = now.Add(-proto.StartIdempotencyKeep - 3*time.Hour)
		}
		added := pruneModelEntry{
			kind:    "ordinary",
			key:     proto.NewStartIdempotencyKey(addedIssued),
			expired: true,
		}
		added.name = string(added.key)
		if err := os.WriteFile(filepath.Join(dir, added.name), []byte(`{"result":{"session":{"session_id":"added"}}}`), 0o600); err != nil {
			rt.Fatalf("write added expired receipt: %v", err)
		}
		entries = append(entries, added)
		_, newBoundary := checkPrune("monotonic", entries)
		if newBoundary < boundary {
			rt.Fatalf("pruning boundary moved backwards: before=%d after=%d", boundary, newBoundary)
		}
	})
}

func TestPropertyStatusMatchesReceiptState(t *testing.T) {
	base := t.TempDir()
	openedErr := errors.New("opened load failed")
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		dataDir := newCaseDirRT(rt, base)
		now := time.Now()
		expired := rapid.Bool().Draw(rt, "expired")
		var age time.Duration
		if expired {
			age = proto.StartIdempotencyKeep + time.Duration(rapid.IntRange(1, 24*60).Draw(rt, "expired_min"))*time.Minute
		} else {
			age = time.Duration(rapid.IntRange(0, 47*60).Draw(rt, "fresh_min")) * time.Minute
		}
		key := proto.NewStartIdempotencyKey(now.Add(-age))
		issuedUnix := keyUnixRT(rt, key)
		states := []string{"missing", "started", "no_session", "error", "corrupt"}
		if !expired {
			states = append(states, "running")
		}
		state := rapid.SampledFrom(states).Draw(rt, "state")
		sessionID := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "session")
		markerKind := rapid.SampledFrom([]string{"none", "lower", "equal", "higher"}).Draw(rt, "marker")
		openedKind := rapid.SampledFrom([]string{"nil", "false", "true", "error"}).Draw(rt, "opened")

		store := &Store{}
		if err := os.MkdirAll(receiptDir(dataDir), 0o700); err != nil {
			rt.Fatalf("create receipt directory: %v", err)
		}
		switch state {
		case "running":
			store.running = map[string]chan struct{}{string(key): make(chan struct{})}
		case "started":
			body := fmt.Sprintf(`{"result":{"session":{"session_id":%q}}}`, sessionID)
			if err := os.WriteFile(ordinaryReceiptPath(dataDir, key), []byte(body), 0o600); err != nil {
				rt.Fatalf("write started receipt: %v", err)
			}
		case "no_session":
			if err := os.WriteFile(ordinaryReceiptPath(dataDir, key), []byte(`{"result":{"ok":true}}`), 0o600); err != nil {
				rt.Fatalf("write sessionless receipt: %v", err)
			}
		case "error":
			if err := os.WriteFile(ordinaryReceiptPath(dataDir, key), []byte(`{"error":{"code":"engine_failed","message":"boom"}}`), 0o600); err != nil {
				rt.Fatalf("write error receipt: %v", err)
			}
		case "corrupt":
			if err := os.WriteFile(ordinaryReceiptPath(dataDir, key), []byte(`{"result":`), 0o600); err != nil {
				rt.Fatalf("write corrupt receipt: %v", err)
			}
		}

		hasMarker := markerKind != "none"
		markerStamp := int64(0)
		if hasMarker {
			switch markerKind {
			case "lower":
				markerStamp = issuedUnix - 1
			case "equal":
				markerStamp = issuedUnix
			case "higher":
				markerStamp = issuedUnix + 10
			}
			markerName := startPrunedPrefix + strconv.FormatInt(markerStamp, 16)
			if err := os.WriteFile(filepath.Join(receiptDir(dataDir), markerName), nil, 0o600); err != nil {
				rt.Fatalf("write marker: %v", err)
			}
		}

		openedCalls := 0
		var openedFn func(context.Context) (string, bool, error)
		switch openedKind {
		case "nil":
		case "false":
			openedFn = func(context.Context) (string, bool, error) {
				openedCalls++
				return "", false, nil
			}
		case "true":
			openedFn = func(context.Context) (string, bool, error) {
				openedCalls++
				return "opened-session", true, nil
			}
		case "error":
			openedFn = func(context.Context) (string, bool, error) {
				openedCalls++
				return "", false, openedErr
			}
		}
		status, err := store.Status(ctx, dataDir, key, openedFn)

		wantState := proto.StartStatusState("")
		wantSession := ""
		wantRetrySafe := false
		wantErrCode := ""
		wantOpenedErr := false
		wantOpenedCalls := 0
		switch {
		case state == "running":
			wantState = proto.StartStatusPending
		case state == "started":
			wantState = proto.StartStatusStarted
			wantSession = sessionID
		case openedKind == "true":
			wantState = proto.StartStatusStarted
			wantSession = "opened-session"
			wantOpenedCalls = 1
		case openedKind == "error":
			wantOpenedErr = true
			wantOpenedCalls = 1
		default:
			if openedKind == "false" {
				wantOpenedCalls = 1
			}
			switch state {
			case "no_session", "corrupt":
				wantErrCode = proto.CodeStartOutcomeUnknown
			case "error":
				wantState = proto.StartStatusUnknown
				wantRetrySafe = expired
			case "missing":
				if hasMarker && markerStamp >= issuedUnix {
					wantErrCode = proto.CodeStartOutcomeUnknown
				} else {
					wantState = proto.StartStatusUnknown
					wantRetrySafe = expired
				}
			}
		}

		if openedCalls != wantOpenedCalls {
			rt.Fatalf("state=%s opened=%s calls=%d want=%d", state, openedKind, openedCalls, wantOpenedCalls)
		}
		if wantOpenedErr {
			if !errors.Is(err, openedErr) {
				rt.Fatalf("state=%s opened=error err=%v want=%v", state, err, openedErr)
			}
			return
		}
		if wantErrCode != "" {
			requireCodeRT(rt, err, wantErrCode)
			return
		}
		if err != nil {
			rt.Fatalf("state=%s marker=%s opened=%s: unexpected error %v", state, markerKind, openedKind, err)
		}
		if status.State != wantState || string(status.SessionID) != wantSession || status.RetrySafe != wantRetrySafe {
			rt.Fatalf("state=%s marker=%s opened=%s expired=%v: status=%+v want state=%q session=%q retrySafe=%v",
				state, markerKind, openedKind, expired, status, wantState, wantSession, wantRetrySafe)
		}
	})
}

func TestPropertyDamagedReceiptsFailClosed(t *testing.T) {
	base := t.TempDir()
	ordinaryFixed := [][]byte{
		[]byte(""),
		[]byte("{}"),
		[]byte("null"),
		[]byte("[]"),
		[]byte("{"),
		[]byte(`{"resume_target":"sess"}`),
		[]byte(`{"resume_target":"sess","resume_phase":"prepared"}`),
		[]byte(`{"resume_target":"sess","resume_phase":"dispatching"}`),
		[]byte(`{"resume_phase":"mystery","result":{"session":{"session_id":"s"}}}`),
	}
	resumeFixed := [][]byte{
		[]byte(""),
		[]byte("{}"),
		[]byte("null"),
		[]byte("[]"),
		[]byte("{"),
		[]byte(`{"resume_target":"sess"}`),
		[]byte(`{"resume_target":"sess","resume_phase":"dispatching"}`),
		[]byte(`{"resume_target":"sess","resume_phase":"mystery"}`),
		[]byte(`{"resume_target":"sess","resume_phase":"prepared","result":{}}`),
		[]byte(`{"resume_target":"sess","resume_phase":"prepared","error":{"message":"x"}}`),
	}
	damage := func(rt *rapid.T, label string, valid []byte) []byte {
		mode := rapid.SampledFrom([]string{"truncate", "append", "array"}).Draw(rt, label+"_mode")
		switch mode {
		case "truncate":
			cut := rapid.IntRange(0, len(valid)-1).Draw(rt, label+"_cut")
			return append([]byte(nil), valid[:cut]...)
		case "append":
			return append(append([]byte(nil), valid...), []byte("garbage")...)
		default:
			body := append([]byte(nil), valid...)
			body[0] = '['
			return body
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		dataDir := newCaseDirRT(rt, base)
		key := proto.NewStartIdempotencyKey(time.Now())
		sessionID := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "session")
		validResult := []byte(fmt.Sprintf(`{"result":{"session":{"session_id":%q}}}`, sessionID))
		validResume := []byte(fmt.Sprintf(`{"resume_target":"sess","result":{"session":{"session_id":%q}}}`, sessionID))
		var ordinaryBody []byte
		if idx := rapid.IntRange(0, len(ordinaryFixed)).Draw(rt, "ordinary_pick"); idx < len(ordinaryFixed) {
			ordinaryBody = append([]byte(nil), ordinaryFixed[idx]...)
		} else {
			ordinaryBody = damage(rt, "ordinary", validResult)
		}
		var resumeBody []byte
		if idx := rapid.IntRange(0, len(resumeFixed)).Draw(rt, "resume_pick"); idx < len(resumeFixed) {
			resumeBody = append([]byte(nil), resumeFixed[idx]...)
		} else {
			resumeBody = damage(rt, "resume", validResume)
		}

		ordinaryPath := ordinaryReceiptPath(dataDir, key)
		resumePath := resumeReceiptPath(dataDir, key)
		writeBytesRT(rt, ordinaryPath, ordinaryBody)
		writeBytesRT(rt, resumePath, resumeBody)

		replay, finish, err := (&Store{}).Begin(ctx, dataDir, key)
		if replay != nil || finish != nil {
			rt.Fatalf("begin accepted damaged ordinary receipt %q: replay=%s finish=%v", ordinaryBody, replay, finish != nil)
		}
		requireCodeRT(rt, err, proto.CodeStartOutcomeUnknown)
		if _, err := (&Store{}).Status(ctx, dataDir, key, nil); err == nil {
			rt.Fatalf("status accepted damaged ordinary receipt %q", ordinaryBody)
		} else {
			requireCodeRT(rt, err, proto.CodeStartOutcomeUnknown)
		}
		launched := false
		rawResume := json.RawMessage(fmt.Sprintf(`{"resume_key":"%s","resume_session_id":"sess","resume_automatic":true}`, key))
		_, err = (&Store{}).Resume(ctx, dataDir, rawResume, func(json.RawMessage) (any, error) {
			launched = true
			return sessionResult("sess"), nil
		})
		if launched {
			rt.Fatalf("resume dispatched damaged receipt %q", resumeBody)
		}
		requireCodeRT(rt, err, proto.CodeStartOutcomeUnknown)
		if got := readFileRT(rt, ordinaryPath); string(got) != string(ordinaryBody) {
			rt.Fatalf("damaged ordinary receipt changed: before=%q after=%q", ordinaryBody, got)
		}
		if got := readFileRT(rt, resumePath); string(got) != string(resumeBody) {
			rt.Fatalf("damaged resume receipt changed: before=%q after=%q", resumeBody, got)
		}
		names := entryNamesRT(rt, receiptDir(dataDir))
		want := []string{string(key), resumePrefix + string(key)}
		sort.Strings(want)
		if strings.Join(names, "\n") != strings.Join(want, "\n") {
			rt.Fatalf("damaged receipts changed directory entries: got=%v want=%v", names, want)
		}
	})
}

func writeBytesRT(rt *rapid.T, path string, body []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		rt.Fatalf("create parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		rt.Fatalf("write %s: %v", path, err)
	}
}

func entryNamesRT(rt *rapid.T, dir string) []string {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		rt.Fatalf("read directory %s: %v", dir, err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	sort.Strings(names)
	return names
}

func TestPropertyResumeValidationStateMachine(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		dataDir := newCaseDirRT(rt, base)
		key := proto.NewStartIdempotencyKey(time.Now())
		session := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "session")
		value := rapid.StringMatching(`[A-Za-z0-9_-]{1,8}`).Draw(rt, "value")
		forbidden := rapid.SampledFrom([]string{
			"", "session_id", "new_session_id", "in_pane", "idempotency_key", "op_id",
			"prompt", "text", "goal", "task_instructions", "task_attachments", "client_msg_id",
			"images", "keys", "pre_keys", "bad_json", "no_session", "not_automatic",
		}).Draw(rt, "forbidden")
		params := map[string]any{
			"resume_key":        key,
			"resume_session_id": session,
			"resume_automatic":  true,
		}
		invalid := true
		var raw json.RawMessage
		switch forbidden {
		case "":
			invalid = false
		case "bad_json":
			raw = json.RawMessage("{")
		case "no_session":
			delete(params, "resume_session_id")
		case "not_automatic":
			params["resume_automatic"] = false
		case "images", "keys", "pre_keys":
			params[forbidden] = []string{value}
		default:
			params[forbidden] = value
		}
		if raw == nil {
			raw = json.RawMessage(rtMarshal(rt, params))
		}
		result := sessionResult("resumed-" + session)
		launches := 0
		launch := func(json.RawMessage) (any, error) {
			launches++
			return result, nil
		}
		got, err := (&Store{}).Resume(ctx, dataDir, raw, launch)
		if invalid {
			if got != nil || launches != 0 {
				rt.Fatalf("forbidden=%s: got=%v launches=%d", forbidden, got, launches)
			}
			requireCodeRT(rt, err, "invalid_params")
			if names := entryNamesRT(rt, receiptDir(dataDir)); len(names) != 0 {
				rt.Fatalf("forbidden=%s created entries %v", forbidden, names)
			}
			return
		}
		if err != nil || got == nil || launches != 1 {
			rt.Fatalf("valid resume: got=%v launches=%d err=%v", got, launches, err)
		}
		replay, err := (&Store{}).Resume(ctx, dataDir, raw, launch)
		if err != nil || replay == nil || launches != 1 {
			rt.Fatalf("valid replay: got=%v launches=%d err=%v", replay, launches, err)
		}
		if string(rtMarshal(rt, got)) != string(rtMarshal(rt, replay)) {
			rt.Fatalf("replay differs: first=%s replay=%s", rtMarshal(rt, got), rtMarshal(rt, replay))
		}
		otherRaw := json.RawMessage(fmt.Sprintf(`{"resume_key":"%s","resume_session_id":"other","resume_automatic":true}`, key))
		_, err = (&Store{}).Resume(ctx, dataDir, otherRaw, launch)
		requireCodeRT(rt, err, "invalid_params")
		if launches != 1 {
			rt.Fatalf("conflicting target launched again: %d", launches)
		}
		names := entryNamesRT(rt, receiptDir(dataDir))
		resumeReceipts := 0
		for _, name := range names {
			if name == resumePrefix+string(key) {
				resumeReceipts++
			} else if name != resumeDispatchLock {
				rt.Fatalf("valid resume created unexpected entry %q", name)
			}
		}
		if resumeReceipts != 1 {
			rt.Fatalf("valid resume entries = %v, want one resume receipt", names)
		}
	})
}

func TestPropertyKeyValidationStaysInsideReceiptDirectory(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		rawKey := rapid.String().Draw(rt, "raw_key")
		if rapid.Bool().Draw(rt, "valid_key") {
			rawKey = string(proto.NewStartIdempotencyKey(time.Now()))
		}
		workspace := newCaseDirRT(rt, base)
		dataDir := filepath.Join(workspace, "data")
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			rt.Fatalf("create data directory: %v", err)
		}
		sentinel := filepath.Join(workspace, "sentinel")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			rt.Fatalf("write sentinel: %v", err)
		}
		key := proto.StartIdempotencyKey(rawKey)
		replay, finish, err := (&Store{}).Begin(ctx, dataDir, key)
		if err != nil {
			if replay != nil || finish != nil {
				rt.Fatalf("key %q: rejected begin returned replay=%s finish=%v", rawKey, replay, finish != nil)
			}
			coded, ok := errors.AsType[*rpc.Error](err)
			if !ok || (coded.Code != "invalid_params" && coded.Code != proto.CodeStartIdempotencyExpired) {
				rt.Fatalf("key %q: unexpected begin error %v", rawKey, err)
			}
			if names := entryNamesRT(rt, receiptDir(dataDir)); len(names) != 0 {
				rt.Fatalf("key %q: rejected begin created entries %v", rawKey, names)
			}
			if coded.Code == "invalid_params" {
				_, statusErr := (&Store{}).Status(ctx, dataDir, key, nil)
				requireCodeRT(rt, statusErr, "invalid_params")
			}
		} else {
			if finish == nil {
				rt.Fatalf("key %q: begin returned neither finish nor error", rawKey)
			}
			result := sessionResult("valid")
			if saveErr, outErr := callFinish(finish, result, nil); saveErr != nil || outErr != nil {
				rt.Fatalf("key %q: finish save=%v out=%v", rawKey, saveErr, outErr)
			}
			path := ordinaryReceiptPath(dataDir, key)
			if filepath.Dir(path) != receiptDir(dataDir) {
				rt.Fatalf("key %q: receipt path escaped directory: %s", rawKey, path)
			}
			if _, err := os.Stat(path); err != nil {
				rt.Fatalf("key %q: receipt missing: %v", rawKey, err)
			}
			replay, finish, err := (&Store{}).Begin(ctx, dataDir, key)
			if err != nil || finish != nil || string(replay) != string(rtMarshal(rt, result)) {
				rt.Fatalf("key %q: replay=%s finish=%v err=%v", rawKey, replay, finish != nil, err)
			}
		}
		workspaceEntries := entryNamesRT(rt, workspace)
		want := []string{"data", "sentinel"}
		sort.Strings(want)
		if strings.Join(workspaceEntries, "\n") != strings.Join(want, "\n") {
			rt.Fatalf("key %q: workspace entries = %v, want %v", rawKey, workspaceEntries, want)
		}
		if string(readFileRT(rt, sentinel)) != "keep" {
			rt.Fatalf("key %q: sentinel changed", rawKey)
		}
	})
}
