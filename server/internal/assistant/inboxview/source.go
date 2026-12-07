package inboxview

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func ExternalNode(kind, id string) assistantwire.ExternalRefNode {
	if id == "" {
		return assistantwire.ExternalRefNode{}
	}
	return assistantwire.ExternalRefNode{Kind: assistantwire.ExternalRefKind(kind), ID: assistantwire.ExternalRefID(id)}
}

func LarkRef(feed string, account int, thing connector.InboxThing) assistantwire.ExternalRef {
	ref := assistantwire.ExternalRef{Provider: "lark"}
	chat, topic := feed, ""
	if account > 1 {
		ref.Channel = assistantwire.ExternalChannelID(strconv.Itoa(account))
	}
	if rest, ok := strings.CutPrefix(thing.Thread, "larkcli:chat:"); ok {
		rest, _, _ = strings.Cut(rest, ":release:")
		chat, topic, _ = strings.Cut(rest, ":thread:")
	}
	if u, err := url.Parse(thing.OpenURL); err == nil && u.Scheme == "https" && u.User == nil &&
		(u.Host == "applink.feishu.cn" || u.Host == "applink.larksuite.com") && u.Path == "/client/thread/open" {
		q := u.Query()
		if linkedChat := q.Get("open_chat_id"); linkedChat != "" && (chat == "" || chat == linkedChat) {
			chat, topic = linkedChat, q.Get("open_thread_id")
		}
	}
	if tagged := ThingTag(thing.Tags, connector.TagChat); tagged != "" && (chat == "" || !strings.HasPrefix(chat, "oc_")) {
		chat = tagged
	}
	if chat == "" {
		if raw, ok := strings.CutPrefix(thing.Thread, "chat:"); ok {
			if account, feed, found := strings.Cut(raw, ":"); found {
				if n, err := strconv.Atoi(account); err == nil && n > 1 {
					ref.Channel, raw = assistantwire.ExternalChannelID(account), feed
				}
			}
			chat = raw
		}
	}
	ref.Container, ref.Item = ExternalNode("chat", chat), ExternalNode("thread", topic)
	return ref
}

// LarkReplayMessage identifies the source message for a thread in the requested chat.
func LarkReplayMessage(base, thread, last string) string {
	if strings.HasPrefix(thread, base+":release:") {
		message, _, _ := strings.Cut(last, ":release:")
		return message
	}
	if thread == base || strings.HasPrefix(thread, base+":thread:") || strings.HasPrefix(thread, base+":handoff:") {
		return last
	}
	return ""
}

func GitHubRef(thing connector.InboxThing) assistantwire.ExternalRef {
	// The notification's own object, or the PR associated with its CI
	// branch, comes from source metadata. A URL in the message is just text.
	raw := ThingTag(thing.Tags, connector.TagExternalObject)
	if raw == "" {
		raw = thing.URL
	}
	if raw == "" {
		raw = thing.OpenURL
	}
	ref := assistantwire.ExternalRef{Provider: "github"}
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Host != "" && u.RawPath == "" {
		ref.Channel = assistantwire.ExternalChannelID(u.Scheme + "://" + u.Host)
		path := strings.Trim(u.Path, "/")
		if strings.EqualFold(u.Hostname(), "api.github.com") {
			path = strings.TrimPrefix(path, "repos/")
		}
		parts := strings.Split(path, "/")
		if len(parts) >= 2 {
			ref.Container = ExternalNode("repository", parts[0]+"/"+parts[1])
		}
		if len(parts) >= 4 {
			switch parts[2] {
			case "pull", "pulls":
				ref.Item = ExternalNode("pull_request", parts[3])
			case "issues":
				ref.Item = ExternalNode("issue", parts[3])
			}
		}
	}
	if ref.Container == (assistantwire.ExternalRefNode{}) {
		repo := ThingTag(thing.Tags, connector.TagRepo)
		if repo == "" {
			repo, _, _ = strings.Cut(thing.Thread, "#")
			if _, err := repositorywire.Parse("https://github.com/"+repo, "github"); err != nil {
				repo = ""
			}
		}
		ref.Container = ExternalNode("repository", repo)
	}
	return ref
}

// GitLabRef uses a connector's source object URL, which can describe a project in nested groups
// or point to a GitLab MR review subpage (/diffs, /commits, /pipelines, /notes, etc.).
func GitLabRef(thing connector.InboxThing) assistantwire.ExternalRef {
	for _, raw := range [...]string{ThingTag(thing.Tags, connector.TagExternalObject), thing.URL, thing.OpenURL} {
		identity, link, ok := parseGitLabTaskLink(raw)
		if ok {
			return assistantwire.ExternalRef{Provider: "gitlab", Channel: assistantwire.ExternalChannelID(identity.InstanceURL),
				Container: ExternalNode("repository", identity.Path), Item: ExternalNode(link.Kind, link.Number)}
		}
	}
	return assistantwire.ExternalRef{}
}

func parseGitLabTaskLink(raw string) (repositorywire.Identity, repositorywire.TaskLink, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	if strings.EqualFold(u.Hostname(), "www.gitlab.com") && u.Port() == "" {
		u.Host = "gitlab.com"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	if identity, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && identity.Provider == "gitlab" {
		return identity, link, true
	}
	if u.RawPath != "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 3; i-- {
		if !strings.EqualFold(parts[i-1], "merge_requests") {
			continue
		}
		if _, err := strconv.ParseUint(parts[i], 10, 64); err != nil {
			continue
		}
		if i+1 < len(parts) {
			switch strings.ToLower(parts[i+1]) {
			case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
				u.Path = "/" + strings.Join(parts[:i+1], "/")
				if identity, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && identity.Provider == "gitlab" {
					return identity, link, true
				}
			}
		}
		break
	}
	return repositorywire.Identity{}, repositorywire.TaskLink{}, false
}

func ThingTag(tags []connector.Tag, key string) string {
	for _, tag := range tags {
		if tag.Key == key {
			return tag.Value
		}
	}
	return ""
}

// BuildExternalPath resolves the canonical external entity path for an Inbox item or connector thing.
func BuildExternalPath(
	source, via, postSource string,
	hasMail bool, mailAccountID, mailMailbox, mailThread string,
	hasLark bool, larkFeedID string, larkAccountID int,
	thing connector.InboxThing,
) []assistantwire.ExternalRef {
	var ref assistantwire.ExternalRef
	provider := source
	// A recipe that retains a provider's own inbox envelope can report the
	// same object as its direct connector. Recipe-generated rows have their own source.
	thread, subscription := strings.CutPrefix(thing.Thread, "sub:"+source+":")
	if !subscription && via != "" {
		provider = via
	}
	switch {
	case hasMail:
		ref = assistantwire.ExternalRef{
			Provider:  "mail",
			Channel:   assistantwire.ExternalChannelID(mailAccountID),
			Container: ExternalNode("mailbox", mailMailbox),
			Item:      ExternalNode("thread", mailThread),
		}
	case hasLark || provider == "lark" || provider == "feishu" || provider == "larkcli":
		ref = LarkRef(larkFeedID, larkAccountID, thing)
	case provider == "github":
		ref = GitHubRef(thing)
	default:
		if provider == "gitlab" {
			ref = GitLabRef(thing)
		}
		if ref.Provider == "" && source != postSource && thread != "" {
			if subscription {
				provider = "subscription"
			}
			ref = assistantwire.ExternalRef{
				Provider:  assistantwire.ExternalProvider(provider),
				Container: ExternalNode("source", source),
				Item:      ExternalNode("item", thread),
			}
		}
	}
	path, _ := externalbindingadapt.Path(ref)
	return path
}

// ExternalEventIDs returns stable source event identifiers for an Inbox arrival, falling back to last.
// GitHub's notification cursor can hold multiple comments at the same timestamp and an account epoch
// used for reply authorization; neither is a comment id.
func ExternalEventIDs(path []assistantwire.ExternalRef, last, mailMessageID string, mailGeneration uint32, larkReplyTo, connectorURL string) []string {
	if len(path) == 0 {
		return nil
	}
	switch path[0].Provider {
	case "mail":
		if id := strings.Trim(mailMessageID, "<> \r\n\t"); id != "" {
			return []string{"message:" + id}
		}
		if last != "" {
			return []string{"uid:" + strconv.FormatUint(uint64(mailGeneration), 10) + ":" + last}
		}
	case "lark":
		if strings.HasPrefix(larkReplyTo, "om_") {
			return []string{larkReplyTo}
		}
	case "github":
		if cursor, epoch, ok := strings.Cut(last, "#"); ok {
			if _, err := strconv.ParseUint(epoch, 10, 64); err == nil {
				last = cursor
			}
		}
		if raw, ok := strings.CutPrefix(last, "gh-message:"); ok {
			var head struct{ IDs []string }
			if json.Unmarshal([]byte(raw), &head) == nil && len(head.IDs) != 0 {
				slices.Sort(head.IDs)
				return slices.Compact(head.IDs)
			}
		}
		if connectorURL != "" {
			if u, err := url.Parse(connectorURL); err == nil {
				if id := githubExternalCommentID(u.Fragment); id != "" {
					return []string{id}
				}
			}
		}
	}
	if last == "" {
		return nil
	}
	return []string{last}
}

func githubExternalCommentID(fragment string) string {
	for _, part := range []struct{ prefix, kind string }{
		{"issuecomment-", "comment:"}, {"pullrequestreview-", "review:"}, {"discussion_r", "review-comment:"},
	} {
		if raw, ok := strings.CutPrefix(fragment, part.prefix); ok {
			if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
				return part.kind + strconv.FormatUint(id, 10)
			}
		}
	}
	return ""
}

// ReadErrorsAfterRound retains the read errors still applicable after a collection
// round and reports whether the set changed. Mail account errors are tracked separately.
func ReadErrorsAfterRound(previous map[string]string, r assistantwire.InboxRound) (map[string]string, bool) {
	next := map[string]string{}
	for id, code := range previous {
		if _, there := r.Names[id]; r.Names == nil || there {
			next[id] = code
		}
	}
	for _, src := range r.Sources {
		if src.ReadError != "" {
			next[src.ID] = src.ReadError
		} else {
			delete(next, src.ID)
		}
	}
	if r.MailReadError != "" {
		next["mail"] = string(r.MailReadError)
	} else if r.Round == assistantwire.RoundFull {
		delete(next, "mail")
	}
	changed := len(next) != len(previous)
	for id, code := range next {
		changed = changed || previous[id] != code
	}
	return next, changed
}

// MailReadNotices computes the visible notices and legacy failure counts for a
// completed mail read. A nil read clears the notices and counts when mail is removed.
func MailReadNotices(mail *assistantwire.InboxMailRead, previousNotices map[string]assistantwire.InboxMailFailed,
	previousFailures map[string]int, failureLimit int,
) (map[string]assistantwire.InboxMailFailed, map[string]int) {
	notices := map[string]assistantwire.InboxMailFailed{}
	failures := map[string]int{}
	if mail != nil {
		for _, f := range mail.Failed {
			if f.ID == "" || f.ReadError == "" {
				continue
			}
			switch f.Notice {
			case assistantwire.MailReadVisible:
				notices[f.ID] = f
				continue
			case assistantwire.MailReadPending:
				continue
			}
			n := min(previousFailures[f.ID]+1, failureLimit)
			failures[f.ID] = n
			_, alreadyShown := previousNotices[f.ID]
			if f.ReadError == assistantwire.ReadLoginRefused || n == failureLimit || alreadyShown {
				notices[f.ID] = f
			}
		}
	}
	return notices, failures
}

// WithoutCounts clears extra.count for a source that does not define it
// (InboxSource.Counts), so each move counts once.
func WithoutCounts(things []connector.InboxThing) []connector.InboxThing {
	var out []connector.InboxThing
	for i, t := range things {
		if t.Extra == nil || t.Extra.Count == 0 {
			continue
		}
		if out == nil {
			out = slices.Clone(things)
		}
		x := *t.Extra
		x.Count = 0
		out[i].Extra = &x
	}
	if out == nil {
		return things
	}
	return out
}

// LarkBatchStart computes the Feishu position of a received batch's first message.
func LarkBatchStart(startPos, lastStr, prevLast string, n int, fresh bool) string {
	if fresh && startPos != "" {
		return startPos
	}
	last, err1 := strconv.ParseInt(lastStr, 10, 64)
	before, err2 := strconv.ParseInt(prevLast, 10, 64)
	if err1 == nil && err2 == nil && last > before {
		return strconv.FormatInt(max(last-int64(n)+1, before+1), 10)
	}
	if prevLast != "" {
		return prevLast
	}
	return lastStr
}

var larkContextLine = lazyre.New(`^\[[^\]]{1,20}\] ([^：]{1,60}?)(（@了我）)?：(.*?)(?: \(id=[^()]*\))?$`) // i18n-ignore

// ParseContextMessages extracts the newest n message lines from a chat's context as [sender, text] pairs.
func ParseContextMessages(context string, n, maxRunes int) [][2]string {
	if context == "" || n <= 0 {
		return nil
	}
	var out [][2]string
	for _, line := range strings.Split(context, "\n") {
		if m := larkContextLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out = append(out, [2]string{m[1], textfmt.Clip(strings.TrimSpace(m[3]), maxRunes)})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out[max(len(out)-n, 0):]
}

// MigratedDocumentIDAccount recovers the account key encoded in a legacy doc:<account>:<notice>:<last> id.
func MigratedDocumentIDAccount(itemID, noticeID string) int {
	if noticeID == "" {
		return 0
	}
	parts := strings.Split(itemID, ":")
	if len(parts) != 4 || parts[0] != "doc" || parts[2] != noticeID {
		return 0
	}
	account, err := strconv.Atoi(parts[1])
	if err != nil || account <= 0 {
		return 0
	}
	return account
}

// AppendMigratedThread appends the migrated Feishu thread key ("chat:...", "doc:...", "moment:...") to b.
func AppendMigratedThread(
	b []byte,
	hasLark bool, larkAccountID int, larkFeedID string,
	hasDoc bool, docAccountID int, docNoticeID, itemID string,
	hasMoment bool, momentPostID string,
) []byte {
	switch {
	case hasLark:
		b = append(b, "chat:"...)
		if larkAccountID > 1 {
			b = append(strconv.AppendInt(b, int64(larkAccountID), 10), ':')
		}
		return append(b, larkFeedID...)
	case hasDoc:
		account := docAccountID
		if account == 0 {
			account = MigratedDocumentIDAccount(itemID, docNoticeID)
		}
		if account > 0 {
			b = append(b, "doc:"...)
			b = strconv.AppendInt(b, int64(account), 10)
			b = append(b, ':')
			return append(b, docNoticeID...)
		}
		return append(append(b, "doc:"...), docNoticeID...)
	case hasMoment:
		return append(append(b, "moment:"...), momentPostID...)
	}
	return b
}
