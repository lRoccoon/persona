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
	"unicode/utf8"
)

// maxTextChars is the longest description or comment Jira accepts (jira.text.field.character.limit, 32,767 on Jira Cloud).
const maxTextChars = 32767

const actionWriteTimeout = 30 * time.Second

func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, actionWriteTimeout)
}

type createArgs struct {
	ProjectID   string `json:"project_id"`
	IssueTypeID string `json:"issuetype_id"`
	Summary     string `json:"summary"`
	Description string `json:"description"`
	AssigneeID  string `json:"assignee_id"`
}

type commentArgs struct {
	Key  string `json:"key"`
	Body string `json:"body"`
}

// createKeyFields mirrors the legacy alphabetical JSON key order so
// legacy plaintext receipts on disk remain verifiable after upgrades.
type createKeyFields struct {
	Assignee    *accountRef `json:"assignee,omitempty"`
	Description string      `json:"description,omitempty"`
	IssueType   idRef       `json:"issuetype"`
	Project     idRef       `json:"project"`
	Summary     string      `json:"summary"`
}

type createReceiptKey struct {
	Action string          `json:"action"`
	Fields createKeyFields `json:"fields"`
}

// commentReceiptKey mirrors the legacy alphabetical JSON key order.
type commentReceiptKey struct {
	Action string `json:"action"`
	Body   string `json:"body"`
	Key    string `json:"key"`
}

func hashReceiptKey(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (in createArgs) validate() error {
	if validID(in.ProjectID, 64) != nil || validID(in.IssueTypeID, 64) != nil {
		return errors.New("invalid project or issue type ID")
	}
	summaryRunes := utf8.RuneCountInString(in.Summary)
	if summaryRunes == 0 || strings.TrimSpace(in.Summary) == "" || summaryRunes > 255 || hasControlOrBiDi(in.Summary) {
		return errors.New("summary is required, single-line without control characters, and at most 255 characters")
	}
	if utf8.RuneCountInString(in.Description) > maxTextChars {
		return errors.New("description is too long: Jira accepts at most 32767 characters")
	}
	if hasMultilineControlOrBiDi(in.Description) {
		return errors.New("description contains unsupported control characters")
	}
	if in.AssigneeID != "" && validID(in.AssigneeID, 128) != nil {
		return errors.New("invalid assignee ID")
	}
	return nil
}

func (in commentArgs) validate() error {
	if err := validKey(in.Key); err != nil {
		return err
	}
	if strings.TrimSpace(in.Body) == "" || utf8.RuneCountInString(in.Body) > maxTextChars {
		return errors.New("comment body is required and at most 32767 characters")
	}
	if hasMultilineControlOrBiDi(in.Body) {
		return errors.New("comment body contains unsupported control characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

// describeActionWithToken builds the approval summary shown to the owner.
// Dynamic draft fields are normalized and redacted once for display while the
// submitted draft itself stays unchanged.
func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	var summary string
	switch name {
	case "jira_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		var b strings.Builder
		b.WriteString("Create Jira issue: ")
		b.WriteString(redactedInline(in.Summary, token))
		b.WriteString("\nProject ID: ")
		b.WriteString(redactedInline(in.ProjectID, token))
		b.WriteString("\nIssue type ID: ")
		b.WriteString(redactedInline(in.IssueTypeID, token))
		if in.AssigneeID != "" {
			b.WriteString("\nAssignee ID: ")
			b.WriteString(redactedInline(in.AssigneeID, token))
		}
		if in.Description != "" {
			b.WriteString("\nDescription:\n")
			b.WriteString(redactedMultiline(in.Description, token))
		}
		summary = b.String()
	case "jira_comment":
		var in commentArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = "Comment on Jira issue " + redactedInline(in.Key, token) + ":\n" + redactedMultiline(in.Body, token)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	cli, store, hub := a.snapshot()
	var key, legacyKey string
	var preflight func() error
	var fn func() (string, error)
	switch name {
	case "jira_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyFields := createKeyFields{
			Description: in.Description,
			IssueType:   idRef{ID: in.IssueTypeID},
			Project:     idRef{ID: in.ProjectID},
			Summary:     in.Summary,
		}
		if in.AssigneeID != "" {
			keyFields.Assignee = &accountRef{AccountID: in.AssigneeID}
		}
		keyData, err := json.Marshal(createReceiptKey{Action: name, Fields: keyFields})
		if err != nil {
			return nil, err
		}
		legacyKey = string(keyData)
		key = hashReceiptKey(keyData)
		preflight = func() error {
			types, err := cli.issueTypes(ctx, in.ProjectID)
			if err != nil {
				a.recordFor(cli, err)
				return err
			}
			for _, typ := range types {
				if typ.ID == in.IssueTypeID && !typ.Subtask {
					return nil
				}
			}
			return errors.New("issue type does not belong to this project or is a subtask")
		}
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			payload := createPayloadFields{
				Project:   idRef{ID: in.ProjectID},
				IssueType: idRef{ID: in.IssueTypeID},
				Summary:   in.Summary,
			}
			if in.Description != "" {
				doc := adfDocument(in.Description)
				payload.Description = &doc
			}
			if in.AssigneeID != "" {
				payload.Assignee = &accountRef{AccountID: in.AssigneeID}
			}
			item, err := cli.create(writeCtx, createRequest{Fields: payload})
			if err != nil {
				a.recordFor(cli, err)
				return "", err
			}
			issueKey := oneLine(clipText(strings.TrimSpace(item.Key), 128))
			if issueKey == "" {
				return "", errors.New("Jira returned no issue key")
			}
			a.recordFor(cli, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Created Jira issue " + redactedInline(issueKey, clientToken(cli)), nil
		}
	case "jira_comment":
		var in commentArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyData, err := json.Marshal(commentReceiptKey{Action: name, Body: in.Body, Key: in.Key})
		if err != nil {
			return nil, err
		}
		legacyKey = string(keyData)
		key = hashReceiptKey(keyData)
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			if err := cli.comment(writeCtx, in.Key, in.Body); err != nil {
				a.recordFor(cli, err)
				return "", err
			}
			a.recordFor(cli, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Commented on Jira issue " + redactedInline(in.Key, clientToken(cli)), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	text, _, err := store.commitWithKeys(ctx, requestID, key, legacyKey, preflight, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
