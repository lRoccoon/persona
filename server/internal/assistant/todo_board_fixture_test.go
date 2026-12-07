//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTodoBoardProjectionFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../../spec/fixtures/todo-board/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				ClosedLimit int        `json:"closed_limit"`
				PageLimit   int        `json:"page_limit"`
				FinalRow    listedTodo `json:"final_row"`
			} `json:"input"`
			Expected struct {
				List struct {
					Todos         []listedTodo                              `json:"todos"`
					Board         json.RawMessage                           `json:"board"`
					ClosedCursors map[string]assistantwire.TodoClosedCursor `json:"closed_cursors"`
				} `json:"list"`
				Page struct {
					Todos []listedTodo `json:"todos"`
					assistantwire.TodoPageMetadata
				} `json:"page"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixtures.Cases {
		switch c.Name {
		case "folded_goal":
			t.Run(c.Name, func(t *testing.T) {
				rows := c.Expected.List.Todos
				views := make([]assistantwire.TodoSummary, len(rows))
				for i := range rows {
					views[i] = *rows[i].View
					rows[i].ChildSummary = nil
				}
				populateTodoChildSummaries(rows, views)
				populateTodoParentTitles(rows)
				got := buildTodoBoardProjectionWithOptions(rows, map[string]string{"conv_release": "Release"}, true, assistantwire.TodoCounts{Open: 1})
				got.ProjectGroups = boardProjectGroups(rows, nil, nil)
				got.PendingDecisions = []assistantwire.TodoPendingDecision{}
				data, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				assertTodoBoardFixtureJSON(t, data, c.Expected.List.Board)
			})
		case "closed_history":
			t.Run(c.Name, func(t *testing.T) {
				rows := append(append(c.Expected.List.Todos, c.Expected.Page.Todos...), c.Input.FinalRow)
				kept, cursor, more := boundedTodoList(rows, c.Input.ClosedLimit)
				if want := c.Expected.List.ClosedCursors["assistant"]; cursor != want.NextCursor || more != want.HasMore ||
					!reflect.DeepEqual(kept, c.Expected.List.Todos) {
					t.Fatalf("bounded window: cursor=%q more=%t rows=%+v", cursor, more, kept)
				}
				after, err := decodeTodoPageCursor(cursor)
				if err != nil {
					t.Fatal(err)
				}
				rawPage, next, hasMore, oversized := todoPageOf(rows, c.Input.PageLimit, &after, todoFieldsFull)
				page := make([]listedTodo, len(rawPage))
				for i, raw := range rawPage {
					if err := json.Unmarshal(raw, &page[i]); err != nil {
						t.Fatal(err)
					}
				}
				if next != c.Expected.Page.NextCursor || hasMore != c.Expected.Page.HasMore || oversized ||
					!reflect.DeepEqual(page, c.Expected.Page.Todos) {
					t.Fatalf("history page: cursor=%q more=%t rows=%+v", next, hasMore, page)
				}
				got := buildTodoBoardProjectionWithOptions(rows, nil, true, assistantwire.TodoCounts{})
				got.ProjectGroups = boardProjectGroups(rows, nil, nil)
				got.PendingDecisions = []assistantwire.TodoPendingDecision{}
				data, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				assertTodoBoardFixtureJSON(t, data, c.Expected.List.Board)
			})
		}
	}
}

func assertTodoBoardFixtureJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var actual, expected any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("wire output differs from the shared fixture:\ngot %s\nwant %s", got, want)
	}
}
