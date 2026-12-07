package assistant

import (
	"errors"
	"strings"
)

const leaderOrderMax = 1000

// normalizeLeaderOrder validates and deduplicates a requested leader order.
// Blank entries are skipped; any non-blank entry must be a valid session/direction id.
func normalizeLeaderOrder(in []string) ([]string, error) {
	if len(in) > leaderOrderMax {
		return nil, errors.New("too many leaders in order")
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if !validSessionID(id) {
			return nil, errors.New("invalid leader id in order")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// reorderLeaders strictly permutes current according to requested without adding or removing any leader.
// Existing leaders listed in requested come first in requested order; any remaining existing leaders
// (such as one pinned concurrently on another device) keep their relative order at the end.
// Unknown ids in requested are ignored.
func reorderLeaders(current, requested []string) []string {
	if len(current) == 0 {
		return current
	}
	present := make(map[string]bool, len(current))
	for _, id := range current {
		present[id] = true
	}
	out := make([]string, 0, len(current))
	placed := make(map[string]bool, len(current))
	for _, id := range requested {
		if !present[id] || placed[id] {
			continue
		}
		placed[id] = true
		out = append(out, id)
	}
	for _, id := range current {
		if placed[id] {
			continue
		}
		placed[id] = true
		out = append(out, id)
	}
	return out
}
