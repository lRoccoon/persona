package node

// Read-only disk transcript reader for stopped omp sessions (runtime coverage wave 2, B2). omp is Oh My Pi and
// writes the same JSONL session entries as pi (integrations/pi/lib/map.js is the reference mapping): header lines
// {"type":"title"|"session",...} followed by one entry per line (type "message" with message.role/content blocks,
// "custom", "compaction", ...). The node maps those entries to proto.Items with the line number as Seq (the same
// convention the pi runtime uses: item ids "<line>#<within-line index>"), preserves the persisted timestamps, and
// pages with the node's after_seq / more_after contract so the extension's forward paging reads the whole transcript
// instead of the old single stopped notice.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ompTranscriptMaxBytes bounds one session file read; larger transcripts are still listed but their items are not
// mapped here (the live omp extension/pi reader owns running sessions).
const ompTranscriptMaxBytes = 64 << 20

// ompTranscriptCacheEntry is a parsed file keyed by its mtime/size stamp.
type ompTranscriptCacheEntry struct {
	mtime time.Time
	size  int64
	items []proto.Item
	lines int
}

// ompTranscriptCache keeps parsed transcripts until the file changes; at most ompTranscriptCacheMax files.
type ompTranscriptCache struct {
	mu     sync.Mutex
	byPath map[string]ompTranscriptCacheEntry
}

const ompTranscriptCacheMax = 32

func (n *Node) ompTranscriptCache() *ompTranscriptCache {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompTranscripts == nil {
		n.ompTranscripts = &ompTranscriptCache{byPath: map[string]ompTranscriptCacheEntry{}}
	}
	return n.ompTranscripts
}

// read returns the mapped items and the number of physical lines (the seq space's end).
func (c *ompTranscriptCache) read(path string) ([]proto.Item, int, time.Time, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, time.Time{}, fmt.Errorf("omp transcript %s is not a regular file", path)
	}
	if st.Size() > ompTranscriptMaxBytes {
		return nil, 0, st.ModTime(), fmt.Errorf("omp transcript exceeds the supported read size")
	}
	c.mu.Lock()
	if e, ok := c.byPath[path]; ok && e.mtime.Equal(st.ModTime()) && e.size == st.Size() {
		items := append([]proto.Item(nil), e.items...)
		c.mu.Unlock()
		return items, e.lines, st.ModTime(), nil
	}
	c.mu.Unlock()
	items, lines, err := parseOmpTranscript(path, st.ModTime())
	if err != nil {
		return nil, lines, st.ModTime(), err
	}
	c.mu.Lock()
	c.byPath[path] = ompTranscriptCacheEntry{mtime: st.ModTime(), size: st.Size(), items: items, lines: lines}
	if len(c.byPath) > ompTranscriptCacheMax {
		for k := range c.byPath {
			delete(c.byPath, k)
			break
		}
	}
	c.mu.Unlock()
	return append([]proto.Item(nil), items...), lines, st.ModTime(), nil
}

// ompEntry is the subset of a pi/omp session line the mapper reads.
type ompEntry struct {
	Type      string          `json:"type"`
	Timestamp json.RawMessage `json:"timestamp"`
	Display   *bool           `json:"display"`
	Content   json.RawMessage `json:"content"`
	Message   *ompMessage     `json:"message"`
}

type ompMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	ToolCallID   string          `json:"toolCallId"`
	IsError      bool            `json:"isError"`
	Command      string          `json:"command"`
	Output       string          `json:"output"`
	ExitCode     *int            `json:"exitCode"`
	Cancelled    bool            `json:"cancelled"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Display      *bool           `json:"display"`
}

type ompBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Redacted  bool            `json:"redacted"`
	MimeType  string          `json:"mimeType"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func parseOmpTranscript(path string, fallbackTS time.Time) ([]proto.Item, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	var out []proto.Item
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	lineNo := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		lineNo++
		out = append(out, ompLineItems(line, lineNo, fallbackTS)...)
	}
	if err := sc.Err(); err != nil {
		return out, lineNo, err
	}
	return out, lineNo, nil
}

// ompLineItems maps one JSONL line to zero or more Persona items, mirroring pi's entryItems. k is the within-line
// item index used in the positional item id.
func ompLineItems(line []byte, seq int, fallbackTS time.Time) []proto.Item {
	var e ompEntry
	if json.Unmarshal(line, &e) != nil {
		return nil // a cut or corrupt line: what parses is used, as the disk scan does
	}
	ts := ompTimestamp(e.Timestamp, fallbackTS)
	var out []proto.Item
	add := func(it proto.Item) {
		it.ID = fmt.Sprintf("%d#%d", seq, len(out))
		it.Seq = seq
		if it.TS.IsZero() {
			it.TS = ts
		}
		out = append(out, it)
	}
	notice := func(text string) {
		add(proto.Item{Role: "system", Kind: "notice", Text: text, TS: ts})
	}
	switch e.Type {
	case "compaction":
		notice("Context was compacted")
		return out
	case "branch_summary":
		notice("Returned from another branch")
		return out
	case "custom_message":
		if e.Display == nil || *e.Display {
			if text := ompTextOf(e.Content); strings.TrimSpace(text) != "" {
				notice(text)
			}
		}
		return out
	case "message":
	default:
		return nil // title/session headers, model/level changes, labels, usage, persona custom entries…
	}
	m := e.Message
	if m == nil {
		return nil
	}
	switch m.Role {
	case "user":
		for _, b := range ompBlocks(m.Content) {
			switch {
			case b.Type == "text" && strings.TrimSpace(b.Text) != "":
				add(proto.Item{Role: "user", Kind: "text", Text: b.Text, TS: ts})
			case b.Type == "image":
				add(proto.Item{Role: "user", Kind: "image", Image: ompImage(b.MimeType), TS: ts})
			}
		}
	case "assistant":
		for _, b := range ompBlocks(m.Content) {
			switch {
			case b.Type == "thinking" && b.Thinking != "" && !b.Redacted:
				add(proto.Item{Role: "assistant", Kind: "thinking", Text: b.Thinking, TS: ts})
			case b.Type == "text" && strings.TrimSpace(b.Text) != "":
				add(proto.Item{Role: "assistant", Kind: "text", Text: b.Text, TS: ts})
			case b.Type == "toolCall":
				add(proto.Item{Role: "assistant", Kind: "tool_use", ToolName: ompToolName(b.Name),
					ToolUseID: b.ID, ToolInput: ompToolInput(b.Arguments), TS: ts})
			}
		}
		switch m.StopReason {
		case "aborted":
			notice("Turn interrupted")
		case "error":
			if strings.TrimSpace(m.ErrorMessage) != "" {
				notice("Error: " + m.ErrorMessage)
			} else {
				notice("An error occurred")
			}
		case "length":
			notice("Output limit reached; the turn stopped")
		}
	case "toolResult":
		add(proto.Item{Role: "user", Kind: "tool_result", ToolUseID: m.ToolCallID, IsError: m.IsError,
			Text: ompTextOf(m.Content), TS: ts})
		for _, b := range ompBlocks(m.Content) {
			if b.Type == "image" {
				add(proto.Item{Role: "user", Kind: "image", ToolUseID: m.ToolCallID, Image: ompImage(b.MimeType), TS: ts})
			}
		}
	case "bashExecution":
		id := "bash-" + fmt.Sprint(seq)
		add(proto.Item{Role: "assistant", Kind: "tool_use", ToolName: "Bash", ToolUseID: id,
			ToolInput: json.RawMessage(`{"command":` + ompJSONString(m.Command) + `}`), TS: ts})
		isErr := m.ExitCode != nil && *m.ExitCode != 0
		text := m.Output
		if m.Cancelled {
			text = text + "\n(cancelled)"
		}
		add(proto.Item{Role: "user", Kind: "tool_result", ToolUseID: id, IsError: isErr, Text: text, TS: ts})
	case "custom":
		if m.Display == nil || *m.Display {
			if text := ompTextOf(m.Content); strings.TrimSpace(text) != "" {
				notice(text)
			}
		}
	}
	return out
}

// ompBlocks decodes a content field that is either a block array or a plain string (pi accepts both).
func ompBlocks(raw json.RawMessage) []ompBlock {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil
	}
	var blocks []ompBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		return blocks
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return []ompBlock{{Type: "text", Text: text}}
	}
	return nil
}

func ompTextOf(raw json.RawMessage) string {
	var b strings.Builder
	for _, block := range ompBlocks(raw) {
		if block.Type == "text" && block.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

func ompImage(mime string) *proto.Image {
	if strings.TrimSpace(mime) == "" {
		mime = "image/png"
	}
	return &proto.Image{Mime: mime, Lazy: true} // bytes come from session.image when that route supports it
}

// ompToolInput keeps a tool call's arguments as a JSON object; absent or non-object arguments become nil.
func ompToolInput(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" || t[0] != '{' {
		return nil
	}
	return raw
}

func ompJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ompToolName maps pi/omp tool names to the names the apps render (same table as integrations/pi/lib/map.js plus
// the SDK's common tool map).
func ompToolName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "exec", "execute", "execute_command", "exec_command", "run_command",
		"run_terminal_command", "terminal":
		return "Bash"
	case "read", "read_file":
		return "Read"
	case "write", "write_file":
		return "Write"
	case "edit", "edit_file":
		return "Edit"
	case "multi_edit", "multi-edit":
		return "MultiEdit"
	case "find", "glob":
		return "Glob"
	case "grep", "search_files":
		return "Grep"
	case "ls", "list_directory":
		return "LS"
	case "web_fetch", "web_extract":
		return "WebFetch"
	case "web_search":
		return "WebSearch"
	case "todo_write":
		return "TodoWrite"
	case "ask_user":
		return "AskUserQuestion"
	default:
		return name
	}
}

// ompTimestamp resolves a pi entry timestamp (epoch milliseconds, epoch seconds as a number or numeric string, or
// RFC 3339) to UTC; an absent or invalid value uses the stable file modification time.
func ompTimestamp(raw json.RawMessage, fallback time.Time) time.Time {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return fallback.UTC()
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return ompEpochMS(int64(n), fallback)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if ms, ok := ompNumericSeconds(s); ok {
			return ompEpochMS(ms, fallback)
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	return fallback.UTC()
}

func ompNumericSeconds(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int64(r-'0')
	}
	return n, true
}

func ompEpochMS(n int64, fallback time.Time) time.Time {
	ms := n
	if abs64(n) < 1e11 { // seconds
		ms = n * 1000
	}
	if ms <= 0 || abs64(ms) > 8.64e15 {
		return fallback.UTC()
	}
	return time.UnixMilli(ms).UTC()
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// ompItemsParams is the subset of session.items parameters the stopped-omp reader honors.
type ompItemsParams struct {
	AfterSeq  *int `json:"after_seq"`
	BeforeSeq int  `json:"before_seq"`
	Limit     int  `json:"limit"`
}

// ompDiskItemsPage answers session.items for a stopped omp session from its disk transcript, with the same paging
// contract as the node's transcript files and the runtime SDK page helper: after_seq pages forward (more_after),
// otherwise the newest limit items counted back (has_more).
func (n *Node) ompDiskItemsPage(id string, raw json.RawMessage) (map[string]any, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, lines, _, err := n.ompTranscriptCache().read(s.Path)
	if err != nil {
		return nil, err
	}
	var p ompItemsParams
	_ = json.Unmarshal(raw, &p)
	history := "omp-disk:" + id
	if p.AfterSeq != nil {
		after := *p.AfterSeq
		var rest []proto.Item
		for _, it := range items {
			if it.Seq > after {
				rest = append(rest, it)
			}
		}
		page := rest
		cut := false
		if len(page) > 500 {
			k := 500
			for k < len(page) && page[k].Seq == page[k-1].Seq {
				k++ // never split one source line's items across pages
			}
			page = page[:k]
			cut = true
		}
		toSeq := lines
		if len(page) > 0 {
			toSeq = page[len(page)-1].Seq
		}
		return map[string]any{
			"items": page, "has_more": false, "more_after": cut,
			"history": history, "from_seq": after, "to_seq": toSeq,
		}, nil
	}
	before := p.BeforeSeq
	var base []proto.Item
	for _, it := range items {
		if before <= 0 || it.Seq < before {
			base = append(base, it)
		}
	}
	limit := p.Limit
	if limit <= 0 || limit > 500 {
		limit = 80
	}
	start := max(0, len(base)-limit)
	for start > 0 && base[start].Seq == base[start-1].Seq {
		start--
	}
	page := base[start:]
	toSeq := lines
	if len(page) > 0 {
		toSeq = page[len(page)-1].Seq
	}
	return map[string]any{
		"items": page, "has_more": start > 0, "history": history, "to_seq": toSeq,
	}, nil
}

// ompDiskItem returns one positional item ("<line>#<index>") whole.
func (n *Node) ompDiskItem(id, itemID string) (proto.Item, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return proto.Item{}, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, _, _, err := n.ompTranscriptCache().read(s.Path)
	if err != nil {
		return proto.Item{}, err
	}
	for _, it := range items {
		if it.ID == itemID {
			return it, nil
		}
	}
	return proto.Item{}, fmt.Errorf("no item %s", itemID)
}
