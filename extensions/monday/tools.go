package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var idSchema = map[string]any{"type": "integer", "minimum": 1}

var readTools = []tool{
	{Name: "monday_boards", Description: "List accessible monday boards with exact board IDs and URLs. No arbitrary GraphQL is accepted; only the documented boards query is used.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}},
	{Name: "monday_items", Description: "Read items in an exact monday board with items_page cursor pagination. Includes names, IDs, status/column values and timestamps.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"board_id"}, "properties": map[string]any{"board_id": idSchema, "cursor": map[string]any{"type": "string", "maxLength": 2048}}}},
	{Name: "monday_board", Description: "Read a monday board's column IDs, types and settings needed to select an existing status label before writing.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"board_id"}, "properties": map[string]any{"board_id": idSchema}}},
	focusTool(),
}

var actionTools = []tool{
	{Name: "monday_create_item", Description: "Create an item in an exact monday board. Only board_id and item_name are sent; no arbitrary column values or board changes. It can modify remote monday.com data and is listed under confirm_always in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"board_id", "name"}, "properties": map[string]any{"board_id": idSchema, "name": map[string]any{"type": "string", "minLength": 1, "maxLength": maxNameChars}}}},
	{Name: "monday_update_status", Description: "Update an existing status column to an existing label. Does not create labels or change arbitrary columns. It can modify remote monday.com data and is listed under confirm_always in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"board_id", "item_id", "column_id", "label"}, "properties": map[string]any{
			"board_id": idSchema, "item_id": idSchema, "column_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 100}, "label": map[string]any{"type": "string", "minLength": 1, "maxLength": maxLabelChars},
		}}},
}

func decode(raw json.RawMessage, out any) error {
	return decodeStrictObject(raw, maxArgsBytes, out, true)
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	switch name {
	case "monday_boards", "monday_items", "monday_board":
	case "monday_focus":
		return a.focusTool(ctx, raw)
	default:
		// Unknown tool names are reported before any argument decoding.
		return "", fmt.Errorf("no tool %s", name)
	}
	var in struct {
		BoardID int64  `json:"board_id"`
		Cursor  string `json:"cursor"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	c, _, _ := a.snapshot()
	if c == nil || c.token == "" {
		return "", errors.New("monday personal API token is not configured")
	}
	token := c.token
	switch name {
	case "monday_boards":
		items, err := c.boards(ctx)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, item := range items {
			fmt.Fprintf(&b, "- Board #%d: %s\n  URL: %s\n", item.ID, clipText(redactedInline(item.Name, token), 500), safeBoardLink(item.URL, token))
		}
		if len(items) >= maxBoards {
			fmt.Fprintf(&b, "Only the first %d boards are shown.\n", maxBoards)
		}
		return clipText(b.String(), 90000), nil
	case "monday_items":
		page, err := c.items(ctx, in.BoardID, in.Cursor)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, item := range page.Items {
			b.WriteString(formatItemWithToken(item, token))
		}
		if len(page.Items) == 0 {
			b.WriteString("No items in this board.\n")
		}
		if page.Cursor != "" {
			fmt.Fprintf(&b, "Next cursor: %s\n", redactedInline(page.Cursor, token))
		}
		return clipText(b.String(), 90000), nil
	case "monday_board":
		item, err := c.board(ctx, in.BoardID)
		a.record(c, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Board #%d: %s\n", item.ID, redactedInline(item.Name, token))
		for _, column := range item.Columns {
			fmt.Fprintf(&b, "- Column %s: %s | type: %s | settings: %s\n", redactedInline(column.ID, token), clipText(redactedInline(column.Title, token), 500), redactedInline(column.Type, token), clipText(redactedInline(column.SettingsStr, token), 10000))
		}
		return clipText(b.String(), 90000), nil
	}
	return "", fmt.Errorf("no tool %s", name)
}

func formatItem(item item) string {
	return formatItemWithToken(item, "")
}

// formatItemWithToken renders one item entry with every remote field
// normalized and redacted once from its own source text.
func formatItemWithToken(item item, token string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- Item #%d: %s\n  Updated: %s\n", item.ID, clipText(redactedInline(item.Name, token), 500), redactedInline(item.UpdatedAt, token))
	for _, column := range item.ColumnValues {
		if column.Text != "" {
			fmt.Fprintf(&b, "  %s: %s\n", redactedInline(column.ID, token), clipText(redactedInline(column.Text, token), 1000))
		}
	}
	return b.String()
}
