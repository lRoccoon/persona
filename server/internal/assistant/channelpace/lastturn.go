package channelpace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// LastTurnPort reads one conversation's recent items and decides whether the
// mirror must skip the turn because the watched bus already observed it.
type LastTurnPort interface {
	Items(ctx context.Context, machine, session string) ([]proto.Item, error)
	WatchedMirror(ctx context.Context, items []proto.Item, machine, session string) bool
}

// LastTurnOf returns the opening prompt of the last answered turn, its assembled answer
// and its mirror identity. ok is false when there is no answer or the watched
// mirror already covered the turn.
func LastTurnOf(ctx context.Context, p LastTurnPort, machine, session string) (asked, answer, turn string, ok bool) {
	return LastTurnMatching(ctx, p, machine, session, nil)
}

// LastTurnMatching checks eligibility on the full page and assembles only the selected answer's turn.
func LastTurnMatching(ctx context.Context, p LastTurnPort, machine, session string, accept func([]proto.Item) bool) (asked, answer, turn string, ok bool) {
	items, err := p.Items(ctx, machine, session)
	if err != nil || accept != nil && !accept(items) {
		return "", "", "", false
	}
	if p.WatchedMirror(ctx, items, machine, session) {
		return "", "", "", false
	}
	items, answeredInput, asked := mirrorTurnItems(items)
	parts := channel.Answer(items)
	if len(parts) == 0 {
		return "", "", "", false
	}
	var inputID string
	automated := false
	for _, it := range answeredInput {
		if inputID == "" {
			inputID = it.ClientMsgID
		}
		automated = automated || it.Injected != nil || it.Source != nil
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.Text
	}
	answer = strings.TrimSpace(strings.Join(texts, "\n\n"))
	last := parts[len(parts)-1]
	if inputID != "" && !automated {
		// The native export can replace projected item IDs and timestamps. Bind
		// the identity to the input and the answer revision so every reader,
		// including the Feishu digest and briefing claim, can distinguish growth.
		sum := sha256.Sum256([]byte(inputID + "\x00" + answer))
		return asked, answer, "input:" + hex.EncodeToString(sum[:16]), answer != ""
	}
	turn = last.ID
	if turn == "" && !last.TS.IsZero() {
		turn = last.TS.UTC().Format(time.RFC3339Nano)
	}
	return asked, answer, turn, answer != ""
}

// mirrorTurnItems finds the latest reply segment before assembling any text.
func mirrorTurnItems(items []proto.Item) (turn, answeredInput []proto.Item, asked string) {
	classes := make([]int, len(items))
	for i, it := range items {
		classes[i] = mirrorRowClass(it)
	}
	newWork := false
	for i := len(items) - 1; i >= 0; i-- {
		switch classes[i] {
		case mirrorReply:
			turn, answeredInput, asked = mirrorAnsweredTurn(items[:i+1], classes[:i+1])
			// Keep same-turn tools and pending inputs for channel.Answer's fallback.
			// Drop passive tail rows, especially notices, which would reset its answer.
			turn = turn[:len(turn):len(turn)]
			for j := i + 1; j < len(items); j++ {
				if classes[j] == mirrorWork || classes[j] == mirrorQueuedInput {
					turn = append(turn, items[j])
				}
			}
			return turn, answeredInput, asked
		case mirrorWake, mirrorNewInput:
			// The older answer had its own trigger. A new unqueued input or
			// wake must never send that answer under a different turn.
			return nil, nil, ""
		case mirrorWork:
			newWork = true
		case mirrorTurnEnd:
			if newWork {
				return nil, nil, "" // work after a closed turn has no answer yet
			}
		}
	}
	return nil, nil, ""
}

// mirrorAnsweredTurn keeps the answer and identity in the latest attempt and
// traces the opening prompt through explicit or hidden continuations.
func mirrorAnsweredTurn(items []proto.Item, classes []int) (turn, answeredInput []proto.Item, asked string) {
	answerStart := -1
	hasInput, hasContinuation := false, false
scan:
	for i := len(items) - 1; i >= 0; i-- {
		switch classes[i] {
		case mirrorWake, mirrorTurnEnd:
			if answerStart < 0 {
				answerStart = i + 1
			}
			if classes[i] == mirrorTurnEnd && (!hasInput || hasContinuation) {
				hasInput, hasContinuation = false, false
				continue
			}
			break scan
		case mirrorQueuedInput, mirrorNewInput:
			hasInput = true
			start := mirrorInputStart(items, classes, i)
			if answeredInput == nil && start >= answerStart {
				answeredInput = items[start : i+1]
			}
			prompt, queued, continuation := "", true, false
			for j := start; j <= i; j++ {
				it := items[j]
				queued = queued && classes[j] == mirrorQueuedInput
				if it.Kind == proto.KindText {
					if prompt == "" {
						prompt = strings.TrimSpace(it.Text)
					}
					continuation = continuation || channel.IsContinuationTurnStart(it)
				}
			}
			if continuation || !queued {
				if answerStart < 0 {
					answerStart = start
				}
				if !continuation {
					asked = prompt // empty for an unqueued image-only opener
					break scan
				}
				hasContinuation = true
			}
			i = start
		}
	}
	return items[max(0, answerStart):], answeredInput, asked
}

const (
	mirrorPassive = iota
	mirrorWake
	mirrorTurnEnd
	mirrorQueuedInput
	mirrorNewInput
	mirrorWork
	mirrorReply
)

func mirrorRowClass(it proto.Item) int {
	switch {
	case it.Wake && !channel.IsContinuationTurnStart(it):
		return mirrorWake
	case it.TurnDuration != nil || it.Kind == "turn_duration":
		return mirrorTurnEnd
	case it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage):
		if it.Queued && !it.Wake {
			return mirrorQueuedInput
		}
		return mirrorNewInput
	case it.Role == "assistant":
		switch it.Kind {
		case proto.KindText:
			if strings.TrimSpace(it.Text) != "" {
				return mirrorReply
			}
		case proto.KindThinking:
			// channel.Answer can retain a folded whole-reply placeholder.
			if it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text) {
				return mirrorReply
			}
			return mirrorWork
		case proto.KindToolUse:
			return mirrorWork
		}
	}
	// Results (including tool images), notices, recaps, visualizations,
	// folds and other metadata do not prove a new turn started.
	return mirrorPassive
}

// mirrorInputStart keeps adjacent blocks of one input together. A client
// message ID can span records, and a native record can carry untagged images.
func mirrorInputStart(items []proto.Item, classes []int, last int) int {
	start := last
	clientID := items[last].ClientMsgID
	for start > 0 {
		prev := items[start-1]
		if classes[start-1] != mirrorQueuedInput && classes[start-1] != mirrorNewInput {
			break
		}
		if clientID != "" && prev.ClientMsgID != "" {
			if clientID != prev.ClientMsgID {
				break
			}
		} else if !sameMirrorInputRecord(prev, items[start]) {
			break
		}
		if clientID == "" {
			clientID = prev.ClientMsgID
		}
		start--
	}
	return start
}

func sameMirrorInputRecord(a, b proto.Item) bool {
	if a.Seq != b.Seq {
		return false
	}
	aSuffix := strings.LastIndexByte(a.ID, '#')
	bSuffix := strings.LastIndexByte(b.ID, '#')
	if aSuffix >= 0 && bSuffix >= 0 {
		return aSuffix > 0 && a.ID[:aSuffix] == b.ID[:bSuffix]
	}
	return a.Seq > 0
}
