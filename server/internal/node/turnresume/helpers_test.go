package turnresume

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type testRefusalError struct {
	code   string
	reason string
}

func (e testRefusalError) Error() string {
	return e.code + ": " + e.reason
}

func asRefusal(err error) (testRefusalError, bool) {
	var ref testRefusalError
	if errors.As(err, &ref) {
		return ref, true
	}
	return testRefusalError{}, false
}

type sessionState struct {
	cause         proto.StopCause
	alive         bool
	toolsDisabled bool
	busy          bool
	slotPresent   bool
	slotFinished  bool
	slotDone      chan struct{}
	file          *transcript.File
	transcriptErr error
	refreshErr    error
	refreshHook   func(id string, f *transcript.File) error
	echo          []proto.Item
	echoHook      func(id string, items []proto.Item) []proto.Item
}

type concurrentGateDeps struct {
	mu                sync.Mutex
	defaultState      sessionState
	sessions          map[string]*sessionState
	stopCauseCalls    int
	procStateCalls    int
	runnerSlotCalls   int
	transcriptCalls   int
	refreshCalls      int
	echoTagCalls      int
	refusalCalls      int
	seenIDs           map[string][]string
	onRunnerSlot      func(id string)
	lastRefusalCode   string
	lastRefusalReason string
}

func newConcurrentGateDeps(def sessionState) *concurrentGateDeps {
	return &concurrentGateDeps{
		defaultState: def,
		sessions:     map[string]*sessionState{},
		seenIDs:      map[string][]string{},
	}
}

func (d *concurrentGateDeps) setSession(id string, st sessionState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cp := st
	d.sessions[id] = &cp
}

func (d *concurrentGateDeps) stateForLocked(id string) *sessionState {
	if st, ok := d.sessions[id]; ok {
		return st
	}
	return &d.defaultState
}

func (d *concurrentGateDeps) recordIDLocked(method, id string) {
	if d.seenIDs == nil {
		d.seenIDs = map[string][]string{}
	}
	d.seenIDs[method] = append(d.seenIDs[method], id)
}

func (d *concurrentGateDeps) StopCause(id string) proto.StopCause {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopCauseCalls++
	d.recordIDLocked("StopCause", id)
	return d.stateForLocked(id).cause
}

func (d *concurrentGateDeps) ProcState(id string) (bool, bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.procStateCalls++
	d.recordIDLocked("ProcState", id)
	st := d.stateForLocked(id)
	return st.alive, st.toolsDisabled, st.busy
}

func (d *concurrentGateDeps) RunnerSlot(id string) (<-chan struct{}, bool, bool) {
	d.mu.Lock()
	d.runnerSlotCalls++
	d.recordIDLocked("RunnerSlot", id)
	st := d.stateForLocked(id)
	done, fin, present := st.slotDone, st.slotFinished, st.slotPresent
	hook := d.onRunnerSlot
	d.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return done, fin, present
}

func (d *concurrentGateDeps) Transcript(id string) (*transcript.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.transcriptCalls++
	d.recordIDLocked("Transcript", id)
	st := d.stateForLocked(id)
	return st.file, st.transcriptErr
}

func (d *concurrentGateDeps) Refresh(id string, f *transcript.File) error {
	d.mu.Lock()
	d.refreshCalls++
	d.recordIDLocked("Refresh", id)
	st := d.stateForLocked(id)
	hook := st.refreshHook
	err := st.refreshErr
	d.mu.Unlock()
	if hook != nil {
		return hook(id, f)
	}
	return err
}

func (d *concurrentGateDeps) EchoTag(id string, items []proto.Item) []proto.Item {
	d.mu.Lock()
	d.echoTagCalls++
	d.recordIDLocked("EchoTag", id)
	st := d.stateForLocked(id)
	hook := st.echoHook
	var echo []proto.Item
	if st.echo != nil {
		echo = append([]proto.Item(nil), st.echo...)
	}
	d.mu.Unlock()
	if hook != nil {
		return hook(id, items)
	}
	if echo != nil {
		return echo
	}
	return items
}

func (d *concurrentGateDeps) Refusal(code, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusalCalls++
	d.lastRefusalCode = code
	d.lastRefusalReason = reason
	return testRefusalError{code: code, reason: reason}
}

func (d *concurrentGateDeps) totalCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopCauseCalls + d.procStateCalls + d.runnerSlotCalls + d.transcriptCalls + d.refreshCalls + d.echoTagCalls + d.refusalCalls
}

type recordingPeer struct {
	mu              sync.Mutex
	calls           int
	lastMethod      string
	lastParams      map[string]any
	lastCtx         context.Context
	lastDeadline    time.Time
	lastHasDeadline bool
	rawResp         []byte
	err             error
	onCall          func(ctx context.Context, method string, params map[string]any, out any) error
}

func (p *recordingPeer) Call(ctx context.Context, method string, params, out any) error {
	var paramCopy map[string]any
	if m, ok := params.(map[string]any); ok {
		paramCopy = make(map[string]any, len(m))
		for k, v := range m {
			paramCopy[k] = v
		}
	}
	dl, hasDL := ctx.Deadline()
	p.mu.Lock()
	p.calls++
	p.lastMethod = method
	p.lastParams = paramCopy
	p.lastCtx = ctx
	p.lastDeadline = dl
	p.lastHasDeadline = hasDL
	hook := p.onCall
	raw := append([]byte(nil), p.rawResp...)
	retErr := p.err
	p.mu.Unlock()
	if hook != nil {
		return hook(ctx, method, paramCopy, out)
	}
	if len(raw) > 0 && out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return retErr
}

type concurrentWriteGateDeps struct {
	mu             sync.Mutex
	cause          proto.StopCause
	peer           PeerCall
	stopCauseCalls int
	peerCallCalls  int
	refusalCalls   int
	lastID         string
	refusals       []testRefusalError
}

func (d *concurrentWriteGateDeps) StopCause(id string) proto.StopCause {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopCauseCalls++
	d.lastID = id
	return d.cause
}

func (d *concurrentWriteGateDeps) PeerCall() PeerCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.peerCallCalls++
	return d.peer
}

func (d *concurrentWriteGateDeps) Refusal(code, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refusalCalls++
	ref := testRefusalError{code: code, reason: reason}
	d.refusals = append(d.refusals, ref)
	return ref
}

func makeUserLine(uuid, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "user",
		"uuid": uuid,
		"message": map[string]any{
			"role":    "user",
			"content": text,
		},
	})
	return string(b)
}

func makeAssistantLine(uuid, parentUUID, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type":       "assistant",
		"uuid":       uuid,
		"parentUuid": parentUUID,
		"message": map[string]any{
			"role":        "assistant",
			"stop_reason": "end_turn",
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		},
	})
	return string(b)
}

func makeAssistantMultiBlockLine(uuid, parentUUID, thinking, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type":       "assistant",
		"uuid":       uuid,
		"parentUuid": parentUUID,
		"message": map[string]any{
			"role":        "assistant",
			"stop_reason": "end_turn",
			"content": []map[string]any{
				{"type": "thinking", "thinking": thinking},
				{"type": "text", "text": text},
			},
		},
	})
	return string(b)
}

func writeTranscriptPath(t testing.TB, path string, lines []string, refresh bool) *transcript.File {
	t.Helper()
	if err := os.WriteFile(path, []byte(joinLines(lines)), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(path)
	if refresh {
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func writeTranscriptFile(t testing.TB, lines ...string) (*transcript.File, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.jsonl")
	return writeTranscriptPath(t, p, lines, true), p
}

func appendTranscriptLines(t testing.TB, path string, lines ...string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(joinLines(lines)); err != nil {
		t.Fatal(err)
	}
}

func makeInterruptedTurnItems(ownerID, ownerText, abortID string) []proto.Item {
	return []proto.Item{
		{ID: "owner-1", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: ownerID, Text: ownerText},
		{ID: abortID, Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice},
	}
}
