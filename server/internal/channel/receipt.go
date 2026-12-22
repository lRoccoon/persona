package channel

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadReceipt checks a previously accepted request by its original message IDs.
// It never sends input. A newer turn can own the status, failure and background
// work. Only the requested turn's own completion can override that state.
// A deadline still returns its final notice if the transcript is unavailable.
func ReadReceipt(ctx context.Context, src ItemSource, run Run, look Look, step Step) (*Result, error) {
	run.Probe, run.FollowContinuations, run.ReceiptPending = "", false, true
	rd, err := ReadTurn(ctx, src, &run)
	if err == nil && rd.Found && len(run.MsgIDs) > 0 {
		words := rd.Words && strings.TrimSpace(rd.Answer) != "" && !Placeholder(rd.Answer)
		// Check applies the deadline before inspecting session activity.
		// A clean, idle tail can still confirm the answer on that last read.
		deadline := step.Do == Finish && step.End == EndGaveUp
		idle := (step.Do == Read || deadline) && look.Exists && !look.Working && !look.Waiting && !look.Failed && !look.Offline
		if words && (rd.Completed || idle) || rd.Stopped != "" && step.Do == Read {
			look.Failed, look.Background = false, 0
			if result := run.Decide(rd, look); result != nil {
				result.ReceiptOnly = !rd.receiptTail
				return result, nil
			}
		}
	}
	if step.Do != Finish {
		return nil, err
	}
	if step.End == EndGaveUp {
		step.Note = i18n.T(look.Lang, "assistant-channels_runs.not_delivered")
	}
	return &Result{Note: step.Note, End: step.End, ReceiptOnly: !rd.receiptTail}, err
}

// LocateItemsByMsgID scans from seq 0 for the first item carrying one of msgIDs and returns the slice from that item
// to the end of the transcript (nil if not found or unreadable).
func LocateItemsByMsgID(ctx context.Context, src ItemSource, msgIDs []string) []proto.Item {
	if len(msgIDs) == 0 {
		return nil
	}
	var kept []proto.Item
	found := false
	after := 0
	for range readPagesMost {
		items, more, to, _, err := src.ItemsAfter(ctx, after)
		if err != nil {
			return nil
		}
		if !found {
			if i := slices.IndexFunc(items, func(it proto.Item) bool {
				return it.ClientMsgID != "" && slices.Contains(msgIDs, it.ClientMsgID)
			}); i >= 0 {
				kept, found = slices.Clone(items[i:]), true
			}
		} else {
			kept = append(kept, items...)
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
	return kept
}

// Drives reports which run may receive approvals. Hub approvals with no
// session can be attributed only to a live run on the same machine.
func (r *Run) Drives(machine, session string) bool {
	return !r.ReceiptPending && r.MachineID == machine && (session == "" || r.SessionID == session)
}

// ApprovalReplyTo selects the original chat message only for a live run
// on this conversation. An explicit subscription can also receive an ask.
func ApprovalReplyTo(runs []Run, machine, session string) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if r := &runs[i]; r.Drives(machine, session) && r.SessionID == session {
			return r.ReplyTo
		}
	}
	return ""
}

// MarksAnswered reports whether a finished run should suppress mirrors and
// phone completion notices for the conversation's current turn.
func (r *Run) MarksAnswered(res *Result) bool {
	return res.End != EndUnrelated && !res.ReceiptOnly && !(r.ReceiptPending && res.End == EndRecalled)
}

// watchedAnchor walks back through explicit manager continuations to the
// request they belong to. A separate app or supervision input ends the walk.
func watchedAnchor(items []proto.Item) (anchor []proto.Item, truncated bool) {
	for {
		start, end := lastTurnInputGroup(items)
		if start < 0 {
			return nil, truncated
		}
		group := items[start:end]
		if slices.ContainsFunc(group, isSupervisionTurnStart) || !slices.ContainsFunc(group, IsContinuationTurnStart) {
			return group, false
		}
		items, truncated = items[:start], true
	}
}

// WatchedInput needs a matching original message, including a tag on
// another block of the same input. A continuation alone is not evidence.
func WatchedInput(items []proto.Item, runs []Run, machine, session string) bool {
	anchor, _ := watchedAnchor(items)
	return watchedMessage(anchor, runs, machine, session)
}

func watchedMessage(anchor []proto.Item, runs []Run, machine, session string) bool {
	for i := range runs {
		r := &runs[i]
		if r.ReceiptPending && r.MachineID == machine && r.SessionID == session {
			for _, it := range anchor {
				if it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
					return true
				}
			}
		}
	}
	return false
}

// WatchedMirror handles a last-turn page that starts at a wake. Only
// re-read in that case, and require the original IDs and the very same tail.
func WatchedMirror(ctx context.Context, src ItemSource, items []proto.Item, runs []Run, machine, session string) bool {
	if len(runs) == 0 || len(items) == 0 {
		return false
	}
	anchor, more := watchedAnchor(items)
	if !more {
		return watchedMessage(anchor, runs, machine, session)
	}
	last := items[len(items)-1]
	if last.ID == "" || last.Seq <= 0 {
		return false
	}
	for _, r := range runs {
		if !r.ReceiptPending || r.MachineID != machine || r.SessionID != session || len(r.MsgIDs) == 0 {
			continue
		}
		r.Probe, r.FollowContinuations = "", false
		rd, err := ReadTurn(ctx, src, &r)
		if err == nil && rd.receiptTail && rd.Last == last.Seq && rd.receiptLastID == last.ID {
			return true
		}
	}
	return false
}

// ActiveAnswers counts only runs that can still drive the channel's typing
// indicator. A passive watch may later deliver a receipt on its own route.
func ActiveAnswers(runs []*Run, id string) int {
	n := 0
	for _, r := range runs {
		if r.Channel == id && !r.ReceiptPending {
			n++
		}
	}
	return n
}
