//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"strings"
	"testing"
)

// #10224 added inline observation without a prompt-size budget increase. Keep that total budget explicit while the
// per-piece baseline continues to be enforced and lowered through TestPromptSizeRatchet.
func TestAgentWaitPromptSizeBudget(t *testing.T) {
	const budget = 289184
	total := 0
	for key, size := range promptSizePieces(t) {
		if !strings.HasPrefix(key, fixedPrefixKey) { // sums of the other pieces
			total += size
		}
	}
	if total > budget {
		t.Errorf("measured prompt size is %d bytes, over the %d-byte budget by %d; compact the wait_seconds guidance instead of raising the baseline", total, budget, total-budget)
	}
}
