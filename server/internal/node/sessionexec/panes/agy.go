package panes

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

const agyToolLanded = "PostToolUse"

// AgyReportGrace is how long a report may wait for its pane to show up in a host's list: the hook can be quicker than the
// refresh that lists the pane.
const AgyReportGrace = 15 * time.Second

// AgyRow is one row of an Antigravity pane and the conversation its host names for it, "" for none. Which rows these are
// and what they name is Antigravity's to say: the book is given them. Persona's own hooks report too (AgyReport).
type AgyRow struct{ pane, conversation string }

// NewAgyRow is the row of pane, for which its host names conversation.
func NewAgyRow(pane, conversation string) AgyRow {
	return AgyRow{pane: pane, conversation: conversation}
}

// AgyPair is the conversation the host names for a pane and the one its hook reported last, "" for none.
type AgyPair struct{ herdr, hook string }

// NewAgyPair is the pair of the two reporters.
func NewAgyPair(herdr, hook string) AgyPair { return AgyPair{herdr: herdr, hook: hook} }

// Herdr is the conversation the host names.
func (p AgyPair) Herdr() string { return p.herdr }

// Hook is the conversation the hook reported.
func (p AgyPair) Hook() string { return p.hook }

// AgyBinding is the conversation last accepted for a pane, never a built-in subagent's. The zero value is none.
type AgyBinding struct {
	conversation string
	verified     bool
	verifiedFor  AgyPair // the reports that led to it, so the same pair is not looked up on disk again (#32816)
}

// NewAgyBinding is the binding a look at the pane's reports came to.
func NewAgyBinding(conversation string, verified bool, verifiedFor AgyPair) AgyBinding {
	return AgyBinding{conversation: conversation, verified: verified, verifiedFor: verifiedFor}
}

// Conversation is the accepted conversation, "" for none.
func (b AgyBinding) Conversation() string { return b.conversation }

// Verified says that the conversation's transcript confirmed it.
func (b AgyBinding) Verified() bool { return b.verified }

// VerifiedFor is the pair of reports that led to it.
func (b AgyBinding) VerifiedFor() AgyPair { return b.verifiedFor }

// AgyReport is what a pane's last hook said. It is comparable: an equal one means nothing was reported since. The zero
// value is no report.
type AgyReport struct {
	conversation, path, event string
	at                        time.Time
	promptDigest              string
	invocationSteps           int
	settled                   bool
	// toolReports counts this conversation's PostToolUse reports: each is a step that just landed, and the list is
	// rebuilt so the row's activity follows it without any polling of the node's own (#26900).
	toolReports  int
	loopbackAddr string
	pid          int
}

// NewAgyReport is one hook's report of the conversation in its pane, at the time the node took it.
func NewAgyReport(conversation, path, event string, at time.Time) AgyReport {
	return AgyReport{conversation: conversation, path: path, event: event, at: at}
}

// WithTurn adds which prompt the turn answers, how many steps it had taken and whether it has settled.
func (r AgyReport) WithTurn(promptDigest string, invocationSteps int, settled bool) AgyReport {
	r.promptDigest, r.invocationSteps, r.settled = promptDigest, invocationSteps, settled
	return r
}

// WithProcess adds where the reporting process listens and its pid.
func (r AgyReport) WithProcess(loopbackAddr string, pid int) AgyReport {
	r.loopbackAddr, r.pid = loopbackAddr, pid
	return r
}

// Conversation is the reported conversation.
func (r AgyReport) Conversation() string { return r.conversation }

// Event is the hook event the report stands at.
func (r AgyReport) Event() string { return r.event }

// At is when the node took the report.
func (r AgyReport) At() time.Time { return r.at }

// PromptDigest names the prompt the turn answers.
func (r AgyReport) PromptDigest() string { return r.promptDigest }

// InvocationSteps is how many steps the invocation had taken.
func (r AgyReport) InvocationSteps() int { return r.invocationSteps }

// Settled says that the turn is over.
func (r AgyReport) Settled() bool { return r.settled }

// Process is where the reporting process listens and its pid, "" and 0 when it did not say.
func (r AgyReport) Process() (loopbackAddr string, pid int) { return r.loopbackAddr, r.pid }

// after is what the pane's report becomes when r comes in after prev. A tool that lands keeps the turn as it was.
func (r AgyReport) after(prev AgyReport) AgyReport {
	next, same := r, r.conversation == prev.conversation
	next.invocationSteps, next.settled = 0, false
	if same {
		next.loopbackAddr, next.pid = prev.loopbackAddr, prev.pid
	}
	if r.loopbackAddr != "" {
		next.loopbackAddr = r.loopbackAddr
	}
	if r.pid > 0 {
		next.pid = r.pid
	} else if !same {
		next.pid = 0
	}
	switch {
	case r.event == agyToolLanded && same:
		next.path, next.event, next.promptDigest = prev.path, prev.event, prev.promptDigest
		next.invocationSteps, next.settled = prev.invocationSteps, prev.settled
		next.toolReports = prev.toolReports + 1
	case r.event == "PreInvocation":
		next.invocationSteps = r.invocationSteps
	case same && r.promptDigest != "" && r.promptDigest == prev.promptDigest:
		// Stop carries no step count. Keep the current invocation's position so a later repetition of the same
		// prompt cannot inherit this completion.
		next.invocationSteps, next.settled = prev.invocationSteps, r.settled
		next.toolReports = prev.toolReports
	}
	return next
}

// shows says whether a session list built from next differs from one built from r.
func (r AgyReport) shows(next AgyReport) bool {
	next.path, next.at, next.loopbackAddr, next.pid = r.path, r.at, r.loopbackAddr, r.pid
	return r != next
}

// AgyReport is what the hook of pane said last.
func (s *state) AgyReport(pane string) AgyReport { return s.agyReports[pane] }

// AgyReports goes through the panes whose hook has reported.
func (s *state) AgyReports() iter.Seq2[string, AgyReport] { return maps.All(s.agyReports) }

// AgyBound is the conversation last accepted for pane.
func (s *state) AgyBound(pane string) AgyBinding { return s.agyBound[pane] }

// AgyJudged is what a hook's report was judged against, on disk and without the lock.
type AgyJudged struct {
	seen    string
	checked map[string]bool
}

// NewAgyJudged is a judgement against the pane's report of the conversation seen, once the report was found to be of none
// of checked, the conversations left behind in the pane, nor of a subagent of theirs.
func NewAgyJudged(seen string, checked map[string]bool) AgyJudged {
	return AgyJudged{seen: seen, checked: checked}
}

// agyHolds says whether nothing the judgement rests on has changed.
func (s *state) agyHolds(pane string, judged AgyJudged) bool {
	for conversation := range s.agyCleared[pane] {
		if !judged.checked[conversation] {
			return false
		}
	}
	return s.agyReports[pane].conversation == judged.seen
}

// NoteAgyReport takes the report r of pane's hook. When the judgement does not hold any more nothing changes and ok is
// false: it has to be made again. changed says whether a session list would show the difference.
func (b *PaneBook) NoteAgyReport(pane string, judged AgyJudged, r AgyReport) (changed, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.view().agyHolds(pane, judged) {
		return false, false
	}
	s := b.edit()
	prev := s.agyReports[pane]
	next := r.after(prev)
	s.agyReports = with(s.agyReports, pane, next)
	return prev.shows(next), true
}

// SeedAgyParent puts pane in parent, the conversation whose subagent r came from. ok is as NoteAgyReport has it.
func (b *PaneBook) SeedAgyParent(pane string, judged AgyJudged, parent string, r AgyReport) (ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.view().agyHolds(pane, judged) {
		return false
	}
	s := b.edit()
	prev := s.agyReports[pane]
	next := AgyReport{conversation: parent, event: agyToolLanded, at: r.at, loopbackAddr: cmp.Or(r.loopbackAddr, prev.loopbackAddr), pid: prev.pid}
	if r.pid > 0 {
		next.pid = r.pid
	}
	s.agyReports = with(s.agyReports, pane, next)
	return true
}

// AgyCleared says whether a clear of the session in pane left conversation behind.
func (s *state) AgyCleared(pane, conversation string) bool {
	return conversation != "" && s.agyCleared[pane][conversation]
}

// AgyClearedSet is a copy of the conversations left behind in pane, nil for none.
func (s *state) AgyClearedSet(pane string) map[string]bool { return maps.Clone(s.agyCleared[pane]) }

// AgyClearedIn goes through the panes where conversation was left behind.
func (s *state) AgyClearedIn(conversation string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for pane, set := range s.agyCleared {
			if set[conversation] && !yield(pane) {
				return
			}
		}
	}
}

// AgyClearedPanes goes through the panes where a conversation was left behind.
func (s *state) AgyClearedPanes() iter.Seq[string] { return maps.Keys(s.agyCleared) }

func (s *state) clearAgy(pane, conversation string) bool {
	if pane == "" || conversation == "" || s.agyCleared[pane][conversation] {
		return false
	}
	s.agyCleared = with(s.agyCleared, pane, with(s.agyCleared[pane], conversation, true))
	return true
}

// UnclearAgy lets pane run conversations again: a resume of them there is meant.
func (b *PaneBook) UnclearAgy(pane string, conversations ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	for _, conversation := range conversations {
		s.unclearAgy(pane, conversation)
	}
}

func (s *state) unclearAgy(pane, conversation string) {
	set := withoutKey(s.agyCleared[pane], conversation)
	if len(set) == 0 {
		s.agyCleared = withoutKey(s.agyCleared, pane)
		return
	}
	s.agyCleared = with(s.agyCleared, pane, set)
}

// ClearAgyPane is ClearPane for an Antigravity pane, whose conversation is not its session's id. It leaves behind every
// conversation known of the pane too: those in known, the hook's and what the hosts still report. It returns the ones
// that were not left behind before, for a clear that fails to take back (UnclearAgy).
func (b *PaneBook) ClearAgyPane(grants GrantStore, pane, session string, known ...string) (added []string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.clearPane(grants, pane, session)
	known = append(slices.Clone(known), s.agyReports[pane].conversation)
	known = slices.AppendSeq(known, s.AgyRawForPane(pane))
	for _, rows := range s.hostAgy {
		for _, row := range rows {
			if row.pane == pane {
				known = append(known, row.conversation)
			}
		}
	}
	for _, conversation := range known {
		if s.clearAgy(pane, conversation) {
			added = append(added, conversation)
		}
	}
	s.agyReports, s.agyBound = withoutKey(s.agyReports, pane), withoutKey(s.agyBound, pane)
	return added
}

// AgyReported is the pair of conversations reported for row, without those its pane left behind.
func (s *state) AgyReported(row AgyRow) AgyPair {
	return AgyPair{herdr: s.agyKept(row.pane, row.conversation), hook: s.agyKept(row.pane, s.agyReports[row.pane].conversation)}
}

func (s *state) agyKept(pane, conversation string) string {
	if s.AgyCleared(pane, conversation) {
		return ""
	}
	return conversation
}

// Agreed is the conversation of the pair, "" when both speak and differ: nothing is known then.
func (p AgyPair) Agreed() string {
	if p.herdr != "" && p.hook != "" && p.herdr != p.hook {
		return ""
	}
	return cmp.Or(p.herdr, p.hook)
}

// Names says whether either reporter names conversation.
func (p AgyPair) Names(conversation string) bool {
	return p.herdr == conversation || p.hook == conversation
}

// AgyClaimedElsewhere says whether another pane than pane is reported in conversation. Two reports of one pane that
// differ both count: neither conversation is given out while its owner is contested.
func (s *state) AgyClaimedElsewhere(pane, conversation string) bool {
	for _, rows := range s.hostAgy {
		for _, row := range rows {
			if row.pane != pane && s.AgyReported(row).Names(conversation) {
				return true
			}
		}
	}
	return false
}

// AgyReportsOf is the pair reported for pane, whose live row is id. ok is false without a report, when the hosts do not
// list the pane exactly once with this very pair, and when another pane is reported in either conversation.
func (s *state) AgyReportsOf(id, pane string) (pair AgyPair, ok bool) {
	row, ok := s.agyLive[id]
	if !ok || row.pane != pane {
		return AgyPair{}, false
	}
	pair = s.AgyReported(row)
	if pair == (AgyPair{}) {
		return AgyPair{}, false
	}
	listed, alike := 0, 0
	for _, rows := range s.hostRows {
		for _, a := range rows {
			if a.PaneID == pane {
				listed++
			}
		}
	}
	for _, rows := range s.hostAgy {
		for _, raw := range rows {
			if raw.pane == pane && s.AgyReported(raw) == pair {
				alike++
			}
		}
	}
	if listed != 1 || alike != 1 || pair.herdr != "" && s.AgyClaimedElsewhere(pane, pair.herdr) ||
		pair.hook != "" && s.AgyClaimedElsewhere(pane, pair.hook) {
		return AgyPair{}, false
	}
	return pair, true
}

// AgyLook is what the book has of an Antigravity pane at one moment. Which conversation the reports mean is looked up on
// disk, without the lock, and SettleAgy then takes the answer only if the look still holds.
type AgyLook struct {
	pair    AgyPair
	bound   AgyBinding
	cleared map[string]bool
}

// Pair is the reports to look up.
func (l AgyLook) Pair() AgyPair { return l.pair }

// Bound is the conversation accepted before, none when another pane has it by now.
func (l AgyLook) Bound() AgyBinding { return l.bound }

// Cleared are the conversations left behind in the pane. The reader does not change it.
func (l AgyLook) Cleared() map[string]bool { return l.cleared }

// LookAgy is the look at pane, whose live row is id. Without usable reports the pane's binding ends and ok is false.
// known is the conversation when the binding already answers for these reports.
func (b *PaneBook) LookAgy(id, pane string) (look AgyLook, known string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	pair, ok := now.AgyReportsOf(id, pane)
	bound := now.agyBound[pane]
	if bound != (AgyBinding{}) && (!ok || now.AgyClaimedElsewhere(pane, bound.conversation)) {
		bound = AgyBinding{}
		b.edit().bindAgy(pane, bound)
	}
	if !ok {
		return AgyLook{}, "", false
	}
	if bound.verified && bound.conversation != "" && !now.AgyCleared(pane, bound.conversation) &&
		(bound.verifiedFor == pair || pair.only(bound.conversation)) {
		known = bound.conversation
	}
	return AgyLook{pair: pair, bound: bound, cleared: now.AgyClearedSet(pane)}, known, true
}

// bindAgy has pane bound to bound, the zero value for none.
func (s *state) bindAgy(pane string, bound AgyBinding) {
	if bound == (AgyBinding{}) {
		s.agyBound = withoutKey(s.agyBound, pane)
		return
	}
	s.agyBound = with(s.agyBound, pane, bound)
}

// only says that no reporter names another conversation than this one.
func (p AgyPair) only(conversation string) bool {
	return (p.herdr == "" || p.herdr == conversation) && (p.hook == "" || p.hook == conversation)
}

// AgySettled is how SettleAgy ended.
type AgySettled struct{ v uint8 }

var (
	AgyStale     = AgySettled{0} // the look does not hold any more: look again
	AgyLeft      = AgySettled{1} // the conversation was left behind in the pane, whose binding ended
	AgyContested = AgySettled{2} // the conversation is another pane's, and this one's binding ended
	AgyTaken     = AgySettled{3} // next is the pane's binding, or it has none when next names no conversation
)

// SettleAgy makes next the binding of pane, as look led to it. A conversation cleared since makes the look stale, for
// next may be a subagent of it.
func (b *PaneBook) SettleAgy(id, pane string, look AgyLook, next AgyBinding) AgySettled {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	if pair, ok := now.AgyReportsOf(id, pane); !ok || pair != look.pair {
		return AgyStale
	}
	if now.AgyCleared(pane, next.conversation) {
		b.edit().bindAgy(pane, AgyBinding{})
		return AgyLeft
	}
	if next.conversation == "" {
		b.edit().bindAgy(pane, AgyBinding{})
		return AgyTaken
	}
	for conversation := range now.agyCleared[pane] {
		if !look.cleared[conversation] {
			return AgyStale
		}
	}
	if now.AgyClaimedElsewhere(pane, next.conversation) {
		b.edit().bindAgy(pane, AgyBinding{})
		return AgyContested
	}
	b.edit().bindAgy(pane, next)
	return AgyTaken
}

// AgyScan is what a scan knows of the Antigravity panes besides its plan's rows.
type AgyScan struct {
	rows       map[string]AgyRow
	own        map[string]bool
	heard      map[string]bool
	restarting map[string]bool
	at         time.Time
}

// NewAgyScan is the scan at the time at. rows are the live rows that are Antigravity's, by session id; own are the panes
// listed under the pane's own row, heard the hosts that answered the scan (nil: every host), and restarting says of each
// pane with a conversation left behind whether its agent is being started again right now.
func NewAgyScan(rows map[string]AgyRow, own, heard, restarting map[string]bool, at time.Time) AgyScan {
	return AgyScan{rows: rows, own: own, heard: heard, restarting: restarting, at: at}
}

// sweepAgy takes the scan's rows and ends what the panes of rows do not bear out any more.
func (s *state) sweepAgy(rows map[string]host.Agent, scan AgyScan) {
	s.agyLive = scan.rows
	if len(s.agyBound)+len(s.agyReports)+len(s.agyCleared) == 0 {
		return
	}
	listed, byPane := make(map[string]bool, len(rows)), make(map[string]AgyRow, len(scan.rows))
	for _, a := range rows {
		listed[a.PaneID] = true
	}
	for _, row := range scan.rows {
		byPane[row.pane] = row
	}
	another := func(pane string) bool { _, agy := byPane[pane]; return listed[pane] && !agy } // another agent runs there
	s.agyBound = without(s.agyBound, func(pane string, _ AgyBinding) bool { return !scan.own[pane] })
	s.agyReports = without(s.agyReports, func(pane string, r AgyReport) bool { // its agent is gone, or no host lists it any more
		return another(pane) || !listed[pane] && scan.at.Sub(r.at) > AgyReportGrace
	})
	for pane, cleared := range s.agyCleared {
		if scan.heard != nil && !scan.heard[host.ParsePane(pane).Kind] {
			continue
		}
		switch bound := s.agyBound[pane].conversation; {
		case another(pane):
			s.agyCleared = withoutKey(s.agyCleared, pane)
			continue
		case listed[pane] && (bound == "" || cleared[bound]):
			continue // the fresh conversation is not known yet
		}
		if restarting, judged := scan.restarting[pane]; !listed[pane] && (restarting || !judged) {
			continue // left behind for the agent that is starting there, or since the scan looked
		}
		for conversation := range cleared {
			if byPane[pane].conversation != conversation && !s.agyStillReported(pane, conversation) {
				s.unclearAgy(pane, conversation)
			}
		}
	}
}

// agyStillReported says whether the hook or a host still names conversation for pane, cleared or not.
func (s *state) agyStillReported(pane, conversation string) bool {
	if s.agyReports[pane].conversation == conversation {
		return true
	}
	for raw := range s.AgyRawForPane(pane) {
		if raw == conversation {
			return true
		}
	}
	for _, rows := range s.hostAgy {
		if slices.Contains(rows, AgyRow{pane: pane, conversation: conversation}) {
			return true
		}
	}
	return false
}

// removeAgyKinds ends the conversations left behind in the panes of kinds.
func (s *state) removeAgyKinds(kinds []string) {
	s.agyCleared = without(s.agyCleared, func(pane string, _ map[string]bool) bool {
		return slices.Contains(kinds, host.ParsePane(pane).Kind)
	})
}
