package main

import "strings"

type texts struct {
	issues, noIssues, projects, noProjects, create, back, more, missingConfig               string
	summary, description, comments, noComments, review, project, reporter                   string
	truncated, truncatedEmpty                                                               string
	focusFilter, focusAll, focusRecent, focusDiscussed                                      string
	activeFocusFilter, clearFocusFilter                                                     string
	noFocusMatches, noFocusMatchesMorePages, noFocusMatchesMore, filteredTruncated          string
	nextPageUnavailable                                                                     string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated, markdownTitleTruncated    string
	markdownHeader, markdownHeaderUntitled                                                  string
	markdownProject, markdownUpdated, markdownStatus, markdownComments                      string
	markdownDescription, markdownCommentsSection, markdownCommentsHeader, markdownCommentBy string
	markdownOpen, markdownResolved, markdownNone                                            string
}

var locales = map[string]*texts{
	"en": {
		issues: "My unresolved YouTrack issues", noIssues: "No unresolved issues assigned to you.", projects: "Projects", noProjects: "No active projects are visible.", create: "Create issue", back: "Back", more: "Load more", missingConfig: "Set the YouTrack instance URL and permanent token in Settings › Extensions first.",
		summary: "Summary", description: "Description", comments: "Comments", noComments: "No comments.", review: "Review", project: "Project", reporter: "Reporter",
		truncated:      "Only the first %d items are shown. Narrow the list in YouTrack to see the rest.",
		truncatedEmpty: "More items exist beyond the page limit, but none fit on this page. Narrow the list in YouTrack to see them.",
		focusFilter:    "Filter by focus", focusAll: "All", focusRecent: "Recent", focusDiscussed: "Discussed",
		activeFocusFilter:       "Focus filter: %s · %d matching issues among loaded issues",
		clearFocusFilter:        "Clear focus filter",
		noFocusMatches:          "No loaded issues match this filter.",
		noFocusMatchesMorePages: "No loaded issues match this filter; more issues may exist on the server. Load more or clear the filter.",
		noFocusMatchesMore:      "No loaded issues match this filter; more issues may exist on the server. Load more or clear the filter.",
		filteredTruncated:       "Only the first %d loaded issues are checked; narrow the filter or load more to check any remaining issues.",
		nextPageUnavailable:     "The next page state exceeds the page state limit; narrow the list before loading more.",
		showMarkdown:            "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown issue brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "The issue title was shortened at the 1800-character and 1800-byte limit.",
		markdownHeader:         "# %s: %s", markdownHeaderUntitled: "# %s",
		markdownProject: "Project: %s", markdownUpdated: "Updated: %s", markdownStatus: "Status: %s", markdownComments: "Comments: %d",
		markdownDescription: "## Description", markdownCommentsSection: "## Comments", markdownCommentsHeader: "## Comments", markdownCommentBy: "### Comment by %s",
		markdownOpen: "unresolved", markdownResolved: "resolved", markdownNone: "none",
	},
	"ja": {
		issues: "自分の未解決YouTrack課題", noIssues: "自分に割り当てられた未解決の課題はありません。", projects: "プロジェクト", noProjects: "アクティブなプロジェクトはありません。", create: "課題を作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でYouTrackインスタンスURLと永続トークンを設定してください。",
		summary: "概要", description: "説明", comments: "コメント", noComments: "コメントはありません。", review: "確認", project: "プロジェクト", reporter: "報告者",
		truncated:      "最初の%d件のみ表示しています。残りはYouTrackで絞り込んでください。",
		truncatedEmpty: "ページ上限を超える項目がありますが、このページには表示できません。YouTrackで絞り込んでください。",
		focusFilter:    "絞り込み", focusAll: "すべて", focusRecent: "最近", focusDiscussed: "議論あり",
		activeFocusFilter:       "絞り込み：%s・読み込み済み課題で%d件一致",
		clearFocusFilter:        "絞り込みを解除",
		noFocusMatches:          "読み込み済み課題にこの絞り込みと一致する課題はありません。",
		noFocusMatchesMorePages: "読み込み済み課題に一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		noFocusMatchesMore:      "読み込み済み課題に一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated:       "読み込み済み課題の先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		nextPageUnavailable:     "次のページの状態がページ状態の上限を超えています。さらに読み込む前に一覧を絞り込んでください。",
		showMarkdown:            "Markdown課題概要を表示", hideMarkdown: "Markdown課題概要を隠す", markdownTitle: "Markdown課題概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# %s：%s", markdownHeaderUntitled: "# %s",
		markdownProject: "プロジェクト：%s", markdownUpdated: "更新日時：%s", markdownStatus: "ステータス：%s", markdownComments: "コメント数：%d",
		markdownDescription: "## 説明", markdownCommentsSection: "## コメント", markdownCommentsHeader: "## コメント", markdownCommentBy: "### コメント：%s",
		markdownOpen: "未解決", markdownResolved: "解決済み", markdownNone: "なし",
	},
	"zh-Hans": {
		issues: "我的 YouTrack 未解决工作项", noIssues: "没有分配给你的未解决工作项。", projects: "项目", noProjects: "没有可见的活跃项目。", create: "创建工作项", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 YouTrack 实例地址和永久令牌。",
		summary: "摘要", description: "描述", comments: "评论", noComments: "暂无评论。", review: "预览", project: "项目", reporter: "报告人",
		truncated:      "仅显示前 %d 项；请在 YouTrack 中缩小范围查看其余内容。",
		truncatedEmpty: "还有超出分页上限的项目，但本页无法显示；请在 YouTrack 中缩小范围查看。",
		focusFilter:    "按聚焦筛选", focusAll: "全部", focusRecent: "近期活跃", focusDiscussed: "有讨论",
		activeFocusFilter:       "当前筛选：%s · 当前已加载工作项中匹配 %d 条",
		clearFocusFilter:        "清除聚焦筛选",
		noFocusMatches:          "当前已加载工作项中没有符合此筛选的工作项。",
		noFocusMatchesMorePages: "当前已加载工作项中没有符合此筛选的工作项；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		noFocusMatchesMore:      "当前已加载工作项中没有符合此筛选的工作项；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated:       "当前已加载工作项中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余工作项。",
		nextPageUnavailable:     "下一页状态超过页面状态上限；请先缩小列表范围再加载更多。",
		showMarkdown:            "显示 Markdown 工作项简报", hideMarkdown: "收起 Markdown 工作项简报", markdownTitle: "Markdown 工作项简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 工作项简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# %s：%s", markdownHeaderUntitled: "# %s",
		markdownProject: "项目：%s", markdownUpdated: "更新时间：%s", markdownStatus: "状态：%s", markdownComments: "评论数：%d",
		markdownDescription: "## 描述", markdownCommentsSection: "## 评论", markdownCommentsHeader: "## 评论", markdownCommentBy: "### 评论：%s",
		markdownOpen: "未解决", markdownResolved: "已解决", markdownNone: "无",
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
