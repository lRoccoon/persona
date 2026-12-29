// Package mcp serves the token-usage tools over the Model Context Protocol: line-delimited JSON-RPC 2.0 on a reader
// and a writer. The reads go through the store and never change it; the two budget tools are the only writes, and they
// touch only the budgets file.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

const (
	protocolVersion = "2025-06-18"
	serverName      = "token-usage"
	serverVersion   = "0.1.0"

	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// Tool is one tool of the server. Read marks a tool that never changes anything.
type Tool struct {
	Name, About string
	Read        bool
	Schema      map[string]any
}

// Summaries and rankings share dimensions. Changes compare groups across periods.
func usageDimensions() []string {
	return []string{"model", "machine", "launcher", "day"}
}

func usageRangeProp() map[string]any {
	return enumProp("Use yesterday for the previous calendar day, month_to_date for this month through today and last_month for the previous month in the reporting time zone. 30d is a rolling window.",
		[]string{"today", yesterday, "7d", "30d", monthToDate, lastMonth})
}

func usageFilterProp() map[string]any {
	schema := object(usageFilterFields())
	schema["minProperties"] = 1
	schema["description"] = "Include only records matching every exact name before grouping or ranking. Omit for all records."
	return schema
}

// Tools returns the tools in the order the server lists them.
func Tools() []Tool {
	return []Tool{
		{Name: "usage_summary", Read: true, About: "Summarize recorded token usage, trends and rankings. Use group_by=model for totals and model leaders in one snapshot. Only rolling ranges and today include a previous period.",
			Schema: object(map[string]any{
				"range":    usageRangeProp(),
				"filter":   usageFilterProp(),
				"group_by": enumProp("Return just this breakdown", usageDimensions()),
			}, "range")},
		{Name: "usage_top", Read: true, About: "Rank models, machines, launchers or days by recorded counts in the selected period. Day rankings include only dates with matching records in the reporting time zone. Use usage_summary for the full trend and usage_changes for differences between periods.",
			Schema: object(map[string]any{
				"range":  usageRangeProp(),
				"filter": usageFilterProp(),
				"metric": enumProp("Rank by total tokens (default), input, output, cache writes, cache reads or request count. Equal counts sort by name.", usage.ChangeMetrics()),
				"dim":    enumProp("Rank by this dimension", usageDimensions()),
				"n":      map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum entries to return (default 8)"},
			}, "range", "dim")},
		changeTool(),
		{Name: "budget_status", Read: true, About: "Report each local token budget, recorded usage, tokens remaining or over the limit, its next reset date, and a pace forecast for the elapsed calendar period in the reporting time zone. pace_status is on_track, at_risk, exceeded or insufficient_data. period_elapsed_ratio is reported for every valid budget, tokens_per_hour and projected_total when the period is far enough along to forecast, and projected_exhaustion_at when at risk; fields that do not apply are omitted. These are user-defined budgets, not provider quotas.",
			Schema: object(map[string]any{})},
		{Name: "budget_set", About: "设置一个预算：某个模型或全部模型的每日或每周上限。已有同一范围和周期的预算会被替换。",
			Schema: object(map[string]any{
				"model": map[string]any{"type": "string", "description": "模型名；省略表示全部模型"},
				"span":  enumProp("周期", []string{"day", "week"}),
				"limit": map[string]any{"type": "integer", "minimum": 1, "description": "上限，单位是 token"},
			}, "span", "limit")},
		{Name: "budget_delete", About: "删除一个预算。",
			Schema: object(map[string]any{
				"model": map[string]any{"type": "string", "description": "模型名；省略表示全部模型的那个"},
				"span":  enumProp("周期", []string{"day", "week"}),
			}, "span")},
	}
}

func object(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func enumProp(desc string, values []string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

const maxLineBytes = 8 << 20

// readBoundedLine reads one '\n'-terminated line up to limit bytes so an unbounded stdin stream cannot exhaust memory.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > limit {
			return nil, fmt.Errorf("request line exceeds %d byte limit", limit)
		}
		buf = append(buf, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

// Serve reads requests from in and writes one answer per request to out, until in ends or ctx is done.
func Serve(ctx context.Context, in io.Reader, out io.Writer, st *store.Store, bf *budget.File, loc *time.Location, now func() time.Time) error {
	r := bufio.NewReader(in)
	s := &server{st: st, bf: bf, loc: loc, now: now}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readBoundedLine(r, maxLineBytes)
		if len(bytes.TrimSpace(line)) > 0 {
			if reply := s.handle(line); reply != nil {
				if _, werr := out.Write(append(reply, '\n')); werr != nil {
					return werr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type server struct {
	st  *store.Store
	bf  *budget.File
	loc *time.Location
	now func() time.Time
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *server) handle(line []byte) []byte {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		return reply(nil, nil, &rpcError{Code: codeParse, Message: "Parse error"})
	}
	if req.JSONRPC != "2.0" || req.Method == nil || !validID(req.ID) {
		return reply(nil, nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}
	if len(req.ID) == 0 {
		return nil
	}
	result, rerr := s.dispatch(*req.Method, req.Params)
	return reply(req.ID, result, rerr)
}

func validID(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return true
	}
	switch c := t[0]; {
	case c == '"', c == '-', c >= '0' && c <= '9', c == 'n':
		return true
	}
	return false
}

func reply(id json.RawMessage, result any, err *rpcError) []byte {
	if id == nil {
		id = json.RawMessage("null")
	}
	r := response{JSONRPC: "2.0", ID: id, Error: err}
	if err == nil {
		b, merr := json.Marshal(result)
		if merr != nil {
			r.Error = &rpcError{Code: codeInternal, Message: merr.Error()}
		} else {
			r.Result = b
		}
	}
	out, _ := json.Marshal(r)
	return out
}

func (s *server) dispatch(method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "version": serverVersion},
		}, nil
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return s.list(), nil
	case "tools/call":
		return s.call(params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "Method not found"}
	}
}

func (s *server) list() any {
	type listed struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"inputSchema"`
	}
	tools := Tools()
	out := make([]listed, 0, len(tools))
	for _, t := range tools {
		out = append(out, listed{Name: t.Name, Description: t.About, InputSchema: t.Schema})
	}
	return map[string]any{"tools": out}
}

func (s *server) call(params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "参数不是合法的 JSON"}
	}
	res, err := s.run(p.Name, p.Arguments)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return toolResult(res), nil
}

// checkFields enforces the exact property names advertised by tools/list. Decoding
// straight into a Go struct can silently turn a misspelled or null model into
// an omitted model, which targets the global budget.
func checkFields(name string, args json.RawMessage) error {
	if len(args) == 0 {
		return nil // The tool handles missing required arguments.
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return errors.New("tool arguments must be an object")
	}
	for _, tool := range Tools() {
		if tool.Name != name {
			continue
		}
		props := tool.Schema["properties"].(map[string]any)
		for key, value := range fields {
			if _, ok := props[key]; !ok {
				return fmt.Errorf("%s has no argument %q", name, key)
			}
			if bytes.Equal(value, []byte("null")) {
				return fmt.Errorf("%s argument %q cannot be null", name, key)
			}
		}
		break
	}
	return nil
}

// run does one tool's work.
func (s *server) run(name string, args json.RawMessage) (any, error) {
	if err := checkFields(name, args); err != nil {
		return nil, err
	}
	switch name {
	case "usage_summary":
		return s.summary(args)
	case "usage_top":
		return s.top(args)
	case "usage_changes":
		return s.changes(args)
	case "budget_status":
		return s.status()
	case "budget_set":
		return s.set(args)
	case "budget_delete":
		return s.del(args)
	default:
		return nil, fmt.Errorf("没有叫 %q 的工具", name)
	}
}

func toolResult(v any) any {
	b, _ := json.Marshal(v)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": v,
	}
}

func toolError(msg string) any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": msg}},
		"isError": true,
	}
}
