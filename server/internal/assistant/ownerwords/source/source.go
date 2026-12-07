package source

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/chatsearch"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Where a user line came from, for owner_messages (reader.go, #22324).
//
// Whether a line is the owner's words at all is the chat search index's rule (chatsearch.IndexText, #22046), the one
// the weekly review's OwnerWords reads: what it leaves out is sorted only by why (ownerElsewhere). Of what it keeps, a
// line the transcript does not count as a typed turn (transcript.UserInputPositions: a task's notice, a wake-up, a
// supervision line) is the system's. A Persona conversation's other lines are the owner's, written in the app. In an
// Agent's session every message reaches the transcript the same way, typed by the owner or not. What the manager
// typed there itself without a mark is known by its exact template (personaTyped, #24235): a task leader's supervision
// message is the system's, the owner's card answer it worded for a task's Agent a relay. The rest is told apart by what
// proves its sender, strongest first:
//
//   - the owner-input record of the owner's own app send (owner_agent_words.go, #22076): owner_app;
//   - another session's tool call that carried the same words in the ownerLookback before the line arrived (an Agent
//     typing into a pane with herdr or tmux, or sending through Persona's API), or a prefix the caller says Agents
//     write: agent. Only calls before it count: an Agent often copies the owner's words into a report afterwards;
//   - such a call in a transcript on the receiving computer's disk, of a session its node may no longer list (a lane
//     closed days ago), which that node finds itself (disk.go): agent;
//   - the send route's client message id without the owner's record (#22055): persona_send;
//   - nothing at all, on a computer whose disk was searched: owner_typed (typed at the computer, or sent from the app
//     before Persona kept the record); on one whose node could not search it (an older node): unverified.

// The sources a row can have, in the order owner_messages lists their counts.
const (
	ownerSourceApp    = "owner_app"
	ownerSourceTyped  = "owner_typed"
	ownerSourceRoute  = "persona_send"
	ownerSourceRelay  = "relay"
	ownerSourceAgent  = "agent"
	ownerSourceSystem = "system"
	// ownerSourceUnverified: nothing proves a sender, and the receiving computer's disk could not be searched for one.
	ownerSourceUnverified = "unverified"
)

var ownerSources = []string{ownerSourceApp, ownerSourceTyped, ownerSourceRoute, ownerSourceRelay, ownerSourceAgent, ownerSourceSystem, ownerSourceUnverified}

const (
	ownerLookback    = proto.SenderLookback    // how long before a line another session's tool call may have sent it
	ownerWindowRunes = proto.SenderWindowRunes // the run of a line's words, whitespace taken out, a tool call must carry
	ownerEvidenceMax = 32 << 10                // bytes of one tool call's words kept for matching
	ownerTextMax     = 1500                    // the most of one message a row shows, as the weekly review reads (its weeklyReviewWordsMax)
)

// ownerLine is one user line owner_messages read: where it is, and whether its session is a Persona conversation.
type ownerLine struct {
	item      proto.Item
	machine   string // the canonical machine id
	session   string
	pane      string // the pane its session runs in now, when known
	persona   bool   // one of the assistant's conversations, not an Agent's session
	typedTurn bool   // the transcript counts it as a typed turn (transcript.UserInputPositions)
}

// ownerVerdict is a line's source, why that is known, and the text its row shows; skip: no row (no words, a command).
type ownerVerdict struct {
	source, why, text string
	words             string // the words a sender's tool call is looked for in (ownerSourceTyped and ownerSourceRoute)
	skip              bool
}

// judgeOwnerLine is what the line itself says about where it came from. A line of the owner's words in an Agent's
// session comes back as ownerSourceTyped or ownerSourceRoute, for judgeOwnerSender to look for its sender.
func judgeOwnerLine(l ownerLine) ownerVerdict {
	it := l.item
	if it.Role != "user" || it.Kind != proto.KindText {
		return ownerVerdict{skip: true}
	}
	words, own := chatsearch.IndexText(it)
	if !own {
		source, why, ok := ownerElsewhere(it)
		if !ok {
			return ownerVerdict{skip: true} // nothing the bubble shows: only a picture or a file
		}
		return ownerVerdict{source: source, why: why, text: textfmt.Clip(strings.TrimSpace(it.Text), ownerTextMax)}
	}
	if NotOwnerWords(words) {
		return ownerVerdict{skip: true}
	}
	text := textfmt.Clip(words, ownerTextMax)
	if source, why, ok := personaTyped(words); ok && !l.persona {
		return ownerVerdict{source: source, why: why, text: text}
	}
	switch {
	case !l.typedTurn:
		return ownerVerdict{source: ownerSourceSystem, why: "the transcript does not count it as a typed turn (a notice, a wake-up or a supervision line)", text: text}
	case l.persona:
		return ownerVerdict{source: ownerSourceApp, why: "written in a Persona conversation", text: text}
	case it.ClientMsgID != "":
		return ownerVerdict{source: ownerSourceRoute, why: "sent through Persona's message route, with no record that the owner's app sent it", text: text, words: words}
	}
	return ownerVerdict{source: ownerSourceTyped, why: "no other sender found: typed at the computer, or sent from the app before Persona recorded app sends", text: text, words: words}
}

// agentRelays are the strings the manager words the owner's answer in for a task's Agent (a card's option, a reply
// from another channel): assistant-reports' *_to_agent, in every language.
var agentRelays = i18n.NewCatalogMatcher(func(key string) bool {
	return strings.HasPrefix(key, "assistant-reports.") && strings.HasSuffix(key, "_to_agent")
})

// personaTyped is the source of words the manager typed into an Agent's terminal itself, known by their exact
// template: such a line reaches the transcript as typed text (a long one as a paste the reader unwraps), with no id and
// no message-source block, as if the owner had typed it (#24235). false for anything else.
func personaTyped(words string) (source, why string, ok bool) {
	words = strings.TrimSpace(words)
	if prompts.IsWorkerSupervise(words) {
		return ownerSourceSystem, "Persona's supervision message to a task leader (agents/worker_supervise)", true
	}
	if key := agentRelays.Key(words); key != "" {
		return ownerSourceRelay, "Persona relayed the owner's answer to the task's Agent (" + key + ")", true
	}
	return "", "", false
}

// ExtensionOpened says whether an assistant conversation with this origin and opened_by (proto.Session) was opened by
// an extension: Lark's /agent (lark_agent), any other extension's (extension), or any conversation an extension's token
// opened. Its user lines are the extension's: its opening prompt and the messages it relays, never the owner's words
// (#24949: an on-call extension's event prompts were sorted as the owner's requests). The same origins the hub keeps
// a person's private notes from (assistant/outward_reader.go).
func ExtensionOpened(origin, openedBy string) bool {
	return origin == "extension" || origin == "lark_agent" || openedBy != ""
}

// NotOwnerWords: words the chat search index keeps that are still not the owner's to read back: a command, or
// Persona's words for the model that came with an app's id. The weekly review's OwnerWords leaves them out with it.
func NotOwnerWords(text string) bool {
	text = strings.TrimSpace(text)
	return text == "" || strings.HasPrefix(text, "/") || prompts.ParseInjected(text) != nil
}

// ownerElsewhere is why the index leaves a user line out of the owner's words, as a source; false when it says nothing
// of where the line came from (no words the bubble shows).
func ownerElsewhere(it proto.Item) (source, why string, ok bool) {
	if it.From != "" {
		return ownerSourceAgent, "a Claude Code message from another session (" + it.From + ")", true
	}
	if it.Injected != nil {
		return ownerSourceSystem, "Persona wrote it for the model (" + it.Injected.Kind + ")", true
	}
	src := prompts.ItemSource(it)
	if src == nil {
		src = prompts.DeliveredSource(it.Text)
	}
	if src != nil {
		source, why = ownerSourceOf(src)
		return source, why, true
	}
	if in := prompts.ParseInjected(it.Text); in != nil {
		return ownerSourceSystem, "Persona wrote it for the model (" + in.Kind + ")", true
	}
	return "", "", false
}

// ownerSourceOf is the source a line Persona delivered has: another conversation's or an Agent's relay, else the
// system's (a notice, a scheduled run, supervision, a meeting, an extension's event, the weekly review).
func ownerSourceOf(src *proto.MessageSource) (source, why string) {
	switch src.Kind {
	case proto.SourceConversation, proto.SourceSideConversation:
		why = "Persona delivered it for another conversation"
		if t := strings.TrimSpace(src.Title); t != "" {
			why += " (" + t + ")"
		}
		return ownerSourceRelay, why
	}
	return ownerSourceSystem, "Persona's " + src.Kind + " message"
}

// ownerCall is one tool call a session made, kept to find the sender of a line that arrived after it.
type ownerCall struct {
	at                     time.Time
	machine, session, name string
	who                    string // the session as a row names it
	words                  string // its arguments' strings, whitespace taken out (ownerSquash), at most ownerEvidenceMax
}

// ownerEvidence is every tool call read, by time.
type ownerEvidence struct{ calls []ownerCall }

// add keeps a tool_use item's arguments.
func (e *ownerEvidence) add(it proto.Item, machine, session, who string) {
	if it.Kind != proto.KindToolUse || it.TS.IsZero() || len(it.ToolInput) == 0 {
		return
	}
	var b strings.Builder
	ownerArgStrings(it.ToolInput, &b)
	words := ownerSquash(b.String())
	if words == "" {
		return
	}
	if len(words) > ownerEvidenceMax {
		words = strings.ToValidUTF8(words[:ownerEvidenceMax], "")
	}
	e.calls = append(e.calls, ownerCall{at: it.TS, machine: machine, session: session, name: it.ToolName, who: who, words: words})
}

// sort orders the calls by time, for sender.
func (e *ownerEvidence) sort() {
	sort.SliceStable(e.calls, func(i, j int) bool { return e.calls[i].at.Before(e.calls[j].at) })
}

// sender is the latest tool call of another session that carried words in the lookback before at; false for none.
func (e *ownerEvidence) sender(words string, at time.Time, machine, session string) (ownerCall, bool) {
	windows, lookback := ownerWindows(words)
	if len(windows) == 0 {
		return ownerCall{}, false
	}
	from := at.Add(-lookback)
	hi := sort.Search(len(e.calls), func(i int) bool { return e.calls[i].at.After(at) })
	for i := hi - 1; i >= 0 && !e.calls[i].at.Before(from); i-- {
		c := e.calls[i]
		if c.machine == machine && c.session == session {
			continue // a session does not send to itself
		}
		for _, w := range windows {
			if strings.Contains(c.words, w) {
				return c, true
			}
		}
	}
	return ownerCall{}, false
}

// judgeOwnerSender settles a line judgeOwnerLine left to its sender: the owner's app record, another session's tool
// call among those read, one its computer found on its disk, the caller's Agent prefix; else the verdict stands, or
// is unverified when that disk could not be searched. recorded says whether the owner's app sent these words.
func judgeOwnerSender(v ownerVerdict, l ownerLine, recorded bool, e *ownerEvidence, disk ownerDiskVerdict, agentPrefix *regexp.Regexp) ownerVerdict {
	if v.source != ownerSourceTyped && v.source != ownerSourceRoute {
		return v
	}
	if recorded {
		v.source, v.why = ownerSourceApp, "the owner's app sent it (Persona's record of the send)"
		return v
	}
	if c, ok := e.sender(v.words, l.item.TS, l.machine, l.session); ok {
		v.source = ownerSourceAgent
		v.why = "another session's " + c.name + " call carried the same words " + ownerAgo(l.item.TS.Sub(c.at)) + " before it arrived: " + c.who
		return v
	}
	if d := disk.sender; d != nil {
		v.source = ownerSourceAgent
		v.why = "a " + d.tool + " call in " + d.who + " on this computer carried the same words " + ownerAgo(d.delay) + " before it arrived"
		if d.pane != "" {
			v.why += ", aimed at pane " + d.pane
		}
		return v
	}
	if agentPrefix != nil && agentPrefix.MatchString(strings.TrimSpace(v.words)) {
		v.source, v.why = ownerSourceAgent, "it starts the way the given Agent prefix says Agents write"
		return v
	}
	if v.source == ownerSourceTyped && !disk.searched {
		v.source = ownerSourceUnverified
		v.why = "no sender among the sessions read, and this computer's transcripts could not be searched for one (" + disk.reason + ")"
	}
	return v
}

// ownerAgo is a short duration as a row says it.
func ownerAgo(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}

// ownerWindows are the runs of a line's words a sender's tool call is looked for by, and how long before the line it
// may be: proto.SenderWindows, the one rule the node's transcript search uses too.
func ownerWindows(words string) ([]string, time.Duration) {
	return proto.SenderWindows(words)
}

// ownerSquash is s without whitespace.
func ownerSquash(s string) string {
	if !strings.ContainsFunc(s, unicode.IsSpace) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// ownerArgStrings writes every string in a tool call's JSON arguments to b, one after another: a command's text, a
// file's content, a message's words.
func ownerArgStrings(raw []byte, b *strings.Builder) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		if utf8.Valid(raw) {
			b.Write(raw)
		}
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x)
			b.WriteByte('\n')
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k])
			}
		}
	}
	walk(v)
}

// ownerAgentPrefix compiles the caller's Agent prefix, anchored at the start of a line; nil for none.
func ownerAgentPrefix(pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, nil
	}
	if !strings.HasPrefix(pattern, "^") {
		pattern = "^(?:" + pattern + ")"
	}
	return regexp.Compile(pattern)
}
