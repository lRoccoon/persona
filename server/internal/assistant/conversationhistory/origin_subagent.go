//persona:layer application
package conversationhistory

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsSubagentNotice reports whether an item is a leading internal subagent notice from runtime adapters.
func IsSubagentNotice(it proto.Item) bool {
	if it.Role != "system" || it.Kind != proto.KindNotice {
		return false
	}
	t := strings.TrimSpace(it.Text)
	return strings.HasPrefix(t, "子 Agent") || strings.HasPrefix(strings.ToLower(t), "subagent") // i18n-ignore: the start of a runtime adapter's subagent notice, matched, never shown
}

// InspectOriginTranscript returns the first non-empty user text, or subagent=true when a subagent notice appears first.
func InspectOriginTranscript(items []proto.Item) (firstText string, subagent bool) {
	for _, it := range items {
		if IsSubagentNotice(it) {
			return "", true
		}
		if it.Role == "user" && it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			return it.Text, false
		}
	}
	return "", false
}

// FindOfflineSubagents returns offline backfilled user IDs (keys of sessionMachine) whose transcript starts with a subagent notice.
func FindOfflineSubagents(
	ctx context.Context,
	mainID string,
	sessionMachine map[string]string,
	hasHubTitle func(id string) bool,
	isSubagent func(ctx context.Context, machine, id string) bool,
) []string {
	var out []string
	for sid, machine := range sessionMachine {
		if sid == "" || sid == mainID {
			continue
		}
		if hasHubTitle != nil && hasHubTitle(sid) {
			continue
		}
		if isSubagent != nil && isSubagent(ctx, machine, sid) {
			out = append(out, sid)
		}
	}
	return out
}

// MergeMissingSessions appends sessions from extra whose SessionID is absent from base.
func MergeMissingSessions(base, extra []proto.Session) []proto.Session {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	for _, s := range base {
		if s.SessionID != "" {
			seen[s.SessionID] = struct{}{}
		}
	}
	out := append([]proto.Session(nil), base...)
	for _, s := range extra {
		if s.SessionID == "" {
			continue
		}
		if _, ok := seen[s.SessionID]; !ok {
			seen[s.SessionID] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// Origins inferred from the opening message or the hub's records.
const (
	OriginUser      = "user"
	OriginInbox     = "inbox"
	OriginTask      = "task"
	OriginSpawned   = "spawned"
	OriginLarkAgent = "lark_agent"
)

// Title markers used to identify which conversations the hub opened.
const (
	TitlePending     = "pending"
	TitleAuto        = "auto"
	TitleByTask      = "task"
	TitleByInbox     = "inbox"
	TitleByAssistant = "assistant"
)

// The first messages of the conversations the hub opens (prompts/inbox/agent.md, assistant/relay.md, task_run.md, and
// the Feishu plugin's /agent), as the node lists an untitled conversation: its first message.
var (
	inboxFirst   = "这是收件箱里的一件事"
	relayFirst   = lazyre.New(`^<` + compat.ContextPattern() + ` kind="context" title="来自对话「[^"]*」"[^>]*>\s*这条消息不是用户本人发的，是 Persona 的另一段对话（([A-Za-z0-9._-]+)）`)
	larkAgentRe  = lazyre.New(`^<` + compat.ContextPattern() + ` kind="instructions" title="给 Agent 的说明">[\s\S]*?/agent`)
	taskFirstPfx = "⏰"
)

// GuessOrigin classifies an unrecorded conversation by the hub evidence and the first user text.
// For untitled conversations the node supplies that text as the title.
func GuessOrigin(title, by, inboxRef, taskRef string, hasInbox bool) (origin, ref string) {
	if hasInbox {
		return OriginInbox, inboxRef
	}
	if taskRef != "" {
		return OriginTask, taskRef
	}
	switch by {
	case TitleByTask:
		return OriginTask, ""
	case TitleByInbox:
		return OriginInbox, ""
	}
	raw := strings.TrimSpace(title)
	body := raw
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: raw}); src != nil && src.Kind == proto.SourceNotice && src.Title == "Inbox" {
		if blocks, _ := compat.FindLeadingContextBlocks(raw); len(blocks) > 0 && strings.Contains(blocks[0].Attrs(), `kind="message-source"`) {
			body = strings.TrimSpace(raw[blocks[0].End():])
		}
	}
	switch {
	case strings.HasPrefix(body, inboxFirst):
		return OriginInbox, ""
	case strings.HasPrefix(raw, taskFirstPfx):
		return OriginTask, ""
	}
	if m := relayFirst.FindStringSubmatch(raw); m != nil {
		return OriginSpawned, m[1]
	}
	if larkAgentRe.MatchString(raw) {
		return OriginLarkAgent, ""
	}
	return OriginUser, ""
}

// HubStarted reports whether the titles book says the hub started the conversation (named after its first turn, or about to be),
// which the app's new conversations, conversation_new's, a channel's and a plugin's all are.
func HubStarted(by string) bool {
	return by == TitlePending || by == TitleAuto || by == TitleByAssistant
}

// OriginUndo records an origin and its checked marker before a backfill changes them.
type OriginUndo[T any] struct {
	id                    string
	origin                T
	checked               bool
	hadOrigin, hadChecked bool
}

// RememberOrigin captures both map entries, including whether each key existed.
func RememberOrigin[T any](origins map[string]T, checked map[string]bool, id string) OriginUndo[T] {
	o, hadOrigin := origins[id]
	c, hadChecked := checked[id]
	return OriginUndo[T]{id: id, origin: o, checked: c, hadOrigin: hadOrigin, hadChecked: hadChecked}
}

// RestoreOrigins undoes the changes of a backfill in reverse order after a failed save.
func RestoreOrigins[T any](origins map[string]T, checked map[string]bool, undos []OriginUndo[T]) {
	for i := len(undos) - 1; i >= 0; i-- {
		u := undos[i]
		if u.hadOrigin {
			origins[u.id] = u.origin
		} else {
			delete(origins, u.id)
		}
		if u.hadChecked {
			checked[u.id] = u.checked
		} else {
			delete(checked, u.id)
		}
	}
}
