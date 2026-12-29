package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func receiptDir(dataDir string) string {
	return filepath.Join(dataDir, DirName)
}

func ordinaryReceiptPath(dataDir string, key proto.StartIdempotencyKey) string {
	return filepath.Join(dataDir, DirName, string(key))
}

func resumeReceiptPath(dataDir string, key proto.StartIdempotencyKey) string {
	return filepath.Join(dataDir, DirName, resumePrefix+string(key))
}

func marshalValue(t testing.TB, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return raw
}

func writeBytes(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return body
}

func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	sort.Strings(names)
	return names
}

func requireRPCCode(t *testing.T, err error, code string) *rpc.Error {
	t.Helper()
	coded, ok := errors.AsType[*rpc.Error](err)
	if !ok || coded.Code != code {
		t.Fatalf("error = %v, want rpc code %q", err, code)
	}
	return coded
}

// callFinish invokes finish and returns the error from persisting the outcome
// and the error value the caller is left with after finish rewrites it.
func callFinish(finish func(any, *error) error, result any, cause error) (error, error) {
	err := cause
	saveErr := finish(result, &err)
	return saveErr, err
}

func finishOK(t *testing.T, finish func(any, *error) error, result any, cause error) error {
	t.Helper()
	saveErr, outErr := callFinish(finish, result, cause)
	if saveErr != nil {
		t.Fatalf("finish returned %v", saveErr)
	}
	return outErr
}

func sessionResult(id string) map[string]any {
	return map[string]any{"session": map[string]any{"session_id": id, "machine_id": "machine-1"}}
}

func resumeRequest(t *testing.T, key proto.StartIdempotencyKey, session string) json.RawMessage {
	t.Helper()
	return json.RawMessage(marshalValue(t, map[string]any{
		"resume_key":        key,
		"resume_session_id": session,
		"resume_automatic":  true,
	}))
}

func requireNoTempReceipts(t *testing.T, dir string) {
	t.Helper()
	for _, name := range entryNames(t, dir) {
		if strings.HasPrefix(name, ".receipt-") {
			t.Fatalf("temporary receipt file left behind: %s", name)
		}
	}
}

type storedReceipt struct {
	ResumeTarget string          `json:"resume_target,omitempty"`
	ResumePhase  string          `json:"resume_phase,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	Error        *rpc.Error      `json:"error,omitempty"`
}

func decodeStoredReceipt(t *testing.T, body []byte) storedReceipt {
	t.Helper()
	var stored storedReceipt
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatalf("decode stored receipt %q: %v", body, err)
	}
	return stored
}

func errorDataMap(t *testing.T, data json.RawMessage) map[string]any {
	t.Helper()
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatalf("decode error data %q: %v", data, err)
	}
	return values
}

// probeContext reports when a caller blocks on its Done channel, so a test
// can release or cancel a waiter without sleeping.
type probeContext struct {
	context.Context
	once sync.Once
	seen chan struct{}
	done chan struct{}
}

func newProbeContext(parent context.Context) *probeContext {
	return &probeContext{
		Context: parent,
		seen:    make(chan struct{}),
		done:    make(chan struct{}),
	}
}

func (c *probeContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.seen) })
	return c.done
}

func (c *probeContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *probeContext) cancel() {
	close(c.done)
}
