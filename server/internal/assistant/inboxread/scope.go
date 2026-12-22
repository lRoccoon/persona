package inboxread

import "github.com/nwverse/persona/server/internal/modapi"

// ScopeMatcher decides whether an Inbox source item belongs to a selected scope. An entry with no channel names the
// whole source; every other entry names one channel.
type ScopeMatcher struct {
	whole map[string]bool
	named map[scopeChannel]bool
}

type scopeChannel struct {
	source string
	id     string
}

// NewScopeMatcher indexes a scope's channels for repeated item matching.
func NewScopeMatcher(channels []modapi.InboxScopeChannel) ScopeMatcher {
	m := ScopeMatcher{whole: map[string]bool{}, named: map[scopeChannel]bool{}}
	for _, c := range channels {
		if c.ID == "" {
			m.whole[c.Source] = true
		} else {
			m.named[scopeChannel{c.Source, string(c.ID)}] = true
		}
	}
	return m
}

// Matches reports whether the source or one of its channels is in the scope. An item without a channel passes an empty
// channel ID and matches only a whole-source entry.
func (m ScopeMatcher) Matches(source, channelID string) bool {
	if m.whole[source] {
		return true
	}
	return m.named[scopeChannel{source, channelID}]
}
