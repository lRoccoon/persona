package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The words a block tells a section's rows with (prompts/assistant/turn_context.md), as a reader of the block meets them.
const (
	rowsMark    = "（只列有变化和新增的行，没列的行照旧）"
	rowsRemoved = "  - （已移除的行："
	rowsOrder   = "  - （行现在的顺序："
	goneSection = "- 这份快照里已经没有的段落"
	deltaIntro  = "实时快照里和上一份比变了的（没列出的照旧）："
	fullIntro   = "实时快照（这条消息发出时的；之后的变化用工具查）："
	tasksHead   = "- 优先显示的开放任务详情（含个人待办；最近结束的对话任务也会列出；task_plan；问已有结果看这里，不够用 agent_read 读它的对话；要它新查、新做或改方向才用 agent_send）："
	tasksKey    = "- 优先显示的开放任务详情"
)

func deltaBlock(lines ...string) string {
	return "<persona-context>\n" + deltaIntro + "\n" + strings.Join(lines, "\n") + "\n</persona-context>"
}

// readBlock is what a conversation holds of the snapshot (section key → text) once it has read block, going only by
// what the block says: a whole snapshot starts over, a section replaces the one it had, a section told by its rows
// changes those rows, and the sections named gone are dropped. It fails on a block that cannot be followed: a row
// taken away that was never there, an order that is not of the rows it has.
func readBlock(t *testing.T, view map[string]string, block string) map[string]string {
	t.Helper()
	body, ok := strings.CutPrefix(block, "<persona-context>\n")
	body, ok2 := strings.CutSuffix(body, "\n</persona-context>")
	intro, body, _ := strings.Cut(body, "\n")
	switch {
	case !ok || !ok2:
		t.Fatalf("not a block:\n%s", block)
	case intro == fullIntro:
		view = map[string]string{}
	case intro != deltaIntro || view == nil:
		t.Fatalf("a block of changes for a conversation that has %d sections starts %q", len(view), intro)
	}
	for _, s := range assistant.SnapshotSections(body) {
		head, rows := assistant.SectionRowsText(s.Text)
		if s.Key == goneSection {
			for _, r := range rows {
				key := assistant.ListMark + strings.TrimPrefix(strings.TrimSpace(r), assistant.ListMark)
				if _, had := view[key]; !had {
					t.Fatalf("%q is told gone and was never there:\n%s", key, block)
				}
				delete(view, key)
			}
			continue
		}
		name, unchanged := strings.CutSuffix(head, rowsMark+"：")
		switch {
		case unchanged:
			head = ""
		case len(rows) > 0 && rows[0] == "  - "+rowsMark:
			name, rows = s.Key, rows[1:]
		default:
			view[s.Key] = s.Text
			continue
		}
		old, had := view[name]
		if inline := assistant.InlineID(name); inline != nil {
			if !had {
				// A compact full block intentionally has no old index. Its changed ids are asserted directly;
				// this reader cannot reconstruct the deliberately omitted, unchanged items.
				continue
			}
			view[name] = readInline(t, old, rows, inline, block)
			continue
		}
		id := assistant.RowID(name)
		if !had || id == nil {
			t.Fatalf("%q is told by its rows and the conversation has no such rows:\n%s", name, block)
		}
		oldHead, have, _, valid := assistant.SnapshotRowIDs(name, old)
		if !valid {
			t.Fatalf("%q had no uniquely keyed rows:\n%s", name, old)
		}
		if head == "" {
			head = oldHead
		}
		at := func(k string) int { return slices.IndexFunc(have, func(r string) bool { return id(r) == k }) }
		var order []string
		group := ""
		for _, r := range rows {
			if list, ok := strings.CutPrefix(r, rowsRemoved); ok {
				for k := range strings.SplitSeq(strings.TrimSuffix(list, "）"), "；") {
					i := at(k)
					if i < 0 {
						t.Fatalf("%s: row %q is removed and was never there:\n%s", name, k, block)
					}
					have = slices.Delete(have, i, i+1)
				}
			} else if list, ok := strings.CutPrefix(r, rowsOrder); ok {
				order = strings.Split(strings.TrimSuffix(list, "）"), "；")
			} else {
				if name == assistant.KnowledgeSection {
					if !strings.HasPrefix(r, "  - ") {
						group = r
						continue
					}
					r = group + "\n" + r
				}
				k := id(r)
				if k == "" {
					t.Fatalf("%q sent an unkeyed row %q:\n%s", name, r, block)
				}
				if i := at(k); i >= 0 {
					have[i] = r
				} else {
					have = append(have, r)
				}
			}
		}
		if order != nil {
			sorted := make([]string, 0, len(have))
			for _, k := range order {
				if i := at(k); i >= 0 {
					sorted = append(sorted, have[i])
				}
			}
			if len(sorted) != len(have) || len(order) != len(have) {
				t.Fatalf("%s: the order %v is not of its %d rows:\n%s", name, order, len(have), block)
			}
			have = sorted
		}
		lines := []string{head}
		group = ""
		for _, r := range have {
			if name == assistant.KnowledgeSection {
				heading, line, _ := strings.Cut(r, "\n")
				if heading != group {
					lines = append(lines, heading)
					group = heading
				}
				r = line
			}
			lines = append(lines, r)
		}
		view[name] = strings.Join(lines, "\n")
	}
	return view
}

// readInline is a one-line section of items (inlineIDs) after the rows a block tells of it: a changed item replaces
// its own, a new one goes first (the index lists the newest first), and the removed ones are dropped.
func readInline(t *testing.T, old string, rows []string, id func(string) string, block string) string {
	t.Helper()
	head, items, ids, ok := assistant.InlineItems(old, id)
	if !ok {
		t.Fatalf("%q is told by its items and cannot be read by them:\n%s", old, block)
	}
	_, rest, _ := strings.Cut(old, "：")
	parts := strings.Split(rest, "；")
	trailer := ""
	if len(parts) > len(ids) {
		trailer = parts[len(parts)-1]
	}
	var added []string
	for _, r := range rows {
		if list, ok := strings.CutPrefix(r, rowsRemoved); ok {
			for k := range strings.SplitSeq(strings.TrimSuffix(list, "）"), "；") {
				i := slices.Index(ids, k)
				if i < 0 {
					t.Fatalf("item %q is removed and was never there:\n%s", k, block)
				}
				ids = slices.Delete(ids, i, i+1)
			}
			continue
		}
		item := strings.TrimPrefix(r, "  - ")
		k := id(item)
		if _, known := items[k]; !known {
			added = append(added, k)
		}
		items[k] = item
	}
	var out []string
	for _, k := range append(added, ids...) {
		out = append(out, items[k])
	}
	if trailer != "" {
		out = append(out, trailer)
	}
	return head + "：" + strings.Join(out, "；")
}

func snapshotOf(sections ...string) string { return strings.Join(sections, "\n") }

func tasksOf(rows ...string) string { return strings.Join(append([]string{tasksHead}, rows...), "\n") }

const (
	rowLogin  = "  - 修登录（todo_1）：在做，server session_id=aaaaaaaa：在跑测试"
	rowDocs   = "  - 写文档（todo_2，链接 http://hub.example.com/todos?id=todo_2，来源对话：「发布（准备（第一轮））：文档」（agy-origin），链接 http://hub.example.com/s/server/agy-origin）：停着：等评审"
	rowDeploy = "  - 部署：灰度（先 10%）（todo_3）：做完了（用户还没看）"
)

func TestSnapshotLeaderDecisionsRowDelta(t *testing.T) {
	render := func(texts ...string) string {
		d := prompts.StandingMemory{}
		for _, text := range texts {
			d.Entries = append(d.Entries, prompts.MemoryEntry{Text: text})
		}
		return prompts.RenderLeaderDecisions(d)
	}
	kept := []string{"Use staged rollout for all hub upgrades", "Keep beta channel builds separate from stable", "Require targeted race tests before merge"}
	first := "- 现在：10:00\n" + render(append(kept, "Hold migration PR until backup completes")...)
	second := "- 现在：10:05\n" + render(append([]string{"Ship hotfix directly to canary"}, kept...)...)
	n := assistantNode(t)
	block1, commit1 := n.turnContext("conv-lead", contextAnswer{Text: first})
	commit1()
	view := readBlock(t, nil, block1)

	block2, commit2 := n.turnContext("conv-lead", contextAnswer{Text: second})
	commit2()
	for _, kept := range kept {
		if strings.Contains(block2, kept) {
			t.Fatalf("unchanged decision row %q should not be resent in delta:\n%s", kept, block2)
		}
	}
	if !strings.Contains(block2, "Ship hotfix directly to canary") || !strings.Contains(block2, "Hold migration PR until backup completes") {
		t.Fatalf("delta missing added or removed decision row:\n%s", block2)
	}
	view = readBlock(t, view, block2)
	for _, want := range []string{"Use staged rollout", "Keep beta channel", "Require targeted race tests", "Ship hotfix directly to canary"} {
		if !strings.Contains(view[assistant.ChineseLeaderDecisionsSection], want) {
			t.Fatalf("reconstructed decisions view missing %q:\n%s", want, view[assistant.ChineseLeaderDecisionsSection])
		}
	}
	if strings.Contains(view[assistant.ChineseLeaderDecisionsSection], "Hold migration PR until backup completes") {
		t.Fatalf("reconstructed decisions view kept removed row:\n%s", view[assistant.ChineseLeaderDecisionsSection])
	}
}

// A conversation that was compacted, and a node that restarted, send the whole snapshot next, rows and all; in
// between, a changed row goes alone.
func TestTurnContextIsWholeAfterCompactionAndRestart(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	now := "- 现在：2026-11-01 周日 15:04（Asia/Shanghai）"
	first := snapshotOf(now, tasksOf(rowLogin, rowDocs, rowDeploy))
	changed := strings.Replace(rowLogin, "在跑测试", "测试过了", 1)
	second := snapshotOf(now, tasksOf(changed, rowDocs, rowDeploy))
	send := func(n *Node, snapshot string) string {
		block, commit := n.turnContext(id, contextAnswer{Text: snapshot})
		commit()
		return block
	}
	wholeBlock := func(snapshot string) string {
		return "<persona-context>\n" + fullIntro + "\n" + snapshot + "\n</persona-context>"
	}

	n := assistantNode(t)
	if block := send(n, first); block != wholeBlock(first) {
		t.Fatalf("a new conversation:\n%s", block)
	}
	if block, want := send(n, second), deltaBlock(now, tasksKey+rowsMark+"：", changed); block != want {
		t.Fatalf("a changed row:\n%s\nwant\n%s", block, want)
	}
	n.contextCompacted(id)
	if block := send(n, first); block != wholeBlock(first) {
		t.Fatalf("after a compaction:\n%s", block)
	}
	if block := send(assistantNode(t), second); block != wholeBlock(second) {
		t.Fatalf("after a node restart:\n%s", block)
	}
	// A message that did not go out (no commit) leaves the conversation where it was: the row is told again.
	if block, _ := n.turnContext(id, contextAnswer{Text: second}); !strings.Contains(block, changed) {
		t.Fatalf("an unsent block:\n%s", block)
	}
	if block, want := send(n, second), deltaBlock(now, tasksKey+rowsMark+"：", changed); block != want {
		t.Fatalf("the row after an unsent block:\n%s\nwant\n%s", block, want)
	}
}
