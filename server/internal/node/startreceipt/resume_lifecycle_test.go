package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResumeRejectsInvalidRequestsWithoutSideEffects(t *testing.T) {
	key := proto.NewStartIdempotencyKey(time.Now())
	valid := map[string]any{
		"resume_key":        key,
		"resume_session_id": "sess-1",
		"resume_automatic":  true,
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
		raw    string
	}{
		{"malformed_json", nil, "{"},
		{"empty_object", func(m map[string]any) {
			for k := range m {
				delete(m, k)
			}
		}, ""},
		{"missing_key", func(m map[string]any) { delete(m, "resume_key") }, ""},
		{"missing_session", func(m map[string]any) { delete(m, "resume_session_id") }, ""},
		{"empty_session", func(m map[string]any) { m["resume_session_id"] = "" }, ""},
		{"not_automatic", func(m map[string]any) { m["resume_automatic"] = false }, ""},
		{"session_id", func(m map[string]any) { m["session_id"] = "x" }, ""},
		{"new_session_id", func(m map[string]any) { m["new_session_id"] = "x" }, ""},
		{"in_pane", func(m map[string]any) { m["in_pane"] = "x" }, ""},
		{"idempotency_key", func(m map[string]any) { m["idempotency_key"] = string(key) }, ""},
		{"op_id", func(m map[string]any) { m["op_id"] = string(key) }, ""},
		{"prompt", func(m map[string]any) { m["prompt"] = "hi" }, ""},
		{"text", func(m map[string]any) { m["text"] = "hi" }, ""},
		{"goal", func(m map[string]any) { m["goal"] = "hi" }, ""},
		{"task_instructions", func(m map[string]any) { m["task_instructions"] = "hi" }, ""},
		{"task_attachments", func(m map[string]any) { m["task_attachments"] = "hi" }, ""},
		{"client_msg_id", func(m map[string]any) { m["client_msg_id"] = "x" }, ""},
		{"images", func(m map[string]any) { m["images"] = []string{"x"} }, ""},
		{"keys", func(m map[string]any) { m["keys"] = []string{"x"} }, ""},
		{"pre_keys", func(m map[string]any) { m["pre_keys"] = []string{"x"} }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var raw json.RawMessage
			if tc.raw != "" {
				raw = json.RawMessage(tc.raw)
			} else {
				params := make(map[string]any, len(valid))
				for k, v := range valid {
					params[k] = v
				}
				tc.mutate(params)
				raw = json.RawMessage(marshalValue(t, params))
			}
			launched := false
			got, err := (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) {
				launched = true
				return sessionResult("sess-1"), nil
			})
			if launched || got != nil {
				t.Fatalf("invalid request dispatched: got=%v launched=%v", got, launched)
			}
			requireRPCCode(t, err, "invalid_params")
			if names := entryNames(t, receiptDir(dir)); len(names) != 0 {
				t.Fatalf("invalid request created entries: %v", names)
			}
		})
	}
}

func TestResumeExpiredAndFutureKeysAreRefusedBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  proto.StartIdempotencyKey
	}{
		{"expired", proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))},
		{"far_future", proto.NewStartIdempotencyKey(time.Now().Add(10 * time.Minute))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			launched := false
			got, err := (&Store{}).Resume(t.Context(), dir, resumeRequest(t, tc.key, "sess-1"), func(json.RawMessage) (any, error) {
				launched = true
				return sessionResult("sess-1"), nil
			})
			if launched || got != nil {
				t.Fatalf("expired key dispatched: got=%v launched=%v", got, launched)
			}
			requireRPCCode(t, err, proto.CodeStartIdempotencyExpired)
			if names := entryNames(t, receiptDir(dir)); len(names) != 0 {
				t.Fatalf("expired key created entries: %v", names)
			}
		})
	}

	t.Run("prepared_receipt_expired", func(t *testing.T) {
		dir := t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))
		path := resumeReceiptPath(dir, key)
		body := []byte(`{"resume_target":"sess-1","resume_phase":"prepared"}`)
		writeBytes(t, path, body)
		launched := false
		_, err := (&Store{}).Resume(t.Context(), dir, resumeRequest(t, key, "sess-1"), func(json.RawMessage) (any, error) {
			launched = true
			return sessionResult("sess-1"), nil
		})
		if launched {
			t.Fatal("expired prepared receipt dispatched")
		}
		requireRPCCode(t, err, proto.CodeStartIdempotencyExpired)
		if after := readBytes(t, path); string(after) != string(body) {
			t.Fatalf("expired prepared receipt changed: %q", after)
		}
	})
}

func TestResumeRecordedErrorReplaysWithoutLaunch(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	request := resumeRequest(t, key, "sess-1")
	launches := 0
	dispatch := func(json.RawMessage) (any, error) {
		launches++
		return nil, &rpc.Error{Code: "resume_not_allowed", Message: "not allowed", Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	if _, err := (&Store{}).Resume(ctx, dir, request, dispatch); err == nil {
		t.Fatal("first resume returned no error")
	} else {
		requireRPCCode(t, err, "resume_not_allowed")
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
	stored := decodeStoredReceipt(t, readBytes(t, resumeReceiptPath(dir, key)))
	if stored.Error == nil || stored.Error.Code != "resume_not_allowed" || stored.ResumeTarget != "sess-1" {
		t.Fatalf("stored resume error = %+v", stored)
	}
	if values := errorDataMap(t, stored.Error.Data); values["idempotency_recorded"] != true {
		t.Fatalf("stored resume error missing marker: %s", stored.Error.Data)
	}
	for range 2 {
		_, err := (&Store{}).Resume(ctx, dir, request, dispatch)
		requireRPCCode(t, err, "resume_not_allowed")
	}
	if launches != 1 {
		t.Fatalf("replay launched again: %d", launches)
	}
	_, err := (&Store{}).Resume(ctx, dir, resumeRequest(t, key, "sess-other"), dispatch)
	requireRPCCode(t, err, "invalid_params")
	if launches != 1 {
		t.Fatalf("conflicting target launched: %d", launches)
	}
}

func TestResumeBusyRefusalReleasesKeyForRetry(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	request := resumeRequest(t, key, "sess-1")
	launches := 0
	dispatch := func(json.RawMessage) (any, error) {
		launches++
		if launches == 1 {
			return nil, &rpc.Error{
				Code:    proto.CodeAgyPoolFull,
				Message: "pool full",
				Data:    json.RawMessage(`{"delivered":"none","retryable":true}`),
			}
		}
		return sessionResult("sess-1"), nil
	}
	if _, err := (&Store{}).Resume(ctx, dir, request, dispatch); err == nil {
		t.Fatal("busy refusal returned no error")
	} else {
		requireRPCCode(t, err, proto.CodeAgyPoolFull)
	}
	got, err := (&Store{}).Resume(ctx, dir, request, dispatch)
	if err != nil || got == nil || launches != 2 {
		t.Fatalf("retry after busy refusal: got=%v launches=%d err=%v", got, launches, err)
	}
	replay, err := (&Store{}).Resume(ctx, dir, request, dispatch)
	if err != nil || replay == nil || launches != 2 {
		t.Fatalf("replay after retry: got=%v launches=%d err=%v", replay, launches, err)
	}
	if string(marshalValue(t, got)) != string(marshalValue(t, replay)) {
		t.Fatalf("replay differs from first result: first=%s replay=%s", marshalValue(t, got), marshalValue(t, replay))
	}
}

func TestSubmitResumeRequiresPreparedReceiptAndChecksContext(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	store := &Store{}
	_, reserved, err := store.beginFor(ctx, dir, key, "sess-1")
	if err != nil || reserved == nil {
		t.Fatalf("reserve prepared: reserved=%v err=%v", reserved != nil, err)
	}
	reserved.release()

	t.Run("canceled_context_keeps_prepared", func(t *testing.T) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		candidate := &reservation{path: resumeReceiptPath(dir, key), target: "sess-1"}
		if err := candidate.submitResume(canceled, key); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled submit = %v", err)
		}
		receipt, err := readStartReceipt(candidate.path)
		if err != nil || receipt.ResumePhase != resumePrepared {
			t.Fatalf("receipt after canceled submit = %+v, err=%v", receipt, err)
		}
	})

	t.Run("wrong_target", func(t *testing.T) {
		candidate := &reservation{path: resumeReceiptPath(dir, key), target: "sess-other"}
		requireRPCCode(t, candidate.submitResume(ctx, key), proto.CodeStartOutcomeUnknown)
	})

	t.Run("missing_receipt", func(t *testing.T) {
		missingKey := proto.NewStartIdempotencyKey(time.Now())
		candidate := &reservation{path: resumeReceiptPath(dir, missingKey), target: "sess-1"}
		requireRPCCode(t, candidate.submitResume(ctx, missingKey), proto.CodeStartOutcomeUnknown)
	})

	t.Run("prepared_consumed_once", func(t *testing.T) {
		candidate := &reservation{path: resumeReceiptPath(dir, key), target: "sess-1"}
		if err := candidate.submitResume(ctx, key); err != nil {
			t.Fatalf("submit prepared: %v", err)
		}
		stored := decodeStoredReceipt(t, readBytes(t, candidate.path))
		if stored.ResumePhase != resumeDispatching || stored.ResumeTarget != "sess-1" {
			t.Fatalf("receipt after submit = %+v", stored)
		}
		requireRPCCode(t, candidate.submitResume(ctx, key), proto.CodeStartOutcomeUnknown)
	})

	t.Run("expired_prepared", func(t *testing.T) {
		expiredKey := proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep - time.Hour))
		path := resumeReceiptPath(dir, expiredKey)
		writeBytes(t, path, []byte(`{"resume_target":"sess-1","resume_phase":"prepared"}`))
		candidate := &reservation{path: path, target: "sess-1"}
		requireRPCCode(t, candidate.submitResume(ctx, expiredKey), proto.CodeStartIdempotencyExpired)
	})
}

func TestResumeReplayAndConflictKeepReceiptBoundaries(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	request := resumeRequest(t, key, "sess-1")
	launches := 0
	dispatch := func(json.RawMessage) (any, error) {
		launches++
		return sessionResult("sess-1"), nil
	}
	first, err := (&Store{}).Resume(ctx, dir, request, dispatch)
	if err != nil || first == nil || launches != 1 {
		t.Fatalf("first resume: got=%v launches=%d err=%v", first, launches, err)
	}
	replay, err := (&Store{}).Resume(ctx, dir, request, dispatch)
	if err != nil || replay == nil || launches != 1 {
		t.Fatalf("replay resume: got=%v launches=%d err=%v", replay, launches, err)
	}
	if string(marshalValue(t, first)) != string(marshalValue(t, replay)) {
		t.Fatalf("replay differs: first=%s replay=%s", marshalValue(t, first), marshalValue(t, replay))
	}
	_, err = (&Store{}).Resume(ctx, dir, resumeRequest(t, key, "sess-2"), dispatch)
	requireRPCCode(t, err, "invalid_params")
	if launches != 1 {
		t.Fatalf("conflicting target launched: %d", launches)
	}
	entries := entryNames(t, receiptDir(dir))
	resumeReceipts := 0
	for _, name := range entries {
		if strings.HasPrefix(name, resumePrefix) {
			resumeReceipts++
		} else if name != resumeDispatchLock {
			t.Fatalf("unexpected resume directory entry %q", name)
		}
	}
	if resumeReceipts != 1 {
		t.Fatalf("resume receipt entries = %v, want one resume receipt", entries)
	}
	replayStart, finish, err := (&Store{}).Begin(ctx, dir, key)
	if err != nil || replayStart != nil || finish == nil {
		t.Fatalf("ordinary start blocked by resume receipt: replay=%s finish=%v err=%v", replayStart, finish != nil, err)
	}
	if outErr := finishOK(t, finish, sessionResult("sess-ordinary"), nil); outErr != nil {
		t.Fatalf("finish ordinary start: %v", outErr)
	}
}

func TestFinishPreservesSuccessAndConvertsSaveFailure(t *testing.T) {
	out := any("kept")
	var callErr error
	calls := 0
	Finish(func(got any, cause *error) error {
		calls++
		if got != "kept" {
			t.Errorf("finish got result %v, want kept", got)
		}
		if cause != &callErr {
			t.Errorf("finish got a different error pointer")
		}
		return nil
	}, &out, &callErr, nil)
	if calls != 1 || out != "kept" || callErr != nil {
		t.Fatalf("successful Finish: calls=%d out=%v err=%v", calls, out, callErr)
	}

	Finish(nil, &out, &callErr, nil)
	Finish(func(any, *error) error {
		t.Error("Finish called finish with nil out")
		return nil
	}, nil, &callErr, nil)
	Finish(func(any, *error) error {
		t.Error("Finish called finish with nil err")
		return nil
	}, &out, nil, nil)

	out = "result"
	callErr = nil
	var logged []string
	Finish(func(got any, cause *error) error {
		if got != "result" {
			t.Errorf("finish got result %v, want result", got)
		}
		return errors.New("disk full")
	}, &out, &callErr, func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	})
	if out != nil {
		t.Fatalf("Finish kept out %v after save failure", out)
	}
	requireRPCCode(t, callErr, proto.CodeStartOutcomeUnknown)
	if len(logged) != 1 || !strings.Contains(logged[0], "disk full") {
		t.Fatalf("Finish logs = %v, want one disk failure log", logged)
	}
}
