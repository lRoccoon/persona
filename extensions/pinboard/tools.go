package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var tagSchema = map[string]any{"type": "string", "maxLength": 300}

var readTools = []tool{
	{Name: "pinboard_recent", Description: "List the current user's most recent Pinboard bookmarks, optionally filtered by up to three space-separated tags. Returns title, URL, notes, tags and read-later state.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"tags": tagSchema}}},
	{Name: "pinboard_all", Description: "Page through the current user's Pinboard archive with start/results and optional up-to-three-tag filtering. Use the returned next start when present.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"tags": tagSchema, "start": map[string]any{"type": "integer", "minimum": 0}}}},
	{Name: "pinboard_tags", Description: "List the current user's Pinboard tags with usage counts, useful for choosing a documented tag filter or new bookmark tags.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	focusTool(),
}

var actionTools = []tool{
	{Name: "pinboard_add", Description: "Add a private read-later Pinboard bookmark. replace=no prevents overwriting an existing URL; shared=no and toread=yes are explicit. This tool can modify remote Pinboard data and is listed under confirm_always in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.",
		InputSchema: map[string]any{"type": "object", "required": []string{"url", "title"}, "properties": map[string]any{
			"url": map[string]any{"type": "string", "format": "uri"}, "title": map[string]any{"type": "string", "minLength": 1, "maxLength": maxTitleChars},
			"notes": map[string]any{"type": "string", "maxLength": 65536}, "tags": map[string]any{"type": "string", "maxLength": 1000, "description": "Space-separated tags: at most 100, each at most 255 characters, without commas"},
		}}},
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if name == "pinboard_focus" {
		return a.focusTool(ctx, raw)
	}
	c, _, _ := a.snapshot()
	if c == nil {
		return "", errNotConfigured
	}
	switch name {
	case "pinboard_recent":
		var in struct {
			Tags string `json:"tags"`
		}
		if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "tags"); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		items, err := c.recent(ctx, in.Tags)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		text := redactSecretsMultiline(formatBookmarks(items, c.token), c.token)
		return clipFocusOutput(text, maxFocusOutputRunes, maxFocusOutputBytes), nil
	case "pinboard_all":
		var in struct {
			Tags  string `json:"tags"`
			Start int    `json:"start"`
		}
		if err := decodeStrictObject(raw, maxArgsBytes, &in, true, "tags", "start"); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		items, err := c.all(ctx, in.Tags, in.Start)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString(formatBookmarks(items, c.token))
		if len(items) == pageSize {
			if in.Start+len(items) <= maxArchiveStart {
				fmt.Fprintf(&b, "\nNext start: %d\n", in.Start+len(items))
			} else {
				b.WriteString("\nArchive limit reached; narrow the tags or use search to find older bookmarks.\n")
			}
		}
		text := redactSecretsMultiline(b.String(), c.token)
		return clipFocusOutput(text, maxFocusOutputRunes, maxFocusOutputBytes), nil
	case "pinboard_tags":
		var in struct{}
		if err := decodeStrictObject(raw, maxArgsBytes, &in, true); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		items, err := c.tags(ctx)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, item := range items {
			tag := clipText(redactedInline(item.Tag, c.token), 255)
			fmt.Fprintf(&b, "- %s: %d\n", tag, item.Count)
		}
		if len(items) == 0 {
			b.WriteString("No tags.\n")
		}
		text := redactSecretsMultiline(b.String(), c.token)
		return clipFocusOutput(text, maxFocusOutputRunes, maxFocusOutputBytes), nil
	}
	return "", fmt.Errorf("no tool %s", name)
}

// formatBookmarks renders recent/all bookmarks. Every dynamic field is
// normalized and redacted with the configured token before clipText bounds it,
// so a credential crossing a 500 or 1000 rune clip boundary cannot leave a
// recognizable prefix behind. A URL that carries credentials is dropped.
func formatBookmarks(items []bookmark, tokens ...string) string {
	if len(items) == 0 {
		return "No bookmarks in this view.\n"
	}
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	var b strings.Builder
	for _, item := range items {
		description := clipText(redactedInline(item.Description, token), 500)
		href := safeBookmarkDisplayLink(item.Href, token)
		tags := redactedInline(item.Tags, token)
		toRead := redactedInline(item.ToRead, token)
		saved := redactedInline(item.Time, token)
		fmt.Fprintf(&b, "- %s\n  URL: %s\n  Tags: %s | read later: %s | saved: %s\n", description, href, tags, toRead, saved)
		if item.Extended != "" {
			notes := clipText(redactedMultiline(item.Extended, token), 1000)
			b.WriteString("  Notes: " + notes + "\n")
		}
	}
	return b.String()
}
