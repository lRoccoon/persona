package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Feishu / Lark grouped batch decision cards: surfaces pending decisions grouped by shared cause
// (pendingDecisionGroups) on a mobile-first card using M2's decisionHeadlineAndDetail and
// botcard.Panel, with two-step botcard.Confirm one-click confirmation ONLY for reversible,
// non-P0 decisions that have a concrete recommended option. Every P0, neverDefault (irreversible or
// visible_to_others), only_owner_knows, acceptance, non-reversible, or unrecommended decision is
// strictly excluded from batch payloads (both at render time and server-side under the action lock)
// and shown separately for individual review.

const (
	// batchDecisionMaxButtonItems caps how many pending decisions one Feishu "Confirm all recommended"
	// button carries so callback payloads stay compact and easy to audit on mobile.
	batchDecisionMaxButtonItems = 8
	// batchDecisionCallbackMaxBytes bounds the serialized JSON of the ENTIRE button callback
	// value map (including "a", "label", and JSON-escaped "items") comfortably below Feishu
	// CardKit's 2048-byte per-button callback payload limit.
	batchDecisionCallbackMaxBytes = 1800
	// batchDecisionCallbackLabelMaxBytes caps the UTF-8 byte length of the callback "label"
	// field so CJK group headings cannot crowd out items inside the 1800-byte callback budget.
	batchDecisionCallbackLabelMaxBytes = 96
	// batchGroupInlineMax is how many items per batchable group are rendered inline before overflow
	// lines fold into the card's collapsible detail panel.
	batchGroupInlineMax = 4
	// batchIndividualInlineMax is how many individual-review items show inline before overflow folds.
	batchIndividualInlineMax = 5
	// batchResultInlineMax is how many per-item execution outcome lines show inline on callback redraw.
	batchResultInlineMax = 6
	// batchRedrawSafetyMargin reserves room for the collapsible panel, footer notes, and workbench stamp.
	batchRedrawSafetyMargin = 1800
)

// batchRecommendEligible reports whether task t's open decision ask a is eligible for grouped
// one-click "Confirm all recommended" confirmation in Feishu.
//
// Unbreakable safety invariants (enforced both when building cards and atomically under the
// per-todo action lock when executing callbacks):
//   - Open, unanswered needs_user decision on an open to-do (not paused on an agent reply,
//     explain_first response, recheck, or supervisor hand-back).
//   - Concrete non-empty recommended option matching one of the decision's option labels.
//   - Not neverDefault (irreversible / visible_to_others), not only_owner_knows, not P0
//     (decisionPushLevel != P0, failing closed on empty/unknown/acceptance/owner_action).
//   - Reversible (a.Reversible == true), safe askRisk, not a manual terminal resume, and not
//     an investigation finding-drop decision.
func batchRecommendEligible(t Todo, a *acceptAsk) bool {
	if a == nil || t.DoneAt != nil || !decideAsk(a) || !a.AcceptedAt.IsZero() {
		return false
	}
	if a.AgentReply != nil || a.Response != "" || !a.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
		return false
	}
	// Require exact trimmed Recommend matching an option label so chooseOptionLocked's exact
	// match (o.Label == strings.TrimSpace(label) && label == a.Recommend) cannot 400 on legacy
	// asks with untrimmed whitespace.
	rec := a.Recommend
	if rec == "" || rec != strings.TrimSpace(rec) || !slices.ContainsFunc(a.Options, func(o DecisionOption) bool { return o.Label == rec }) {
		return false
	}
	why := strings.TrimSpace(a.WhyOwner)
	if neverDefault(why) || why == whyOnlyOwnerKnow || decisionPushLevel(why) == assistantwire.LevelP0 {
		return false
	}
	if !a.Reversible || a.manualTerminalRecommendation(t.Agents) {
		return false
	}
	if findingDropCard(a.Reason, a.Options) {
		return false
	}
	if a.VisualEvidence.HasAny() || len(a.Links) > 1 {
		return false
	}
	return askRisk(a, t.Agents) == assistantwire.OwnerAskRiskSafe
}

// batchIneligibleReasonKey returns the localized explanation key for why an open decision is
// excluded from one-click batch confirmation and shown for individual review instead.
func batchIneligibleReasonKey(t Todo, a *acceptAsk) string {
	if a == nil {
		return "assistant-reports.batch_reason_manual"
	}
	why := strings.TrimSpace(a.WhyOwner)
	switch {
	case why == whyIrreversible:
		return "assistant-reports.batch_reason_irreversible"
	case why == whyVisible:
		return "assistant-reports.batch_reason_visible"
	case why == whyOnlyOwnerKnow:
		return "assistant-reports.batch_reason_owner_knows"
	case why == whyAcceptance:
		return "assistant-reports.batch_reason_acceptance"
	case strings.TrimSpace(a.Recommend) == "":
		return "assistant-reports.batch_reason_no_recommend"
	case !a.Reversible:
		return "assistant-reports.batch_reason_not_reversible"
	case a.VisualEvidence.HasAny():
		return "assistant-reports.batch_reason_visual_evidence"
	case a.manualTerminalRecommendation(t.Agents):
		return "assistant-reports.batch_reason_manual"
	default:
		return "assistant-reports.batch_reason_manual"
	}
}

type batchDecisionEntry struct {
	todo         Todo
	ask          acceptAsk
	headline     string
	detail       string
	askID        string
	askedAt      string
	recommend    string
	eligible     bool
	reasonKey    string
	groupLabel   string
	taskLink     string
	evidenceLink string
}

type batchDecisionSection struct {
	key       string
	causeKind assistantwire.TodoDecisionCauseKind
	label     string
	url       string
	appPage   bool
	items     []batchDecisionEntry
}

// batchTodoPolicyBlocked reports whether task t (and optionally its pending ask a) is blocked
// or redacted from Feishu batch decision cards under track/space isolation, private ("Just me")
// turns, or content-level exitPolicy inspection (matching visual_evidence.go / todo_ask.go / briefing.go).
func (s *Service) batchTodoPolicyBlocked(ctx context.Context, t Todo, a *acceptAsk) bool {
	return s.askPolicyBlocked(ctx, t, a)
}

func (s *Service) collectLarkDecisionGroups(ctx context.Context) (batchable []batchDecisionSection, individual []batchDecisionEntry, total int, err error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, nil, 0, err
	}
	l := s.botLang(ctx)
	web := s.webBase(ctx)
	grouped := s.pendingDecisionGroups(ctx, false)
	if grouped.TotalPending == 0 {
		return nil, nil, 0, nil
	}

	var singletons []batchDecisionEntry
	for _, g := range grouped.Groups {
		var eligible []batchDecisionEntry
		for _, wireID := range g.TodoIds {
			id := string(wireID)
			todo, ok := s.todoNow(id)
			if !ok || todo.DoneAt != nil || s.todoPolicyBlocked(ctx, "", todo) {
				continue
			}
			ask, err := s.askRound(ctx, id, "")
			if err != nil || ask == nil || s.batchTodoPolicyBlocked(ctx, todo, ask) {
				continue
			}
			headline, detail := decisionHeadlineAndDetail(ask)
			if headline == "" {
				headline = clipWordSafe(oneLine(cmp.Or(ask.Reason, todo.Title, todo.ID)), decisionHeadlineMaxRunes)
			}
			entry := batchDecisionEntry{
				todo:         todo,
				ask:          *ask,
				headline:     headline,
				detail:       detail,
				askID:        projection.DecisionAskID(ask.AskedAt),
				askedAt:      ask.AskedAt.Format(timeKeyLayout),
				recommend:    strings.TrimSpace(ask.Recommend),
				eligible:     batchRecommendEligible(todo, ask),
				groupLabel:   strings.TrimSpace(g.Label),
				taskLink:     todoLink(web, todo.ID),
				evidenceLink: askEvidenceLink(ask.Link, web, todo.ID),
			}
			total++
			if entry.eligible {
				eligible = append(eligible, entry)
			} else {
				entry.reasonKey = batchIneligibleReasonKey(todo, ask)
				individual = append(individual, entry)
			}
		}
		if len(eligible) == 0 {
			continue
		}
		if g.CauseKind == assistantwire.TodoDecisionCauseKindSingleton {
			singletons = append(singletons, eligible...)
			continue
		}
		label := strings.TrimSpace(g.Label)
		if label == "" {
			label = g.Key
		}
		u := strings.TrimSpace(g.URL)
		batchable = append(batchable, batchDecisionSection{
			key:       g.Key,
			causeKind: g.CauseKind,
			label:     label,
			url:       u,
			appPage:   web != "" && u != "" && strings.HasPrefix(u, strings.TrimRight(web, "/")+"/"),
			items:     eligible,
		})
	}

	switch len(singletons) {
	case 0:
	case 1:
		it := singletons[0]
		label := cmp.Or(strings.TrimSpace(it.todo.Title), it.todo.ID)
		link := it.evidenceLink
		appPage := false
		if link == "" && it.taskLink != "" {
			link = it.taskLink
			appPage = true
		} else if web != "" && link != "" && strings.HasPrefix(link, strings.TrimRight(web, "/")+"/") {
			appPage = true
		}
		batchable = append(batchable, batchDecisionSection{
			key:       "todo:" + it.todo.ID,
			causeKind: assistantwire.TodoDecisionCauseKindSingleton,
			label:     label,
			url:       link,
			appPage:   appPage,
			items:     singletons,
		})
	default:
		batchable = append(batchable, batchDecisionSection{
			key:       "singletons",
			causeKind: assistantwire.TodoDecisionCauseKindSingleton,
			label:     i18n.T(l, "assistant-reports.batch_group_misc"),
			items:     singletons,
		})
	}

	return batchable, individual, total, nil
}

func clipCallbackLabel(label string, maxBytes int) string {
	s := strings.TrimSpace(oneLine(label))
	if s == "" || maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	budget := maxBytes - len(ellipsis)
	if budget <= 0 {
		return ""
	}
	end := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > budget {
			break
		}
		end = next
	}
	trimmed := strings.TrimSpace(s[:end])
	if trimmed == "" {
		return ""
	}
	return trimmed + ellipsis
}

// selectBatchButtonItems chooses the largest prefix of eligible items such that the ENTIRE
// marshaled CardKit callback value map (including "a", "label", and JSON-escaped "items") fits
// within both batchDecisionMaxButtonItems and batchDecisionCallbackMaxBytes (< 2048 B).
func selectBatchButtonItems(entries []batchDecisionEntry, groupLabel string) ([]batchDecisionItem, map[string]any) {
	limit := min(len(entries), batchDecisionMaxButtonItems)
	callbackLabel := clipCallbackLabel(groupLabel, batchDecisionCallbackLabelMaxBytes)
	buildValue := func(itemsJSON, lbl string) (map[string]any, int, bool) {
		val := map[string]any{
			"a":     "batch_decide",
			"items": itemsJSON,
		}
		if lbl != "" {
			val["label"] = lbl
		}
		raw, err := json.Marshal(val)
		if err != nil {
			return nil, 0, false
		}
		return val, len(raw), true
	}

	selected := make([]batchDecisionItem, 0, limit)
	var callbackVal map[string]any
	for i := 0; i < limit; i++ {
		e := entries[i]
		if !e.eligible || e.recommend == "" || e.askID == "" || e.askedAt == "" {
			continue
		}
		candidate := append(selected, batchDecisionItem{
			TodoID:          e.todo.ID,
			Option:          e.recommend,
			ExpectedAskID:   e.askID,
			ExpectedAskedAt: e.askedAt,
		})
		rawItems, err := json.Marshal(candidate)
		if err != nil {
			break
		}
		val, size, ok := buildValue(string(rawItems), callbackLabel)
		if !ok || size > batchDecisionCallbackMaxBytes {
			// If the first item alone overflows with a label, retry once without "label".
			if len(selected) == 0 && callbackLabel != "" {
				val, size, ok = buildValue(string(rawItems), "")
				if ok && size <= batchDecisionCallbackMaxBytes {
					selected = candidate
					callbackVal = val
					callbackLabel = ""
					continue
				}
			}
			break
		}
		selected = candidate
		callbackVal = val
	}
	return selected, callbackVal
}

// decisionGroupsCards renders the /decisions grouped Feishu cards and their plain-text fallbacks.
func (s *Service) decisionGroupsCards(ctx context.Context) ([]*botcard.Card, []string) {
	l := s.botLang(ctx)
	batchable, individual, total, err := s.collectLarkDecisionGroups(ctx)
	if err != nil {
		title := i18n.T(l, "assistant-reports.batch_decisions_empty_title")
		msg := i18n.T(l, "http-status.unavailable")
		c := botcard.NewCard(title, botcard.Red, title).
			Tag(i18n.T(l, "assistant-reports.tag_decision"), botcard.Neutral).
			Markdown(botcard.EscapeMarkdown(msg))
		return []*botcard.Card{c}, []string{title + "\n\n" + msg}
	}
	if total == 0 {
		title := i18n.T(l, "assistant-reports.batch_decisions_empty_title")
		empty := i18n.T(l, "assistant-feishu_cards.tasks_no_decide")
		c := botcard.NewCard(title, botcard.Blue, title).
			Tag(i18n.T(l, "assistant-reports.tag_decision"), botcard.Neutral).
			Markdown(botcard.EscapeMarkdown(empty))
		return []*botcard.Card{c}, []string{title + "\n\n" + empty}
	}

	batchableCount := 0
	for _, g := range batchable {
		batchableCount += len(g.items)
	}
	return s.packBatchDecisionCards(l, batchable, individual, total, batchableCount)
}

type renderedBatchBlock struct {
	add      func(*botcard.Card)
	details  []string
	fallback string
	bytes    int
	elements int
}

func (s *Service) packBatchDecisionCards(l i18n.Lang, batchable []batchDecisionSection, individual []batchDecisionEntry, total, batchableCount int) ([]*botcard.Card, []string) {
	blocks := make([]renderedBatchBlock, 0, len(batchable)+1)
	for _, g := range batchable {
		blocks = append(blocks, buildBatchGroupBlock(l, g))
	}
	if len(individual) > 0 {
		blocks = append(blocks, buildIndividualReviewBlock(l, individual))
	}

	baseTitle := i18n.T(l, "assistant-reports.batch_decisions_title", i18n.Args{"count": total})
	summary := i18n.T(l, "assistant-reports.batch_decisions_summary", i18n.Args{"count": total})
	partSample := i18n.T(l, "assistant-reports.part", i18n.Args{"k": 99, "n": 99})
	makeCard := func(title string) *botcard.Card {
		c := botcard.NewCard(title, botcard.Orange, summary).
			Tag(i18n.T(l, "assistant-reports.tag_decision"), botcard.Orange)
		if batchableCount > 0 {
			c.Tag(i18n.T(l, "assistant-reports.batch_tag_safe", i18n.Args{"n": batchableCount}), botcard.Blue)
		}
		if len(individual) > 0 {
			c.Tag(i18n.T(l, "assistant-reports.batch_tag_individual", i18n.Args{"n": len(individual)}), botcard.Red)
		}
		return c
	}

	headBytes := len(makeCard(baseTitle + partSample).JSON())
	hrBytes := botcard.ElementBytes(func(c *botcard.Card) { c.HR() })
	// Reserve headroom for the collapsible panel + workbench stamp so each card stays well inside MaxBytes/MaxElements.
	const collapsibleReserveBytes = 2600
	const collapsibleReserveEls = 2
	byteLimit := botcard.MaxBytes - collapsibleReserveBytes
	elLimit := botcard.MaxElements - collapsibleReserveEls

	var pages [][]renderedBatchBlock
	var cur []renderedBatchBlock
	curBytes, curEls := headBytes, 0
	for _, blk := range blocks {
		addBytes, addEls := blk.bytes, blk.elements
		if len(cur) > 0 {
			addBytes += hrBytes
			addEls++
		}
		if len(cur) > 0 && (curBytes+addBytes > byteLimit || curEls+addEls > elLimit) {
			pages = append(pages, cur)
			cur = nil
			curBytes, curEls = headBytes, 0
			addBytes, addEls = blk.bytes, blk.elements
		}
		cur = append(cur, blk)
		curBytes += addBytes
		curEls += addEls
	}
	if len(cur) > 0 {
		pages = append(pages, cur)
	}

	cards := make([]*botcard.Card, 0, len(pages))
	fallbacks := make([]string, 0, len(pages))
	for i, page := range pages {
		title := baseTitle
		if len(pages) > 1 {
			title += i18n.T(l, "assistant-reports.part", i18n.Args{"k": i + 1, "n": len(pages)})
		}
		c := makeCard(title)
		var detailSections []string
		var fbLines []string
		fbLines = append(fbLines, title)
		for j, blk := range page {
			if j > 0 {
				c.HR()
			}
			blk.add(c)
			detailSections = append(detailSections, blk.details...)
			if blk.fallback != "" {
				fbLines = append(fbLines, blk.fallback)
			}
		}
		appendBoundedCollapsible(c, l, detailSections)
		cards = append(cards, c)
		fallbacks = append(fallbacks, clip(strings.Join(fbLines, "\n"), reportFallbackMax))
	}
	return cards, fallbacks
}

// formatBatchGroupLabel turns a raw group label (often a full PR/MR URL from pendingDecisionGroups)
// into a concise mobile-friendly heading without mid-URL slicing.
func formatBatchGroupLabel(raw string) string {
	s := strings.TrimSpace(oneLine(raw))
	if s == "" {
		return ""
	}
	prefix := ""
	if i := strings.Index(s, ": http"); i > 0 {
		prefix = strings.TrimSpace(s[:i]) + ": "
		s = strings.TrimSpace(s[i+2:])
	}
	if isHTTPURL(s) {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			segs := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
			n := len(segs)
			switch {
			case n >= 4 && segs[n-2] == "merge_requests":
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return clipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" !"+segs[n-1], 60)
				}
			case n >= 4 && (segs[n-2] == "pull" || segs[n-2] == "issues"):
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return clipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" #"+segs[n-1], 60)
				}
			case n > 0:
				return clipWordSafe(prefix+u.Host+"/…/"+segs[n-1], 60)
			default:
				return clipWordSafe(prefix+u.Host, 60)
			}
		}
	}
	return clipWordSafe(prefix+s, 60)
}

func buildBatchGroupBlock(l i18n.Lang, g batchDecisionSection) renderedBatchBlock {
	groupLabel := formatBatchGroupLabel(g.label)
	heading := i18n.T(l, "assistant-reports.batch_group_heading", i18n.Args{
		"label": botcard.EscapeMarkdown(groupLabel),
		"count": len(g.items),
	})

	inlineCount := min(len(g.items), batchGroupInlineMax)
	var lines []string
	var fbLines []string
	var details []string
	lines = append(lines, heading)
	fbLines = append(fbLines, fmt.Sprintf("%s (%d)", fallbackText.Replace(groupLabel), len(g.items)))

	for i, item := range g.items {
		taskTitle := cmp.Or(strings.TrimSpace(item.todo.Title), item.todo.ID)
		shortTitle := clipWordSafe(oneLine(taskTitle), 28)
		shortHead := clipWordSafe(oneLine(item.headline), 72)
		shortRec := clipWordSafe(oneLine(item.recommend), 32)
		line := i18n.T(l, "assistant-reports.batch_item_line", i18n.Args{
			"task":      botcard.EscapeMarkdown(shortTitle),
			"headline":  botcard.EscapeMarkdown(shortHead),
			"recommend": botcard.EscapeMarkdown(shortRec),
		})
		for _, evidence := range item.ask.Links {
			if evidence.URL != item.evidenceLink && botcard.MarkdownLinkOK(evidence.URL) {
				line += " · [" + botcard.EscapeMarkdown(evidence.Label) + "](" + evidence.URL + ")"
			}
		}
		if i < inlineCount {
			lines = append(lines, line)
		}
		fbLines = append(fbLines, fmt.Sprintf("- %s: %s -> %s",
			fallbackText.Replace(shortTitle), fallbackText.Replace(shortHead), fallbackText.Replace(shortRec)))

		// Overflow items, clipped headlines, evidence_detail, or cost_of_waiting go into the collapsible panel.
		if i >= inlineCount || shortHead != item.headline || item.detail != "" || fullCostOfWaiting(&item.ask) != "" {
			details = append(details, formatBatchItemDetail(l, item, true))
		}
	}

	btnItems, callbackVal := selectBatchButtonItems(g.items, groupLabel)
	var capNote string
	if len(btnItems) > 0 && len(btnItems) < len(g.items) {
		capNote = i18n.T(l, "assistant-reports.batch_group_more", i18n.Args{
			"batch": len(btnItems),
			"total": len(g.items),
		})
	}

	var buttons []botcard.Button
	if len(btnItems) > 0 && callbackVal != nil {
		btnLabel := i18n.T(l, "assistant-reports.batch_btn_confirm", i18n.Args{"count": len(btnItems)})
		confirmTitle := i18n.T(l, "assistant-reports.batch_confirm_title", i18n.Args{"count": len(btnItems)})
		confirmBody := clipWordSafe(oneLine(i18n.T(l, "assistant-reports.batch_confirm_body", i18n.Args{
			"label": groupLabel,
			"count": len(btnItems),
		})), 160)
		btn := botcard.Btn(btnLabel, botcard.Primary, callbackVal)
		buttons = append(buttons, botcard.Confirm(btn, confirmTitle, confirmBody))
	}
	if linkBtn := safeBatchLinkButton(i18n.T(l, "assistant-reports.accept_open"), g.url, g.appPage); linkBtn != nil {
		buttons = append(buttons, linkBtn)
	}

	md := strings.Join(lines, "\n")
	add := func(c *botcard.Card) {
		c.Markdown(md)
		if capNote != "" {
			c.Note(capNote)
		}
		c.Buttons(buttons...)
	}
	probe := botcard.NewCard("", "", "")
	add(probe)
	return renderedBatchBlock{
		add:      add,
		details:  details,
		fallback: strings.Join(fbLines, "\n"),
		bytes:    botcard.ElementBytes(add),
		elements: len(probe.Body.Elements),
	}
}

func buildIndividualReviewBlock(l i18n.Lang, items []batchDecisionEntry) renderedBatchBlock {
	heading := i18n.T(l, "assistant-reports.batch_individual_heading", i18n.Args{"count": len(items)})
	tag := botcard.InlineTag(i18n.T(l, "assistant-reports.batch_individual_tag"), botcard.Red)
	note := i18n.T(l, "assistant-reports.batch_individual_note")

	inlineCount := min(len(items), batchIndividualInlineMax)
	var lines []string
	var fbLines []string
	var details []string
	lines = append(lines, heading)
	fbLines = append(fbLines, fallbackText.Replace(heading))

	for i, item := range items {
		taskTitle := cmp.Or(strings.TrimSpace(item.todo.Title), item.todo.ID)
		shortTitle := clipWordSafe(oneLine(taskTitle), 28)
		shortHead := clipWordSafe(oneLine(item.headline), 68)
		reason := i18n.T(l, item.reasonKey)
		line := i18n.T(l, "assistant-reports.batch_individual_line", i18n.Args{
			"tag":      tag,
			"task":     botcard.EscapeMarkdown(shortTitle),
			"headline": botcard.EscapeMarkdown(shortHead),
			"reason":   botcard.EscapeMarkdown(reason),
		})
		link := cmp.Or(item.evidenceLink, item.taskLink)
		if botcard.MarkdownLinkOK(link) {
			line += " · [" + botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.accept_open")) + "](" + link + ")"
		}
		for _, evidence := range item.ask.Links {
			if evidence.URL != item.evidenceLink && botcard.MarkdownLinkOK(evidence.URL) {
				line += " · [" + botcard.EscapeMarkdown(evidence.Label) + "](" + evidence.URL + ")"
			}
		}
		if i < inlineCount {
			lines = append(lines, line)
		}
		fbLines = append(fbLines, fmt.Sprintf("- [%s] %s: %s (%s)",
			i18n.T(l, "assistant-reports.batch_individual_tag"),
			fallbackText.Replace(shortTitle), fallbackText.Replace(shortHead), reason))

		if i >= inlineCount || shortHead != item.headline || item.detail != "" || fullCostOfWaiting(&item.ask) != "" {
			details = append(details, formatBatchItemDetail(l, item, false))
		}
	}

	md := strings.Join(lines, "\n")
	add := func(c *botcard.Card) {
		c.Markdown(md)
		c.Note(note)
	}
	probe := botcard.NewCard("", "", "")
	add(probe)
	return renderedBatchBlock{
		add:      add,
		details:  details,
		fallback: strings.Join(fbLines, "\n"),
		bytes:    botcard.ElementBytes(add),
		elements: len(probe.Body.Elements),
	}
}

func formatBatchItemDetail(l i18n.Lang, item batchDecisionEntry, showRec bool) string {
	taskTitle := cmp.Or(strings.TrimSpace(item.todo.Title), item.todo.ID)
	var parts []string
	head := "**" + botcard.EscapeMarkdown(clipWordSafe(oneLine(taskTitle), 48)) + "**"
	if item.headline != "" {
		head += "\n" + botcard.EscapeMarkdown(item.headline)
	}
	if showRec && item.recommend != "" {
		head += "\n" + botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.verdict_recommend", i18n.Args{"option": item.recommend}))
	} else if !showRec && item.reasonKey != "" {
		head += "\n" + botcard.InlineTag(i18n.T(l, item.reasonKey), botcard.Red)
	}
	parts = append(parts, head)
	if item.detail != "" {
		parts = append(parts, closeOpenMarkdown(botcard.CardMarkdown(closeOpenMarkdown(item.detail))))
	}
	if cue := visualevidence.MetaCue(l, visualEvidenceSummary(l, item.ask.VisualEvidence)); cue != "" {
		parts = append(parts, botcard.EscapeMarkdown(cue))
	}
	if cost := fullCostOfWaiting(&item.ask); cost != "" {
		parts = append(parts, botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.decision_cost", i18n.Args{"cost": cost})))
	}
	if link := cmp.Or(item.evidenceLink, item.taskLink); botcard.MarkdownLinkOK(link) {
		parts = append(parts, i18n.T(l, "assistant-reports.verdict_link", i18n.Args{
			"link": "[" + botcard.EscapeMarkdown(clip(link, 80)) + "](" + link + ")",
		}))
	}
	for _, evidence := range item.ask.Links {
		if evidence.URL != item.evidenceLink && botcard.MarkdownLinkOK(evidence.URL) {
			parts = append(parts, "["+botcard.EscapeMarkdown(evidence.Label)+"]("+evidence.URL+")")
		}
	}
	return strings.Join(parts, "\n")
}

func safeBatchLinkButton(label, rawURL string, appPage bool) botcard.Button {
	if !botcard.MarkdownLinkOK(rawURL) {
		return nil
	}
	if appPage {
		return botcard.PageBtn(label, rawURL)
	}
	return botcard.LinkBtn(label, rawURL)
}

// appendBoundedCollapsible attaches a collapsed detail panel only when detailSections is non-empty,
// dropping trailing sections at whole-section boundaries first and only trimming a single remaining
// section safely at line/tag boundaries so CardKit Markdown and <text_tag> stay valid within MaxBytes.
func appendBoundedCollapsible(c *botcard.Card, l i18n.Lang, detailSections []string) {
	if len(detailSections) == 0 || len(c.Body.Elements) >= botcard.MaxElements {
		return
	}
	title := i18n.T(l, "assistant-reports.batch_details_title")
	baseBytes := len(c.JSON())
	minPanelBytes := botcard.ElementBytes(func(tmp *botcard.Card) { tmp.Panel(title, false, "x") })
	if baseBytes+minPanelBytes > botcard.MaxBytes {
		return
	}
	fits := func(md string) bool {
		if strings.TrimSpace(md) == "" {
			return false
		}
		return baseBytes+botcard.ElementBytes(func(tmp *botcard.Card) { tmp.Panel(title, false, md) }) <= botcard.MaxBytes
	}
	kept := slices.Clone(detailSections)
	for len(kept) > 0 {
		joined := strings.Join(kept, "\n\n")
		if fits(joined) {
			c.Panel(title, false, joined)
			return
		}
		if len(kept) == 1 {
			break
		}
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 1 {
		if trimmed := trimCollapsibleSectionSafe(kept[0], fits); trimmed != "" {
			c.Panel(title, false, trimmed)
		}
	}
}

func trimCollapsibleSectionSafe(section string, fits func(string) bool) string {
	if fits(section) {
		return section
	}
	lines := strings.Split(section, "\n")
	for len(lines) > 1 {
		lines = lines[:len(lines)-1]
		cand := closeOpenMarkdown(strings.Join(lines, "\n"))
		if fits(cand) {
			return cand
		}
	}
	line := lines[0]
	for maxRunes := min(utf8.RuneCountInString(line)-1, 400); maxRunes >= 24; maxRunes = maxRunes * 3 / 4 {
		cand := sanitizeTruncatedMarkdown(clipWordSafe(line, maxRunes))
		if strings.TrimSpace(cand) != "" && fits(cand) {
			return cand
		}
		if maxRunes <= 24 {
			break
		}
	}
	return ""
}

func sanitizeTruncatedMarkdown(s string) string {
	if openIdx := strings.LastIndex(s, "<text_tag"); openIdx >= 0 {
		if !strings.Contains(s[openIdx:], "</text_tag>") {
			s = strings.TrimRight(s[:openIdx], " ·—-\t")
		}
	}
	if lt := strings.LastIndex(s, "<"); lt >= 0 && strings.LastIndex(s, ">") < lt {
		s = strings.TrimRight(s[:lt], " ·—-\t")
	}
	if lb := strings.LastIndex(s, "["); lb >= 0 {
		tail := s[lb:]
		rb := strings.Index(tail, "]")
		if rb < 0 {
			s = strings.TrimRight(s[:lb], " ·—-\t")
		} else if rest := tail[rb+1:]; strings.HasPrefix(rest, "(") && !strings.Contains(rest, ")") {
			s = strings.TrimRight(s[:lb], " ·—-\t")
		}
	}
	return closeOpenMarkdown(strings.TrimSpace(s))
}

// parseLarkBatchDecisionAction extracts and validates a Feishu "batch_decide" callback payload.
// Unlike the HTTP batch endpoint, Feishu batch-confirm callbacks strictly enforce:
//   - at most batchDecisionMaxButtonItems items (fail-closed on oversized tampered payloads),
//   - every item carries a non-empty option (never free-text reply), and
//   - every item carries both expected_ask_id and expected_asked_at epoch fences.
func parseLarkBatchDecisionAction(a *botcard.CardAction) (groupLabel string, items []batchDecisionItem, err error) {
	if a == nil {
		return "", nil, errors.New("missing card action")
	}
	raw, ok := a.Action.Value["items"]
	if !ok || raw == nil {
		return "", nil, errors.New("missing batch decision items")
	}
	var decoded []batchDecisionItem
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return "", nil, errors.New("empty batch decision items")
		}
		if err := json.Unmarshal([]byte(v), &decoded); err != nil {
			return "", nil, err
		}
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return "", nil, err
		}
		if err := json.Unmarshal(b, &decoded); err != nil {
			return "", nil, err
		}
	}
	validated, err := validateBatchDecisionItems(decoded)
	if err != nil {
		return "", nil, err
	}
	if len(validated) > batchDecisionMaxButtonItems {
		return "", nil, fmt.Errorf("items contains %d entries, exceeding Feishu batch limit %d", len(validated), batchDecisionMaxButtonItems)
	}
	for i, it := range validated {
		if it.Option == "" || it.Reply != "" {
			return "", nil, fmt.Errorf("items[%d]: batch confirm requires a recommended option only", i)
		}
		if it.ExpectedAskID == "" || it.ExpectedAskedAt == "" {
			return "", nil, fmt.Errorf("items[%d]: expected_ask_id and expected_asked_at are required", i)
		}
	}
	return strings.TrimSpace(a.Str("label")), validated, nil
}

// batchDecisionAction executes a Feishu "batch_decide" card callback: re-verifies every item's
// epoch fence, policy redaction, dismissal state, and batch eligibility atomically under the
// per-todo action lock via resolveBatchDecisionsGuarded, then redraws the card with an honest
// execution summary and any live remaining pending decisions.
func (s *Service) batchDecisionAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	l := s.botLang(ctx)
	ctx = i18n.With(ctx, l)
	groupLabel, items, err := parseLarkBatchDecisionAction(a)
	if err != nil {
		return &botcard.CardResponse{Toast: &botcard.Toast{Type: "info", Content: i18n.T(l, "assistant-feishu_cards.card_expired")}}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return &botcard.CardResponse{Toast: &botcard.Toast{Type: "error", Content: i18n.T(l, "http-status.unavailable")}}
	}

	redactedLabel := i18n.T(l, "assistant-reports.batch_item_redacted_title")
	titles := make(map[string]string, len(items))
	for _, it := range items {
		if t, ok := s.todoNow(it.TodoID); ok {
			ask, _ := s.askRound(ctx, it.TodoID, "")
			if s.batchTodoPolicyBlocked(ctx, t, ask) {
				titles[it.TodoID] = redactedLabel
				continue
			}
			if title := strings.TrimSpace(t.Title); title != "" {
				titles[it.TodoID] = title
				continue
			}
		}
		titles[it.TodoID] = it.TodoID
	}

	guard := func(ctx context.Context, t Todo, ask *acceptAsk, item batchDecisionItem) error {
		if s.batchTodoPolicyBlocked(ctx, t, ask) {
			titles[item.TodoID] = redactedLabel
			return errBatchDecisionIneligible
		}
		if dismissed, err := s.decisionDismissed(ctx, t); err != nil {
			return err
		} else if dismissed {
			return errAskStale
		}
		if !batchRecommendEligible(t, ask) {
			return errBatchDecisionIneligible
		}
		if item.Option != ask.Recommend {
			return errBatchDecisionIneligible
		}
		return nil
	}

	resp := s.resolveBatchDecisionsGuarded(ctx, items, guard)
	toastType, toastText := batchDecisionOutcomeToast(l, resp)
	card := s.renderBatchDecisionResultCard(ctx, l, groupLabel, items, titles, resp)
	return &botcard.CardResponse{
		Toast: &botcard.Toast{Type: toastType, Content: toastText},
		Card:  card.Raw(),
	}
}

func batchDecisionOutcomeToast(l i18n.Lang, resp batchDecisionResponse) (kind, text string) {
	switch {
	case resp.Succeeded > 0 && resp.Failed == 0:
		return "success", i18n.T(l, "assistant-reports.batch_result_all_ok", i18n.Args{"count": resp.Succeeded})
	case resp.Succeeded > 0 && resp.Failed > 0:
		return "warning", i18n.T(l, "assistant-reports.batch_result_partial", i18n.Args{"ok": resp.Succeeded, "failed": resp.Failed})
	default:
		allStale := len(resp.Results) > 0
		for _, r := range resp.Results {
			if r.Status != http.StatusConflict && r.Status != http.StatusNotFound {
				allStale = false
				break
			}
		}
		if allStale {
			return "info", i18n.T(l, "assistant-reports.batch_result_none_ok", i18n.Args{"failed": resp.Failed})
		}
		return "warning", i18n.T(l, "assistant-reports.batch_result_none_ok", i18n.Args{"failed": resp.Failed})
	}
}

func batchDecisionResultReason(l i18n.Lang, r batchDecisionResult) string {
	switch r.Status {
	case http.StatusConflict, http.StatusNotFound:
		return i18n.T(l, "assistant-reports.batch_item_stale")
	case http.StatusForbidden:
		return i18n.T(l, "assistant-reports.batch_item_ineligible")
	default:
		if s := clipWordSafe(oneLine(r.Error), 120); s != "" {
			return s
		}
		return i18n.T(l, "http-status.unavailable")
	}
}

func (s *Service) renderBatchDecisionResultCard(ctx context.Context, l i18n.Lang, groupLabel string, items []batchDecisionItem, titles map[string]string, resp batchDecisionResponse) *botcard.Card {
	batchable, individual, totalRemaining, loadErr := s.collectLarkDecisionGroups(ctx)
	if loadErr != nil {
		batchable, individual, totalRemaining = nil, nil, 0
	}
	batchableRemaining := 0
	for _, g := range batchable {
		batchableRemaining += len(g.items)
	}

	optionByID := make(map[string]string, len(items))
	for _, it := range items {
		optionByID[it.TodoID] = it.Option
	}

	var outcomeSummary string
	switch {
	case resp.Succeeded > 0 && resp.Failed == 0:
		outcomeSummary = i18n.T(l, "assistant-reports.batch_result_all_ok", i18n.Args{"count": resp.Succeeded})
	case resp.Succeeded > 0 && resp.Failed > 0:
		outcomeSummary = i18n.T(l, "assistant-reports.batch_result_partial", i18n.Args{"ok": resp.Succeeded, "failed": resp.Failed})
	default:
		outcomeSummary = i18n.T(l, "assistant-reports.batch_result_none_ok", i18n.Args{"failed": resp.Failed})
	}

	title := i18n.T(l, "assistant-reports.batch_decisions_done_title")
	color := botcard.Grey
	switch {
	case totalRemaining > 0:
		title = i18n.T(l, "assistant-reports.batch_decisions_title", i18n.Args{"count": totalRemaining})
		color = botcard.Orange
	case loadErr != nil && resp.Succeeded > 0 && resp.Failed == 0:
		color = botcard.Blue
	case loadErr == nil && resp.Succeeded > 0 && resp.Failed == 0:
		color = botcard.Green
	}

	c := botcard.NewCard(title, color, outcomeSummary)
	switch {
	case totalRemaining > 0:
		c.Tag(i18n.T(l, "assistant-reports.tag_decision"), botcard.Orange)
		if batchableRemaining > 0 {
			c.Tag(i18n.T(l, "assistant-reports.batch_tag_safe", i18n.Args{"n": batchableRemaining}), botcard.Blue)
		}
		if len(individual) > 0 {
			c.Tag(i18n.T(l, "assistant-reports.batch_tag_individual", i18n.Args{"n": len(individual)}), botcard.Red)
		}
	case loadErr == nil && resp.Succeeded > 0 && resp.Failed == 0:
		c.Tag(i18n.T(l, "assistant-reports.batch_tag_done"), botcard.Green)
	default:
		c.Tag(i18n.T(l, "assistant-reports.tag_decision"), botcard.Neutral)
	}

	var outcomeLines []string
	var overflowOutcome []string
	if groupLabel != "" {
		outcomeLines = append(outcomeLines, "**"+botcard.EscapeMarkdown(clipWordSafe(oneLine(groupLabel), 60))+"** · "+botcard.EscapeMarkdown(outcomeSummary))
	} else {
		outcomeLines = append(outcomeLines, "**"+botcard.EscapeMarkdown(outcomeSummary)+"**")
	}
	for i, r := range resp.Results {
		name := clipWordSafe(oneLine(cmp.Or(titles[r.TodoID], r.TodoID)), 32)
		var line string
		if r.OK {
			line = i18n.T(l, "assistant-reports.batch_result_item_ok", i18n.Args{
				"task":   botcard.EscapeMarkdown(name),
				"option": botcard.EscapeMarkdown(clipWordSafe(oneLine(optionByID[r.TodoID]), 32)),
			})
		} else {
			line = i18n.T(l, "assistant-reports.batch_result_item_failed", i18n.Args{
				"task":   botcard.EscapeMarkdown(name),
				"reason": botcard.EscapeMarkdown(batchDecisionResultReason(l, r)),
			})
		}
		if i < batchResultInlineMax {
			outcomeLines = append(outcomeLines, line)
		} else {
			overflowOutcome = append(overflowOutcome, line)
		}
	}
	c.Markdown(strings.Join(outcomeLines, "\n"))

	var detailSections []string
	if len(overflowOutcome) > 0 {
		detailSections = append(detailSections, strings.Join(overflowOutcome, "\n"))
	}

	if loadErr != nil {
		appendBoundedCollapsible(c, l, detailSections)
		c.Note(i18n.T(l, "assistant-reports.batch_reload_failed_note"))
		return c
	}

	if totalRemaining == 0 {
		appendBoundedCollapsible(c, l, detailSections)
		if resp.Failed == 0 {
			c.Note(i18n.T(l, "assistant-reports.batch_all_clear"))
		}
		return c
	}

	c.HR()
	c.Markdown(i18n.T(l, "assistant-reports.batch_remaining_heading", i18n.Args{"count": totalRemaining}))

	blocks := make([]renderedBatchBlock, 0, len(batchable)+1)
	for _, g := range batchable {
		blocks = append(blocks, buildBatchGroupBlock(l, g))
	}
	if len(individual) > 0 {
		blocks = append(blocks, buildIndividualReviewBlock(l, individual))
	}

	hrBytes := botcard.ElementBytes(func(tmp *botcard.Card) { tmp.HR() })
	truncated := false
	for i, blk := range blocks {
		needBytes := blk.bytes
		needEls := blk.elements
		if i > 0 {
			needBytes += hrBytes
			needEls++
		}
		if len(c.JSON())+needBytes > botcard.MaxBytes-batchRedrawSafetyMargin ||
			len(c.Body.Elements)+needEls > botcard.MaxElements-3 {
			truncated = true
			break
		}
		if i > 0 {
			c.HR()
		}
		blk.add(c)
		detailSections = append(detailSections, blk.details...)
	}

	if truncated {
		c.Note(i18n.T(l, "assistant-reports.batch_more_cards_note"))
	}
	appendBoundedCollapsible(c, l, detailSections)
	return c
}
