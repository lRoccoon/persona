package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	maxURLChars   = 4096
	maxTitleChars = 255
)

type addArgs struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Notes string `json:"notes,omitempty"`
	Tags  string `json:"tags,omitempty"`
}

func (in addArgs) validate() error {
	if len([]rune(in.URL)) > maxURLChars || hasUnsafeRune(in.URL) {
		return errors.New("bookmark URL must be a valid HTTPS URL without embedded credentials or control characters")
	}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("bookmark URL must be a valid HTTPS URL without embedded credentials")
	}
	if strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > maxTitleChars {
		return errors.New("bookmark title must be nonempty and at most 255 characters")
	}
	for _, r := range in.Title {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("bookmark title contains unsupported control characters")
		}
	}
	if len([]rune(in.Notes)) > 65536 || len(in.Tags) > 1000 {
		return errors.New("bookmark notes or tags exceed the documented limits")
	}
	for _, r := range in.Notes {
		if (r == 0 || unicode.IsControl(r)) && r != '\n' && r != '\t' {
			return errors.New("bookmark notes contain unsupported control characters")
		}
		if isBiDiControl(r) {
			return errors.New("bookmark notes contain unsupported bidirectional control characters")
		}
	}
	for _, r := range in.Tags {
		if (r == 0 || unicode.IsControl(r)) && r != '\n' && r != '\t' {
			return errors.New("bookmark tags contain unsupported control characters")
		}
		if isBiDiControl(r) {
			return errors.New("bookmark tags contain unsupported bidirectional control characters")
		}
	}
	tags := strings.Fields(in.Tags)
	if len(tags) > 100 || strings.Contains(in.Tags, ",") {
		return errors.New("bookmark tags must be space-separated and at most 100 tags")
	}
	for _, tag := range tags {
		if len([]rune(tag)) > 255 {
			return errors.New("each bookmark tag must be at most 255 characters")
		}
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	if name != "pinboard_add" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in addArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "url", "title", "notes", "tags"); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := "Add a private read-later Pinboard bookmark\nTitle: " + redactedInline(in.Title, token) + "\nURL: " + redactedInline(in.URL, token)
	if in.Notes != "" {
		summary += "\nNotes: " + redactedMultiline(in.Notes, token)
	}
	if in.Tags != "" {
		summary += "\nTags: " + redactedInline(in.Tags, token)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Refuse a canceled entry before touching the receipt state machine.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "pinboard_add" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in addArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "url", "title", "notes", "tags"); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, receipts := a.snapshot()
	if c == nil || c.token == "" {
		return nil, asPreWriteErr(errNotConfigured)
	}
	if receipts == nil {
		// Never substitute a throwaway store: it would silently break per-request-id
		// idempotency and singleflight.
		return nil, errStoreUnavailable
	}
	keyData, _ := json.Marshal(in)
	key := name + ":" + string(keyData)
	text, _, err := receipts.commitCtx(ctx, requestID, key, func() (string, error) {
		// Detach the leader's cancellation so it cannot abort the in-flight write
		// or kill merged waiters; bound the write itself instead. The timer is
		// created only inside the leader's function, never on non-leader paths.
		writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelWrite()
		if err := c.add(writeCtx, in.URL, in.Title, in.Notes, in.Tags); err != nil {
			return "", err
		}
		// Bound the first-success side effects to the real remote write itself.
		// This closure runs outside the store lock and exactly once per id, so a
		// canceled leader with no waiters still records sync state and invalidates
		// the page exactly once; waiters and done replays never run it.
		a.record(c, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return "Added private read-later Pinboard bookmark: " + redactedInline(in.Title, c.token), nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
