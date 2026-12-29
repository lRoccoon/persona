package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

type beginOutcome struct {
	replay json.RawMessage
	finish func(any, *error) error
	err    error
}

func TestConcurrentBeginSameKeyWaitsAndReplays(t *testing.T) {
	t.Run("released_owner_replays", func(t *testing.T) {
		ctx, dir := t.Context(), t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		store := &Store{}
		_, finish, err := store.Begin(ctx, dir, key)
		if err != nil || finish == nil {
			t.Fatalf("owner begin: finish=%v err=%v", finish != nil, err)
		}
		probe := newProbeContext(ctx)
		waiter := make(chan beginOutcome, 1)
		go func() {
			replay, again, err := store.Begin(probe, dir, key)
			waiter <- beginOutcome{replay: replay, finish: again, err: err}
		}()
		waitForSignal(t, probe.seen, "waiter did not block on the running key")
		result := sessionResult("shared")
		if outErr := finishOK(t, finish, result, nil); outErr != nil {
			t.Fatalf("owner finish: %v", outErr)
		}
		got := <-waiter
		if got.err != nil || got.finish != nil || string(got.replay) != string(marshalValue(t, result)) {
			t.Fatalf("waiter outcome: replay=%s finish=%v err=%v", got.replay, got.finish != nil, got.err)
		}
	})

	t.Run("canceled_waiter", func(t *testing.T) {
		ctx, dir := t.Context(), t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		store := &Store{}
		_, finish, err := store.Begin(ctx, dir, key)
		if err != nil || finish == nil {
			t.Fatalf("owner begin: finish=%v err=%v", finish != nil, err)
		}
		probe := newProbeContext(ctx)
		waiter := make(chan beginOutcome, 1)
		go func() {
			replay, again, err := store.Begin(probe, dir, key)
			waiter <- beginOutcome{replay: replay, finish: again, err: err}
		}()
		waitForSignal(t, probe.seen, "waiter did not block on the running key")
		probe.cancel()
		got := <-waiter
		if !errors.Is(got.err, context.Canceled) || got.finish != nil || got.replay != nil {
			t.Fatalf("canceled waiter: replay=%s finish=%v err=%v", got.replay, got.finish != nil, got.err)
		}
		result := sessionResult("after-cancel")
		if outErr := finishOK(t, finish, result, nil); outErr != nil {
			t.Fatalf("owner finish: %v", outErr)
		}
		replay, again, err := (&Store{}).Begin(ctx, dir, key)
		if err != nil || again != nil || string(replay) != string(marshalValue(t, result)) {
			t.Fatalf("replay after canceled waiter: replay=%s finish=%v err=%v", replay, again != nil, err)
		}
	})

	t.Run("many_waiters_same_result", func(t *testing.T) {
		ctx, dir := t.Context(), t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		store := &Store{}
		_, finish, err := store.Begin(ctx, dir, key)
		if err != nil || finish == nil {
			t.Fatalf("owner begin: finish=%v err=%v", finish != nil, err)
		}
		const waiters = 8
		probes := make([]*probeContext, waiters)
		outcomes := make(chan beginOutcome, waiters)
		for i := range waiters {
			probe := newProbeContext(ctx)
			probes[i] = probe
			go func() {
				replay, again, err := store.Begin(probe, dir, key)
				outcomes <- beginOutcome{replay: replay, finish: again, err: err}
			}()
		}
		for i, probe := range probes {
			waitForSignal(t, probe.seen, fmt.Sprintf("waiter %d did not block on the running key", i))
		}
		result := sessionResult("many")
		if outErr := finishOK(t, finish, result, nil); outErr != nil {
			t.Fatalf("owner finish: %v", outErr)
		}
		for i := range waiters {
			got := <-outcomes
			if got.err != nil || got.finish != nil || string(got.replay) != string(marshalValue(t, result)) {
				t.Fatalf("waiter %d: replay=%s finish=%v err=%v", i, got.replay, got.finish != nil, got.err)
			}
		}
	})

	t.Run("many_waiters_replay_refusal", func(t *testing.T) {
		ctx, dir := t.Context(), t.TempDir()
		key := proto.NewStartIdempotencyKey(time.Now())
		store := &Store{}
		_, finish, err := store.Begin(ctx, dir, key)
		if err != nil || finish == nil {
			t.Fatalf("owner begin: finish=%v err=%v", finish != nil, err)
		}
		const waiters = 6
		probes := make([]*probeContext, waiters)
		outcomes := make(chan beginOutcome, waiters)
		for i := range waiters {
			probe := newProbeContext(ctx)
			probes[i] = probe
			go func() {
				replay, again, err := store.Begin(probe, dir, key)
				outcomes <- beginOutcome{replay: replay, finish: again, err: err}
			}()
		}
		for i, probe := range probes {
			waitForSignal(t, probe.seen, fmt.Sprintf("waiter %d did not block on the running key", i))
		}
		cause := error(&rpc.Error{Code: "engine_failed", Message: "failed"})
		if outErr := finishOK(t, finish, nil, cause); outErr == nil {
			t.Fatal("owner refusal lost its error")
		} else {
			requireRPCCode(t, outErr, "engine_failed")
		}
		for i := range waiters {
			got := <-outcomes
			if got.finish != nil || got.replay != nil || got.err == nil {
				t.Fatalf("waiter %d: replay=%s finish=%v err=%v", i, got.replay, got.finish != nil, got.err)
			}
			requireRPCCode(t, got.err, "engine_failed")
		}
	})
}

func TestConcurrentDistinctKeysAllFinishIndependently(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	store := &Store{}
	const workers = 16
	type outcome struct {
		key      proto.StartIdempotencyKey
		id       string
		replay   json.RawMessage
		saveErr  error
		outErr   error
		beginErr error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, workers)
	for i := range workers {
		go func(i int) {
			<-start
			key := proto.NewStartIdempotencyKey(time.Now())
			id := fmt.Sprintf("sess-%d", i)
			_, finish, err := store.Begin(ctx, dir, key)
			if err != nil || finish == nil {
				outcomes <- outcome{key: key, id: id, beginErr: fmt.Errorf("begin finish=%v err=%v", finish != nil, err)}
				return
			}
			status, statusErr := store.Status(ctx, dir, key, nil)
			if statusErr != nil || status.State != proto.StartStatusPending {
				outcomes <- outcome{key: key, id: id, beginErr: fmt.Errorf("in-flight status=%+v err=%v", status, statusErr)}
				return
			}
			saveErr, outErr := callFinish(finish, sessionResult(id), nil)
			outcomes <- outcome{key: key, id: id, saveErr: saveErr, outErr: outErr}
		}(i)
	}
	close(start)
	results := make([]outcome, 0, workers)
	for range workers {
		got := <-outcomes
		if got.beginErr != nil || got.saveErr != nil || got.outErr != nil {
			t.Fatalf("worker outcome: %+v", got)
		}
		results = append(results, got)
	}
	for _, got := range results {
		replay, finish, err := (&Store{}).Begin(ctx, dir, got.key)
		if err != nil || finish != nil || !strings.Contains(string(replay), got.id) {
			t.Fatalf("replay %s: replay=%s finish=%v err=%v", got.id, replay, finish != nil, err)
		}
		status, err := (&Store{}).Status(ctx, dir, got.key, nil)
		if err != nil || status.State != proto.StartStatusStarted || string(status.SessionID) != got.id {
			t.Fatalf("status %s: %+v err=%v", got.id, status, err)
		}
	}
	if names := entryNames(t, receiptDir(dir)); len(names) != workers {
		t.Fatalf("receipt entries = %d, want %d", len(names), workers)
	}
	requireNoTempReceipts(t, receiptDir(dir))
}

func TestConcurrentResumeSameKeyLaunchesOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw := resumeRequest(t, key, "sess-1")
	const workers = 8
	var launches atomic.Int32
	store := &Store{}
	start := make(chan struct{})
	type outcome struct {
		got any
		err error
	}
	outcomes := make(chan outcome, workers)
	for range workers {
		go func() {
			<-start
			got, err := store.Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
				launches.Add(1)
				return sessionResult("resumed"), nil
			})
			outcomes <- outcome{got: got, err: err}
		}()
	}
	close(start)
	var firstJSON string
	for i := range workers {
		got := <-outcomes
		if got.err != nil || got.got == nil {
			t.Fatalf("worker %d: got=%v err=%v", i, got.got, got.err)
		}
		encoded := string(marshalValue(t, got.got))
		if i == 0 {
			firstJSON = encoded
		} else if encoded != firstJSON {
			t.Fatalf("worker %d result %s differs from %s", i, encoded, firstJSON)
		}
	}
	if launches.Load() != 1 {
		t.Fatalf("launches = %d, want 1", launches.Load())
	}
	replay, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
		launches.Add(1)
		return sessionResult("unexpected"), nil
	})
	if err != nil || replay == nil || launches.Load() != 1 {
		t.Fatalf("replay: got=%v launches=%d err=%v", replay, launches.Load(), err)
	}
	if string(marshalValue(t, replay)) != firstJSON {
		t.Fatalf("replay %s differs from %s", marshalValue(t, replay), firstJSON)
	}
}

func TestConcurrentCompetingStoresResumeLaunchesOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw := resumeRequest(t, key, "sess-1")
	const workers = 6
	var launches atomic.Int32
	start := make(chan struct{})
	type outcome struct {
		got any
		err error
	}
	outcomes := make(chan outcome, workers)
	for range workers {
		go func() {
			<-start
			got, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
				launches.Add(1)
				return sessionResult("resumed"), nil
			})
			outcomes <- outcome{got: got, err: err}
		}()
	}
	close(start)
	successes := 0
	for i := range workers {
		got := <-outcomes
		if got.err == nil {
			if got.got == nil {
				t.Fatalf("worker %d: nil result without error", i)
			}
			successes++
			continue
		}
		if _, coded := errors.AsType[*rpc.Error](got.err); !coded {
			t.Fatalf("worker %d: unexpected error %v", i, got.err)
		}
		requireRPCCode(t, got.err, proto.CodeStartOutcomeUnknown)
	}
	if launches.Load() != 1 {
		t.Fatalf("launches = %d, want 1", launches.Load())
	}
	if successes == 0 {
		t.Fatal("no caller observed the resume outcome")
	}
	replay, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
		launches.Add(1)
		return sessionResult("unexpected"), nil
	})
	if err != nil || replay == nil || launches.Load() != 1 {
		t.Fatalf("replay: got=%v launches=%d err=%v", replay, launches.Load(), err)
	}
}

func TestConcurrentResumeWaiterCancel(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw := resumeRequest(t, key, "sess-1")
	store := &Store{}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseLaunch := func() {
		releaseOnce.Do(func() { close(release) })
	}
	t.Cleanup(releaseLaunch)
	type outcome struct {
		got any
		err error
	}
	owner := make(chan outcome, 1)
	go func() {
		got, err := store.Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
			close(entered)
			<-release
			return sessionResult("resumed"), nil
		})
		owner <- outcome{got: got, err: err}
	}()
	waitForSignal(t, entered, "owner launch did not start")

	probe := newProbeContext(ctx)
	waiter := make(chan outcome, 1)
	go func() {
		got, err := store.Resume(probe, dir, raw, func(json.RawMessage) (any, error) {
			return nil, errors.New("second launch must not run")
		})
		waiter <- outcome{got: got, err: err}
	}()
	waitForSignal(t, probe.seen, "resume waiter did not block on the running key")
	probe.cancel()
	got := <-waiter
	if !errors.Is(got.err, context.Canceled) || got.got != nil {
		t.Fatalf("canceled resume waiter: got=%v err=%v", got.got, got.err)
	}
	releaseLaunch()
	ownerResult := <-owner
	if ownerResult.err != nil || ownerResult.got == nil {
		t.Fatalf("owner resume: got=%v err=%v", ownerResult.got, ownerResult.err)
	}
	launches := 0
	replay, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
		launches++
		return sessionResult("unexpected"), nil
	})
	if err != nil || replay == nil || launches != 0 {
		t.Fatalf("replay after canceled waiter: got=%v launches=%d err=%v", replay, launches, err)
	}
}

func TestConcurrentCompetingStoresReserveOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	type outcome struct {
		replay json.RawMessage
		finish func(any, *error) error
		err    error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, 2)
	for _, store := range []*Store{{}, {}} {
		go func(store *Store) {
			<-start
			replay, finish, err := store.Begin(ctx, dir, key)
			outcomes <- outcome{replay: replay, finish: finish, err: err}
		}(store)
	}
	close(start)
	var winner, loser outcome
	for range 2 {
		got := <-outcomes
		if got.finish != nil {
			if winner.finish != nil {
				t.Fatal("two stores reserved the same key")
			}
			winner = got
		} else {
			loser = got
		}
	}
	if winner.finish == nil {
		t.Fatal("no store reserved the key")
	}
	if loser.err == nil || loser.replay != nil {
		t.Fatalf("losing store: replay=%s err=%v", loser.replay, loser.err)
	}
	requireRPCCode(t, loser.err, proto.CodeStartOutcomeUnknown)
	result := sessionResult("winner")
	if outErr := finishOK(t, winner.finish, result, nil); outErr != nil {
		t.Fatalf("winner finish: %v", outErr)
	}
	replay, finish, err := (&Store{}).Begin(ctx, dir, key)
	if err != nil || finish != nil || string(replay) != string(marshalValue(t, result)) {
		t.Fatalf("replay after race: replay=%s finish=%v err=%v", replay, finish != nil, err)
	}
}

func TestConcurrentStartsStatusAndPruneKeepBoundedDirectory(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	now := time.Now()
	expiredKeys := make([]proto.StartIdempotencyKey, 0, 24)
	for i := range 24 {
		key := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - time.Hour - time.Duration(i)*time.Minute))
		expiredKeys = append(expiredKeys, key)
		writeBytes(t, ordinaryReceiptPath(dataDir, key), []byte(`{"result":{"session":{"session_id":"expired"}}}`))
	}
	freshPre := make([]proto.StartIdempotencyKey, 0, 4)
	for i := range 4 {
		key := proto.NewStartIdempotencyKey(now.Add(-time.Duration(i+1) * time.Minute))
		freshPre = append(freshPre, key)
		writeBytes(t, ordinaryReceiptPath(dataDir, key), []byte(fmt.Sprintf(`{"result":{"session":{"session_id":"pre-%d"}}}`, i)))
	}

	store := &Store{}
	const workers = 8
	const perWorker = 3
	type outcome struct {
		key      proto.StartIdempotencyKey
		id       string
		beginErr error
		saveErr  error
		outErr   error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, workers*perWorker)
	for w := range workers {
		go func(w int) {
			<-start
			for j := range perWorker {
				key := proto.NewStartIdempotencyKey(time.Now())
				id := fmt.Sprintf("w%d-%d", w, j)
				_, finish, err := store.Begin(ctx, dataDir, key)
				if err != nil || finish == nil {
					outcomes <- outcome{key: key, id: id, beginErr: fmt.Errorf("begin finish=%v err=%v", finish != nil, err)}
					continue
				}
				status, statusErr := store.Status(ctx, dataDir, key, nil)
				if statusErr != nil || status.State != proto.StartStatusPending {
					outcomes <- outcome{key: key, id: id, beginErr: fmt.Errorf("in-flight status=%+v err=%v", status, statusErr)}
					continue
				}
				saveErr, outErr := callFinish(finish, sessionResult(id), nil)
				outcomes <- outcome{key: key, id: id, saveErr: saveErr, outErr: outErr}
			}
		}(w)
	}

	statusDone := make(chan struct{})
	var statusWG sync.WaitGroup
	for s := range 2 {
		statusWG.Add(1)
		go func(s int) {
			defer statusWG.Done()
			for i := 0; ; i++ {
				select {
				case <-statusDone:
					return
				default:
				}
				if (i+s)%2 == 0 {
					_, _ = store.Status(ctx, dataDir, expiredKeys[(i+s)%len(expiredKeys)], nil)
				} else {
					_, _ = store.Status(ctx, dataDir, freshPre[(i+s)%len(freshPre)], nil)
				}
				runtime.Gosched()
			}
		}(s)
	}
	close(start)
	results := make([]outcome, 0, workers*perWorker)
	for range workers * perWorker {
		got := <-outcomes
		if got.beginErr != nil || got.saveErr != nil || got.outErr != nil {
			t.Fatalf("worker outcome: %+v", got)
		}
		results = append(results, got)
	}
	close(statusDone)
	statusWG.Wait()

	for _, got := range results {
		replay, finish, err := (&Store{}).Begin(ctx, dataDir, got.key)
		if err != nil || finish != nil || !strings.Contains(string(replay), got.id) {
			t.Fatalf("replay %s: replay=%s finish=%v err=%v", got.id, replay, finish != nil, err)
		}
	}
	for i, key := range freshPre {
		replay, finish, err := (&Store{}).Begin(ctx, dataDir, key)
		if err != nil || finish != nil || !strings.Contains(string(replay), fmt.Sprintf("pre-%d", i)) {
			t.Fatalf("pre-existing fresh %d: replay=%s finish=%v err=%v", i, replay, finish != nil, err)
		}
	}
	for _, key := range expiredKeys {
		if _, _, err := (&Store{}).Begin(ctx, dataDir, key); err == nil {
			t.Fatalf("expired key %s still starts", key)
		}
	}
	names := entryNames(t, receiptDir(dataDir))
	markers := 0
	for _, name := range names {
		if _, ok := startPrunedThrough(name); ok {
			markers++
		}
		if strings.HasPrefix(name, ".receipt-") {
			t.Fatalf("temporary receipt left behind: %s", name)
		}
	}
	if markers != 1 {
		t.Fatalf("pruning markers = %d, want 1", markers)
	}
	if len(names) != 1+len(freshPre)+len(results) {
		t.Fatalf("receipt directory entries = %d, want %d", len(names), 1+len(freshPre)+len(results))
	}
	newestIssued, err := expiredKeys[0].IssuedAt()
	if err != nil {
		t.Fatal(err)
	}
	wantMarker := startPrunedPrefix + fmt.Sprintf("%x", newestIssued.Unix())
	foundMarker := false
	for _, name := range names {
		if name == wantMarker {
			foundMarker = true
		}
	}
	if !foundMarker {
		t.Fatalf("pruning marker %s not found in %v", wantMarker, names)
	}
}
