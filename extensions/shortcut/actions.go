package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const actionWriteTimeout = 30 * time.Second

func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), actionWriteTimeout)
}

type createArgs struct {
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	WorkflowStateID int64  `json:"workflow_state_id"`
	StoryType       string `json:"story_type,omitempty"`
	Deadline        string `json:"deadline,omitempty"`
}

type updateArgs struct {
	StoryID         int64 `json:"story_id"`
	WorkflowStateID int64 `json:"workflow_state_id"`
}

// maxNameChars and maxDescriptionChars bound story fields across validation, tool schemas and page state.
const (
	maxNameChars        = 512
	maxDescriptionChars = 10000
)

func isBiDiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("story text is not valid UTF-8")
	}
	if utf8.RuneCountInString(value) > limit {
		return errors.New("story text exceeds the extension limit")
	}
	for _, r := range value {
		if r == 0 || isBiDiControl(r) || (!multiline && (r == '\u2028' || r == '\u2029')) || unicode.IsControl(r) && (!multiline || r != '\n' && r != '\t') {
			return errors.New("story text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxNameChars, false) != nil || validText(in.Description, maxDescriptionChars, true) != nil {
		return errors.New("story title must be nonempty, one line and at most 512 characters; description is at most 10000 characters")
	}
	if in.WorkflowStateID <= 0 {
		return errors.New("workflow_state_id must be positive")
	}
	if in.StoryType != "" && in.StoryType != "feature" && in.StoryType != "bug" && in.StoryType != "chore" {
		return errors.New("story type must be feature, bug or chore")
	}
	return validDeadline(in.Deadline)
}

func (in updateArgs) validate() error {
	if in.StoryID <= 0 || in.WorkflowStateID <= 0 {
		return errors.New("story and workflow state IDs must be positive")
	}
	return nil
}

func receiptKeys(name string, args any) (string, string, error) {
	keyData, err := json.Marshal(args)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(keyData)
	return name + ":sha256:" + hex.EncodeToString(sum[:]), name + ":" + string(keyData), nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	var summary string
	switch name {
	case "shortcut_create_story":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = "Create Shortcut story owned by you\nTitle: " + redactedInline(in.Name, token) + fmt.Sprintf("\nWorkflow state ID: %d", in.WorkflowStateID)
		if in.StoryType != "" {
			summary += "\nType: " + redactedInline(in.StoryType, token)
		}
		if in.Deadline != "" {
			summary += "\nDeadline: " + redactedInline(in.Deadline, token)
		}
		if in.Description != "" {
			summary += "\nDescription: " + redactedMultiline(in.Description, token)
		}
	case "shortcut_update_story_state":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Move Shortcut story #%d to workflow state %d", in.StoryID, in.WorkflowStateID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	text, err := a.doActionText(ctx, requestID, name, raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}

func (a *app) doActionText(ctx context.Context, requestID, name string, raw json.RawMessage) (string, error) {
	if err := validRequestID(requestID); err != nil {
		return "", err
	}
	cl, hub, receipts := a.snapshot()
	if receipts == nil {
		return "", errors.New("Shortcut write store is not initialized")
	}
	onCommitted := func() {
		a.recordFor(cl, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
	}
	var preflight func() error
	var fn func() (string, error)
	var keyArgs any
	switch name {
	case "shortcut_create_story":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := in.validate(); err != nil {
			return "", err
		}
		keyArgs = in
		var ownerID string
		preflight = func() error {
			me, err := cl.member(ctx)
			if err != nil {
				a.recordFor(cl, err)
				return err
			}
			if !validOwnerID(me.ID) {
				return errors.New("Shortcut did not return the current member ID")
			}
			workflows, err := cl.workflows(ctx)
			if err != nil {
				a.recordFor(cl, err)
				return err
			}
			if !validState(workflows, 0, in.WorkflowStateID) {
				return errors.New("workflow_state_id is not in the current workspace workflows; no story was created")
			}
			ownerID = me.ID
			return nil
		}
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			item, err := cl.createStory(writeCtx, in.Name, in.Description, in.StoryType, in.Deadline, in.WorkflowStateID, ownerID)
			if err != nil {
				a.recordFor(cl, err)
				return "", err
			}
			onCommitted()
			title := redactedInline(item.Name, cl.token)
			if title == "" {
				title = redactedInline(in.Name, cl.token)
			}
			return fmt.Sprintf("Created Shortcut story #%d: %s", item.ID, clipText(title, maxNameChars)), nil
		}
	case "shortcut_update_story_state":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := in.validate(); err != nil {
			return "", err
		}
		keyArgs = in
		preflight = func() error {
			item, err := cl.story(ctx, in.StoryID)
			if err != nil {
				a.recordFor(cl, err)
				return err
			}
			if item.WorkflowID <= 0 {
				return errors.New("Shortcut did not return the story's workflow ID; no story was changed")
			}
			workflows, err := cl.workflows(ctx)
			if err != nil {
				a.recordFor(cl, err)
				return err
			}
			if !validState(workflows, item.WorkflowID, in.WorkflowStateID) {
				return errors.New("state must belong to the story's current workflow; no story was changed")
			}
			return nil
		}
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			if _, err := cl.updateStoryState(writeCtx, in.StoryID, in.WorkflowStateID); err != nil {
				a.recordFor(cl, err)
				return "", err
			}
			onCommitted()
			return fmt.Sprintf("Moved Shortcut story #%d to state %d", in.StoryID, in.WorkflowStateID), nil
		}
	default:
		return "", fmt.Errorf("unknown action %q", name)
	}
	key, legacyKey, err := receiptKeys(name, keyArgs)
	if err != nil {
		return "", err
	}
	text, _, err := receipts.commitWithKeys(ctx, requestID, key, legacyKey, preflight, fn)
	if err != nil {
		return "", err
	}
	return text, nil
}

func validState(workflows []workflow, workflowID, stateID int64) bool {
	for _, workflow := range workflows {
		if workflowID != 0 && workflow.ID != workflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID == stateID {
				return true
			}
		}
	}
	return false
}
