package assistant

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/suggestnext"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) heldBy(ctx context.Context, machine, session string) *proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	return channelpace.HeldByInteraction(res.Interactions, machine, session, s.releasedCard)
}

func (s *Service) releasedCard(ix proto.Interaction) bool {
	v, _ := s.fleet.cards.View(ix.ID)
	return ix.Kind == proto.IxPermission && (v.PreparedWaiting() || v.PreparedTerminal())
}

func (s *Service) pendingIDs(ctx context.Context) map[string]time.Time {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		return nil
	}
	return channelpace.PendingInteractionTimes(res.Interactions)
}

// checkChannelRun answers a run whose turn ended (channel.Run.Check and Decide), reporting when the current turn may need a mirror.
func (s *Service) checkChannelRun(id string) (mayMirror bool) {
	r, prog := s.channelRunByID(id)
	if r == nil || prog == nil {
		return
	}
	if !prog.checking.TryLock() {
		return // another check is on it
	}
	defer prog.checking.Unlock()
	c := &s.chans
	c.mu.Lock()
	recalled, head, started, now := r.Recalled, r.Head, r.Started, c.clock()
	msgIDs := slices.Clone(r.MsgIDs)
	c.mu.Unlock()
	if recalled { // its end did not go out when it was recalled (recallChannelRun): tried again
		s.finishChannelRun(r, recalledResult())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if len(msgIDs) > 0 && !head {
		waiting, allFailed, failedErr := s.keptMessages().RunMessageStatus(ctx, r.SessionID, msgIDs)
		if handled, res := channelpace.KeptCheckDecision(waiting, allFailed, failedErr, started, now, s.botLang(ctx)); handled {
			if res != nil {
				s.finishChannelRun(r, res)
				return
			}
			c.mu.Lock()
			prog.unsettled = time.Time{}
			c.mu.Unlock()
			return true
		}
	}
	sess, exists, err := s.sessionNow(ctx, r.MachineID, r.SessionID)
	if err != nil {
		return // the hub could not be asked: next tick
	}
	look := channel.Look{Exists: exists, Working: channel.Working(sess), Offline: sess.Status == proto.StatusOffline, Background: channel.Background(sess),
		Lang: s.botLang(ctx)}
	if !exists {
		d, _, _ := s.deviceKnown(ctx, r.MachineID)
		look.Online = d.Online
	} else if !look.Working {
		held := s.heldBy(ctx, r.MachineID, r.SessionID)
		look.Waiting = sess.Status == proto.StatusBlocked || held != nil || s.transientRetryPending(ctx, r.MachineID, sess)
		look.Failed = !look.Waiting && func() bool { e, _ := turnError(sess); return e != "" }()
		if held != nil && prog.heldBy != held.ID { // said once per card, not on every tick
			prog.heldBy = held.ID
			s.logf("channels: %s: held by card %s (%s, raised %s ago)", r.ID, held.ID, held.ToolName, c.clock().Sub(held.CreatedAt).Round(time.Second))
		}
	}
	c.mu.Lock()
	look.Now = c.clock()
	step := r.Check(look)
	c.mem.Relate(r, c.st.Runs)
	snap := *r
	snap.MsgIDs = slices.Clone(r.MsgIDs)
	turnWait := prog.turnWait && c.mem.AskOutstanding(r, c.st.Runs)
	c.mu.Unlock()
	// Another turn can own the session's busy or blocked state, even at
	// the deadline. Check the original request before closing its watch.
	named := len(snap.MsgIDs) > 0 && !snap.Head && !snap.Asked() && !snap.Held
	if snap.ReceiptPending || named && step.Do == channel.Finish && step.End == channel.EndGaveUp {
		s.checkChannelReceipt(ctx, r, prog, snap, look, step)
		return true
	}
	switch step.Do {
	case channel.Wait:
		c.mu.Lock()
		prog.unsettled = time.Time{} // working or waiting again: a later read of its end settles afresh
		c.mu.Unlock()
		return
	case channel.Finish:
		if step.End == channel.EndGone {
			// The run ends without reading the conversation: its answer never goes out. Said in the log, so a conversation
			// its node does not list can be told from one that was really closed.
			s.logf("channels: %s: %s/%s is not listed while its machine is online, %s after it was asked: ending the run (%d messages) as gone",
				snap.ID, snap.MachineID, snap.SessionID, look.Now.Sub(snap.WaitFrom()).Round(time.Second), max(len(snap.MsgIDs), 1))
		}
		s.finishChannelRun(r, &channel.Result{Note: step.Note, Quiet: step.Note == "", End: step.End})
		return
	}
	if turnWait {
		return // it asks for its answer once the other run has got its own
	}
	// The end was not seen, or the message was not there last time: look now and then, not every second.
	c.mu.Lock()
	if (!snap.Seen || prog.notFound) && look.Now.Sub(prog.checked) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	prog.checked = look.Now
	c.mu.Unlock()
	rd, err := s.transcript(&snap).ReadTurn(ctx, &snap)
	if err != nil {
		s.logf("channels: read the answer: %v", err)
		return // next tick
	}
	c.mu.Lock()
	prog.notFound = !rd.Found
	located := prog.from != 0
	c.mu.Unlock()
	if !rd.Found {
		if snap.Queued(look.Now) && !(located && look.Failed) {
			return
		}
		if named {
			// A native worker may still consume an accepted prompt after the live
			// input disappears. Keep its route and original deadline across restarts.
			c.mu.Lock()
			if c.live[id] == prog && !r.Recalled {
				r.ReceiptPending = true
				mayMirror = true
				prog.live, prog.updated = "", time.Time{}
				s.saveChannelStateLocked()
			}
			c.mu.Unlock()
			if mayMirror {
				s.channelsChanged()
			}
			s.logf("channels: %s: result unconfirmed (input seen=%v, session failed=%v); watching original message IDs", id, located, look.Failed)
			return
		}
		s.finishChannelRun(r, &channel.Result{Note: i18n.T(look.Lang, "assistant-channels_runs.not_delivered"), End: channel.EndGaveUp})
		return
	}
	if rd.Stopped == "" && !look.Working {
		rd.Stopped = channel.StopReason(fleetview.TurnErrorText(look.Lang, sess.TurnError)) // a Codex turn the model service failed writes no line of it
	}
	if rd.InFlight && !look.Working && !prog.inFlightNoted { // the row contradicts the transcript: say which, once (#31323)
		prog.inFlightNoted = true
		s.logf("channels: %s: session %s status=%s starting=%v compacting=%v offline=%v exists=%v (seen working=%v) while its transcript ends in a tool call; waiting", r.ID, r.SessionID, sess.Status, sess.Starting, sess.Compaction.Running(), look.Offline, look.Exists, snap.Seen)
	}
	res := snap.Decide(rd, look)
	if res == nil {
		c.mu.Lock()
		prog.unsettled = time.Time{} // still waiting: a settle mark from before the wait must not end the turn early
		c.mu.Unlock()
		return
	}
	if res.Note != "" && channel.Placeholder(res.Answer) {
		res.Answer = "" // the note (its background work goes on) without the placeholder
	}
	if res.Mixed && strings.TrimSpace(res.Answer) != "" && !channel.Placeholder(res.Answer) {
		c.mu.Lock()
		settle, queued, ask := c.mem.SharedTurn(&snap, c.st.Runs, rd, res, look, &prog.unsettled)
		prog.turnWait = queued
		if settle {
			prog.checked = time.Time{}
		} else {
			prog.steps, prog.items = nil, nil // its process is not this run's to show either
		}
		c.mu.Unlock()
		if settle || queued || ask && s.askAgain(ctx, r, prog, rd) {
			return
		}
		s.logf("channels: %s: the turn's words speak to other destinations too; they are not sent", r.ID)
		return s.finishChannelRun(r, res)
	}
	if !res.Quiet && res.Note == "" && res.End == "" {
		empty := strings.TrimSpace(res.Answer) == "" || channel.Placeholder(res.Answer)
		// The node can say the turn is over just before its last words are in: a wordless end is re-read for a few seconds.
		c.mu.Lock()
		unsure := !rd.Words || empty
		settling := channelpace.Settling(unsure, look.Now, &prog.unsettled)
		if unsure {
			prog.checked = time.Time{}
		}
		c.mu.Unlock()
		if settling {
			return
		}
		if empty && res.Stopped == "" {
			c.mu.Lock()
			wait := !snap.Asked() && !c.mem.ClaimAsk(r, c.st.Runs)
			prog.turnWait = wait
			c.mu.Unlock()
			if wait || !snap.Asked() && s.askAgain(ctx, r, prog, rd) {
				return
			}
			s.logf("channels: %s: no answer this turn (placeholder=%v)", r.ID, channel.Placeholder(res.Answer))
			res.MarkNoAnswer(look.Lang)
		}
	}
	return s.finishChannelRun(r, res)
}

// checkChannelReceipt only reads. It cannot ask for another turn, pick up
// unrelated background work, or use the latest session error as this turn's.
func (s *Service) checkChannelReceipt(ctx context.Context, r *channel.Run, prog *chanLive, snap channel.Run, look channel.Look, step channel.Step) {
	c := &s.chans
	c.mu.Lock()
	if step.Do != channel.Finish && look.Now.Sub(prog.checked) < 10*time.Second {
		c.mu.Unlock()
		return
	}
	prog.checked = look.Now
	c.mu.Unlock()

	result, err := channel.ReadReceipt(ctx, s.transcript(&snap), snap, look, step)
	if err != nil {
		s.logf("channels: %s: read pending receipt: %v", snap.ID, err)
	}
	if result != nil {
		c.mu.Lock()
		c.mem.CloseReplied(r, result)
		c.mu.Unlock()
		s.finishChannelRun(r, result)
	}
}

// askAgain asks a turn that ended without an answer, or with one for several destinations (rd.Mixed), for one, once;
// false when not sent (a coding agent's conversation). The caller claimed the ask (ClaimAsk); it is released here.
func (s *Service) askAgain(ctx context.Context, r *channel.Run, prog *chanLive, rd channel.Reading) bool {
	c := &s.chans
	defer c.mem.ReleaseAsk(r, &c.mu)
	if r.TargetKind == channel.TargetAgent {
		return false
	}
	locale := s.hello(ctx).Locale
	name := r.Channel
	if r.Channel == channel.Feishu {
		name = i18n.T(i18n.Lang(locale), "assistant-channels_runs.feishu")
	} else if v, ok := s.pluginChannel(ctx, r.Channel); ok && v.Name != "" {
		name = v.Name
	}
	text := prompts.RenderChannelAnswerAgain(prompts.ChannelAnswerAgain{Name: name, Language: answerLanguage(locale), Mixed: rd.Mixed, Requests: rd.Requests})
	_, body, _ := strings.Cut(text, "\n") // the first line is the context tag
	id := channel.ClientMsgID(r.Channel, r.ID+"-again")
	// The manager's own words, not the owner's: they preempt no background round (owner_preempt.go).
	params := map[string]any{"session_id": r.SessionID, "text": text, "client_msg_id": id}
	if r.Ext["public"] == "1" {
		params["public"] = true
	}
	p, err := s.messageParams(ctx, SendParams{MachineID: r.MachineID, SessionID: r.SessionID, Params: params}, false)
	if err == nil {
		err = s.sendOnce(ctx, r.MachineID, p)
	}
	if err != nil {
		s.logf("channels: %s: no answer this turn; asking again failed: %v", r.ID, err)
		return false
	}
	s.logf("channels: %s: no answer this turn; asked the conversation again", r.ID)
	c.mu.Lock()
	c.mem.NoteRequests(r, c.clock())
	r.AskAgainIn(rd.Last, rd.History, rd.Rescanned, id, channel.Probe(body), c.clock().UTC())
	if rd.Mixed {
		prog.nextTurn() // the new turn is this run's own to show
	} else if prog.shared { // so is this one, after what the run showed of its turn before it was shared
		prog.from, prog.upTo, prog.shared = 0, 0, false
	}
	prog.live, prog.queued = "", false
	prog.unsettled, prog.checked, prog.notFound = time.Time{}, time.Time{}, false
	s.saveChannelStateLocked()
	c.mu.Unlock()
	return true
}

func (s *Service) transcript(r *channel.Run) channelpace.Transcript {
	return channelpace.NewTranscript(s.call, r.MachineID, r.SessionID)
}

func (s *Service) suggestNext() *suggestnext.Component {
	if c := s.nextSug.Load(); c != nil {
		return c
	}
	s.nextSug.CompareAndSwap(nil, assembly.NewSuggestNext(s, assembly.SuggestNextPorts{
		DeliveryCloseout: closeout.DeliveryBlock,
		FullItem: func(ctx context.Context, machine, sid, id string) (proto.Item, error) {
			return channelpace.NewTranscript(s.call, machine, sid).Full(ctx, id)
		},
		LastTurn: func(items []proto.Item) []proto.Item { _, last := splitLastTurn(items); return last },
		Models:   s.models,
		NextSuggestionsOn: func(ctx context.Context) bool {
			v := s.settings(ctx).NextSuggestions
			return v != nil && *v
		},
		PublishSessions: s.publishSessions,
		SessionWatched: func(machine, sid string) bool {
			return s.devs != nil && s.devs.Watched(machine, sid)
		},
		TurnFailed: func(sess proto.Session) bool { text, _ := latestTurnError(sess); return text != "" },
	}))
	return s.nextSug.Load()
}

// finishChannelRun sends a run's answer and ends it, or — held — keeps it for the turn its background work starts.
// A sink that can't be reached now is tried again on the next look (channelAnswerTries), with the same refs. Giving
// up, an end that sends nothing, and an answer whose run is over or has no live progress are logged.
func (s *Service) finishChannelRun(r *channel.Run, res *channel.Result) (unrelated bool) {
	c := &s.chans
	c.mu.Lock()
	prog := c.live[r.ID]
	if prog != nil {
		// Its answer is about to go out, so a later message must not fold this run in. It is marked before waiting
		// for prog.mu: a progress update may hold that lock for a while; marked after it, a message that came in
		// that time folded this run in and the same answer went out twice.
		c.mem.SetAnswering(r.ID, true)
	}
	c.mu.Unlock()
	if prog == nil {
		if res != nil && res.Answer != "" { // its progress is gone (a restart, or it ended just now): said, not silent (#31323)
			s.logf("channels: %s: the run has no live progress; its answer (%d bytes) is not sent", r.ID, len(res.Answer))
		}
		return
	}
	defer func() {
		c.mu.Lock()
		c.mem.SetAnswering(r.ID, false)
		c.mu.Unlock()
	}()
	prog.mu.Lock()
	defer prog.mu.Unlock()
	if prog.finished {
		if res != nil && res.Answer != "" {
			s.logf("channels: %s: the run had already ended; its answer (%d bytes) is not sent", r.ID, len(res.Answer))
		}
		return
	}
	c.mu.Lock()
	if r.Recalled {
		res = recalledResult() // an answer read just before the recall does not go out
	}
	now := c.clock()
	took := now.Sub(r.WaitFrom())
	snap := *r
	snap.Ext = cloneExt(r.Ext)
	snap.Folded = slices.Clone(r.Folded)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sink, err := s.sinkFor(ctx, r.Channel)
	if err == nil && sink == nil {
		err = errNoChannel // not listed now: uninstalled, or between two starts of its extension. Not dropped unsaid.
	}
	if err != nil {
		if s.answerAgain(prog, now) {
			s.logf("channels: %s: where to answer: %v; trying again", r.ID, err)
			return
		}
		s.logf("channels: %s: where to answer: %v; giving up on it: its answer (%d bytes) is not sent", r.ID, err, len(res.Answer))
	}
	if sink != nil {
		quiet := res.Quiet || strings.TrimSpace(res.Answer) == "" && res.Note == "" && snap.Held
		answer := res.Answer
		if strings.TrimSpace(answer) == "" && res.Note == "" && !quiet {
			answer = channelpace.EmptyAnswer(s.botLang(ctx), res.Stopped)
		}
		if err := sink.answer(ctx, &snap, answer, res.Note, took, !res.Held, quiet, res.End); err != nil {
			if s.answerAgain(prog, now) {
				s.logf("channels: %s: the answer did not go out: %v; trying again", r.ID, err)
				return
			}
			s.logf("channels: %s: the answer did not go out: %v; giving up on it", r.ID, err)
		}
	}
	c.mu.Lock()
	prog.failing = time.Time{}
	if res.Held {
		r.HoldIn(res.Last, res.History, res.Rescanned, now.UTC())
		prog.unsettled = time.Time{}
		delete(r.Ext, "card") // the next turn gets its own progress message
		for _, k := range []string{"cot", "cot_msg", "cot_para", "cot_calls", "cot_done", "cot_off", "cot_answer"} {
			delete(r.Ext, k) // the next turn gets its own agent message (and asks for one again)
		}
		prog.nextTurn()
		if n, ok := prog.sink.(interface{ NextTurn() }); ok {
			n.NextTurn() // the sink's agent message of the turn goes with it
		}
	} else {
		c.mem.NoteRequests(r, now)
		prog.finished = true
		delete(c.live, r.ID)
		c.st.Runs = slices.DeleteFunc(c.st.Runs, func(o *channel.Run) bool { return o == r })
		if r.MarksAnswered(res) {
			c.mem.MarkAnswered(r.MachineID, r.SessionID, now)
		}
	}
	others := channel.ActiveAnswers(c.st.Runs, r.Channel) > 0
	s.saveChannelStateLocked()
	c.mu.Unlock()
	if res.Held {
		return
	}
	if res.End == channel.EndUnrelated {
		s.logf("channels: %s: an ordinary user turn took over the conversation it waited on: ended with nothing more sent", r.ID)
	}
	close(prog.done)
	if id := r.Ext["clarify"]; id != "" {
		clarifyFlow.ChannelEnded(resolvePortFor(s), id, r.ID)
	}
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok && !others {
		ts.typing(ctx, false)
	}
	return res.End == channel.EndUnrelated
}

// channelAnswerTries is how long an answer that can't be handed over is tried again before the run gives up on it.
var channelAnswerTries = 2 * time.Minute

// answerAgain: the answer failed now; true while it is worth trying again (the first failure starts the clock).
func (s *Service) answerAgain(prog *chanLive, now time.Time) bool {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if prog.failing.IsZero() {
		prog.failing = now
	}
	prog.checked = time.Time{} // the next look reads again at once
	return now.Sub(prog.failing) < channelAnswerTries
}

func cloneExt(m map[string]string) map[string]string { return maps.Clone(m) }

const (
	transientPreTriageCap = channelpace.TransientPreTriageCap
	transientPostSendCap  = channelpace.TransientPostSendCap
)

func (s *Service) channelAnswered(ctx context.Context, machine, session string) bool {
	window := 30*time.Second + time.Duration(s.hello(ctx).DoneDelayMS)*time.Millisecond
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(ctx)
	return channelpace.HasActiveRun(c.st.Runs, machine, session) || c.mem.AnsweredWithin(machine, session, window, c.clock())
}

// transientRetryPending reports whether the mechanical auto-continue loop will still retry sess's failed turn.
// It is the single read-only source of truth shared by checkChannelRun keepalive and mirror suppression.
func (s *Service) transientRetryPending(ctx context.Context, machine string, sess proto.Session) bool {
	if machine == "" {
		machine = sess.MachineID
	}
	if machine == "" || sess.SessionID == "" || !s.triageSwitches(ctx).transientOn() {
		return false
	}
	if sess.Status == proto.StatusWorking || sess.Starting || sess.Status == proto.StatusOffline ||
		sess.Status == proto.StatusBlocked || sess.PendingInteractions > 0 ||
		sess.ReadOnlyReason != "" || sess.HiddenByDirectory() || s.isReviewer(machine, sess.SessionID) {
		return false
	}
	if !turnErrorTransient(sess) && !s.invalidArgumentRecovers(ctx, sess) {
		return false
	}
	k := [2]string{machine, sess.SessionID}
	s.work.mu.Lock()
	s.work.init()
	var (
		entry    db.SessionWork
		hasEntry bool
		tried    triedTurn
		hasTried bool
	)
	if e := s.work.entries[k]; e != nil {
		entry, hasEntry = *e, true
	}
	tried, hasTried = s.work.tried[k]
	sentAt := s.work.sent[k]
	retrying := s.work.retrying[k]
	triaging := s.work.triaging[k]
	s.work.mu.Unlock()

	now := s.chans.clock()
	cfg := s.triageCfg(ctx)

	if hasEntry && sameTurn(sess, entry.TurnAt) {
		if workRetiredForTurn(entry.Work, sess.UpdatedAt) || entry.Work.Deferred {
			return false
		}
		if entry.Work.Phase != proto.WorkBlocked || entry.Work.On != proto.WaitTransient || !entry.Work.ResetsAt.IsZero() {
			return false
		}
		if entry.WakeAt != nil {
			_, _, _, stopped, _, _, _ := s.evalTransientStop(ctx, machine, sess, entry, cfg)
			return !stopped
		}
		// Policy stops keep Max > 0 while a delivered continuation clears Max to 0 (agentdelivery.DeliverWake).
		if entry.Work.Max > 0 {
			return false
		}
		if retrying {
			return true
		}
		if sentAt.IsZero() || sentAt.Before(entry.Work.At) {
			return false
		}
		since := sentAt
		if entry.UpdatedAt.After(since) {
			since = entry.UpdatedAt
		}
		return channelpace.WithinTransientCap(now, since, channelpace.TransientPostSendCap)
	}

	// Pre-triage window: workTurnEnded has not persisted this turn yet (default settleOf = 15s).
	if hasEntry && workRetiredForTurn(entry.Work, sess.UpdatedAt) {
		return false
	}
	if !triaging && hasTried && sameTurn(sess, tried.turn) && !tried.modelFailed {
		return false
	}
	if !channelpace.WithinTransientCap(now, sess.UpdatedAt, channelpace.TransientPreTriageCap) {
		return false
	}
	candidate := db.SessionWork{
		MachineID: machine,
		SessionID: sess.SessionID,
		TurnAt:    sess.UpdatedAt,
		Work:      proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Wait: clip(oneLine(sess.TurnError), 200)},
	}
	if hasEntry {
		carryCounts(&candidate, entry, sess)
	}
	_, _, _, stopped, _, _, _ := s.evalTransientStop(ctx, machine, sess, candidate, cfg)
	return !stopped
}

// channelTurnEnded: a conversation finished a turn (session.turn_ended). Its runs are checked at once; a turn nobody asked
// for in a channel is mirrored to those that sync — not a quiet task's finish (quietTaskTurn, #2396).
func (s *Service) channelTurnEnded(ctx context.Context, machine, session string) {
	if s.meetingHooks().TurnNow(machine, session) {
		return // a meeting's batch: neither a channel's answer nor mirrored (meeting_turns.go)
	}
	if s.meetingHooks().JustMeNow(machine, session) {
		return // a Just me turn: mirrored nowhere (meeting_justme.go)
	}
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(ctx)
	ids, active := channelpace.TurnEndedRuns(c.st.Runs, machine, session, func(id string) {
		if p := c.live[id]; p != nil {
			p.checked = time.Time{}
		}
	})
	c.mu.Unlock()
	// Poll passive receipts too. Only live runs and confirmed current answers own this turn.
	mirror := !active
	for _, id := range ids {
		mirror = s.checkChannelRun(id) || mirror
	}
	if mirror && !s.quietTaskTurn(ctx, machine, session) && !s.channelAnswered(ctx, machine, session) {
		s.feishuMirrorChecked(ctx, machine, session, true)
		s.extensionMirrorChecked(ctx, machine, session, true)
	}
}

// recalledResult is the end of a run whose message the owner recalled: no answer, its progress message closed.
func recalledResult() *channel.Result { return &channel.Result{Quiet: true, End: channel.EndRecalled} }

// recallChannelRun takes a message the owner recalled (ref, the chat app's id; msgID its client_msg_id) out of the
// run answering it (#5248). A run that answers only it ends as EndRecalled with no answer, and once the message is in
// the conversation its turn is interrupted, as /stop does (one still queued behind another turn is not: that would
// stop the other). A run that answers others too goes on without it. A run whose answer is going out, or that was
// answered already (held), is left alone; a message not taken yet is held back by the caller.
func (s *Service) recallChannelRun(ch, ref, msgID string) {
	if ref == "" {
		return
	}
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(context.Background())
	r := channelpace.FindRecalledRun(c.st.Runs, ch, ref)
	if r == nil || r.Held || r.Recalled || c.mem.Answering(r.ID) {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if gone, ok := r.Unfold(ref, msgID); ok {
		c.mem.NoteRequests(r, c.clock(), msgID)
		s.saveChannelStateLocked()
		c.mu.Unlock()
		s.keptMessages().DropWaiting(ctx, r.SessionID, msgID)
		s.logf("channels: %s: a message recalled; the others are still answered", r.ID)
		if sink, _ := s.sinkFor(ctx, ch); sink != nil {
			if rs, ok := sink.(channelRecall); ok {
				rs.recalled(ctx, gone)
			}
		}
		s.channelsChanged()
		return
	}
	r.Recalled = true
	s.saveChannelStateLocked()
	prog := c.live[r.ID]
	in := prog != nil && prog.from != 0
	pending := r.ReceiptPending
	msgIDs := slices.Clone(r.MsgIDs)
	c.mu.Unlock()
	dropped := false
	for _, id := range msgIDs {
		dropped = s.keptMessages().DropWaiting(ctx, r.SessionID, id) || dropped
	}
	if pending || (dropped && !in) {
		s.finishChannelRun(r, recalledResult())
		return
	}
	if !in {
		in = s.transcript(r).MessageIn(ctx, r, &c.mu)
	}
	s.logf("channels: %s: its message recalled; the turn is stopped (in the conversation: %v)", r.ID, in)
	s.finishChannelRun(r, recalledResult()) // not watched yet: its first check ends it
	if !in {
		return
	}
	if err := s.call(ctx, r.MachineID, "session.interrupt", map[string]any{"session_id": r.SessionID}, nil); err != nil {
		s.logf("channels: %s: interrupt after the recall: %v", r.ID, err)
	}
}
