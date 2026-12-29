package kbtools

import (
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

var knownScenes = map[string]bool{
	"owner_main": true, "owner_leader": true, "owner_private_space": true, "work_space": true,
	"dev_agent_handoff": true, "outward": true, "lockscreen_push": true, "third_party_ext": true,
}

// SceneLabel maps an empty or future caller scene to a bounded label.
func SceneLabel(scene string) string {
	scene = strings.TrimSpace(scene)
	if scene == "" {
		return "unknown"
	}
	if knownScenes[scene] {
		return scene
	}
	return "other"
}

// ReasonLabel maps the cache's internal trigger reason to its closed metric set.
func ReasonLabel(reason string) string {
	switch reason {
	case memrecall.CacheRefreshCold, memrecall.CacheRefreshEvent, memrecall.CacheRefreshGenerationChanged,
		memrecall.CacheRefreshFallbackTTL, memrecall.CacheRefreshDayRollover, memrecall.CacheRefreshRetry:
		return reason
	case "":
		return "unknown"
	default:
		return "other"
	}
}

// Standing reports the real rendered section bytes and logs only when the role-based warning line is crossed. The
// caller has already sent every entry, so an over-limit event never changes delivery.
func ObserveStanding(logf func(string, ...any), role, scene string, entries []proto.AssistantEntry, section string) {
	receiver := memoryapp.StandingReceiver(role)
	scene = SceneLabel(scene)
	textBytes := memoryapp.StandingTextBytes(entries)
	sectionBytes := len(section)
	warnBytes := memoryapp.StandingWarnBytes(role, os.Getenv)
	telemetry.MemoryStanding(receiver, scene, sectionBytes, warnBytes)
	if sectionBytes <= warnBytes {
		return
	}
	if logf != nil {
		logf("memory: [standing] over threshold role=%s scene=%s entries=%d text_bytes=%d section_bytes=%d warn_bytes=%d sent=all",
			receiver, scene, len(entries), textBytes, sectionBytes, warnBytes)
	}
}

// ObserveHandoffRules reports the selected dispatch rule bytes. Delivery is already complete: a result above the
// worker warning threshold produces a bounded log with the real scene and counts, never a dropped entry. ruleIDs are
// the extension's standing-rule assembler ids; facts in the same selected slice are excluded from this measurement.
func ObserveHandoffRules(logf func(string, ...any), role, scene string, selected []proto.AssistantEntry, ruleIDs []string) {
	if logf == nil || len(ruleIDs) == 0 {
		return
	}
	wanted := make(map[string]bool, len(ruleIDs))
	for _, id := range ruleIDs {
		wanted[id] = true
	}
	var rules []proto.AssistantEntry
	for _, e := range selected {
		if wanted[string(e.ID)] {
			rules = append(rules, e)
		}
	}
	if len(rules) == 0 {
		return
	}
	role = handoffRoleLabel(role)
	textBytes := memoryapp.HandoffTextBytes(rules)
	warnBytes := memoryapp.StandingWarnBytes(role, os.Getenv)
	if textBytes <= warnBytes {
		return
	}
	logf("memory: [handoff_rules] over threshold role=%s scene=%s entries=%d text_bytes=%d warn_bytes=%d sent=all",
		role, SceneLabel(scene), len(rules), textBytes, warnBytes)
}

// SelectHandoff picks what a dispatched Agent receives and reports an oversized rule set.
func SelectHandoff(logf func(string, ...any), role, scene string, all []proto.AssistantEntry, f memoryapp.Assembly, info func(proto.AssistantEntry) sceneuse.InfoUse, rule func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule, ext []memoryapp.Entry) ([]proto.AssistantEntry, []string) {
	entries, sensitive := memoryapp.SelectHandoff(all, f, info, rule, ext)
	ObserveHandoffRules(logf, role, scene, entries, memoryapp.HandoffRuleIDs(ext))
	return entries, sensitive
}

func handoffRoleLabel(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	switch role {
	case "main", "leader", "worker", "background":
		return role
	default:
		return "other"
	}
}

// Refresh reports one merged source read and its cache-refresh outcome. sources and failed count provider
// contributions; discarded means the generation changed while reading and the result was not committed.
func ObserveRefresh(logf func(string, ...any), reason string, sourceGeneration uint64, entries, sources, failed int, discarded bool) {
	reason = ReasonLabel(reason)
	outcome := "ok"
	switch {
	case discarded:
		outcome = "discarded"
	case failed > 0 && failed < sources:
		outcome = "partial"
	case failed > 0:
		outcome = "failed"
	}
	if logf != nil {
		logf("memory: extension refresh reason=%s source_generation=%d entries=%d failed=%d outcome=%s",
			reason, sourceGeneration, entries, failed, outcome)
	}
	telemetry.MemoryEntriesPull(reason, outcome)
	telemetry.MemoryCacheRefresh(reason, outcome)
}
