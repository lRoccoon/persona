package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var dreamStyleExtraURLRe = lazyre.New(`(?i)\b(?:www\.[a-z0-9-]+\.[a-z]{2,}|mailto:)`)

const (
	memoryDreamStyleKey            = "assistant.memory_dream_style"
	memoryDreamStyleTimeout        = 90 * time.Second
	memoryDreamStyleInterval       = 24 * time.Hour
	memoryDreamStyleMinEdits       = 3
	memoryDreamStyleMaxEntities    = 5
	memoryDreamStyleMaxDiffs       = 12
	memoryDreamStyleDiffMaxRunes   = 400
	memoryDreamStyleDiffMaxBytes   = 1200
	memoryDreamStyleMaxPages       = 10
	memoryDreamStyleMaxWatermarks  = 1024
	memoryDreamStyleModelMaxTokens = 400
	memoryDreamStyleLookbackDays   = 90
)

type memoryDreamSentStore interface {
	SentAsUsers(ctx context.Context, before int64, limit int, connector string) ([]db.SentAsUser, int64, error)
}

var _ memoryDreamSentStore = (*db.DB)(nil)

type memoryDreamStyleEntityState struct {
	LastProcessedID int64     `json:"last_processed_id"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type memoryDreamStyleProgress struct {
	CheckedAt time.Time                              `json:"checked_at,omitzero"`
	Entities  map[string]memoryDreamStyleEntityState `json:"entities,omitempty"`
}

type dreamStyleEditRow struct {
	ID                  int64
	Source              string
	Conversation        string
	ContactID           string
	ExtraAliases        []string
	AllowPersonFallback bool
	Before              string
	After               string
	OriginMachine       string
	OriginSession       string
	OriginExtension     string
}

type dreamStyleEntityRef struct {
	Kind         string // kb.KindChat or kb.KindPerson
	ID           string
	Key          string // "<kind>:<id>"
	CurrentStyle string
	Locked       bool
	PeerKeys     []string
}

type dreamStyleCandidate struct {
	Entity       dreamStyleEntityRef
	SeedSource   string
	SeedConv     string
	SeedContact  string
	AllowPerson  bool
	Rows         []dreamStyleEditRow // newest -> oldest as scanned
	MaxRowID     int64
	ExtraAliases map[string]bool
}

// memoryDreamStyle distills per-contact / per-chat communication_style preferences from
// owner-edited approval sends recorded in sent_as_user, gated by per-entity edit count
// threshold (>= 3) and independent per-entity watermarks so advancing one entity never
// swallows below-threshold edits belonging to another entity.
func (s *Service) memoryDreamStyle(ctx context.Context) {
	h := s.hello(ctx)
	if h.Assistant.Standby {
		return
	}
	st := s.store()
	if st == nil {
		return
	}
	ledger, ok := st.(memoryDreamSentStore)
	if !ok {
		return
	}
	cfg := s.settings(ctx)
	if !s.memoryDreamingOn(ctx, cfg) {
		return
	}
	machine := s.confirmedMainMachine(ctx, cfg)
	if !s.sameMachine(machine, cfg.MachineID) {
		return
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil || e.Store == nil || e.Store.ReadOnly() || !s.knowledge.Writable(ctx) {
		return
	}

	var progress memoryDreamStyleProgress
	if _, err := st.Setting(ctx, memoryDreamStyleKey, &progress); err != nil {
		s.logf("memory dreaming (style): read progress: %v", err)
		return
	}
	if !progress.CheckedAt.IsZero() && time.Since(progress.CheckedAt) < memoryDreamStyleInterval {
		return
	}

	inboxCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return
	}
	visCfg := inboxCfg.Visibility

	cutoff := time.Now().UTC().AddDate(0, 0, -memoryDreamStyleLookbackDays)
	rows, okScan := scanDreamStyleSentRows(ctx, ledger, cutoff)
	if !okScan || len(rows) == 0 {
		return
	}
	var oldestScannedID int64
	for _, r := range rows {
		if r.ID > 0 && (oldestScannedID == 0 || r.ID < oldestScannedID) {
			oldestScannedID = r.ID
		}
	}

	var devices []Device
	devicesLoaded := false
	getDevices := func() []Device {
		if !devicesLoaded {
			devices = s.devices(ctx)
			devicesLoaded = true
		}
		return devices
	}

	originCache := map[string]bool{}
	grouped := map[string]*dreamStyleCandidate{}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		parsed, ok := parseDreamStyleEditRow(row)
		if !ok {
			continue
		}
		if s.memoryDreamStyleOriginBlocked(ctx, cfg, parsed.OriginMachine, parsed.OriginSession, parsed.OriginExtension, visCfg, getDevices(), originCache) {
			continue
		}
		ref, ok := resolveDreamStyleEntity(e, parsed.Source, parsed.Conversation, parsed.ContactID, parsed.AllowPersonFallback)
		if !ok {
			continue
		}
		if parsed.ID <= dreamStyleMaxWatermark(progress, ref.PeerKeys) {
			continue
		}
		cand := grouped[ref.Key]
		if cand == nil {
			cand = &dreamStyleCandidate{
				Entity:       ref,
				SeedSource:   parsed.Source,
				SeedConv:     parsed.Conversation,
				SeedContact:  parsed.ContactID,
				AllowPerson:  parsed.AllowPersonFallback,
				ExtraAliases: map[string]bool{},
			}
			grouped[ref.Key] = cand
		}
		cand.Rows = append(cand.Rows, parsed)
		if parsed.ID > cand.MaxRowID {
			cand.MaxRowID = parsed.ID
		}
		if parsed.Conversation != "" {
			cand.ExtraAliases[parsed.Conversation] = true
		}
		if parsed.ContactID != "" {
			cand.ExtraAliases[parsed.ContactID] = true
		}
		for _, alias := range parsed.ExtraAliases {
			if alias != "" {
				cand.ExtraAliases[alias] = true
			}
		}
	}

	var candidates []*dreamStyleCandidate
	for _, cand := range grouped {
		if len(cand.Rows) >= memoryDreamStyleMinEdits {
			candidates = append(candidates, cand)
		}
	}
	if len(candidates) == 0 {
		return
	}
	slices.SortStableFunc(candidates, func(a, b *dreamStyleCandidate) int {
		if c := cmp.Compare(b.MaxRowID, a.MaxRowID); c != 0 {
			return c
		}
		return cmp.Compare(a.Entity.Key, b.Entity.Key)
	})

	lang := outboundTonePromptLanguage(s.lang(ctx))
	distilledAttempts := 0
	checkedAtSaved := false

	for _, cand := range candidates {
		if ctx.Err() != nil || distilledAttempts >= memoryDreamStyleMaxEntities {
			break
		}
		verified, allowed := s.verifyDreamStyleEntity(ctx, e, cand, visCfg)
		if !allowed {
			continue
		}
		if verified.Key != cand.Entity.Key {
			continue
		}
		if verified.Locked {
			// Skip LLM when the user or an extension locked communication_style, and
			// advance this entity's watermark safely so future runs do not spin on it.
			if s.memoryDreamCanCommit(ctx, cfg, machine) && s.knowledge.Writable(ctx) {
				setDreamStyleWatermark(&progress, verified.Key, cand.MaxRowID, time.Now().UTC(), oldestScannedID, cutoff)
				if err := st.PutSetting(ctx, memoryDreamStyleKey, progress); err != nil {
					s.logf("memory dreaming (style): checkpoint locked entity %s: %v", verified.Key, err)
				}
			}
			continue
		}
		if verified.CurrentStyle != "" {
			if _, safeCur := ownerStyleProfileContentSafe(verified.CurrentStyle); !safeCur || !s.memoryDreamStyleKBWriteAllowed(ctx, verified.CurrentStyle, "") {
				// Existing profile carries unsafe/sensitive signals: fail closed without sending it to LLM.
				continue
			}
		}

		// Filter diffs through kbWriteCheckOf / exitPolicy BEFORE enforcing the >= 3 threshold
		// and before calling the distillation model.
		var cleanRows []dreamStyleEditRow
		for _, r := range cand.Rows {
			if ctx.Err() != nil {
				return
			}
			if !s.memoryDreamStyleKBWriteAllowed(ctx, r.Before+"\n"+r.After, r.OriginSession) {
				continue
			}
			cleanRows = append(cleanRows, r)
			if len(cleanRows) >= memoryDreamStyleMaxDiffs {
				break
			}
		}
		if len(cleanRows) < memoryDreamStyleMinEdits {
			continue
		}
		// Present edits chronologically (oldest -> newest).
		slices.Reverse(cleanRows)
		promptDiffs := make([]prompts.MemoryDreamStyleDiff, len(cleanRows))
		for i, r := range cleanRows {
			bClip, aClip := clipDreamStyleDiffPair(r.Before, r.After, memoryDreamStyleDiffMaxRunes, memoryDreamStyleDiffMaxBytes)
			promptDiffs[i] = prompts.MemoryDreamStyleDiff{Before: bClip, After: aClip}
		}

		if !s.memoryDreamCanCommit(ctx, cfg, machine) || !s.knowledge.Writable(ctx) {
			return
		}
		if !checkedAtSaved {
			// Throttle failed model attempts once per interval, matching memoryDream.
			progress.CheckedAt = time.Now().UTC()
			if err := st.PutSetting(ctx, memoryDreamStyleKey, progress); err != nil {
				s.logf("memory dreaming (style): save progress: %v", err)
				return
			}
			checkedAtSaved = true
		}

		distilledAttempts++
		currentTag, diffsTag, beforeTag, afterTag := newDreamStyleNonceTags(verified.CurrentStyle, promptDiffs)
		entityKindLabel := "chat"
		if verified.Kind == kb.KindPerson {
			entityKindLabel = "person"
		}
		sysPrompt := prompts.RenderMemoryDreamStyle(prompts.MemoryDreamStyle{
			Language:   lang,
			CurrentTag: currentTag,
			DiffsTag:   diffsTag,
			BeforeTag:  beforeTag,
			AfterTag:   afterTag,
		})
		userPrompt := prompts.RenderMemoryDreamStyleInput(prompts.MemoryDreamStyleInput{
			EntityKind:   entityKindLabel,
			CurrentStyle: verified.CurrentStyle,
			CurrentTag:   currentTag,
			DiffsTag:     diffsTag,
			BeforeTag:    beforeTag,
			AfterTag:     afterTag,
			Diffs:        promptDiffs,
		})

		var result struct {
			NoChange           bool   `json:"no_change"`
			CommunicationStyle string `json:"communication_style"`
		}
		if err := s.models().PurposeModel("kb").JSONMax(ctx, sysPrompt, userPrompt, memoryDreamStyleModelMaxTokens, &result); err != nil {
			if ctx.Err() == nil && !ai.IsPaused(err) {
				s.logf("memory dreaming (style): model request failed for %s", verified.Key)
			}
			if ai.IsPaused(err) || ctx.Err() != nil {
				return
			}
			continue
		}

		rawStyle := strings.TrimSpace(result.CommunicationStyle)
		if result.NoChange || rawStyle == "" {
			if !s.memoryDreamCanCommit(ctx, cfg, machine) || !s.knowledge.Writable(ctx) {
				return
			}
			setDreamStyleWatermark(&progress, verified.Key, cand.MaxRowID, time.Now().UTC(), oldestScannedID, cutoff)
			if err := st.PutSetting(ctx, memoryDreamStyleKey, progress); err != nil {
				s.logf("memory dreaming (style): checkpoint progress: %v", err)
			}
			continue
		}

		nonceTags := []string{currentTag, diffsTag, beforeTag, afterTag}
		cleanStyle, valid := s.validateDreamStyleOutput(ctx, rawStyle, verified.CurrentStyle, promptDiffs, nonceTags)
		if !valid {
			continue
		}

		// Double fail-closed verification right before writing back to KB.
		if !s.memoryDreamCanCommit(ctx, cfg, machine) || !s.knowledge.Writable(ctx) {
			return
		}
		freshInboxCfg, freshErr := s.inboxConfigFresh(ctx)
		if freshErr != nil {
			return
		}
		reverified, stillAllowed := s.verifyDreamStyleEntity(ctx, e, cand, freshInboxCfg.Visibility)
		if !stillAllowed || reverified.Key != verified.Key {
			continue
		}
		if reverified.Locked {
			setDreamStyleWatermark(&progress, reverified.Key, cand.MaxRowID, time.Now().UTC(), oldestScannedID, cutoff)
			if err := st.PutSetting(ctx, memoryDreamStyleKey, progress); err != nil {
				s.logf("memory dreaming (style): checkpoint locked entity %s: %v", reverified.Key, err)
			}
			continue
		}
		if reverified.CurrentStyle != verified.CurrentStyle {
			// Concurrent update to communication_style happened during the model call;
			// skip writing and leave watermark untouched so a later run sees the fresh value.
			continue
		}

		if cleanStyle != reverified.CurrentStyle {
			if _, writeErr := e.ApplyCommunicationStyle(reverified.Kind, reverified.ID, verified.CurrentStyle, cleanStyle); writeErr != nil {
				if errors.Is(writeErr, kb.ErrStyleConflict) {
					// Atomic CAS detected a concurrent update after reverification;
					// do not clobber it and leave watermark untouched for a later run.
					continue
				}
				if !errors.Is(writeErr, kb.ErrFieldLocked) {
					s.logf("memory dreaming (style): write %s: %v", reverified.Key, writeErr)
					continue
				}
			}
		}

		setDreamStyleWatermark(&progress, reverified.Key, cand.MaxRowID, time.Now().UTC(), oldestScannedID, cutoff)
		if err := st.PutSetting(ctx, memoryDreamStyleKey, progress); err != nil {
			s.logf("memory dreaming (style): checkpoint progress: %v", err)
		}
	}
}

func scanDreamStyleSentRows(ctx context.Context, ledger memoryDreamSentStore, cutoff time.Time) ([]db.SentAsUser, bool) {
	var (
		before int64
		out    []db.SentAsUser
	)
	for range memoryDreamStyleMaxPages {
		if ctx.Err() != nil {
			return nil, false
		}
		page, next, err := ledger.SentAsUsers(ctx, before, db.SentAsUserMost, "")
		if err != nil {
			return nil, false
		}
		reachedCutoff := false
		for _, row := range page {
			if !row.At.IsZero() && row.At.Before(cutoff) {
				reachedCutoff = true
				break
			}
			out = append(out, row)
		}
		if reachedCutoff || next <= 0 || next == before {
			break
		}
		before = next
	}
	return out, true
}

func parseNodeSentConversationMessagePath(p string) (string, bool) {
	segs := strings.Split(strings.Trim(strings.TrimSpace(p), "/"), "/")
	if len(segs) == 3 &&
		segs[0] == "conversations" && segs[1] != "" && segs[1] != "*" &&
		segs[2] == "messages" {
		return segs[1], true
	}
	if len(segs) == 5 &&
		segs[0] == "conversations" && segs[1] != "" && segs[1] != "*" &&
		segs[2] == "messages" && segs[3] != "" && segs[3] != "*" &&
		segs[4] == "replies" {
		return segs[1], true
	}
	return "", false
}

// parseDreamStyleEditRow strictly validates one sent_as_user ledger row against the
// repository's actual write paths (outbound_messages.go and extmgr/sent_ledger.go:RecordNodeSent).
// Missing/corrupt JSON, non-delivered outcomes, bot identity, unedited sends, pure whitespace
// changes, placeholder/truncation pseudo-diffs, and deterministic PII all fail closed.
func parseDreamStyleEditRow(row db.SentAsUser) (dreamStyleEditRow, bool) {
	if row.ID <= 0 || row.RecalledAt != nil {
		return dreamStyleEditRow{}, false
	}
	source := strings.TrimSpace(row.Connector)
	if source == "" || strings.TrimSpace(row.Text) == "" || len(row.LetThrough) == 0 || len(row.Target) == 0 || len(row.Origin) == 0 {
		return dreamStyleEditRow{}, false
	}

	var through struct {
		Kind       string  `json:"kind"`
		Outcome    *string `json:"outcome"`
		EditedFrom string  `json:"edited_from"`
		AnsweredBy string  `json:"answered_by"`
	}
	if json.Unmarshal(row.LetThrough, &through) != nil {
		return dreamStyleEditRow{}, false
	}
	if through.Kind != "card" || strings.TrimSpace(through.AnsweredBy) != "" || strings.TrimSpace(through.EditedFrom) == "" {
		return dreamStyleEditRow{}, false
	}

	var target struct {
		Chat           string          `json:"chat"`
		Conversation   string          `json:"conversation"`
		Thread         string          `json:"thread"`
		FeedID         string          `json:"feed_id"`
		ResolvedTarget string          `json:"resolved_target"`
		Channel        string          `json:"channel"`
		Identity       string          `json:"identity"`
		Connector      string          `json:"connector"`
		Method         string          `json:"method"`
		Path           string          `json:"path"`
		AccountID      string          `json:"account_id"`
		Recipient      json.RawMessage `json:"recipient"`
		To             json.RawMessage `json:"to"`
		Cc             json.RawMessage `json:"cc"`
		Bcc            json.RawMessage `json:"bcc"`
	}
	if json.Unmarshal(row.Target, &target) != nil {
		return dreamStyleEditRow{}, false
	}

	identity := strings.TrimSpace(target.Identity)
	if through.Outcome != nil {
		// outbound_messages.go path: outcome must be strictly "sent" (never pending,
		// already_delivered, failed_or_unknown, refused, unavailable) and identity must be "user".
		if strings.TrimSpace(*through.Outcome) != "sent" {
			return dreamStyleEditRow{}, false
		}
		if identity != "user" {
			return dreamStyleEditRow{}, false
		}
	} else {
		// extmgr/sent_ledger.go RecordNodeSent (lark.sent): recorded strictly after 2xx
		// delivery on the owner's gated API, without an outcome field and without bot identity.
		pathConv, okPath := parseNodeSentConversationMessagePath(target.Path)
		targetConv := strings.TrimSpace(target.Conversation)
		if source != connector.Lark ||
			strings.ToUpper(strings.TrimSpace(target.Method)) != "POST" ||
			!okPath ||
			targetConv == "" ||
			targetConv != pathConv {
			return dreamStyleEditRow{}, false
		}
		if identity != "" && identity != "user" {
			return dreamStyleEditRow{}, false
		}
	}

	var origin struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Extension string `json:"extension"`
	}
	if json.Unmarshal(row.Origin, &origin) != nil {
		return dreamStyleEditRow{}, false
	}
	originMachine := strings.TrimSpace(origin.MachineID)
	originSession := strings.TrimSpace(origin.SessionID)
	originExt := strings.TrimSpace(origin.Extension)
	if originMachine == "" || originSession == "" || originExt != "" {
		return dreamStyleEditRow{}, false
	}

	before, after, okDiff := cleanDreamStyleDiffPair(through.EditedFrom, row.Text)
	if !okDiff {
		return dreamStyleEditRow{}, false
	}

	conv, contactID, aliases, allowPerson, okTarget := extractDreamStyleTarget(source, target.Chat, target.Conversation, target.Thread, target.FeedID, target.ResolvedTarget, target.Channel, target.AccountID, target.Recipient, target.To, target.Cc, target.Bcc)
	if !okTarget {
		return dreamStyleEditRow{}, false
	}

	return dreamStyleEditRow{
		ID:                  row.ID,
		Source:              source,
		Conversation:        conv,
		ContactID:           contactID,
		ExtraAliases:        aliases,
		AllowPersonFallback: allowPerson,
		Before:              before,
		After:               after,
		OriginMachine:       originMachine,
		OriginSession:       originSession,
		OriginExtension:     originExt,
	}, true
}

func decodeStringOrList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		if s := strings.TrimSpace(single); s != "" {
			return []string{s}
		}
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		var out []string
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func extractDreamStyleTarget(
	source, chat, conversation, thread, feedID, resolvedTarget, channel, accountID string,
	recipientRaw, toRaw, ccRaw, bccRaw json.RawMessage,
) (conv, contactID string, aliases []string, allowPerson bool, ok bool) {
	seen := map[string]bool{}
	addAlias := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		if !seen[v] {
			seen[v] = true
			aliases = append(aliases, v)
		}
		if s := messageTarget(v); s != "" && !seen[s] {
			seen[s] = true
			aliases = append(aliases, s)
		}
		if f, ok := larkChatFeed(v); ok && !seen[f] {
			seen[f] = true
			aliases = append(aliases, f)
		}
	}
	for _, raw := range []string{chat, conversation, thread, feedID, resolvedTarget, channel} {
		addAlias(raw)
	}

	toList := decodeStringOrList(toRaw)
	ccList := decodeStringOrList(ccRaw)
	bccList := decodeStringOrList(bccRaw)
	recList := decodeStringOrList(recipientRaw)
	for _, list := range [][]string{toList, ccList, bccList, recList} {
		for _, item := range list {
			addAlias(item)
		}
	}

	primary := strings.TrimSpace(chat)
	if primary == "" {
		primary = strings.TrimSpace(conversation)
	}
	if primary == "" {
		primary = strings.TrimSpace(thread)
	}

	if source == "mail" {
		multiRecipient := len(toList) > 1 || len(ccList) > 0 || len(bccList) > 0 || len(recList) > 1
		if multiRecipient {
			return "", "", nil, false, false
		}
		if primary == "" {
			switch {
			case len(toList) == 1:
				primary = toList[0]
			case len(recList) == 1:
				primary = recList[0]
			}
		}
		if primary == "" {
			return "", "", nil, false, false
		}
		norm := normalizeOwnerStyleTarget(source, primary)
		if norm.empty() {
			return "", "", nil, false, false
		}
		acct := strings.TrimSpace(accountID)
		lowerConv := strings.ToLower(norm.conversation)
		convOut := norm.conversation
		emailOut := ""
		if strings.Contains(lowerConv, "@") {
			if acct != "" {
				prefix := strings.ToLower(acct) + "-"
				if rest, hadPrefix := strings.CutPrefix(lowerConv, prefix); hadPrefix {
					emailOut = rest
				} else {
					emailOut = lowerConv
					convOut = acct + "-" + lowerConv
					addAlias(convOut)
				}
			} else {
				emailOut = lowerConv
			}
			if emailOut != "" {
				addAlias(emailOut)
			}
		}
		allowPerson = !multiRecipient && emailOut != ""
		return convOut, emailOut, aliases, allowPerson, true
	}

	if primary == "" {
		return "", "", nil, false, false
	}
	norm := normalizeOwnerStyleTarget(source, primary)
	if norm.empty() {
		return "", "", nil, false, false
	}
	// Only an explicit Lark user open_id (ou_*) is an unambiguous 1:1 direct contact
	// without an existing kb.Chat. Never treat oc_* or numeric feed IDs as Person targets.
	allowPerson = isLarkFamilySource(norm.source) && strings.HasPrefix(norm.conversation, "ou_")
	if allowPerson {
		contactID = norm.conversation
	}
	return norm.conversation, contactID, aliases, allowPerson, true
}

func normalizeDreamStylePrivacyText(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' { // i18n-ignore: ASCII fullwidth normalization for PII screening
			return r - '！' + '!' // i18n-ignore: ASCII fullwidth normalization for PII screening
		}
		return r
	}, html.UnescapeString(s))
}

func isDreamStyleNoisePayload(s string) bool {
	if s == "" {
		return true
	}
	if withoutURLs := strings.TrimSpace(ownerStyleBareURLRe.ReplaceAllString(s, " ")); !stringContainsLetter(withoutURLs) {
		return true
	}
	if (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s)) {
		return true
	}
	if strings.Contains(s, "```") || strings.Contains(s, "~~~") {
		blocks, nonFenced := splitToneFencedBlocks(s)
		if startsWithToneFence(s) && len(blocks) == 0 {
			return true
		}
		if len(blocks) > 0 {
			prose := strings.TrimSpace(strings.Join(nonFenced, " "))
			if utf8.RuneCountInString(prose) < 10 || !stringContainsLetter(prose) {
				return true
			}
		}
	}
	lines := strings.Split(s, "\n")
	if len(lines) >= 5 {
		logLike := 0
		for _, l := range lines {
			if ownerStyleLogPrefixRe.MatchString(l) || strings.HasPrefix(l, "panic:") || strings.HasPrefix(l, "Traceback (") {
				logLike++
			}
		}
		if logLike*2 >= len(lines) {
			return true
		}
	}
	return false
}

func stripDreamStyleExplicitTruncationMarker(s string) (trimmed string, hadMarker bool) {
	trimmed = strings.TrimSpace(s)
	for _, suffix := range []string{"[Message truncated]", "[message truncated]", "[truncated]"} {
		if before, ok := strings.CutSuffix(trimmed, suffix); ok {
			return strings.TrimSpace(before), true
		}
	}
	return trimmed, false
}

func stripDreamStyleEllipsis(s string) (trimmed string, hadEllipsis bool) {
	trimmed = strings.TrimSpace(s)
	for _, suffix := range []string{"...", "…"} {
		if before, ok := strings.CutSuffix(trimmed, suffix); ok {
			return strings.TrimSpace(before), true
		}
	}
	return trimmed, false
}

func isDreamStyleTruncationPseudoDiff(rawBefore, rawAfter, normBefore, normAfter string) bool {
	bTrim, bExplicit := stripDreamStyleExplicitTruncationMarker(normBefore)
	aTrim, aExplicit := stripDreamStyleExplicitTruncationMarker(normAfter)
	if bExplicit || aExplicit {
		if bTrim == "" || aTrim == "" || bTrim == aTrim {
			return true
		}
		if bExplicit && strings.HasPrefix(aTrim, bTrim) {
			return true
		}
		if aExplicit && strings.HasPrefix(bTrim, aTrim) {
			return true
		}
	}

	rawBeforeRunes := utf8.RuneCountInString(rawBefore)
	rawAfterRunes := utf8.RuneCountInString(rawAfter)
	bEllipTrim, bHasEllip := stripDreamStyleEllipsis(normBefore)
	aEllipTrim, aHasEllip := stripDreamStyleEllipsis(normAfter)
	bClippedEllip := bHasEllip && rawBeforeRunes >= ownerStyleClippedMinRune
	aClippedEllip := aHasEllip && rawAfterRunes >= ownerStyleClippedMinRune
	if bClippedEllip && (bEllipTrim == "" || bEllipTrim == aEllipTrim || strings.HasPrefix(aEllipTrim, bEllipTrim)) {
		return true
	}
	if aClippedEllip && (aEllipTrim == "" || aEllipTrim == bEllipTrim || strings.HasPrefix(bEllipTrim, aEllipTrim)) {
		return true
	}

	if rawBeforeRunes >= connector.SentTextMost || rawAfterRunes >= connector.SentTextMost {
		if strings.HasPrefix(normBefore, normAfter) || strings.HasPrefix(normAfter, normBefore) {
			return true
		}
		if bHasEllip && bEllipTrim != "" && strings.HasPrefix(normAfter, bEllipTrim) {
			return true
		}
		if aHasEllip && aEllipTrim != "" && strings.HasPrefix(normBefore, aEllipTrim) {
			return true
		}
	}
	return false
}

func cleanDreamStyleDiffSide(raw string) string {
	s := stripUnsafeToneControls(normalizeToneNewlines(raw))
	rawLines := strings.Split(s, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		compact := strings.Join(strings.Fields(line), " ")
		if compact == "" {
			continue
		}
		out = append(out, compact)
	}
	return strings.Join(out, "\n")
}

func cleanDreamStyleDiffPair(rawBefore, rawAfter string) (before, after string, ok bool) {
	if !utf8.ValidString(rawBefore) || !utf8.ValidString(rawAfter) {
		return "", "", false
	}
	before = cleanDreamStyleDiffSide(rawBefore)
	after = cleanDreamStyleDiffSide(rawAfter)
	if before == "" || after == "" {
		return "", "", false
	}
	normBefore := strings.Join(strings.Fields(before), " ")
	normAfter := strings.Join(strings.Fields(after), " ")
	if normBefore == "" || normAfter == "" || normBefore == normAfter {
		return "", "", false
	}
	if isDreamStyleTruncationPseudoDiff(rawBefore, rawAfter, normBefore, normAfter) {
		return "", "", false
	}

	strippedBefore := strings.Join(strings.Fields(stripOwnerStyleAttachments(before)), " ")
	strippedAfter := strings.Join(strings.Fields(stripOwnerStyleAttachments(after)), " ")
	if utf8.RuneCountInString(strippedBefore) < ownerStyleMinSampleRunes || !stringContainsLetter(strippedBefore) ||
		utf8.RuneCountInString(strippedAfter) < ownerStyleMinSampleRunes || !stringContainsLetter(strippedAfter) {
		return "", "", false
	}
	if strippedBefore == strippedAfter {
		return "", "", false
	}
	if isDreamStyleNoisePayload(after) || isDreamStyleNoisePayload(before) {
		return "", "", false
	}
	if kb.PrivateProfileLine(before) || kb.PrivateProfileLine(after) {
		return "", "", false
	}
	if hasOutboundPrivacySignal(normalizeDreamStylePrivacyText(before)) ||
		hasOutboundPrivacySignal(normalizeDreamStylePrivacyText(after)) {
		return "", "", false
	}
	return before, after, true
}

func clipDreamStyleDiffPair(before, after string, maxRunes, maxBytes int) (string, string) {
	if utf8.RuneCountInString(before) <= maxRunes && len(before) <= maxBytes &&
		utf8.RuneCountInString(after) <= maxRunes && len(after) <= maxBytes {
		return before, after
	}
	br := []rune(before)
	ar := []rune(after)
	pre := 0
	for pre < len(br) && pre < len(ar) && br[pre] == ar[pre] {
		pre++
	}
	suf := 0
	for suf < len(br)-pre && suf < len(ar)-pre && br[len(br)-1-suf] == ar[len(ar)-1-suf] {
		suf++
	}
	bClip := clipDreamStyleRunesAround(br, pre, len(br)-suf, maxRunes, maxBytes)
	aClip := clipDreamStyleRunesAround(ar, pre, len(ar)-suf, maxRunes, maxBytes)
	return bClip, aClip
}

func clipDreamStyleRunesAround(runes []rune, diffStart, diffEnd, maxRunes, maxBytes int) string {
	s := string(runes)
	if len(runes) <= maxRunes && len(s) <= maxBytes {
		return s
	}
	if diffStart < 0 {
		diffStart = 0
	}
	if diffEnd < diffStart {
		diffEnd = diffStart
	}
	if diffEnd > len(runes) {
		diffEnd = len(runes)
	}
	// Reserve room for up to two ellipsis markers ("…").
	budgetRunes := max(maxRunes-2, 16)
	start := 0
	end := len(runes)
	if len(runes) > budgetRunes {
		diffLen := diffEnd - diffStart
		if diffLen >= budgetRunes {
			start = diffStart
			end = min(diffStart+budgetRunes, len(runes))
		} else {
			pad := (budgetRunes - diffLen) / 2
			start = max(diffStart-pad, 0)
			end = start + budgetRunes
			if end > len(runes) {
				end = len(runes)
				start = max(end-budgetRunes, 0)
			}
		}
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	b.WriteString(strings.TrimSpace(string(runes[start:end])))
	if end < len(runes) {
		b.WriteString("…")
	}
	res := b.String()
	if utf8.RuneCountInString(res) > maxRunes || len(res) > maxBytes {
		return clipOwnerStyleBudget(res, maxRunes, maxBytes)
	}
	return res
}

// memoryDreamStyleOriginBlocked enforces fail-closed origin session isolation:
// requires the owner's own assistant machine and a positively verified personal
// non-guest, non-extension, non-lark-agent, non-isolated, non-health, non-Just-me
// session with no pending info-tag turn, no excluded OriginInbox item, no isolated/redacted
// linked Todo, and no sensitive conversation category.
func (s *Service) memoryDreamStyleOriginBlocked(
	ctx context.Context,
	cfg Settings,
	machine, session, ext string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []Device,
	cache map[string]bool,
) bool {
	if machine == "" || session == "" || ext != "" {
		return true
	}
	cacheKey := machine + "\x00" + session
	if blocked, ok := cache[cacheKey]; ok {
		return blocked
	}
	blocked := s.checkDreamStyleOriginBlocked(ctx, cfg, machine, session, visCfg, devices)
	cache[cacheKey] = blocked
	return blocked
}

func (s *Service) checkDreamStyleOriginBlocked(
	ctx context.Context,
	cfg Settings,
	machine, session string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []Device,
) bool {
	if !s.sameMachine(machine, cfg.MachineID) {
		return true
	}
	if s.dreamStyleOriginSessionIsGuest(ctx, session) {
		return true
	}
	originKind, originRef, untrusted := s.dreamStyleOriginSessionInfo(ctx, session)
	if untrusted {
		return true
	}
	if originKind == OriginInbox && originRef != "" && s.ownerStyleInboxItemIDExcluded(ctx, originRef, visCfg) {
		return true
	}
	if s.infoTagWaiting.Has(session) {
		return true
	}

	verifiedPersonal := false
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return true
	}
	dirMach := s.directionMachine(ctx, cfg, session)
	if cwd := s.callerCwd(ctx, dirMach, session); cwd != "" {
		if runSpace(proto.Session{Cwd: cwd}) != "" {
			return true
		}
		verifiedPersonal = true
	}
	noted, err := s.readNotedSpaces(ctx, []string{session})
	if err != nil {
		return true
	}
	if sp, ok := noted[session]; ok {
		if sp != "" {
			return true
		}
		verifiedPersonal = true
	}

	seenMachines := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(strings.TrimSpace(mid))
		if mid == "" || seenMachines[mid] {
			return false
		}
		seenMachines[mid] = true
		if s.justMeNow(mid, session) {
			return true
		}
		if c, ok := s.session(ctx, mid, session); ok {
			if spaceOf(c) != "" || runSpace(c) != "" {
				return true
			}
			if !(s.isLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "") &&
				!(c.Status == proto.StatusOffline && c.Space == "" && c.Cwd == "") {
				verifiedPersonal = true
			}
		}
		if del, ok, delErr := s.deletedConversation(ctx, mid, session); delErr != nil || (ok && del.Space != "") {
			return true
		} else if ok {
			verifiedPersonal = true
		}
		return false
	}
	if checkMachine(machine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(dirMach) {
		return true
	}
	for _, d := range devices {
		if checkMachine(d.ID) {
			return true
		}
	}
	if !verifiedPersonal {
		// Fail closed whenever no authoritative source confirms personal space "".
		return true
	}

	// If durable conversation categories exist, reject any conversation carrying sensitive categories
	// (or fail closed if the category store cannot be read).
	if st, durable := s.store().(infoCategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return true
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := normalCategories(cats)
			if pol := policyOf(infoUse{Categories: norm, Known: true}); pol.NoKBWrite || pol.Redact || pol.ConfirmOutbound {
				return true
			}
		}
	}

	// Check every Todo (open or completed) tied to this session so a completed health/isolated
	// task cannot bypass isolation during the daily dream pass.
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return true
	}
	var related []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		matched := t.Origin == session || (t.Supervision != nil && t.Supervision.Supervisor == session)
		if !matched {
			for _, ag := range t.Agents {
				if ag.SessionID == session {
					matched = true
					break
				}
			}
		}
		if matched {
			related = append(related, *t)
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range related {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return true
			}
		}
		if s.ownerStyleTodoBlocked(ctx, t) {
			return true
		}
	}
	return false
}

func (s *Service) dreamStyleOriginSessionIsGuest(ctx context.Context, session string) bool {
	if session == "" {
		return true
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return true
	}
	return b.m[session] != nil
}

func (s *Service) dreamStyleOriginSessionInfo(ctx context.Context, session string) (origin, ref string, untrusted bool) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return "", "", true
	}
	o := b.m[session]
	b.mu.Unlock()
	if o == nil {
		return "", "", false
	}
	if o.Origin == OriginLarkAgent || o.Origin == OriginExtension || o.Ext != "" {
		return o.Origin, o.Ref, true
	}
	return o.Origin, strings.TrimSpace(o.Ref), false
}

func (s *Service) memoryDreamStyleKBWriteAllowed(ctx context.Context, text, session string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if check := kbWriteCheckOf(ctx); check != nil {
		if err := check(text); err != nil {
			return false
		}
	}
	if session != "" {
		if s.infoTagWaiting.Has(session) {
			return false
		}
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false
		}
	}
	// Background dreaming fails closed when info.tag fails or times out, rather than writing untagged
	// content into the knowledge base.
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	if tagState == privacy.TagTimedOut() {
		return false
	}
	pol := policyOf(info)
	return !pol.NoKBWrite && !pol.Redact
}

// resolveDreamStyleEntity maps (source, conversation) to an existing canonical KB chat
// (preferring exact/crosswalked kb.Chat) or, strictly when no kb.Chat exists and
// allowPersonFallback is true, an unambiguous existing kb.Person. Never creates entities.
func resolveDreamStyleEntity(e *kb.Engine, source, conv, contactID string, allowPersonFallback bool) (dreamStyleEntityRef, bool) {
	if e == nil || e.Store == nil || source == "" || conv == "" {
		return dreamStyleEntityRef{}, false
	}
	target := ownerStyleTarget{source: source, conversation: conv, isDirect: allowPersonFallback}
	if allowPersonFallback {
		if contactID != "" {
			target.contactID = contactID
		} else {
			target.contactID = conv
		}
	}
	chats, okChats := resolveOwnerStyleChats(e, target)
	if !okChats {
		return dreamStyleEntityRef{}, false
	}
	if len(chats) > 0 {
		// Sort deterministically by chat ID so crosswalked peers (e.g. lark-f_cw and
		// larksync-oc_cw) always collapse onto the exact same canonical entity key
		// regardless of which source recorded a given edit row.
		sort.Slice(chats, func(i, j int) bool { return chats[i].ID < chats[j].ID })
		hasGroup, hasNonGroup := false, false
		locked := false
		peerKeys := make([]string, 0, len(chats))
		var canonical *kb.Chat
		for _, c := range chats {
			if c == nil || c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
			if c.Kind == "group" {
				hasGroup = true
			} else {
				hasNonGroup = true
			}
			if kbwire.TaggingFieldLocked(&c.Tagging, "communication_style") {
				locked = true
			}
			peerKeys = append(peerKeys, kb.KindChat+":"+c.ID)
			if canonical == nil && strings.TrimSpace(c.CommunicationStyle) != "" {
				canonical = c
			}
		}
		if hasGroup && hasNonGroup {
			return dreamStyleEntityRef{}, false
		}
		if canonical == nil {
			canonical = chats[0]
		}
		return dreamStyleEntityRef{
			Kind:         kb.KindChat,
			ID:           canonical.ID,
			Key:          kb.KindChat + ":" + canonical.ID,
			CurrentStyle: kb.SanitizeCommunicationStyle(canonical.CommunicationStyle),
			Locked:       locked,
			PeerKeys:     peerKeys,
		}, true
	}

	if !allowPersonFallback {
		return dreamStyleEntityRef{}, false
	}
	people, okPeople := resolveOwnerStyleDirectPeople(e, target, nil)
	if !okPeople || len(people) == 0 {
		return dreamStyleEntityRef{}, false
	}
	allPeople, okSib := expandDreamStylePeopleSiblingsStrict(e, people)
	if !okSib || len(allPeople) == 0 {
		return dreamStyleEntityRef{}, false
	}
	locked := false
	peerKeys := make([]string, 0, len(allPeople))
	var canonical *kb.Person
	for _, p := range allPeople {
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			return dreamStyleEntityRef{}, false
		}
		if kbwire.TaggingFieldLocked(&p.Tagging, "communication_style") {
			locked = true
		}
		peerKeys = append(peerKeys, kb.KindPerson+":"+p.ID)
		if canonical == nil && strings.TrimSpace(p.CommunicationStyle) != "" {
			canonical = p
		}
	}
	if canonical == nil {
		canonical = allPeople[0]
	}
	return dreamStyleEntityRef{
		Kind:         kb.KindPerson,
		ID:           canonical.ID,
		Key:          kb.KindPerson + ":" + canonical.ID,
		CurrentStyle: kb.SanitizeCommunicationStyle(canonical.CommunicationStyle),
		Locked:       locked,
		PeerKeys:     peerKeys,
	}, true
}

func expandDreamStylePeopleSiblingsStrict(e *kb.Engine, people []*kb.Person) ([]*kb.Person, bool) {
	seen := map[string]bool{}
	var out []*kb.Person
	for _, p := range people {
		sibs, ok := ownerStylePersonSiblingsStrict(e, p)
		if !ok {
			return nil, false
		}
		for _, sp := range sibs {
			if sp == nil || seen[sp.ID] {
				continue
			}
			if sp.Status == "ignored" || sp.Status == "self" {
				return nil, false
			}
			seen[sp.ID] = true
			out = append(out, sp)
		}
	}
	if len(out) > 1 && !ownerStyleDirectPeopleConsistent(out) {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, true
}

// verifyDreamStyleEntity re-reads the target entity strictly and enforces every Wave E-2
// visibility, quarantine, bot, sensitivity, and lock guard fail-closed.
func (s *Service) verifyDreamStyleEntity(
	ctx context.Context,
	e *kb.Engine,
	cand *dreamStyleCandidate,
	visCfg *assistantwire.InboxVisibilityConfig,
) (dreamStyleEntityRef, bool) {
	if e == nil || e.Store == nil || cand == nil {
		return dreamStyleEntityRef{}, false
	}
	ref, ok := resolveDreamStyleEntity(e, cand.SeedSource, cand.SeedConv, cand.SeedContact, cand.AllowPerson)
	if !ok {
		return dreamStyleEntityRef{}, false
	}
	target := ownerStyleTarget{source: cand.SeedSource, conversation: cand.SeedConv}
	if ref.Kind == kb.KindChat {
		chats, okChats := resolveOwnerStyleChats(e, target)
		if !okChats || len(chats) == 0 {
			return dreamStyleEntityRef{}, false
		}
		allGroup := true
		for _, c := range chats {
			if c == nil || c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
			if c.Kind != "group" {
				allGroup = false
			}
			if kbEntitySensitive(e, c.Tagging, c.Projects) ||
				kbChatDirectPersonSensitive(e, c) ||
				s.ownerStyleChatDirectPeopleExcluded(ctx, e, c, visCfg) {
				return dreamStyleEntityRef{}, false
			}
		}
		target.kbChat = ref.ID
		target.isDirect = !allGroup
		targetIDs := collectOwnerStyleTargetIDs(target, chats)
		for alias := range cand.ExtraAliases {
			targetIDs[alias] = true
		}
		if !allGroup {
			// Include direct chat member SourceIDs (and siblings) so ownerStyleHasBotInboxItem
			// catches KindBot inbox items even when FeedID differs from SenderID.
			for _, c := range chats {
				if c == nil || c.Kind == "group" {
					continue
				}
				for _, pid := range c.People {
					p, exists, pErr := e.Store.PersonStrict(pid)
					if pErr != nil {
						return dreamStyleEntityRef{}, false
					}
					if !exists || p == nil || p.Status == "self" {
						continue
					}
					if sid := strings.TrimSpace(p.SourceID); sid != "" {
						targetIDs[sid] = true
					}
					sibs, okSib := ownerStylePersonSiblingsStrict(e, p)
					if !okSib {
						return dreamStyleEntityRef{}, false
					}
					for _, sp := range sibs {
						if sp != nil && sp.Status != "self" {
							if sid := strings.TrimSpace(sp.SourceID); sid != "" {
								targetIDs[sid] = true
							}
						}
					}
				}
			}
		}
		if s.ownerStyleVisibilityExcluded(ctx, target, chats, targetIDs, visCfg) {
			return dreamStyleEntityRef{}, false
		}
		if s.ownerStyleHasBotInboxItem(ctx, target, chats, targetIDs) {
			return dreamStyleEntityRef{}, false
		}
		return ref, true
	}

	// KindPerson path: strictly unambiguous direct/mail contact with no existing kb.Chat.
	target.isDirect = true
	target.contactID = cand.SeedContact
	if target.contactID == "" {
		target.contactID = cand.SeedConv
	}
	people, okPeople := resolveOwnerStyleDirectPeople(e, target, nil)
	if !okPeople || len(people) == 0 {
		return dreamStyleEntityRef{}, false
	}
	allPeople, okSib := expandDreamStylePeopleSiblingsStrict(e, people)
	if !okSib || len(allPeople) == 0 {
		return dreamStyleEntityRef{}, false
	}
	targetIDs := collectOwnerStyleTargetIDs(target, nil)
	for alias := range cand.ExtraAliases {
		targetIDs[alias] = true
	}
	for _, p := range allPeople {
		if p.SourceID != "" {
			targetIDs[p.SourceID] = true
		}
		if kbEntitySensitive(e, p.Tagging, p.Projects) || s.ownerStylePersonDMExcluded(ctx, e, p, visCfg) {
			return dreamStyleEntityRef{}, false
		}
		for _, cid := range p.Chats {
			c, exists, chatErr := e.Store.ChatStrict(cid)
			if chatErr != nil {
				return dreamStyleEntityRef{}, false
			}
			if exists && c != nil && c.Kind == "bot" {
				return dreamStyleEntityRef{}, false
			}
		}
	}
	if s.ownerStyleVisibilityExcluded(ctx, target, nil, targetIDs, visCfg) {
		return dreamStyleEntityRef{}, false
	}
	if s.ownerStyleHasBotInboxItem(ctx, target, nil, targetIDs) {
		return dreamStyleEntityRef{}, false
	}
	return ref, true
}

func dreamStyleMaxWatermark(progress memoryDreamStyleProgress, keys []string) int64 {
	var best int64
	for _, k := range keys {
		if st, ok := progress.Entities[k]; ok && st.LastProcessedID > best {
			best = st.LastProcessedID
		}
	}
	return best
}

func setDreamStyleWatermark(progress *memoryDreamStyleProgress, key string, id int64, now time.Time, oldestScannedID int64, cutoff time.Time) {
	if progress == nil || key == "" || id <= 0 {
		return
	}
	if progress.Entities == nil {
		progress.Entities = map[string]memoryDreamStyleEntityState{}
	}
	cur := progress.Entities[key]
	if id < cur.LastProcessedID {
		id = cur.LastProcessedID
	}
	progress.Entities[key] = memoryDreamStyleEntityState{
		LastProcessedID: id,
		UpdatedAt:       now,
	}
	pruneDreamStyleWatermarks(progress, oldestScannedID, cutoff)
}

func dreamStyleWatermarkExpired(st memoryDreamStyleEntityState, oldestScannedID int64, cutoff time.Time) bool {
	if oldestScannedID > 0 && st.LastProcessedID < oldestScannedID {
		return true
	}
	if !cutoff.IsZero() && !st.UpdatedAt.IsZero() && st.UpdatedAt.Before(cutoff) {
		return true
	}
	return false
}

func pruneDreamStyleWatermarks(progress *memoryDreamStyleProgress, oldestScannedID int64, cutoff time.Time) {
	if progress == nil || len(progress.Entities) <= memoryDreamStyleMaxWatermarks {
		return
	}
	type entry struct {
		key     string
		st      memoryDreamStyleEntityState
		expired bool
	}
	entries := make([]entry, 0, len(progress.Entities))
	for k, v := range progress.Entities {
		entries = append(entries, entry{
			key:     k,
			st:      v,
			expired: dreamStyleWatermarkExpired(v, oldestScannedID, cutoff),
		})
	}
	// Evict out-of-window expired watermarks first so active entities within the current
	// scan window (at most floor(MaxPages*SentAsUserMost/MinEdits) = 666 < 1024) are never
	// prematurely dropped and re-distilled in a daily loop.
	slices.SortFunc(entries, func(a, b entry) int {
		if a.expired != b.expired {
			if a.expired {
				return -1
			}
			return 1
		}
		if !a.st.UpdatedAt.Equal(b.st.UpdatedAt) {
			if a.st.UpdatedAt.Before(b.st.UpdatedAt) {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.st.LastProcessedID, b.st.LastProcessedID); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	drop := len(entries) - memoryDreamStyleMaxWatermarks
	for i := range drop {
		delete(progress.Entities, entries[i].key)
	}
}

func newDreamStyleNonceTags(currentStyle string, diffs []prompts.MemoryDreamStyleDiff) (currentTag, diffsTag, beforeTag, afterTag string) {
	texts := make([]string, 0, len(diffs)*2+1)
	if currentStyle != "" {
		texts = append(texts, currentStyle)
	}
	for _, d := range diffs {
		texts = append(texts, d.Before, d.After)
	}
	var avoid []string
	if currentStyle != "" {
		currentTag = newIsolatedStyleNonceTag("dream-style-current-", avoid, texts)
		avoid = append(avoid, currentTag)
	}
	diffsTag = newIsolatedStyleNonceTag("dream-style-diffs-", avoid, texts)
	avoid = append(avoid, diffsTag)
	beforeTag = newIsolatedStyleNonceTag("dream-style-before-", avoid, texts)
	avoid = append(avoid, beforeTag)
	afterTag = newIsolatedStyleNonceTag("dream-style-after-", avoid, texts)
	return currentTag, diffsTag, beforeTag, afterTag
}

func countASCIIDigits(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			n++
		}
	}
	return n
}

func hasCurrencyOrHashPrefix(tok string) bool {
	if tok == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(tok)
	return r == '$' || r == '¥' || r == '€' || r == '£' || r == '#'
}

func (s *Service) validateDreamStyleOutput(
	ctx context.Context,
	rawStyle string,
	currentStyle string,
	diffs []prompts.MemoryDreamStyleDiff,
	nonceTags []string,
) (string, bool) {
	if !utf8.ValidString(rawStyle) {
		return "", false
	}
	if strings.Contains(rawStyle, "```") || strings.Contains(rawStyle, "~~~") {
		return "", false
	}
	stripZeroWidth := func(in string) string {
		return strings.Map(func(r rune) rune {
			switch r {
			case '\u200b', '\u200c', '\u200d', '\ufeff', '\u00ad':
				return -1
			default:
				return r
			}
		}, in)
	}
	hasForbiddenMarker := func(lower string) bool {
		collapsed := stripZeroWidth(lower)
		for _, tag := range nonceTags {
			if tag == "" {
				continue
			}
			lt := strings.ToLower(tag)
			if strings.Contains(lower, lt) || strings.Contains(collapsed, lt) {
				return true
			}
		}
		for _, marker := range []string{"dream-style-", "owner-style-", "persona-context"} {
			if strings.Contains(lower, marker) || strings.Contains(collapsed, marker) {
				return true
			}
		}
		return false
	}
	if hasForbiddenMarker(strings.ToLower(rawStyle)) {
		return "", false
	}

	clean := kb.SanitizeCommunicationStyle(rawStyle)
	if clean == "" || utf8.RuneCountInString(clean) > kb.CommunicationStyleMaxRunes || len(clean) > kb.CommunicationStyleMaxBytes {
		return "", false
	}
	// Re-check markers after SanitizeCommunicationStyle strips invisible/zero-width controls
	// so split payloads like "dream-style\u200b-diffs-..." cannot reassemble a nonce/marker.
	if hasForbiddenMarker(strings.ToLower(clean)) {
		return "", false
	}
	if strings.Count(clean, "&lt;") > strings.Count(rawStyle, "&lt;") {
		// Reject model outputs that emitted XML/HTML closing or prompt-delimiter tags.
		return "", false
	}
	safe, ok := ownerStyleProfileContentSafe(clean)
	if !ok {
		return "", false
	}
	if strings.Contains(safe, "```") || strings.Contains(safe, "~~~") {
		return "", false
	}
	if dreamStyleExtraURLRe.MatchString(safe) {
		return "", false
	}

	candInv := extractToneInvariants(safe, "")
	if len(candInv.urls) > 0 || len(candInv.emails) > 0 || len(candInv.atTags) > 0 || candInv.rawAtCount > 0 ||
		len(candInv.mentions) > 0 || len(candInv.fencedBlocks) > 0 {
		return "", false
	}
	curInv := extractToneInvariants(currentStyle, "")
	diffNumTokens := map[string]bool{}
	diffInlineCode := map[string]bool{}
	for _, d := range diffs {
		for _, side := range []string{d.Before, d.After} {
			inv := extractToneInvariants(side, "")
			for tok := range inv.numTokens {
				diffNumTokens[strings.ToLower(tok)] = true
			}
			for code := range inv.inlineCode {
				diffInlineCode[code] = true
			}
		}
	}
	for code := range candInv.inlineCode {
		if curInv.inlineCode[code] > 0 {
			continue
		}
		if diffInlineCode[code] {
			return "", false
		}
	}
	for tok := range candInv.numTokens {
		if curInv.numTokens[tok] > 0 || tok == "1:1" {
			continue
		}
		digits := countASCIIDigits(tok)
		if digits >= 4 || hasCurrencyOrHashPrefix(tok) {
			return "", false
		}
		if diffNumTokens[strings.ToLower(tok)] && (digits >= 2 || memrecall.HasASCIILetter(tok)) {
			return "", false
		}
	}

	if !s.memoryDreamStyleKBWriteAllowed(ctx, safe, "") {
		return "", false
	}
	return safe, true
}
