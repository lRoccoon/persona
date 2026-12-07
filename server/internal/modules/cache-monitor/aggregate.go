package cachemonitor

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

type window struct {
	id   string
	size time.Duration
}

var windows = [...]window{{"1h", time.Hour}, {"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}}

const coldInput = 50_000

type metrics struct {
	steps, input, write, read, cold, coldInput int64
}

func addCount(a, b int64) int64 {
	return a + min(b, math.MaxInt64-a)
}

func (m *metrics) add(t tokenuse.Tokens, cold bool) {
	m.steps++
	m.input = addCount(m.input, t.Input)
	m.write = addCount(m.write, t.CacheWrite)
	m.read = addCount(m.read, t.CacheRead)
	if cold {
		m.cold++
		m.coldInput = addCount(m.coldInput, t.Input)
	}
}

func (m metrics) hit() (float64, bool) {
	total := float64(m.input) + float64(m.write) + float64(m.read)
	if total <= 0 {
		return 0, false
	}
	return float64(m.read) / total, true
}

type group struct{ engine, model string }

type sample struct {
	total   metrics
	groups  map[group]metrics
	gaps    [6]metrics
	engines map[string]*engineMetrics
}

type engineMetrics struct {
	total metrics
	gaps  [6]metrics
}

func gapBucket(gap time.Duration) int {
	for i, limit := range [...]time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute, time.Hour} {
		if gap <= limit {
			return i + 1
		}
	}
	return 5
}

// Model identifiers are arbitrary launcher data. Only these public identifiers may
// appear in a view. Custom identifiers are combined into the "Other models" row.
func publicModel(id string) string {
	// Unknown and custom model IDs fall back to "Other models" to keep private names out of views.
	switch id {
	case "claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6", "claude-opus-4-5",
		"claude-sonnet-4-6", "claude-sonnet-4-5", "claude-haiku-4-5",
		"gpt-5", "gpt-5.1", "gpt-5.2", "gpt-5.3-codex", "gpt-5.2-codex", "gpt-5.4", "gpt-5.4-mini",
		"gemini-2.5-pro", "gemini-2.5-flash", "gemini-3-pro-preview", "gemini-3-flash-preview", "gemini-3.1-pro-preview":
		return id
	}
	return ""
}

// aggregate walks requests once in time order. The latest seen request before
// each window can still be the predecessor of its first in-window request.
func aggregate(records []tokenuse.Record, end time.Time) [len(windows)]sample {
	var out [len(windows)]sample
	var starts [len(windows)]time.Time
	for i, w := range windows {
		starts[i] = end.Add(-w.size)
		out[i].groups = make(map[group]metrics)
		out[i].engines = make(map[string]*engineMetrics)
	}
	slices.SortStableFunc(records, func(a, b tokenuse.Record) int { return a.Time.Compare(b.Time) })
	prior := make(map[[2]string]time.Time)
	seen := make(map[string]bool)
	for _, r := range records {
		if r.More || r.Zero() || r.Time.IsZero() || !r.Time.Before(end) || r.Session == "" ||
			r.Input < 0 || r.CacheRead < 0 || r.CacheWrite < 0 || r.Output < 0 || !tokenuse.FileMetered(r.Agent) {
			continue
		}
		session := [2]string{r.Agent, r.Session}
		previous := prior[session]
		prior[session] = r.Time
		// Keep copied history as a predecessor in its session, while counting
		// each provider request only once across transcripts.
		if r.Key != "" {
			if seen[r.Key] {
				continue
			}
			seen[r.Key] = true
		}
		bucket, cold := 0, false
		if !previous.IsZero() {
			bucket = gapBucket(r.Time.Sub(previous))
			cold = r.CacheRead == 0 && r.Input >= coldInput
		}
		g := group{r.Agent, publicModel(r.Model)}
		for i, start := range starts {
			if r.Time.Before(start) {
				continue
			}
			s := &out[i]
			s.total.add(r.Tokens, cold)
			s.gaps[bucket].add(r.Tokens, cold)
			e := s.engines[r.Agent]
			if e == nil {
				e = &engineMetrics{}
				s.engines[r.Agent] = e
			}
			e.total.add(r.Tokens, cold)
			e.gaps[bucket].add(r.Tokens, cold)
			m := s.groups[g]
			m.add(r.Tokens, cold)
			s.groups[g] = m
		}
	}
	return out
}

func sortedGroups(s sample) []group {
	groups := make([]group, 0, len(s.groups))
	for g := range s.groups {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b group) int {
		if byEngine := cmp.Compare(a.engine, b.engine); byEngine != 0 {
			return byEngine
		}
		if bySteps := cmp.Compare(s.groups[b].steps, s.groups[a].steps); bySteps != 0 {
			return bySteps
		}
		return cmp.Compare(a.model, b.model)
	})
	return groups
}
