package nodeupdate

import (
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestProcessStartSelf(t *testing.T) {
	start, err := processStart(os.Getpid())
	if err != nil || start == "" {
		t.Fatalf("processStart(self) = %q, %v", start, err)
	}
}

func TestAliveIsIdentityFallback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		precise  string
		current  string
		known    bool
		birth    string
		err      error
		want     bool
		fallback bool
	}{
		{name: "exact-match", precise: "linux:1", current: "linux:1", known: true, want: true},
		{name: "legacy-ticks-matches-canonical-linux", precise: "ticks:1", current: "linux:1", known: true, want: true},
		{name: "legacy-usec-matches-canonical-darwin", precise: "usec:1764780000000042", current: "darwin:1764780000.42", known: true, want: true},
		{name: "legacy-ft-matches-canonical-windows", precise: "ft:1700000000123456700", current: "windows:133444736001234567", known: true, want: true},
		{name: "exact-mismatch", precise: "ticks:1", current: "linux:2", known: true},
		{name: "malformed-precise-rejected", precise: "not-a-mark", current: "linux:1", known: true},
		{name: "gone", precise: "ticks:1", known: true, birth: "start"},
		{name: "gone-legacy", known: true, birth: "start"},
		{name: "unknown-match", precise: "ticks:1", birth: "start", want: true, fallback: true},
		{name: "unknown-mismatch", precise: "ticks:1", birth: "another start", fallback: true},
		{name: "unknown-empty", precise: "ticks:1", fallback: true},
		{name: "unknown-error", precise: "ticks:1", birth: "start", err: errors.New("ps failed"), fallback: true},
		{name: "legacy-live", current: "ticks:1", known: true, birth: "start", want: true, fallback: true},
		{name: "legacy-unknown", birth: "start", want: true, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := aliveIsWith(123, "start", tc.precise, func(pid int) (osproc.ProcIdentity, bool) {
				if pid != 123 {
					t.Fatalf("identity pid = %d", pid)
				}
				return osproc.ProcIdentity{Start: tc.current}, tc.known
			}, func(pid int) (string, error) {
				calls++
				if pid != 123 {
					t.Fatalf("fallback pid = %d", pid)
				}
				return tc.birth, tc.err
			})
			if got != tc.want || (calls == 1) != tc.fallback || calls > 1 {
				t.Fatalf("alive = %v, fallback calls = %d; want %v, fallback = %v", got, calls, tc.want, tc.fallback)
			}
		})
	}
}
