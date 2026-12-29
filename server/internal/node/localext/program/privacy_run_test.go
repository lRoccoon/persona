package program

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

type privacyBuiltins struct {
	calls int
	via   string
	prog  string
}

func (b *privacyBuiltins) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (b *privacyBuiltins) Privacy() (string, string) {
	b.calls++
	return b.via, b.prog
}

// TestRunTakesPrivacyAttributionOnceAtStart replaces the darwin harness's direct spec inspection: the process
// environment is built at run time from Builtins.Privacy, never at registration, and uses the platform encoding.
func TestRunTakesPrivacyAttributionOnceAtStart(t *testing.T) {
	h, _ := testHost(t)
	b := &privacyBuiltins{via: "ssh", prog: "/usr/local/bin/persona-node"}
	h.mu.Lock()
	h.builtins = b
	h.mu.Unlock()

	prog, pkg := testPackage(t, "1.0.0")
	if err := put(t, h, prog, pkg); err != nil {
		t.Fatal(err)
	}
	// Registration/Acquire must not probe the process-level attribution.
	if b.calls != 0 {
		t.Fatalf("Privacy called %d times before run", b.calls)
	}
	st, err := h.start(context.Background(), startParams("1.0.0", "rpc"))
	if err != nil || st.State != "running" {
		t.Fatalf("start: %+v %v", st, err)
	}
	if b.calls != 1 {
		t.Fatalf("Privacy called %d times for one run, want 1", b.calls)
	}
	t.Cleanup(func() { h.stop("notes") })

	h.mu.Lock()
	r := h.running["notes"]
	var env []string
	if r != nil {
		env = r.proc.Spec().Env
	}
	h.mu.Unlock()
	joined := strings.Join(env, "\n")
	want := privacyEnv(runtime.GOOS, b.via, b.prog)
	if len(want) == 0 {
		if strings.Contains(joined, "PERSONA_NODE_VIA=") || strings.Contains(joined, "PERSONA_NODE_PRIVACY_PROGRAM=") {
			t.Fatalf("privacy env present on %s: %v", runtime.GOOS, env)
		}
		return
	}
	for _, kv := range want {
		if !strings.Contains(joined, kv) {
			t.Fatalf("environment missing %q: %v", kv, env)
		}
	}
}
