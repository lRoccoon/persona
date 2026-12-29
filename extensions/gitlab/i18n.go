package main

import "strings"

type texts struct {
	reviews, open, search, results, back, openMR, approve, unapprove, comment string
	author, reviewers, description, comments, noMRs, missingConfig, more      string
	assigned, review, body, reviewComment, confirmComment, noComments         string

	focusFilter, allFocus, readyFocus, discussedFocus            string
	activeFocusFilter, clearFocusFilter, noFocusMatches          string
	noFocusMatchesMore, filteredTruncated, listCapped            string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated string
	markdownTitleTruncated                                       string
	markdownHeader, markdownHeaderUntitled                       string
	markdownStatus, markdownDraft, markdownBranches              string
	markdownAuthor, markdownReviewers, markdownUpdated           string
	markdownDescription, markdownComments                        string
	markdownNone, markdownUnknown, markdownYes, markdownNo       string
}

var locales = map[string]*texts{
	"en": {
		reviews: "Merge request reviews", open: "Open MRs", search: "Search MR titles", results: "%d open MRs", back: "Back", openMR: "Open in GitLab", approve: "Approve", unapprove: "Remove approval", comment: "Add comment",
		author: "Author", reviewers: "Reviewers", description: "Description", comments: "Discussion", noMRs: "No open merge requests in this scope.", missingConfig: "Set the GitLab instance URL and personal access token in Settings › Extensions first.", more: "Load more",
		assigned: "Assigned to me", review: "Awaiting my review", body: "Comment", reviewComment: "Review comment", confirmComment: "Post comment", noComments: "No user comments yet.",
		focusFilter: "Filter by focus", allFocus: "All", readyFocus: "Ready", discussedFocus: "Discussed",
		activeFocusFilter: "Focus filter: %s · %d matching merge requests among loaded merge requests", clearFocusFilter: "Clear focus filter",
		noFocusMatches: "No loaded merge requests match this filter.", noFocusMatchesMore: "No loaded merge requests match this filter; more merge requests exist on the server. Load more or clear the filter.",
		filteredTruncated: "Showing matches among the first %d loaded merge requests; more merge requests exist in GitLab.", listCapped: "Showing the first %d loaded merge requests; more merge requests exist in GitLab.",
		showMarkdown: "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown merge request brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "The title was shortened to the 1800-character and 1800-byte limit.",
		markdownHeader:         "# %s: %s", markdownHeaderUntitled: "# %s",
		markdownStatus: "Status: %s", markdownDraft: "Draft: %s", markdownBranches: "Branches: %s → %s",
		markdownAuthor: "Author: %s", markdownReviewers: "Reviewers: %s", markdownUpdated: "Updated: %s",
		markdownDescription: "## Description", markdownComments: "## Comments",
		markdownNone: "none", markdownUnknown: "unknown", markdownYes: "yes", markdownNo: "no",
	},
	"ja": {
		reviews: "マージリクエストレビュー", open: "オープンMR", search: "MRタイトルを検索", results: "%d件のオープンMR", back: "戻る", openMR: "GitLabで開く", approve: "承認", unapprove: "承認を取り消す", comment: "コメントを追加",
		author: "作成者", reviewers: "レビュアー", description: "説明", comments: "ディスカッション", noMRs: "この範囲にオープンなマージリクエストはありません。", missingConfig: "設定 › 拡張機能でGitLabインスタンスURLと個人アクセストークンを設定してください。", more: "さらに読み込む",
		assigned: "自分に割り当て", review: "自分のレビュー待ち", body: "コメント", reviewComment: "コメントの確認", confirmComment: "コメントを投稿", noComments: "ユーザーコメントはまだありません。",
		focusFilter: "注目度で絞り込む", allFocus: "すべて", readyFocus: "レビュー待ち", discussedFocus: "議論あり",
		activeFocusFilter: "絞り込み：%s・読み込み済みマージリクエストで%d件一致", clearFocusFilter: "注目度の絞り込みを解除",
		noFocusMatches: "読み込み済みマージリクエストにこの絞り込みと一致するものはありません。", noFocusMatchesMore: "読み込み済みマージリクエストに一致するものはありません。サーバーには未読み込みのページがあります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated: "先頭%d件の読み込み済みマージリクエストのうち一致するものを表示しています。GitLabにはさらにマージリクエストがあります。", listCapped: "先頭%d件の読み込み済みマージリクエストを表示しています。GitLabにはさらにマージリクエストがあります。",
		showMarkdown: "Markdownブリーフを表示", hideMarkdown: "Markdownブリーフを隠す", markdownTitle: "Markdownマージリクエスト概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# %s：%s", markdownHeaderUntitled: "# %s",
		markdownStatus: "状態：%s", markdownDraft: "下書き：%s", markdownBranches: "ブランチ：%s → %s",
		markdownAuthor: "作成者：%s", markdownReviewers: "レビュアー：%s", markdownUpdated: "更新日時：%s",
		markdownDescription: "## 説明", markdownComments: "## コメント",
		markdownNone: "なし", markdownUnknown: "不明", markdownYes: "はい", markdownNo: "いいえ",
	},
	"zh-Hans": {
		reviews: "合并请求评审", open: "打开的 MR", search: "搜索 MR 标题", results: "%d 个打开的 MR", back: "返回", openMR: "在 GitLab 中打开", approve: "批准", unapprove: "取消批准", comment: "添加评论",
		author: "作者", reviewers: "评审人", description: "描述", comments: "讨论", noMRs: "这个范围内没有打开的合并请求。", missingConfig: "先在「设置 › 扩展」中填写 GitLab 实例地址和个人访问令牌。", more: "加载更多",
		assigned: "分配给我", review: "等待我评审", body: "评论", reviewComment: "确认评论", confirmComment: "发表评论", noComments: "还没有用户评论。",
		focusFilter: "按关注筛选", allFocus: "全部", readyFocus: "待评审", discussedFocus: "有讨论",
		activeFocusFilter: "当前筛选：%s · 当前已加载合并请求中匹配 %d 条", clearFocusFilter: "清除关注筛选",
		noFocusMatches: "当前已加载合并请求中没有符合此筛选的合并请求。", noFocusMatchesMore: "当前已加载合并请求中没有符合此筛选的合并请求；服务端还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated: "仅在前 %d 个已加载合并请求中显示匹配项；GitLab 中还有更多合并请求。", listCapped: "仅显示前 %d 个已加载合并请求；GitLab 中还有更多合并请求。",
		showMarkdown: "显示 Markdown 简报", hideMarkdown: "收起 Markdown 简报", markdownTitle: "Markdown 合并请求简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# %s：%s", markdownHeaderUntitled: "# %s",
		markdownStatus: "状态：%s", markdownDraft: "草稿：%s", markdownBranches: "分支：%s → %s",
		markdownAuthor: "作者：%s", markdownReviewers: "评审人：%s", markdownUpdated: "更新时间：%s",
		markdownDescription: "## 描述", markdownComments: "## 评论",
		markdownNone: "无", markdownUnknown: "未知", markdownYes: "是", markdownNo: "否",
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
