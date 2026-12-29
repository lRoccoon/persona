package main

import "strings"

type texts struct {
	stories, noStories, create, back, more, missingConfig, name, description   string
	state, deadline, typeLabel, open, edit, review, save, comments, noComments string
	feature, bug, chore                                                        string

	dueFilter, allDue, overdueDue, upcomingDue                                             string
	activeDueFilter, clearDueFilter, noDueMatches, noDueMatchesMorePages                   string
	listTruncated, filteredTruncated, nextPageUnavailable                                  string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated                           string
	markdownHeader, markdownHeaderUntitled, markdownType, markdownStatus, markdownDeadline string
	markdownDescription, markdownComments, markdownNone, markdownOpen, markdownCompleted   string
}

var locales = map[string]*texts{
	"en": {
		stories: "My Shortcut stories", noStories: "No incomplete stories owned by you.", create: "Create story", back: "Back", more: "Load more", missingConfig: "Set the Shortcut API token in Settings › Extensions first.", name: "Title", description: "Description",
		state: "Workflow state", deadline: "Deadline (YYYY-MM-DD)", typeLabel: "Type", open: "Open in Shortcut", edit: "Update state", review: "Review", save: "Save state", comments: "Comments", noComments: "No comments.",
		feature: "Feature", bug: "Bug", chore: "Chore",
		dueFilter: "Filter by deadline", allDue: "All", overdueDue: "Overdue", upcomingDue: "Upcoming",
		activeDueFilter: "Due filter: %s · %d matching stories among loaded stories", clearDueFilter: "Clear due filter",
		noDueMatches: "No loaded stories match this filter.", noDueMatchesMorePages: "No loaded stories match this filter; more stories exist on the server. Load more or clear the filter.",
		listTruncated: "Only the first 250 items on this page are shown.", filteredTruncated: "Only the first %d loaded stories on this page are checked; narrow the filter or load more to see the rest.", nextPageUnavailable: "More items exist, but the next page token cannot be displayed here.",
		showMarkdown: "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown story brief",
		markdownTruncated: "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownHeader:    "# Story #%s: %s", markdownHeaderUntitled: "# Story #%s", markdownType: "Type: %s", markdownStatus: "Status: %s", markdownDeadline: "Deadline: %s",
		markdownDescription: "## Description", markdownComments: "## Comments", markdownNone: "none", markdownOpen: "open", markdownCompleted: "completed",
	},
	"ja": {
		stories: "Shortcutの自分のストーリー", noStories: "自分が担当する未完了のストーリーはありません。", create: "ストーリーを作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でShortcut APIトークンを設定してください。", name: "タイトル", description: "説明",
		state: "ワークフロー状態", deadline: "期限(YYYY-MM-DD)", typeLabel: "種類", open: "Shortcutで開く", edit: "状態を更新", review: "確認", save: "状態を保存", comments: "コメント", noComments: "コメントはありません。",
		feature: "機能", bug: "バグ", chore: "雑務",
		dueFilter: "期限で絞り込む", allDue: "すべて", overdueDue: "期限超過", upcomingDue: "今後7日",
		activeDueFilter: "絞り込み：%s・読み込み済みストーリーで%d件一致", clearDueFilter: "期限の絞り込みを解除",
		noDueMatches: "読み込み済みストーリーにこの絞り込みと一致するストーリーはありません。", noDueMatchesMorePages: "読み込み済みストーリーに一致するものはありません。サーバーには未読み込みのページがあります。さらに読み込むか絞り込みを解除してください。",
		listTruncated: "このページの先頭250件のみを表示しています。", filteredTruncated: "このページで確認できた読み込み済みストーリーは先頭%d件までです。絞り込みを狭めるか、さらに読み込んでください。", nextPageUnavailable: "続きの項目がありますが、この画面では次ページのトークンを表示できません。",
		showMarkdown: "Markdownストーリー概要を表示", hideMarkdown: "Markdownストーリー概要を隠す", markdownTitle: "Markdownストーリー概要",
		markdownTruncated: "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownHeader:    "# ストーリー#%s：%s", markdownHeaderUntitled: "# ストーリー#%s", markdownType: "種類：%s", markdownStatus: "状態：%s", markdownDeadline: "期限：%s",
		markdownDescription: "## 説明", markdownComments: "## コメント", markdownNone: "なし", markdownOpen: "未完了", markdownCompleted: "完了",
	},
	"zh-Hans": {
		stories: "我的 Shortcut 故事", noStories: "没有你负责的未完成故事。", create: "创建故事", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Shortcut API token。", name: "标题", description: "描述",
		state: "工作流状态", deadline: "截止日期 (YYYY-MM-DD)", typeLabel: "类型", open: "在 Shortcut 中打开", edit: "更新状态", review: "预览", save: "保存状态", comments: "评论", noComments: "暂无评论。",
		feature: "功能", bug: "缺陷", chore: "杂务",
		dueFilter: "按截止日期筛选", allDue: "全部", overdueDue: "已逾期", upcomingDue: "即将到期",
		activeDueFilter: "当前筛选：%s · 当前已加载故事中匹配 %d 条", clearDueFilter: "清除到期筛选",
		noDueMatches: "当前已加载故事中没有符合此筛选的故事。", noDueMatchesMorePages: "当前已加载故事中没有符合此筛选的故事；服务端还有未加载的页面，可加载更多或清除筛选。",
		listTruncated: "当前页面仅显示前 250 条记录，其余条目已省略。", filteredTruncated: "当前已加载故事中仅检查本页前 %d 条；请缩小筛选范围或加载更多以查看其余故事。", nextPageUnavailable: "还有更多条目，但下一页游标超出界面限制无法在此继续加载。",
		showMarkdown: "显示 Markdown 故事简报", hideMarkdown: "收起 Markdown 故事简报", markdownTitle: "Markdown 故事简报",
		markdownTruncated: "仅导出 %d/%d 行：Markdown 故事简报上限为 2000 字符与 2000 字节。",
		markdownHeader:    "# 故事 #%s：%s", markdownHeaderUntitled: "# 故事 #%s", markdownType: "类型：%s", markdownStatus: "状态：%s", markdownDeadline: "截止日期：%s",
		markdownDescription: "## 描述", markdownComments: "## 评论", markdownNone: "无", markdownOpen: "未完成", markdownCompleted: "已完成",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	norm := strings.ReplaceAll(locale, "_", "-")
	if t := locales[norm]; t != nil {
		return t
	}
	for i := strings.LastIndex(norm, "-"); i > 0; i = strings.LastIndex(norm[:i], "-") {
		if t := locales[norm[:i]]; t != nil {
			return t
		}
	}
	if strings.HasPrefix(norm, "zh") {
		return locales["zh-Hans"]
	}
	if strings.HasPrefix(norm, "ja") {
		return locales["ja"]
	}
	return locales["en"]
}
