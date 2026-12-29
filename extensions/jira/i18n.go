package main

import "strings"

type texts struct {
	issues, recent, search, create, review, confirm, back, open                         string
	project, status, assignee, priority, description, comments, noIssues, missingConfig string
	more, limited                                                                       string

	focusFilter, focusAll, focusRecent, focusStale             string
	activeFocusFilter, clearFocusFilter                        string
	noFocusMatches, noFocusMatchesMorePages, filteredTruncated string

	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated    string
	markdownTitleTruncated                                          string
	markdownHeader, markdownHeaderUntitled                          string
	markdownProject, markdownType, markdownStatus, markdownPriority string
	markdownAssignee, markdownUpdated                               string
	markdownDescription, markdownComments, markdownNone             string
}

var locales = map[string]*texts{
	"en": {
		issues: "My Jira issues", recent: "Recently updated", search: "Search issues", create: "New issue", review: "Review and create", confirm: "Confirm create", back: "Back", open: "Open in Jira",
		project: "Project", status: "Status", assignee: "Assignee", priority: "Priority", description: "Description", comments: "Comments", noIssues: "No unresolved assigned issues.", missingConfig: "Set the Jira instance URL and personal access token in Settings › Extensions first.", more: "Load more",
		limited:     "List limit reached; any remaining issues are not shown.",
		focusFilter: "Focus filter", focusAll: "All", focusRecent: "Recent", focusStale: "Follow up",
		activeFocusFilter: "Focus filter: %s · %d matching issues among loaded issues", clearFocusFilter: "Clear focus filter",
		noFocusMatches: "No loaded issues match this filter.", noFocusMatchesMorePages: "No loaded issues match this filter; more issues may exist on the server. Load more or clear the filter.",
		filteredTruncated: "Only the first %d loaded issues are checked; narrow the filter or load more to check any remaining issues.",
		showMarkdown:      "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown issue brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "Title shortened to the 1800-character and 1800-byte limit.",
		markdownHeader:         "# Issue %s: %s", markdownHeaderUntitled: "# Issue %s",
		markdownProject: "Project: %s", markdownType: "Type: %s", markdownStatus: "Status: %s", markdownPriority: "Priority: %s",
		markdownAssignee: "Assignee: %s", markdownUpdated: "Updated: %s",
		markdownDescription: "## Description", markdownComments: "## Comments", markdownNone: "none",
	},
	"ja": {
		issues: "自分のJira課題", recent: "最近の更新", search: "課題を検索", create: "新しい課題", review: "確認して作成", confirm: "作成を確認", back: "戻る", open: "Jiraで開く",
		project: "プロジェクト", status: "ステータス", assignee: "担当者", priority: "優先度", description: "説明", comments: "コメント", noIssues: "未解決の担当課題はありません。", missingConfig: "設定 › 拡張機能でJiraインスタンスURLと個人アクセストークンを設定してください。", more: "さらに読み込む",
		limited:     "表示上限に達したため、残りの課題は表示されていません。",
		focusFilter: "絞り込み", focusAll: "すべて", focusRecent: "最近更新", focusStale: "要フォロー",
		activeFocusFilter: "絞り込み：%s・読み込み済み課題で%d件一致", clearFocusFilter: "絞り込みを解除",
		noFocusMatches: "読み込み済み課題にこの絞り込みと一致する課題はありません。", noFocusMatchesMorePages: "読み込み済み課題に一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated: "読み込み済み課題の先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		showMarkdown:      "Markdown課題概要を表示", hideMarkdown: "Markdown課題概要を隠す", markdownTitle: "Markdown課題概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# 課題%s：%s", markdownHeaderUntitled: "# 課題%s",
		markdownProject: "プロジェクト：%s", markdownType: "種類：%s", markdownStatus: "ステータス：%s", markdownPriority: "優先度：%s",
		markdownAssignee: "担当者：%s", markdownUpdated: "更新日時：%s",
		markdownDescription: "## 説明", markdownComments: "## コメント", markdownNone: "なし",
	},
	"zh-Hans": {
		issues: "我的 Jira 工作项", recent: "最近更新", search: "搜索工作项", create: "新建工作项", review: "复核并创建", confirm: "确认创建", back: "返回", open: "在 Jira 中打开",
		project: "项目", status: "状态", assignee: "负责人", priority: "优先级", description: "描述", comments: "评论", noIssues: "没有分配给你的未完成工作项。", missingConfig: "先在「设置 › 扩展」中填写 Jira 实例地址和个人访问令牌。", more: "加载更多",
		limited:     "已达列表上限，其余工作项未显示。",
		focusFilter: "聚焦筛选", focusAll: "全部", focusRecent: "近期活跃", focusStale: "待跟进",
		activeFocusFilter: "当前筛选：%s · 当前已加载工作项中匹配 %d 条", clearFocusFilter: "清除聚焦筛选",
		noFocusMatches: "当前已加载工作项中没有符合此筛选的工作项。", noFocusMatchesMorePages: "当前已加载工作项中没有符合此筛选的工作项；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated: "当前已加载工作项中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余工作项。",
		showMarkdown:      "显示 Markdown 工作项简报", hideMarkdown: "收起 Markdown 工作项简报", markdownTitle: "Markdown 工作项简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 工作项简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# 工作项 %s：%s", markdownHeaderUntitled: "# 工作项 %s",
		markdownProject: "项目：%s", markdownType: "类型：%s", markdownStatus: "状态：%s", markdownPriority: "优先级：%s",
		markdownAssignee: "负责人：%s", markdownUpdated: "更新时间：%s",
		markdownDescription: "## 描述", markdownComments: "## 评论", markdownNone: "无",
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
