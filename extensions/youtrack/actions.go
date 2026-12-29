package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type createArgs struct {
	ProjectID   string `json:"project_id"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
}

// maxSummaryChars and maxDescriptionChars bound issue drafts across validation, tool schemas, and page state checks.
const (
	maxSummaryChars     = 500
	maxDescriptionChars = 30000
	maxSummaryDescChars = 300
)

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("issue text must be valid UTF-8")
	}
	if len([]rune(value)) > limit {
		return errors.New("issue text exceeds the extension limit")
	}
	for _, r := range value {
		if r == 0 || isBiDiControl(r) || (unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\t'))) {
			return errors.New("issue text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if err := validResourceID(in.ProjectID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Summary) == "" ||
		validText(in.Summary, maxSummaryChars, false) != nil ||
		validText(in.Description, maxDescriptionChars, true) != nil {
		return errors.New("summary must be nonempty and at most 500 characters; description is at most 30000 characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	if name != "youtrack_create_issue" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := "Create YouTrack issue in project " + redactedInline(in.ProjectID, token) +
		"\nSummary: " + redactedInline(in.Summary, token)
	if desc := clipText(redactedInline(in.Description, token), maxSummaryDescChars); desc != "" {
		summary += "\nDescription: " + desc
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "youtrack_create_issue" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, receipts, gen := a.snapshot()
	// The remote write must not be aborted by the leader's context cancellation:
	// overlapping waiters share the same in-flight write. Derive a detached,
	// bounded context for the actual requests while keeping the caller context
	// for waiting on the singleflight result.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)
	fn := func() (string, error) {
		// Only the leader that actually performs the remote write creates this
		// detached, bounded context, so waiter/replay/early-error paths never
		// allocate a timer. It is canceled when the write itself finishes and
		// is unaffected by the leader context being canceled.
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
		defer cancelWrite()
		if c == nil || !c.configured() {
			return "", asPreWriteErr(errNotConfigured)
		}
		project, err := c.project(writeCtx, in.ProjectID)
		if err != nil {
			return "", asPreWriteErr(err)
		}
		if project.Archived {
			return "", asPreWriteErr(errors.New("cannot create an issue in an archived YouTrack project"))
		}
		item, err := c.createIssue(writeCtx, in.ProjectID, in.Summary, in.Description)
		if err != nil {
			return "", err
		}
		// Bind the success side effects to the remote write itself, which runs in
		// this worker regardless of whether the leader keeps waiting. This runs
		// exactly once per singleflight (the closure executes once); waiters and
		// done-cache replays never reach it. The store mutex is not held here.
		a.record(gen, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return "Created YouTrack issue " + redactedInline(item.IDReadable, c.token) + ": " + redactedInline(item.Summary, c.token), nil
	}
	text, _, err := receipts.commitCtx(ctx, requestID, key, key, fn)
	if err != nil {
		return nil, err
	}
	token := ""
	if c != nil {
		token = c.token
	}
	return map[string]any{"text": redactedInline(text, token)}, nil
}
