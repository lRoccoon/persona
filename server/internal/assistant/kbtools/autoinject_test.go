package kbtools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestAutoInjectTraceRecordsFirstReasonAndElapsed(t *testing.T) {
	ctx, finish := BeginAutoInject(context.Background())
	NoteAutoInjectReason(ctx, injectTimeout)
	NoteAutoInjectReason(ctx, injectSourceBackoff) // must not overwrite
	finish(nil, 0)

	tr := injectTraceFrom(ctx)
	if got := tr.reasonOr("fallback"); got != injectTimeout {
		t.Fatalf("first reason = %q, want %q", got, injectTimeout)
	}
}

func TestAutoInjectLogsOneLinePerRound(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	ctx, finish := BeginAutoInject(context.Background())
	_, nested := BeginAutoInject(ctx)
	nested(logf, 5)
	NoteAutoInjectReason(ctx, injectTimeout)
	finish(logf, 3)
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "memory auto_inject entries=3 reason=delivered elapsed_ms=") {
		t.Fatalf("want one line with the final count, got %v", logs)
	}
}

func TestAutoInjectExhaustedLogsTheTurn(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	ctx, cancel := context.WithCancel(t.Context())
	if AutoInjectExhausted(ctx, logf) || len(logs) != 0 {
		t.Fatalf("live turn reported as exhausted: %v", logs)
	}
	cancel()
	if !AutoInjectExhausted(ctx, logf) || len(logs) != 1 || !strings.Contains(logs[0], "entries=0 reason=context_timeout") {
		t.Fatalf("logs=%v", logs)
	}
}

func TestMainFactsLogsTimings(t *testing.T) {
	h := newHost(t)
	if _, err := h.e.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{Update: kb.Update{Summary: "Orchard irrigation schedule starts Thursday."}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, query string
		reader      memorySearchReader
		want        []string
	}{
		{"delivered after a provider timeout", "orchard irrigation schedule", delayedFacts{delay: 3 * time.Second}, []string{"entries=1 reason=delivered", "semantic=timeout", "local_rows=1", "semantic_rows=0"}},
		{"backoff", "orchard irrigation schedule", factRead{{Err: memoryhost.ErrSourceBackoff}}, []string{"entries=1 reason=delivered", "semantic=source_backoff"}},
		{"nothing relevant", "warehouse forklift inspection", factRead{{SceneMatched: true, Pages: []wire.MemoryEntriesResult{{Tagged: true}}}}, []string{"entries=0 reason=source_empty", "semantic=confirmed_empty", "semantic_rows=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			c := NewWithSync(h, tc.reader, WithLogger(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }))
			c.MainFacts(WithMemoryPersonal(t.Context(), true), tc.query, nil)
			if len(logs) != 1 {
				t.Fatalf("want one line, got %v", logs)
			}
			for _, part := range append(tc.want, " budget_ms=", " prep_ms=", " local_ms=", " semantic_ms=", " finish_ms=", fmt.Sprintf(" query_bytes=%d searched_bytes=%d", len(tc.query), len(tc.query))) {
				if !strings.Contains(logs[0], part) {
					t.Errorf("missing %q in %q", part, logs[0])
				}
			}
			if strings.Contains(logs[0], "orchard") || strings.Contains(logs[0], "Thursday") {
				t.Errorf("log leaked content: %q", logs[0])
			}
		})
	}
}

func TestAssemblyGateReasonOrder(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"meeting wins", AssemblyGateReason(true, true, false, false, false, false, false, false), InjectMeetingRoom},
		{"space policy", AssemblyGateReason(false, true, false, false, false, false, false, false), InjectSpacePolicyBlocked},
		{"classification pending", AssemblyGateReason(false, false, false, true, false, false, false, false), InjectTopicUnclassified},
		{"named space", AssemblyGateReason(false, false, true, true, false, true, false, false), InjectSpaceScoped},
		{"not eligible", AssemblyGateReason(false, false, true, false, false, false, false, false), InjectNotEligible},
		{"eligible", AssemblyGateReason(false, false, true, true, false, false, false, false), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}

func TestClassifyPrimaryReadsDistinguishesEmptyAndBackoff(t *testing.T) {
	ctx := withInjectTrace(context.Background())

	classifyPrimaryReads(ctx, []extmgr.MemorySourceRead{{Extension: "hindsight-memory", Err: memoryhost.ErrSourceBackoff}})
	if got := injectTraceFrom(ctx).reasonOr(""); got != injectSourceBackoff {
		t.Fatalf("backoff reason = %q", got)
	}

	ctx2 := withInjectTrace(context.Background())
	classifyPrimaryReads(ctx2, []extmgr.MemorySourceRead{{
		Extension: "hindsight-memory",
		Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: nil}},
	}})
	if got := injectTraceFrom(ctx2).reasonOr(""); got != injectSourceEmpty {
		t.Fatalf("empty healthy read reason = %q, want %q", got, injectSourceEmpty)
	}

	ctx3 := withInjectTrace(context.Background())
	timeoutCtx, cancel := context.WithTimeout(ctx3, time.Millisecond)
	defer cancel()
	<-timeoutCtx.Done()
	classifyPrimaryReads(timeoutCtx, nil)
	if got := injectTraceFrom(timeoutCtx).reasonOr(""); got != injectTimeout {
		t.Fatalf("timeout reason = %q", got)
	}
}

func TestEmitAutoInjectNeverContainsContent(t *testing.T) {
	var line string
	emitAutoInject(func(format string, args ...any) {
		line = strings.TrimSpace(fmt.Sprintf(format, args...))
	}, "source_backoff", 12*time.Millisecond)
	if !strings.Contains(line, "reason=source_backoff") || !strings.Contains(line, "elapsed_ms=12") {
		t.Fatalf("unexpected log line: %q", line)
	}
}

func TestMainFactsRecentFallback(t *testing.T) {
	const query = "What did we decide about that one?"
	wait := func(ctx context.Context) []string {
		<-ctx.Done()
		return []string{"Orchard schedule"}
	}
	for _, tc := range []struct {
		name   string
		recent func(context.Context) []string
		want   string
	}{
		{"timeout", wait, "recent=timeout"},
		{"unavailable", nil, "recent=unavailable"},
		{"empty", func(context.Context) []string { return nil }, "recent=unavailable"},
		{"sensitive", func(context.Context) []string { return []string{"Orchard private key", "Orchard schedule"} }, "recent=filtered"},
		{"total deadline", wait, "reason=timeout"},
		{"already canceled", nil, "reason=timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			var queries []string
			r := semanticReadFunc(func(p wire.MemoryEntriesParams, personal bool) []wire.MemoryEntriesResult {
				queries = append(queries, p.Query)
				return enginePage("The team chose Thursday.")(p, personal)
			})
			c := NewWithSync(newHost(t), r, WithLogger(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }))
			ctx := WithMemoryPersonal(t.Context(), true)
			if tc.name == "total deadline" {
				timed, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
				ctx = timed
			} else if tc.name == "already canceled" {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			c.MainFacts(ctx, query, nil, tc.recent)
			t.Logf("calls=%d logs=%v", len(queries), logs)
			if len(logs) != 1 || !strings.Contains(logs[0], tc.want) || strings.Contains(logs[0], "Orchard") || strings.Contains(logs[0], "private key") || strings.Contains(logs[0], query) {
				t.Errorf("unexpected trace: %v", logs)
			}
			if tc.want == "reason=timeout" {
				if len(queries) != 0 {
					t.Error("expired turn reached provider")
				}
			} else if len(queries) != 1 || queries[0] != query || !strings.Contains(strings.Join(logs, " "), "entries=1 reason=delivered") {
				t.Errorf("expected one current-only search, got %q", queries)
			}
		})
	}
}
