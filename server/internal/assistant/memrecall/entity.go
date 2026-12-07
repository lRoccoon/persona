package memrecall

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Entity memory recall: the pure, deterministic core of the entity-triggered memory
// section (server/internal/assistant/memory_entity.go owns the Service wiring, the
// sensitivity/scene gates, the byte budget and rendering). These helpers have no IO
// and no Service dependency so the matching, scope policy and ranking stay table-tested
// in this subpackage while the assistant root package only wires them.

// EntityStopwords filters high-frequency generic nouns and scene labels so only
// discriminative entity names (project/repo names, people, machines, concrete
// tools/services) trigger automatic entity memory. It is matched against memory
// subjects, not displayed copy, which is why the CJK entries carry i18n-ignore.
var EntityStopwords = map[string]bool{
	// Generic English terms & scene/facet labels
	"persona": true, "assistant": true, "agent": true, "agents": true,
	"task": true, "tasks": true, "todo": true, "todos": true,
	"test": true, "tests": true, "testing": true, "doc": true, "docs": true, "document": true,
	"system": true, "model": true, "models": true, "config": true, "configuration": true,
	"tool": true, "tools": true, "plan": true, "plans": true, "report": true, "reports": true,
	"note": true, "notes": true, "project": true, "projects": true, "memory": true,
	"code": true, "deploy": true, "release": true, "issue": true, "issues": true,
	"fix": true, "bug": true, "feature": true, "data": true, "file": true, "files": true,
	"script": true, "scripts": true, "service": true, "services": true, "server": true, "client": true,
	"user": true, "users": true, "work": true, "chat": true, "message": true, "messages": true,
	"status": true, "review": true, "launch": true, "push": true, "pull": true, "merge": true,
	"build": true, "check": true, "dispatch": true, "ask": true, "reply": true,
	"workflow": true, "judgement": true, "interaction": true, "world": true, "people": true,
	"profile": true, "general": true, "global": true, "default": true, "main": true, "core": true,
	"update": true, "change": true, "list": true, "read": true, "write": true, "run": true, "start": true, "stop": true,
	// Generic Chinese terms & scene labels
	"任务": true, "测试": true, "文档": true, "系统": true, "模型": true, "配置": true, "工具": true, // i18n-ignore: matched against memory subjects, not display copy
	"方案": true, "实验": true, "报告": true, "笔记": true, "项目": true, "助手": true, "对话": true, // i18n-ignore: matched against memory subjects, not display copy
	"记忆": true, "平台": true, "代码": true, "开发": true, "部署": true, "发布": true, "问题": true, // i18n-ignore: matched against memory subjects, not display copy
	"修复": true, "需求": true, "计划": true, "日志": true, "数据": true, "文件": true, "目录": true, // i18n-ignore: matched against memory subjects, not display copy
	"脚本": true, "接口": true, "服务": true, "版本": true, "用户": true, "工作": true, "沟通": true, // i18n-ignore: matched against memory subjects, not display copy
	"协作": true, "汇报": true, "提问": true, "派活": true, "评审": true, "验收": true, "开工": true, // i18n-ignore: matched against memory subjects, not display copy
	"回复": true, "排期": true, "门禁": true, "待办": true, "设置": true, "消息": true, "通知": true, // i18n-ignore: matched against memory subjects, not display copy
	"提醒": true, "摘要": true, "总结": true, "规则": true, "规矩": true, "原则": true, "策略": true, // i18n-ignore: matched against memory subjects, not display copy
	"状态": true, "进展": true, "结果": true, "决定": true, "决策": true, "背景": true, "信息": true, // i18n-ignore: matched against memory subjects, not display copy
	"内容": true, "方式": true, "流程": true, "时间": true, "今天": true, "明天": true, "昨天": true, // i18n-ignore: matched against memory subjects, not display copy
	"最近": true, "现在": true, "所有": true, "全部": true, "通用": true, "全局": true, "默认": true, // i18n-ignore: matched against memory subjects, not display copy
	"其他": true, "个人": true, "主要": true, "基础": true, "核心": true, "用户侧写": true, // i18n-ignore: matched against memory subjects, not display copy
}

// EntityRecallOpen reports whether the entity-triggered section may run for a
// conversation that is not the main one, given the owner switch. The switch defaults
// off: with it off only the main conversation is open, preserving the historical
// main-only gate (the root's guard is then the exact old predicate); with it on every
// owner-personal scope (direction leaders, space/track conversations and ordinary
// non-main chats) is open. Authorization (ownersPersonal) and sensitivity/scene
// filtering stay in the root and are applied regardless of this predicate.
func EntityRecallOpen(switchOn, isMain bool) bool {
	return isMain || switchOn
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// HasASCIILetter reports whether s contains an ASCII letter.
func HasASCIILetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
			return true
		}
	}
	return false
}

func containsLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// HighDiscriminabilitySubject normalizes a subject and reports whether it is specific
// enough to trigger automatic entity recall without matching generic prose or short
// ASCII substrings.
func HighDiscriminabilitySubject(raw string) (norm string, ascii bool, ok bool) {
	norm = strings.ToLower(strings.Join(strings.Fields(raw), " "))
	if norm == "" || EntityStopwords[norm] {
		return "", false, false
	}
	if isASCIIString(norm) {
		if len(norm) < 3 || !HasASCIILetter(norm) {
			return "", true, false
		}
		return norm, true, true
	}
	if utf8.RuneCountInString(norm) < 2 || !containsLetter(norm) {
		return "", false, false
	}
	return norm, false, true
}

// MatchASCIIWholeWord reports whether termLower occurs in textLower with
// non-alphanumeric boundaries on both sides.
func MatchASCIIWholeWord(textLower, termLower string) bool {
	if termLower == "" || len(termLower) > len(textLower) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(textLower[start:], termLower)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(termLower)
		leftOK := pos == 0 || !isASCIIAlnum(textLower[pos-1])
		rightOK := end == len(textLower) || !isASCIIAlnum(textLower[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

// MatchEntityInQuery checks whether a high-discriminability subject appears in
// queryLower. Pure ASCII subjects require whole-word boundaries (and >=3 chars);
// org/repo also allows matching its repo segment when that segment itself passes the
// high-discriminability check. The returned length is the matched subject's length
// (runes for CJK, bytes for ASCII) used for longest-hit ranking.
func MatchEntityInQuery(queryLower, subject string) (int, bool) {
	norm, ascii, ok := HighDiscriminabilitySubject(subject)
	if !ok {
		return 0, false
	}
	if ascii {
		if MatchASCIIWholeWord(queryLower, norm) {
			return len(norm), true
		}
		if slash := strings.LastIndexByte(norm, '/'); slash >= 0 && slash+1 < len(norm) {
			if repo, repoASCII, repoOK := HighDiscriminabilitySubject(norm[slash+1:]); repoOK && repoASCII && MatchASCIIWholeWord(queryLower, repo) {
				return len(repo), true
			}
		}
		return 0, false
	}
	if strings.Contains(queryLower, norm) {
		return utf8.RuneCountInString(norm), true
	}
	return 0, false
}

// EntityEntry is one visible (already sensitivity/scene-filtered) memory entry
// candidate for entity-triggered recall. The root builds it with NewEntityEntry; ID is
// the per-turn dedup identity (the root applies the memory-extension id prefix), Text
// is the raw entry text, Tags are the subjects whose mention triggers the entry, Rank
// is the extension's importance rank and Order is the candidate's stable order among
// equals (the visible list follows the batch's importance order, most important last).
type EntityEntry struct {
	id    string
	text  string
	tags  []string
	rank  int
	order int
}

// NewEntityEntry builds an entity recall candidate.
func NewEntityEntry(id, text string, tags []string, rank, order int) EntityEntry {
	return EntityEntry{id: id, text: text, tags: tags, rank: rank, order: order}
}

// ID is the per-turn dedup identity.
func (e EntityEntry) ID() string { return e.id }

// Text is the raw entry text.
func (e EntityEntry) Text() string { return e.text }

// Tags are the triggering subjects.
func (e EntityEntry) Tags() []string { return e.tags }

// Rank is the extension importance rank.
func (e EntityEntry) Rank() int { return e.rank }

// Order is the candidate's index in the visible list.
func (e EntityEntry) Order() int { return e.order }

// EntityMatch is a candidate that matched at least one query subject, with the
// ranking signals the shared entity section sorts by.
type EntityMatch struct {
	entry      EntityEntry
	hitCount   int
	longestHit int
}

// Entry is the matched candidate.
func (m EntityMatch) Entry() EntityEntry { return m.entry }

// HitCount is the number of distinct matching subjects.
func (m EntityMatch) HitCount() int { return m.hitCount }

// LongestHit is the length of the longest matched subject.
func (m EntityMatch) LongestHit() int { return m.longestHit }

// MatchEntityEntries runs the entity matching and the shared deterministic ranking for
// one turn. Candidates whose ID or normalized text is already in dedup (the standing
// section or an earlier channel of the same turn) are skipped; an empty normalized
// text skips the candidate too. normText is the root's line normalization (one line,
// context-body stripped, lowercased and fields joined) so dedup keys match the ones
// the assembly channels record. The result is ordered by: distinct subject hit count
// desc, longest matched subject length desc, entry Rank desc, original Order desc (the
// later, more important candidate wins an exact tie, matching the root's historical
// comparator). The caller applies the byte budget, renders the lines and commits
// appended entries to the same TurnDedup.
func MatchEntityEntries(queryLower string, entries []EntityEntry, dedup *TurnDedup, normText func(string) string) []EntityMatch {
	var matches []EntityMatch
	for _, e := range entries {
		var norm string
		if normText != nil {
			norm = normText(e.text)
			if norm == "" {
				continue
			}
		}
		if dedup.Has(e.id, norm) {
			continue
		}
		hits, longest := 0, 0
		seenSubjects := map[string]bool{}
		for _, subj := range e.tags {
			if n, ok := MatchEntityInQuery(queryLower, subj); ok {
				key := strings.ToLower(strings.TrimSpace(subj))
				if !seenSubjects[key] {
					seenSubjects[key] = true
					hits++
				}
				if n > longest {
					longest = n
				}
			}
		}
		if hits == 0 {
			continue
		}
		matches = append(matches, EntityMatch{entry: e, hitCount: hits, longestHit: longest})
	}
	slices.SortStableFunc(matches, func(x, y EntityMatch) int {
		if c := cmp.Compare(y.hitCount, x.hitCount); c != 0 {
			return c
		}
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.entry.rank, x.entry.rank); c != 0 {
			return c
		}
		return cmp.Compare(y.entry.order, x.entry.order)
	})
	return matches
}
