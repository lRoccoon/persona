package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

type createArgs struct {
	BoardID int64  `json:"board_id"`
	Name    string `json:"name"`
}

type statusArgs struct {
	BoardID  int64  `json:"board_id"`
	ItemID   int64  `json:"item_id"`
	ColumnID string `json:"column_id"`
	Label    string `json:"label"`
}

// The longest item name and status label: the validation, the tool schemas and the page state check use them.
const (
	maxNameChars  = 500
	maxLabelChars = 100
)

func validText(value string, limit int) error {
	if strings.TrimSpace(value) == "" || len([]rune(value)) > limit {
		return errors.New("text must be nonempty and within the extension limit")
	}
	for _, r := range value {
		if r == 0 || unicode.IsControl(r) {
			return errors.New("text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if in.BoardID <= 0 {
		return errors.New("board ID must be positive")
	}
	return validText(in.Name, maxNameChars)
}

func (in statusArgs) validate() error {
	if in.BoardID <= 0 || in.ItemID <= 0 {
		return errors.New("board and item IDs must be positive")
	}
	if err := validText(in.ColumnID, 100); err != nil {
		return err
	}
	return validText(in.Label, maxLabelChars)
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	return describeActionWithToken(name, raw, "")
}

func describeActionWithToken(name string, raw json.RawMessage, token string) (map[string]any, error) {
	var summary string
	switch name {
	case "monday_create_item":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Create monday item in board %d\nTitle: %s", in.BoardID, redactedInline(in.Name, token))
	case "monday_update_status":
		var in statusArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Update monday item %d on board %d\nColumn %s → %s", in.ItemID, in.BoardID, redactedInline(in.ColumnID, token), redactedInline(in.Label, token))
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	c, hub, receipts := a.snapshot()
	if receipts == nil {
		return nil, errors.New("monday write receipt store is unavailable")
	}
	var preflight func() error
	var fn func() (string, error)
	var keyArgs any
	switch name {
	case "monday_create_item":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyArgs = in
		preflight = func() error {
			if c == nil || c.token == "" {
				return errors.New("monday personal API token is not configured")
			}
			_, err := c.board(ctx, in.BoardID)
			a.record(c, err)
			return err
		}
		fn = func() (string, error) {
			item, err := c.createItem(ctx, in.BoardID, in.Name)
			a.record(c, err)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Created monday item #%d: %s", item.ID, redactedInline(item.Name, c.token)), nil
		}
	case "monday_update_status":
		var in statusArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyArgs = in
		preflight = func() error {
			if c == nil || c.token == "" {
				return errors.New("monday personal API token is not configured")
			}
			board, err := c.board(ctx, in.BoardID)
			a.record(c, err)
			if err != nil {
				return err
			}
			if !statusLabelExists(board, in.ColumnID, in.Label) {
				return errors.New("label must already exist on the selected status column; no label was created")
			}
			return nil
		}
		fn = func() (string, error) {
			_, err := c.updateStatusColumn(ctx, in.BoardID, in.ItemID, in.ColumnID, in.Label)
			a.record(c, err)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Updated monday item #%d to %s", in.ItemID, redactedInline(in.Label, c.token)), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	keyData, _ := json.Marshal(keyArgs)
	text, executed, err := receipts.commitWithPreflight(ctx, requestID, name+":"+string(keyData), preflight, fn)
	if err != nil {
		return nil, err
	}
	if executed && hub != nil {
		_ = hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}

func statusLabelExists(board board, columnID, label string) bool {
	for _, column := range board.Columns {
		if column.ID != columnID || column.Type != "status" {
			continue
		}
		var settings struct {
			Labels          map[string]string `json:"labels"`
			LabelsPositions map[string]int    `json:"labels_positions"`
		}
		if json.Unmarshal([]byte(column.SettingsStr), &settings) != nil {
			return false
		}
		for _, name := range settings.Labels {
			if name == label {
				return true
			}
		}
	}
	return false
}
