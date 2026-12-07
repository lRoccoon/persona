package inboxview

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// WatchSourceLabel formats the localized source label for an external watch reference.
func WatchSourceLabel(l i18n.Lang, ref assistantwire.ExternalRef) string {
	var provider string
	switch ref.Provider {
	case "mail":
		provider = i18n.T(l, "assistant-external_watches.source_mail")
	case "lark":
		provider = i18n.T(l, "assistant-external_watches.source_lark")
	case "github":
		provider = i18n.T(l, "assistant-external_watches.source_github")
	case "subscription":
		provider = i18n.T(l, "assistant-external_watches.source_subscription")
	default:
		provider = string(ref.Provider)
	}
	parts := []string{provider}
	for _, part := range []string{string(ref.Channel), string(ref.Container.ID)} {
		if part != "" {
			parts = append(parts, textfmt.Clip(textfmt.OneLine(part), 64))
		}
	}
	return strings.Join(parts, " · ")
}

// WatchSender returns the first non-empty trimmed sender name.
func WatchSender(senders []string) string {
	for _, s := range senders {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// WatchNotifyTitle picks and clips the push notification title for an external watch hit.
func WatchNotifyTitle(watchTitle, eventTitle, fallback string, maxRunes int) string {
	wt, et := strings.TrimSpace(watchTitle), strings.TrimSpace(eventTitle)
	switch {
	case wt != "" && et != "" && !strings.EqualFold(wt, et):
		return clipRunesExact(wt+" · "+et, maxRunes)
	case et != "":
		return clipRunesExact(et, maxRunes)
	case wt != "":
		return clipRunesExact(wt, maxRunes)
	default:
		return clipRunesExact(fallback, maxRunes)
	}
}

// WatchNotifyBody formats and clips the push notification body for an external watch hit.
func WatchNotifyBody(l i18n.Lang, sender, title, summary, link string, maxRunes int) string {
	var lines []string
	if sender != "" {
		lines = append(lines, i18n.T(l, "assistant-external_watches.from", i18n.Args{"sender": sender}))
	}
	if sum := strings.TrimSpace(summary); sum != "" && !strings.EqualFold(sum, strings.TrimSpace(title)) {
		lines = append(lines, clipRunesExact(sum, 320))
	}
	if u := strings.TrimSpace(link); u != "" {
		lines = append(lines, u)
	}
	return clipRunesExact(strings.Join(lines, "\n"), maxRunes)
}

func clipRunesExact(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// CompareReleaseSurvivor orders candidate release-correlation rows so an existing aggregate or
// completed row wins over newly observed rows, with deterministic tie-breaking by StartedAt then ID.
func CompareReleaseSurvivor(
	aMerged, cMerged bool,
	aDone, cDone bool,
	aNew, cNew bool,
	aStarted, cStarted time.Time,
	aID, cID string,
) int {
	if aMerged != cMerged {
		if aMerged {
			return -1
		}
		return 1
	}
	if aDone != cDone {
		if aDone {
			return -1
		}
		return 1
	}
	if aNew != cNew {
		if !aNew {
			return -1
		}
		return 1
	}
	if n := aStarted.Compare(cStarted); n != 0 {
		return n
	}
	return cmp.Compare(aID, cID)
}

// VisibilityMatch evaluates stored metadata against the configured source visibility boundary.
// Explicit IDs match groups and direct chats; direct-chat exclusion fails closed when a selected
// item has no verifiable chat ID or type.
func VisibilityMatch(
	cfg *assistantwire.InboxVisibilityConfig,
	source, kind string,
	hasLark bool, larkFeedID string, larkIsGroup bool,
	hasConnector bool, connectorTags []connector.Tag,
) bool {
	if !cfg.AppliesTo(source) {
		return false
	}
	chatID, direct, known := "", false, false
	ambiguous := false
	if hasLark {
		chatID, direct, known = strings.TrimSpace(larkFeedID), !larkIsGroup, true
	} else if hasConnector {
		for _, tag := range connectorTags {
			if tag.Key != connector.TagChat {
				continue
			}
			id := strings.TrimSpace(tag.Value)
			if chatID == "" {
				chatID = id
			} else if id != chatID {
				ambiguous = true
			}
			ambiguous = ambiguous || id == ""
		}
		switch kind {
		case "dm", "bot":
			direct, known = true, true
		case "group", "mention", connectorwire.OwnerPromiseKind:
			known = true
		}
	}
	if (chatID == "" || ambiguous) && (cfg.DirectChats || len(cfg.Chats) > 0) {
		return true
	}
	for _, excluded := range cfg.Chats {
		if chatID != "" && strings.TrimSpace(excluded) == strings.TrimSpace(chatID) {
			return true
		}
	}
	return cfg.DirectChats && (!known || direct)
}
