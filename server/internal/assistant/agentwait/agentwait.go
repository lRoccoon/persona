// Package agentwait holds the pure correlation rules for the bounded inline observation
// that agent_send and task_plan run while waiting for a dispatched input's reply. The
// polling loop and its node RPCs stay in the assistant root (they orchestrate Service
// calls); the rules that decide whether a recent-exchanges page contains this exact
// input's completed reply are here so they can be tested without a Service harness and
// shared by every wait entry point.
//
//persona:layer library
package agentwait

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// MaxWait is the clamp for a requested wait_seconds; it stays below the transport's normal
// tool deadline. Expiring this budget never cancels, resends or reviews the dispatched task.
const MaxWait = 50 * time.Second

// WaitDuration parses the wait_seconds argument and clamps it to [0, MaxWait], multiplying
// after the clamp to avoid integer overflow on untrusted input.
func WaitDuration(args json.RawMessage) (time.Duration, error) {
	var a struct {
		Seconds int `json:"wait_seconds"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return 0, fmt.Errorf("wait_seconds: %w", err)
	}
	if a.Seconds < 0 {
		return 0, fmt.Errorf("wait_seconds must be a nonnegative integer")
	}
	return time.Duration(min(a.Seconds, int(MaxWait/time.Second))) * time.Second, nil
}

// PollInterval is how often a wait re-reads the agent's recent exchanges.
const PollInterval = time.Second

// FinalReadBudget bounds the one extra read taken after the wait deadline when the last
// regular poll did not settle an outcome: a reply landing in the final window must be
// returned, not reported as a timeout.
const FinalReadBudget = time.Second

// FindInput returns the user item carrying the exact input correlator. A later plain user
// text without the correlator makes attribution ambiguous and reports not found, so the
// wait never substitutes a newer message for the input it sent.
func FindInput(items []proto.Item, inputID string) (proto.Item, bool) {
	var input proto.Item
	for _, it := range items {
		if it.Role != "user" {
			continue
		}
		if it.ClientMsgID == inputID {
			input = it
		} else if it.Kind == proto.KindText && input.ID != "" {
			return proto.Item{}, false
		}
	}
	return input, input.ID != ""
}

// Observe finds this exact input, then a non-narration assistant text reply after it and an
// idle/done session snapshot strictly newer than that reply. A cached idle snapshot alone is
// not completion; a later independent input makes attribution ambiguous. Interrupted/offline
// sessions yield the interrupted state so the caller can report the stopped state. The return
// values are the state ("completed"/"interrupted"), the clipped reply text and a detail string.
func Observe(items []proto.Item, inputID string, c proto.Session) (state, reply, detail string, ok bool) {
	seen := false
	var replyItem proto.Item
	for _, it := range items {
		if !seen {
			if it.Role == "user" && it.ClientMsgID == inputID {
				seen = true
			}
			continue
		}
		if it.Role == "user" && it.Kind == proto.KindText && it.ClientMsgID != inputID {
			return "", "", "", false
		}
		if it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && strings.TrimSpace(it.Text) != "" {
			replyItem = it
		}
	}
	if !seen || replyItem.ID == "" || replyItem.TS.IsZero() || !c.UpdatedAt.After(replyItem.TS) {
		return "", "", "", false
	}
	switch c.Status {
	case proto.StatusIdle, proto.StatusDone:
		return "completed", textfmt.Clip(replyItem.Text, 40000), "", true
	case proto.StatusInterrupted, proto.StatusOffline:
		return "interrupted", "", "The agent stopped; its latest text is not confirmed as a completed reply.", true
	}
	return "", "", "", false
}
