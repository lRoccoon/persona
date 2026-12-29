package memoryapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	turnMemorySummaryMaxRunes = 220
	turnMemoryMatchBefore     = 15 * time.Second
	turnMemoryMatchAfter      = 3 * time.Minute
)

// Defense-in-depth patterns for user-visible memory summaries. Entries reaching
// MainFacts have already passed kbtools and sensitivity screening; these guards
// ensure raw credentials, tokens, or internal IDs never leak to the chat UI.
var (
	turnMemoryTagRe      = lazyre.New(`(?s)<persona-[a-z0-9_-]+\b[^>]*>.*?</persona-[a-z0-9_-]+>|<[^>]+>`)
	turnMemorySecretRe   = lazyre.New(`(?i)\b(?:bearer\s+[a-z0-9._\-]{8,}|sk-[a-z0-9]{16,}|gh[pousr]_[a-z0-9]{16,}|xox[baprs]-[a-z0-9\-]{10,}|akia[0-9a-z]{16}|[a-z][a-z0-9+.\-]*://[^/\s:@]+:[^/\s@]+@|(?:api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|app[_-]?secret|password|passwd|dbpwd|private[_-]?key|authorization)\s*[:=]\s*\S+)`)
	turnMemoryInternalRe = lazyre.New(`(?i)\b(?:machine_id|session_id|conversation_id|entry_id|ext_id|node_id)\s*[:=]\s*[a-z0-9._:/-]+`)
	turnMemoryLeadingXML = lazyre.New(`(?s)^\s*(?:<persona-context\b[^>]*>.*?</persona-context>\s*)+`)
)

// TurnMemoryStore persists and lists per-turn injected reference memories.
type TurnMemoryStore interface {
	UpsertTurnMemoryInjection(ctx context.Context, rec proto.TurnMemoryRecord) error
	ListTurnMemoryInjections(ctx context.Context, conversationID string, limit int) ([]proto.TurnMemoryRecord, error)
}

// ClassifyInjectionSource maps a delivered memory entry onto a closed UI source label.
func ClassifyInjectionSource(e Entry) proto.MemoryInjectionSource {
	src := strings.ToLower(strings.TrimSpace(e.source))
	if e.workerShared {
		return proto.MemoryInjectionSourceProjectShared
	}
	if src != "" && src != "archive" && src != "local" && src != "kb" && src != "local_kb" {
		return proto.MemoryInjectionSourceExtension
	}
	return proto.MemoryInjectionSourceLocalKB
}

// SanitizeTurnMemorySummary strips control markup, blocks raw credentials, removes
// internal machine/session key-value fragments, and bounds the summary length for UI display.
func SanitizeTurnMemorySummary(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Restore escaped angle brackets only to strip markup cleanly.
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = turnMemoryTagRe.ReplaceAllString(s, " ")
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return -1
		}
		return r
	}, s)
	s = textfmt.OneLine(s)
	if s == "" || turnMemorySecretRe.MatchString(s) {
		return ""
	}
	s = strings.TrimSpace(turnMemoryInternalRe.ReplaceAllString(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > turnMemorySummaryMaxRunes {
		runes := []rune(s)
		s = strings.TrimSpace(string(runes[:turnMemorySummaryMaxRunes-1])) + "…"
	}
	return s
}

// MainFactsWithInjections renders policy-selected facts for the model prompt and
// returns the matching sanitized, user-visible TurnMemoryInjection summaries.
// Both hold the same entries, without a count or size limit of their own.
// An optional callback receives the closed reason when nothing survives; it
// never receives entry text or source ids.
func MainFactsWithInjections(entries []Entry, lang string, dedup *memrecall.TurnDedup, norm func(string) string, note ...func(reason string)) (string, []proto.AssistantEntry, []proto.TurnMemoryInjection) {
	d := prompts.StandingMemory{Language: lang}
	var sent []proto.AssistantEntry
	var injected []proto.TurnMemoryInjection
	skippedDedup, skippedContent := 0, 0
	for _, e := range entries {
		id, key := ExtensionEntryIDPrefix+e.ID(), norm(e.record.Text)
		if key == "" || dedup.Has(id, key) {
			skippedDedup++
			continue
		}
		summary := SanitizeTurnMemorySummary(e.Guarded(lang))
		if summary == "" { // a secret or bare markup: neither the model nor the owner sees it
			skippedContent++
			continue
		}
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: FactLine(e.PromptText(lang))})
		dedup.Add(id, key)
		sent = append(sent, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
		injected = append(injected, proto.TurnMemoryInjection{Summary: summary, Source: ClassifyInjectionSource(e)})
	}
	section := ""
	if len(d.Entries) > 0 {
		section = prompts.RenderReferenceFacts(d)
	}
	if len(injected) == 0 && len(entries) > 0 && len(note) > 0 {
		reason := "candidates_filtered"
		switch {
		case skippedContent > 0 && skippedDedup == 0:
			reason = "content_rejected"
		case skippedDedup > 0:
			reason = "already_injected"
		}
		note[0](reason)
	}
	return section, sent, injected
}

// TurnQueryHash produces a deterministic normalized digest of a user's turn text
// so historical transcripts from older nodes (without client_msg_id) can still match
// their recorded turn memory injections without persisting raw user text.
func TurnQueryHash(query string) string {
	cleaned := turnMemoryLeadingXML.ReplaceAllString(query, "")
	cleaned = strings.Join(strings.Fields(strings.TrimSpace(cleaned)), " ")
	if cleaned == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(cleaned))
	return hex.EncodeToString(sum[:16])
}

// RecordTurnMemoryInjection persists sanitized turn injections when a backing TurnMemoryStore is present.
func RecordTurnMemoryInjection(ctx context.Context, store any, conversationID, machineID, sessionID string, clientMsgID wireids.ClientMsgID, query string, items proto.TurnMemoryInjections, logf func(string, ...any)) {
	if len(items) == 0 || conversationID == "" {
		return
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return
	}
	rec := proto.TurnMemoryRecord{
		ConversationID: wireids.ConversationID(conversationID),
		MachineID:      wireids.MachineID(machineID),
		SessionID:      wireids.SessionID(sessionID),
		ClientMsgID:    wireids.ClientMsgID(strings.TrimSpace(clientMsgID.String())),
		QueryHash:      TurnQueryHash(query),
		DeliveredAt:    time.Now().UTC(),
		Items:          items,
	}
	if err := st.UpsertTurnMemoryInjection(ctx, rec); err != nil && logf != nil {
		logf("memory: record turn injections: %v", err)
	}
}

type sessionItemsReq struct {
	SessionID  string `json:"session_id"`
	UserInputs bool   `json:"user_inputs"`
	Strict     bool   `json:"strict"`
}

// SessionItemsID extracts session_id from a session.items request payload.
func SessionItemsID(reqRaw json.RawMessage) string {
	var p sessionItemsReq
	if json.Unmarshal(reqRaw, &p) != nil {
		return ""
	}
	return p.SessionID
}

// OverlayTurnMemoryInjections attaches persisted turn memory injections onto matching
// user items of a session.items response. When disabled, empty, or unsupported, it returns
// respRaw unchanged with zero database work.
func OverlayTurnMemoryInjections(ctx context.Context, store any, enabled bool, conversationID string, reqRaw, respRaw json.RawMessage) json.RawMessage {
	if !enabled || conversationID == "" || len(respRaw) == 0 {
		return respRaw
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return respRaw
	}
	var req sessionItemsReq
	if json.Unmarshal(reqRaw, &req) != nil || req.SessionID == "" || req.UserInputs || req.Strict {
		return respRaw
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(respRaw, &doc) != nil || doc == nil {
		return respRaw
	}
	rawItems, ok := doc["items"]
	if !ok || len(rawItems) == 0 {
		return respRaw
	}
	var items []proto.Item
	if json.Unmarshal(rawItems, &items) != nil || len(items) == 0 {
		return respRaw
	}
	hasEligibleUser := false
	for _, it := range items {
		if eligibleTurnMemoryItem(it) {
			hasEligibleUser = true
			break
		}
	}
	if !hasEligibleUser {
		return respRaw
	}
	records, err := st.ListTurnMemoryInjections(ctx, conversationID, 200)
	if err != nil || len(records) == 0 {
		return respRaw
	}
	if !ApplyTurnMemoryRecords(items, records) {
		return respRaw
	}
	encodedItems, err := json.Marshal(items)
	if err != nil {
		return respRaw
	}
	doc["items"] = encodedItems
	out, err := json.Marshal(doc)
	if err != nil {
		return respRaw
	}
	return out
}

func eligibleTurnMemoryItem(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && !it.Withdrawn && it.Injected == nil && it.Source == nil && len(it.MemoryInjections) == 0
}

// ApplyTurnMemoryRecords matches recorded turn injections onto eligible user items in place.
// Exact client_msg_id matches run first; remaining records match by normalized query digest
// within a bounded timestamp window. Returns true if any item was annotated.
func ApplyTurnMemoryRecords(items []proto.Item, records []proto.TurnMemoryRecord) bool {
	if len(items) == 0 || len(records) == 0 {
		return false
	}
	used := make([]bool, len(records))
	byClient := make(map[string]int, len(records))
	for i, r := range records {
		if r.ClientMsgID != "" && len(r.Items) > 0 {
			byClient[r.ClientMsgID.String()] = i
		}
	}
	changed := false
	// Pass 1: exact ClientMsgID match (preferred, immune to duplicate wording).
	for i := range items {
		if !eligibleTurnMemoryItem(items[i]) || items[i].ClientMsgID == "" {
			continue
		}
		idx, ok := byClient[items[i].ClientMsgID]
		if !ok || used[idx] {
			continue
		}
		items[i].MemoryInjections = records[idx].Items
		used[idx] = true
		changed = true
	}
	// Pass 2: fallback match by normalized query hash + delivery timestamp window.
	for i := range items {
		if !eligibleTurnMemoryItem(items[i]) {
			continue
		}
		h := TurnQueryHash(items[i].Text)
		if h == "" {
			continue
		}
		for idx, r := range records {
			if used[idx] || len(r.Items) == 0 || r.QueryHash == "" || r.QueryHash != h {
				continue
			}
			if !items[i].TS.IsZero() && !r.DeliveredAt.IsZero() {
				delta := items[i].TS.Sub(r.DeliveredAt)
				if delta < -turnMemoryMatchBefore || delta > turnMemoryMatchAfter {
					continue
				}
			}
			items[i].MemoryInjections = r.Items
			used[idx] = true
			changed = true
			break
		}
	}
	return changed
}
