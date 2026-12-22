package channel

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Reading a run's answer out of the conversation is the same wherever the transcript comes from: the assistant reads it
// over the hub's bus (session.items), the voice extension over the hub's HTTP API (…/items?after_seq=, …/full). An
// ItemSource is that transcript; ReadTurn and RunAnswer are the one copy of the rules (docs/extensions/channels.md "Message flow").

// ItemSource is one conversation's transcript, read a page at a time.
type ItemSource interface {
	// ItemsAfter is a page of the items after seq after (lazy images: the text is what counts). moreAfter: the page
	// was cut short, more follow after toSeq; toSeq: the last seq the page covers; history: the transcript generation
	// the page came from ("" when the source does not report one).
	ItemsAfter(ctx context.Context, after int) (items []proto.Item, moreAfter bool, toSeq int, history string, err error)
	// Full is item id whole: a long item comes in a page cut (FullSize says it was).
	Full(ctx context.Context, id string) (proto.Item, error)
}

// How much ReadTurn reads at most: pages of the transcript, and the items it keeps for a run that names no message
// (the answer is at the end).
const (
	readPagesMost = 100
	readKeepMost  = 1000
)

// ReadTurn is what the conversation answered after r's base: after its message when r names one (MsgIDs, Probe). It
// reads to the end of the transcript (a long turn has more lines than one page), keeping the items from that message
// on, or the last ones without one; the answer's long items are read whole. When a named run's message is not found
// after r.Base and the transcript reports a different history generation or a lower to_seq than r.Base (e.g., an
// active synthetic projection replaced by a shorter exported transcript), ReadTurn rescans from seq 0 while guarding
// against matching older turns. r is not changed. An error: a page could not be read (Last is then r.Base).
func ReadTurn(ctx context.Context, src ItemSource, r *Run) (Reading, error) {
	named := len(r.MsgIDs) > 0 || r.Probe != ""
	rd, firstTo, allFound, err := readTurnPass(ctx, src, r, r.Base, false)
	if err != nil || rd.Found || allFound || r.Base <= 0 || r.Head || !named {
		return rd, err
	}
	historyChanged := r.BaseHistory != "" && rd.History != "" && rd.History != r.BaseHistory
	shrunk := firstTo > 0 && firstTo < r.Base
	if !historyChanged && !shrunk {
		return rd, nil
	}
	rescanRd, _, _, rescanErr := readTurnPass(ctx, src, r, 0, true)
	if rescanErr != nil {
		return Reading{Last: r.Base}, rescanErr
	}
	return rescanRd, nil
}

func readTurnPass(ctx context.Context, src ItemSource, r *Run, startAfter int, rescan bool) (Reading, int, bool, error) {
	holds := func(it proto.Item) bool {
		if strings.Contains(it.Text, r.Probe) {
			return true
		}
		if it.FullSize == 0 {
			return false
		}
		// A long message (a forwarded chat) is cut in pages, maybe before what the user wrote.
		full, err := src.Full(ctx, it.ID)
		return err == nil && strings.Contains(full.Text, r.Probe)
	}
	named := len(r.MsgIDs) > 0 || r.Probe != ""
	var kept []proto.Item
	unrelated := false
	// A Head run's first message is the first thing after its base: everything from there on is kept, and its named
	// messages must be in too before it answers.
	found := !named || (!rescan && r.Head)
	after := startAfter
	firstTo := 0
	history := ""
	for page := 0; page < readPagesMost; page++ {
		items, more, to, h, err := src.ItemsAfter(ctx, after)
		if err != nil {
			return Reading{Last: r.Base}, firstTo, false, err
		}
		if page == 0 {
			firstTo = to
		}
		if h != "" {
			history = h
		}
		if !rescan && r.Held && !named {
			// Check every page before the retained-item window can trim away the user item. A wake earlier in the
			// backlog does not make a later ordinary user's answer this run's answer.
			unrelated = unrelated || UnrelatedHeldTurn(items)
		}
		switch {
		case !found:
			// Its first message starts what is kept; a later page holding another of its messages (folded) adds to
			// it, not starts it again.
			var i int
			var ok bool
			if rescan {
				i, ok = findRescan(r, items, holds)
			} else {
				i, ok = r.Find(items, holds)
			}
			if ok {
				i = turnInputGroupStart(items, i)
				kept, found = slices.Clone(items[i:]), true
			}
		case named || r.Head:
			kept = append(kept, items...)
		default:
			kept = append(kept, items...)
			if len(kept) > readKeepMost {
				kept = slices.Clone(kept[len(kept)-readKeepMost:])
			}
		}
		next := to
		if len(items) > 0 && items[len(items)-1].Seq > next {
			next = items[len(items)-1].Seq
		}
		if next > after {
			after = next
		} else if more {
			break
		}
		if !more {
			break
		}
	}
	if !r.Head && len(r.MsgIDs) == 1 {
		// A probe can match on a page before the runtime echoes the actual request on a later page.
		if i := slices.IndexFunc(kept, func(it proto.Item) bool { return it.ClientMsgID == r.MsgIDs[0] }); i > 0 {
			if i = turnInputGroupStart(kept, i); i > 0 {
				kept = kept[i:]
			}
		}
	}
	allFound := found && allMsgIDsPresent(r.MsgIDs, kept)
	if !rescan && r.Head && named {
		later := *r
		later.Head = false
		if _, in := later.Find(kept, holds); !in {
			return Reading{Last: after, History: history, Rescanned: rescan}, firstTo, false, nil // a message folded in is not in the conversation yet
		}
	}
	if !rescan && r.Held && !named && unrelated {
		return Reading{Found: true, Last: after, History: history, Unrelated: true}, firstTo, true, nil
	}
	answer, tail, all, bounded := runAnswerTail(r, kept)
	if !found || !all {
		return Reading{Last: after, History: history, Rescanned: rescan}, firstTo, false, nil
	}
	rd := Reading{Last: after, History: history, Rescanned: rescan, receiptTail: r.ReceiptPending && !bounded}
	if rd.receiptTail && len(tail) > 0 {
		rd.receiptLastID = tail[len(tail)-1].ID
	}
	if named && len(answer) == 0 && !slices.ContainsFunc(tail, func(it proto.Item) bool { return it.Role == "assistant" }) {
		// Its message is in, nothing after it yet: its turn has not answered (the session's status can come before its
		// lines, two messages one right after the other): as one still waiting. Unless the turn was stopped before it
		// said anything (#4505): only the "Interrupted" notice follows it, and the turn is over without words. Or a turn
		// that ended with a turn_duration only (#4895) or was followed by another request: it took its turn and is over.
		// Only once all of a folded run's messages are in (a later one's turn is still to come; one only queued behind
		// this wordless turn does not count, #4895), and not for an API error Claude Code is still retrying (the turn
		// goes on).
		why := Stopped(tail)
		lastTurn := tail
		if start := lastTurnStart(tail); start > 0 {
			lastTurn = tail[start:]
		}
		if (bounded || why != "" || hasTurnDuration(lastTurn)) && !retrying(lastTurn) && !tail[0].Queued {
			if _, _, all, _ := runAnswerTail(r, notQueued(kept)); all {
				rd.Found, rd.Stopped = true, why
				return rd, firstTo, true, nil
			}
		}
		return rd, firstTo, allFound, nil
	}
	var out []string
	for _, it := range answer {
		text := it.Text
		if it.FullSize > 0 {
			if full, err := src.Full(ctx, it.ID); err == nil && full.Text != "" {
				text = full.Text
			}
		}
		out = append(out, TrimAnswer(text))
	}
	words := endsInWords(tail)
	completed := words && lastTurnCompleted(tail)
	// An idle session can vouch for an unmarked reply only at its current
	// tail. A later turn or a conflicting duration needs positive proof.
	if r.ReceiptPending && words && !completed && (bounded || hasTurnDuration(tail)) {
		return rd, firstTo, allFound, nil
	}
	rd.Found, rd.Answer = true, strings.Join(out, "\n\n")
	rd.Stopped, rd.Words, rd.Completed = Stopped(tail), words, completed
	rd.InFlight, rd.LastItemAt = inFlight(tail), lastItemAt(tail)
	return rd, firstTo, true, nil
}

// findRescan locates a named run's message during a full rescan from seq 0 after a history change or seq shrink.
// Runs with MsgIDs match only by exact client_msg_id so older turns with the same text cannot false-match. Probe-only
// runs require items at or before r.Base to carry no client_msg_id and a timestamp at or after r.WaitFrom().
func findRescan(r *Run, items []proto.Item, holds func(proto.Item) bool) (int, bool) {
	if len(r.MsgIDs) > 0 {
		for i, it := range items {
			if it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
				return i, true
			}
		}
		return 0, false
	}
	if r.Probe == "" {
		return 0, false
	}
	waitFrom := r.WaitFrom()
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || it.ClientMsgID != "" {
			continue
		}
		if it.Seq <= r.Base && (waitFrom.IsZero() || it.TS.IsZero() || it.TS.Before(waitFrom)) {
			continue
		}
		if holds(it) {
			return i, true
		}
	}
	return 0, false
}

func allMsgIDsPresent(ids []string, items []proto.Item) bool {
	if len(ids) == 0 {
		return true
	}
	need := make(map[string]bool, len(ids))
	for _, id := range ids {
		need[id] = true
	}
	for _, it := range items {
		if it.ClientMsgID != "" {
			delete(need, it.ClientMsgID)
		}
	}
	return len(need) == 0
}

func isSupervisionTurnStart(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.Queued {
		return false
	}
	src := prompts.ItemSource(it)
	return src != nil && src.Kind == proto.SourceSupervision
}

// AutoResumeClientIDPrefix marks the one ordinary "continue" message the restart
// recovery sends. It mirrors transcript.AutoResumeClientIDPrefix.
const AutoResumeClientIDPrefix = "turn-resume:"

// IsContinuationTurnStart reports whether an input continues existing work,
// including automatic retries, usage-limit continuations, wakes and work-card answers.
func IsContinuationTurnStart(it proto.Item) bool {
	if it.Role != "user" || it.Kind != proto.KindText || it.ToolUseID != "" {
		return false
	}
	if it.Source != nil && it.Source.Kind == proto.SourceAutoContinue {
		return true
	}
	if it.Injected != nil && it.Injected.Kind == proto.InjectedFollowup {
		switch it.Injected.State {
		case "wake", "limit_continue", "limit_fallback":
			return true
		}
	}
	if strings.HasPrefix(it.ClientMsgID, "model-retry:") ||
		strings.HasPrefix(it.ClientMsgID, "work-wake:") ||
		strings.HasPrefix(it.ClientMsgID, "work-answer:") ||
		strings.HasPrefix(it.ClientMsgID, AutoResumeClientIDPrefix) {
		return true
	}
	return isCIWakeItem(it)
}

func isCIWakeItem(it proto.Item) bool {
	if !isCIWakeID(it.ClientMsgID) {
		return false
	}
	return strings.Contains(it.Text, "<persona-wake>") || strings.Contains(it.Text, "⏰（Persona 叫醒你") // i18n-ignore: match legacy wake marker
}

func isCIWakeID(id string) bool {
	hexPart, ok := strings.CutPrefix(id, "ci-")
	if !ok || len(hexPart) != 64 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// trimRunPart ends a run's transcript span before the next request. A standalone run can also be separated by an
// untagged user input unless the run is following continuation turns. Explicit manager continuations and wakes
// remain within the current span, while supervision turns and separate requests bound it. A passive receipt needs
// the same boundary for every folded part. Live folds keep their legacy handling of untagged inputs.
//
// A message the agent took into the turn while it worked (Queued: another sender's, a supervision digest) is no next
// request: the turn goes on and its last words answer the run's message too, so the span runs through it. Bounding
// there sent the passing line written before it as the answer and never the real one (#31323). Only a span that
// already ended in the assistant's words stops at it: that turn answered, and what follows answers the other message.
func trimRunPart(items []proto.Item, standalone bool) []proto.Item {
	groupEnd := 1
	leadClientID := ""
	if len(items) > 0 {
		leadClientID = items[0].ClientMsgID
		if isTurnInput(items[0]) {
			groupEnd = turnInputGroupEnd(items, 0)
			if gid := turnInputGroupClientID(items, 0, groupEnd); gid != "" {
				leadClientID = gid
			}
		}
	}
	for i := 1; i < len(items); i++ {
		it := items[i]
		if isSupervisionTurnStart(it) {
			return items[:i]
		}
		if IsContinuationTurnStart(it) || takenMidTurn(items[:i], leadClientID, it) {
			continue
		}
		if it.ClientMsgID != "" {
			if i < groupEnd {
				continue
			}
			if it.ClientMsgID != leadClientID {
				return items[:i]
			}
			continue // another block of the same input
		}
		if standalone && isTurnInput(it) && i >= groupEnd && (it.Seq == 0 || it.Seq != items[0].Seq) {
			return items[:i]
		}
	}
	return items
}

// takenMidTurn: it is another message's text or picture that went into the turn before still at work (it had not
// answered yet), not the start of a turn of its own.
func takenMidTurn(before []proto.Item, leadClientID string, it proto.Item) bool {
	return it.Queued && it.Role == "user" && it.ClientMsgID != "" && it.ClientMsgID != leadClientID && !endsInWords(before)
}

// RunAnswer is the answer to r's messages and whether they are in the transcript. A folded run takes each of its
// messages' answers in transcript order, with a Head run also taking the initial turn. Without echoed IDs, a folded
// run uses the last words as before.
func RunAnswer(r *Run, items []proto.Item) ([]proto.Item, bool) {
	if !r.Head && len(r.MsgIDs) < 2 && (len(r.MsgIDs) == 1 || r.Probe != "") {
		start, ok := r.Find(items, nil)
		if !ok {
			return nil, false
		}
		start = turnInputGroupStart(items, start)
		items = items[start:]
	}
	answer, _, all, _ := runAnswerTail(r, items)
	return answer, all
}

// runAnswerTail returns the answer and its final turn's span, whether all of r's messages are present, and whether
// a later request bounded the final span. The boundary also closes a turn that ended without words.
func runAnswerTail(r *Run, items []proto.Item) (answer, tail []proto.Item, all, bounded bool) {
	if len(r.MsgIDs) < 2 && !(r.Head && len(r.MsgIDs) == 1) {
		if r.Head {
			// It started the conversation without a client message ID. Its first input is at the head.
			if start := slices.IndexFunc(items, isTurnInput); start >= 0 {
				items = items[start:]
			}
		}
		if r.Head || len(r.MsgIDs) == 1 || r.Probe != "" {
			tail := trimRunPart(items, !r.FollowContinuations)
			return Answer(tail), tail, true, len(tail) < len(items)
		}
		return Answer(items), items, true, false
	}
	ours := map[string]bool{}
	for _, id := range r.MsgIDs {
		ours[id] = true
	}
	var parts [][]proto.Item
	seen, cur, ids := map[string]bool{}, "", false
	for i, it := range items {
		msgID := it.ClientMsgID
		if msgID == "" && it.Kind == proto.KindImage && isTurnInput(it) {
			if start, end := turnInputGroupContaining(items, i); start >= 0 {
				msgID = turnInputGroupClientID(items, start, end)
			}
		}
		ids = ids || msgID != ""
		if ours[msgID] && msgID != cur || len(parts) == 0 {
			if ours[msgID] {
				cur, seen[msgID] = msgID, true
			}
			parts = append(parts, nil)
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], it)
	}
	if !ids {
		tail := trimRunPart(items, false)
		return Answer(tail), tail, true, len(tail) < len(items)
	}
	if len(seen) < len(ours) {
		return nil, nil, false, false // one of its messages is not in the conversation yet
	}
	for i, p := range parts {
		tail = trimRunPart(p, r.ReceiptPending)
		bounded = len(tail) < len(p)
		if i < len(parts)-1 && !endsInWords(tail) {
			continue
		}
		answer = append(answer, Answer(tail)...)
	}
	return answer, tail, true, bounded
}

// UnrelatedHeldTurn reports whether items contain ordinary user input. A held run already answered its only channel
// message, so any such input after its base belongs to another turn, even when a background wake appears earlier.
// Background notices and tool results are not ordinary user input. Tool-result images carry the user role too;
// their ToolUseID distinguishes them from photos the owner sent.
func UnrelatedHeldTurn(items []proto.Item) bool {
	for _, it := range items {
		if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage && it.ToolUseID == "") {
			return true
		}
	}
	return false
}

// inFlight: the last of items that says anything is a tool call or its result, with no turn_duration after it — the
// turn is still working. Thinking, empty text and a compaction say nothing of how it ends (as in endsInWords).
func inFlight(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindThinking, it.Kind == proto.KindText && strings.TrimSpace(it.Text) == "",
			it.Kind == proto.KindNotice && it.Task == nil && compaction(it):
			continue
		case isTurnDuration(it):
			return false
		case it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult:
			return true
		}
		return false
	}
	return false
}

// lastItemAt is the newest timestamp items carry (zero when none does).
func lastItemAt(items []proto.Item) time.Time {
	var at time.Time
	for _, it := range items {
		if it.TS.After(at) {
			at = it.TS
		}
	}
	return at
}

// endsInWords: the last of items that says anything is the assistant's text (a turn that ended with its answer).
func endsInWords(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		// The line a turn ends with (its duration) and a compaction say nothing of how it ended (as in Stopped).
		case it.Kind == proto.KindThinking, isTurnDuration(it), it.Kind == proto.KindText && strings.TrimSpace(it.Text) == "",
			it.Kind == proto.KindNotice && it.Task == nil && compaction(it):
			continue
		case it.Role == "assistant" && it.Kind == proto.KindText:
			return true
		}
		return false
	}
	return false
}

// retrying: the last notice in items is an API error Claude Code is still retrying (read on the whole text: Stopped
// clips it).
func retrying(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == proto.KindNotice && !compaction(items[i]) { // as Stopped skips them
			return strings.HasSuffix(strings.TrimSpace(items[i].Text), transcript.APIRetrying)
		}
	}
	return false
}

func isTurnDuration(it proto.Item) bool {
	return it.TurnDuration != nil || it.Kind == "turn_duration"
}

// hasTurnDuration: items has a whole-turn duration recorded (a turn that finished, words or not).
func hasTurnDuration(items []proto.Item) bool {
	return slices.ContainsFunc(items, isTurnDuration)
}

func isTurnInput(it proto.Item) bool {
	return it.Role == "user" && !it.Queued && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

func turnInputPrefix(id string) string {
	if i := strings.LastIndexByte(id, '#'); i > 0 {
		return id[:i]
	}
	return ""
}

func sameTurnInputRecord(prev, cur proto.Item) bool {
	if !isTurnInput(prev) || !isTurnInput(cur) {
		return false
	}
	prevPrefix, curPrefix := turnInputPrefix(prev.ID), turnInputPrefix(cur.ID)
	if prev.Seq > 0 && cur.Seq > 0 {
		if prev.Seq != cur.Seq {
			return false
		}
		return prevPrefix == "" || curPrefix == "" || prevPrefix == curPrefix
	}
	return prev.Seq == 0 && cur.Seq == 0 && prevPrefix != "" && prevPrefix == curPrefix && prev.ID != cur.ID
}

func sameTurnInputGroupMember(groupClientID string, groupSrc *proto.MessageSource, groupRelayID string, groupHasNonImage bool, candidate proto.Item) bool {
	curSrc := prompts.ItemSource(candidate)
	curRelayID := prompts.RelayMessageID(candidate.Text)
	switch {
	case groupClientID != "" && candidate.ClientMsgID != "":
		if groupClientID != candidate.ClientMsgID {
			return false
		}
	case groupClientID != "" && candidate.ClientMsgID == "":
		if candidate.Kind != proto.KindImage || curSrc != nil || curRelayID != "" {
			return false
		}
	case groupClientID == "" && candidate.ClientMsgID != "":
		if groupHasNonImage || groupSrc != nil || groupRelayID != "" {
			return false
		}
	}
	if groupRelayID != "" && curRelayID != "" {
		if groupRelayID != curRelayID {
			return false
		}
	} else if groupClientID == "" && candidate.ClientMsgID == "" {
		if groupRelayID != "" && candidate.Kind != proto.KindImage {
			return false
		}
		if curRelayID != "" && groupHasNonImage {
			return false
		}
	}
	if groupSrc != nil && curSrc != nil {
		return *groupSrc == *curSrc
	}
	if groupClientID != "" || candidate.ClientMsgID != "" {
		return true
	}
	if groupSrc != nil {
		return candidate.Kind == proto.KindImage
	}
	if curSrc != nil {
		return !groupHasNonImage
	}
	return true
}

func turnInputGroupClientID(items []proto.Item, start, end int) string {
	for i := start; i < end; i++ {
		if items[i].ClientMsgID != "" {
			return items[i].ClientMsgID
		}
	}
	return ""
}

func turnInputGroupEnd(items []proto.Item, start int) int {
	if start < 0 || start >= len(items) || !isTurnInput(items[start]) {
		return start
	}
	groupClientID := items[start].ClientMsgID
	groupSrc := prompts.ItemSource(items[start])
	groupRelayID := prompts.RelayMessageID(items[start].Text)
	groupHasNonImage := items[start].Kind != proto.KindImage
	end := start + 1
	for end < len(items) && sameTurnInputRecord(items[end-1], items[end]) &&
		sameTurnInputGroupMember(groupClientID, groupSrc, groupRelayID, groupHasNonImage, items[end]) {
		if groupClientID == "" {
			groupClientID = items[end].ClientMsgID
		}
		if groupSrc == nil {
			groupSrc = prompts.ItemSource(items[end])
		}
		if groupRelayID == "" {
			groupRelayID = prompts.RelayMessageID(items[end].Text)
		}
		if items[end].Kind != proto.KindImage {
			groupHasNonImage = true
		}
		end++
	}
	return end
}

func turnInputGroupContaining(items []proto.Item, idx int) (int, int) {
	if idx < 0 || idx >= len(items) || !isTurnInput(items[idx]) {
		return -1, -1
	}
	baseStart := idx
	for baseStart > 0 && sameTurnInputRecord(items[baseStart-1], items[baseStart]) {
		baseStart--
	}
	pos := baseStart
	for pos <= idx {
		next := turnInputGroupEnd(items, pos)
		if next <= pos {
			return idx, idx + 1
		}
		if idx < next {
			return pos, next
		}
		pos = next
	}
	return idx, idx + 1
}

func turnInputGroupStart(items []proto.Item, idx int) int {
	if start, _ := turnInputGroupContaining(items, idx); start >= 0 {
		return start
	}
	return idx
}

func lastTurnInputGroup(items []proto.Item) (int, int) {
	for i := len(items) - 1; i >= 0; i-- {
		if isTurnInput(items[i]) {
			return turnInputGroupContaining(items, i)
		}
	}
	return -1, -1
}

func matchesTurnInputID(opening []proto.Item, userItemID string) bool {
	if userItemID == "" {
		return false
	}
	for _, it := range opening {
		if it.ID == userItemID {
			return true
		}
	}
	return false
}

// lastTurnStart returns the index of the first item in the last user input group starting a turn in items,
// or -1 when items carry none.
func lastTurnStart(items []proto.Item) int {
	start, _ := lastTurnInputGroup(items)
	return start
}

// lastTurnCompleted reports whether the last answered turn in items has a closing turn_duration marker belonging to
// that turn. Durations from earlier turns or injected supervision turns do not count.
func lastTurnCompleted(items []proto.Item) bool {
	if !endsInWords(items) {
		return false
	}
	start, end := lastTurnInputGroup(items)
	turn := items
	var opening []proto.Item
	if start >= 0 {
		opening = items[start:end]
		if slices.ContainsFunc(opening, isSupervisionTurnStart) {
			return false
		}
		turn = items[start:]
	}
	lastText := -1
	for i := len(turn) - 1; i >= 0; i-- {
		if turn[i].Role == "assistant" && turn[i].Kind == proto.KindText && strings.TrimSpace(turn[i].Text) != "" {
			lastText = i
			break
		}
	}
	if lastText < 0 {
		return false
	}
	for i, it := range turn {
		if !isTurnDuration(it) {
			continue
		}
		if it.TurnDuration != nil && it.TurnDuration.UserItemID != "" {
			if len(opening) > 0 {
				if matchesTurnInputID(opening, it.TurnDuration.UserItemID) {
					return true
				}
				continue
			}
			if i > lastText {
				return true
			}
			continue
		}
		if i > lastText {
			return true
		}
	}
	return false
}

// notQueued is items without the messages queued mid-turn: where nothing was said, one of them may still get a turn
// of its own. Elsewhere a queued message counts as in (the agent took it in and answered it with the rest).
func notQueued(items []proto.Item) []proto.Item {
	return slices.DeleteFunc(slices.Clone(items), func(it proto.Item) bool { return it.Queued })
}
