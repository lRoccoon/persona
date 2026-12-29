package memoryapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Dispatch standing memory: the standing rules of the worker's first message are a
// separate channel from fact details. The pure decisions live here so the
// assistant root only wires the sources and settings.

// RenderEntries is the dispatched-task memory block in the answer language.
// It never prints entry ids; each body is trimmed and its newlines indented
// inside the context block.
func RenderEntries(entries []proto.AssistantEntry, language string) string {
	d := prompts.MemoryEntries{Language: language}
	for i, e := range entries {
		text := strings.ReplaceAll(strings.TrimSpace(prompts.ContextBody(e.Text)), "\n", "\n      ")
		d.Entries = append(d.Entries, prompts.MemoryEntry{N: i + 1, Text: text})
	}
	return prompts.RenderMemoryEntries(d)
}

// EntryIDs are the assembler ids of entries, in order.
func EntryIDs(entries []proto.AssistantEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, string(e.ID))
	}
	return out
}

// MemoryExecutor keeps the historical "any" unless applicability checks are on and the
// entry carries a triple; then the actual receiving role is reported.
func MemoryExecutor(e proto.AssistantEntry, check bool, role string) string {
	if check && (e.Where != nil || e.Who != nil || e.When != nil) {
		return role
	}
	return "any"
}

// EntryApplicable checks an extension entry's applicability triple. Ledger entries and
// the switch-off path are unchanged; unknown facts fail open inside Allows.
func EntryApplicable(e proto.AssistantEntry, check bool, place [4]string, main bool, role string, now time.Time, todoClosed func(string) bool) bool {
	return !check || !strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix) ||
		Allows(e.Where, e.Who, e.When, place, main, role, now, todoClosed)
}

// OnTopic reports whether every information category is known and carried by
// the confirmed topic. An unknown category set or incomplete topic fails closed.
func OnTopic(categories []string, known, topicKnown bool, topic []string) bool {
	if !known || !topicKnown || len(categories) == 0 {
		return false
	}
	for _, c := range categories {
		if !slices.Contains(topic, c) {
			return false
		}
	}
	return true
}

// HandoffRulesOn reports whether the expanded hand-off rule channel is
// effective. Standing dispatch rules depend on applicability: without applicability checks, carrying rules
// whole would bypass the where/who/when gate that makes the larger set safe.
// Either switch off keeps the old query-selected hand-off.
func HandoffRulesOn(applicability, handoff bool) bool {
	return applicability && handoff
}

// ResolveHandoffProject chooses the project coordinate for worker memory in
// precedence order: an explicit task project, a unique project matched from
// the task directory, then the dispatching leader's bound project. The
// inherited slug is accepted only when validate confirms it is a live,
// non-sensitive, worker-shareable project; callers never guess.
func ResolveHandoffProject(explicit, dirSlug, leaderSlug string, validate func(string) bool) string {
	if slug := strings.TrimSpace(explicit); slug != "" {
		return slug
	}
	if slug := strings.TrimSpace(dirSlug); slug != "" {
		return slug
	}
	leaderSlug = strings.TrimSpace(leaderSlug)
	if leaderSlug != "" && validate != nil && validate(leaderSlug) {
		return leaderSlug
	}
	return ""
}

// HandoffTodoProjectAllowed reports whether the live todo's project permits
// the handoff coordinate. An empty todo project is the legacy case and allows
// directory/leader inheritance; a named todo project must match the resolved
// task project.
func HandoffTodoProjectAllowed(todoProject, taskProject string) bool {
	todoProject = strings.TrimSpace(todoProject)
	return todoProject == "" || todoProject == strings.TrimSpace(taskProject)
}

// UniqueProjectSlug is the one distinct non-empty project slug among a task
// directory's matches. No match, or more than one distinct project, returns ""
// so assembly fails open instead of choosing one arbitrarily. Repeated copies
// of the same slug (possible when several directories of one project match)
// count as one.
func UniqueProjectSlug(slugs []string) string {
	found := ""
	for _, slug := range slugs {
		slug = strings.TrimSpace(slug)
		if slug == "" {
			continue
		}
		if found == "" {
			found = slug
			continue
		}
		if found != slug {
			return ""
		}
	}
	return found
}

// HandoffRuleIDs are the assembler ids of the extension's standing entries, the dispatch rule channel.
func HandoffRuleIDs(ext []Entry) []string {
	var ids []string
	for _, e := range ext {
		if e.IsStanding() {
			ids = append(ids, ExtensionEntryIDPrefix+e.ID())
		}
	}
	return ids
}

// HandoffTextBytes is the UTF-8 byte total of selected dispatch entry text, including provenance tails.
func HandoffTextBytes(entries []proto.AssistantEntry) int {
	total := 0
	for _, e := range entries {
		total += len(e.Text)
	}
	return total
}

// PartitionHandoff splits entries into the standing-rule channel and the fact
// channel, preserving each group's order. ruleIDs are the assembler ids of
// the extension's standing entries; every other entry, including every ledger
// entry, is a fact detail.
func PartitionHandoff(entries []proto.AssistantEntry, ruleIDs []string) (rules, facts []proto.AssistantEntry) {
	set := make(map[string]bool, len(ruleIDs))
	for _, id := range ruleIDs {
		set[id] = true
	}
	for _, e := range entries {
		if set[string(e.ID)] {
			rules = append(rules, e)
		} else {
			facts = append(facts, e)
		}
	}
	return rules, facts
}

// MergeHandoff appends the channels in order and drops a repeated entry id,
// keeping the first copy. Partition normally makes the groups disjoint; this
// is the strict id boundary for any duplicate source row or future overlap.
func MergeHandoff(groups ...[]proto.AssistantEntry) []proto.AssistantEntry {
	var out []proto.AssistantEntry
	seen := map[string]bool{}
	for _, group := range groups {
		for _, e := range group {
			id := string(e.ID)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, e)
		}
	}
	return out
}

// MergeIDs joins id lists in order without duplicates, for the sensitive-id
// companion of MergeHandoff.
func MergeIDs(groups ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, group := range groups {
		for _, id := range group {
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func SharedOpening(entries []Entry, lang string) []proto.AssistantEntry {
	var out []proto.AssistantEntry

	for _, e := range entries {
		row := e.Assistant(lang)
		row.Text = FactLine(e.PromptText(lang))
		out = append(out, row)

	}
	return out
}
