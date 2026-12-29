package node

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A live Claude whose transcript the node cannot find (#28383). session.items answers a session that may not have
// written its first line yet with an empty page (startingSession), and a live agent is always one of those: right after
// its first message, Claude has not written its file yet, and an error then flashed on the chat page. But a Claude can
// run for hours with a file the node never finds: run by another OS user, with a CLAUDE_CONFIG_DIR the node has not seen
// in its own user's processes. Its page stayed empty for good, and nobody was told why.
//
// So the node notes when it first saw a live Claude working, or done with a turn, while it had no transcript of it.
// Once that has lasted noTranscriptGrace, session.items answers not_found with reason no_transcript, as /info already
// does, and the clients show their "can't find its history" message instead of an empty page. A Claude that has not
// been sent anything (idle), or waits at a dialog before its first message (blocked), keeps its empty page.

// noTranscriptGrace is how long a live Claude may work with no transcript found before its page says so: well past
// the second or so Claude takes to write its first line.
var noTranscriptGrace = 2 * time.Minute

// missingTranscripts holds, per session, when the node first saw it as a live Claude that worked with no transcript.
type missingTranscripts struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// observe notes whether session id is seen now as a live Claude that worked with no transcript found (missing), and
// returns since when it has been (zero when it is not). missing false forgets it: its file turned up, or it rests.
func (t *missingTranscripts) observe(id string, missing bool, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !missing {
		delete(t.m, id)
		return time.Time{}
	}
	if since, ok := t.m[id]; ok {
		return since
	}
	if t.m == nil {
		t.m = map[string]time.Time{}
	}
	t.m[id] = now
	return now
}

// keepOnly forgets the sessions live does not hold: their agents are gone.
func (t *missingTranscripts) keepOnly(live func(id string) bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.m {
		if !live(id) {
			delete(t.m, id)
		}
	}
}

// claudeWorked says a live Claude's status shows it took a message: working on it, or done with a turn.
func claudeWorked(agent, status string) bool {
	return agent == "claude" && (status == proto.StatusWorking || status == proto.StatusDone)
}

// transcriptOverdue says session id is a live Claude that has worked for noTranscriptGrace with no transcript the node
// can find. Called where its transcript was not found, it goes by its host's status: with no transcript there is no
// more to tell it by (liveStatus would look for the file again, and read the terminal).
func (n *Node) transcriptOverdue(id string) bool {
	a, live := n.panes.View().AgentOK(id)
	if !live {
		return false
	}
	now := time.Now()
	since := n.missingTranscripts.observe(id, claudeWorked(a.Agent, a.AgentStatus), now)
	return !since.IsZero() && now.Sub(since) >= noTranscriptGrace
}
