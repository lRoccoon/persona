package kb

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// ProjectFactCheck resolves coarse project references against a single read
// of the local decision ledger. A tombstone or replacement invalidates the
// old revision even if the provider still has it. Never cache across turns.
func (s *Store) ProjectFactCheck(slug string) func(string) (time.Time, bool) {
	deny := func(string) (time.Time, bool) { return time.Time{}, false }
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	p, ok, err := s.ProjectStrict(slug)
	if err != nil || !ok || p.Slug != slug || !p.Live() || p.Status == "ignored" || p.referenceOnly() || p.LocalOnly || len(p.SensitiveCategories) != 0 {
		return deny
	}
	s.mu.Lock()
	rows, _, err := s.readProjectMemoryLocked(slug, true)
	s.mu.Unlock()
	if err != nil {
		return deny
	}
	normalize := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
	choices := map[string]string{}
	successors := map[string]*ProjectMemoryRecord{}
	for i := range rows {
		r := &rows[i]
		if r.Type == ProjectMemoryDecision {
			choices[r.ID] = normalize(r.Decision)
		}
		if r.SupersedesID != "" {
			// Multiple successors cannot prove an unambiguous promotion.
			if _, exists := successors[r.SupersedesID]; exists {
				successors[r.SupersedesID] = nil
			} else {
				successors[r.SupersedesID] = r
			}
		}
	}
	if len(choices) == 0 {
		return func(string) (time.Time, bool) { return time.Time{}, true }
	}
	current := map[string]kbwire.DurableSourceRef{}
	err = visitCurrentDecisions(p, rows, func(id string, m kbwire.RetainMaterial) error {
		current[normalize(m.Content)] = m.Ref
		current[choices[id]] = m.Ref
		return nil
	})
	if err != nil {
		return deny
	}
	var obsolete []string
	for i := range rows {
		old := &rows[i]
		next, hidden := successors[old.ID]
		if !hidden || choices[old.ID] == "" {
			continue
		}
		if next != nil && unchangedPromotion(old, next) {
			if _, replaced := successors[next.ID]; !replaced {
				continue
			}
		}
		obsolete = append(obsolete, choices[old.ID])
	}
	logs := map[string]kbwire.DurableSourceRef{}
	if len(obsolete) > 0 {
		// Only a published row may claim a key. An unpublished duplicate
		// must not shadow an older, independently authorized row.
		err := s.visitProjectLogsLocked(slug, "", "", func(m kbwire.RetainMaterial) bool {
			key := normalize(m.Content)
			if _, seen := logs[key]; key != "" && !seen {
				if known, err := s.matchSourceRef(m.Ref, true); err == nil && known {
					logs[key] = m.Ref
				}
			}
			return true
		})
		if err != nil {
			return deny
		}
	}
	summary := normalize(s.Summary(KindProject, slug))
	return func(text string) (time.Time, bool) {
		key := normalize(text)
		if ref, found := current[key]; found {
			known, err := s.hasSourceRef(ref)
			return ref.ObservedAt, known && err == nil
		}
		// Legacy results carry no revision. Once a decision is revoked, only
		// independently verifiable summary or published log text can pass.
		if len(obsolete) == 0 {
			return time.Time{}, true
		}
		for _, choice := range obsolete {
			if strings.Contains(key, choice) {
				return time.Time{}, false
			}
		}
		if ref, ok := logs[key]; ok {
			return ref.ObservedAt, true
		}
		return time.Time{}, key != "" && strings.Contains(summary, key)
	}
}

// Settlement copies an agent report into a new accepted row. Only that exact
// transition preserves the claim. Equal choices alone can hide a changed
// question or rationale, and a later restoration cannot erase a retirement.
func unchangedPromotion(old, next *ProjectMemoryRecord) bool {
	if old.Verification != ProjectMemoryAgentReported || next.Type != ProjectMemoryDecision ||
		next.Verification != ProjectMemoryAccepted || old.TodoID == "" || old.TodoID != next.TodoID ||
		old.Question != next.Question || old.Decision != next.Decision || old.Reason != next.Reason {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, next.RecordedAt); err != nil {
		return false
	}
	id, ok := strings.CutPrefix(next.ID, "accepted:"+old.TodoID+":")
	if !ok {
		return false
	}
	done, index, ok := strings.Cut(id, "/promote/decision/")
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, done)
	n, parseErr := strconv.Atoi(index)
	return err == nil && parseErr == nil && n > 0
}
