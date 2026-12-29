package main

import "strings"

type texts struct {
	reviews, open, search, results, read, back, openPR, approve, unapprove string
	author, reviewers, description, comments, noPRs, missingConfig, more   string
	focusFilter, focusAll, focusNeedsReview, focusApproved                 string
	activeFocusFilter, clearFocusFilter                                    string
	noFocusMatches, noFocusMatchesMorePages                                string
	noQueryMatches, noQueryMatchesMorePages                                string
	showMarkdown, hideMarkdown, markdownTitle                              string
	markdownTruncated, markdownTitleTruncated                              string
	markdownHeader, markdownHeaderUntitled                                 string
	markdownStatus, markdownBranches, markdownAuthor, markdownReviewers    string
	markdownReviewerItem                                                   string
	markdownDescription, markdownCommentsSection, markdownCommentBy        string
	markdownNone, markdownYes, markdownNo                                  string
}

var locales = map[string]*texts{
	"en": {
		reviews: "Pull request reviews", open: "Open PRs", search: "Search PRs", results: "%d open PRs", read: "Read", back: "Back", openPR: "Open in Bitbucket", approve: "Approve", unapprove: "Remove approval",
		author: "Author", reviewers: "Reviewers", description: "Description", comments: "Discussion", noPRs: "No open pull requests.", missingConfig: "Set the Bitbucket instance URL and personal access token in Settings › Extensions first.", more: "Load more",
		focusFilter: "Filter by focus", focusAll: "All", focusNeedsReview: "Needs review", focusApproved: "Approved",
		activeFocusFilter:       "Focus filter: %s · %d matching pull requests among loaded pull requests",
		clearFocusFilter:        "Clear focus filter",
		noFocusMatches:          "No loaded pull requests match this filter.",
		noFocusMatchesMorePages: "No loaded pull requests match this filter; more pull requests may exist on the server. Load more or clear the filter.",
		noQueryMatches:          "No loaded pull requests match this search.",
		noQueryMatchesMorePages: "No loaded pull requests match this search; more pull requests may exist on the server. Load more or clear the search.",
		showMarkdown:            "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown pull request brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "The pull request title was shortened at the 1800-character and 1800-byte limit.",
		markdownHeader:         "#%d: %s", markdownHeaderUntitled: "#%d",
		markdownStatus: "Status: %s", markdownBranches: "Branches: %s → %s", markdownAuthor: "Author: %s",
		markdownReviewers:    "Reviewers: %s",
		markdownReviewerItem: "%s (approved=%s, status=%s)",
		markdownDescription:  "## Description", markdownCommentsSection: "## Comments", markdownCommentBy: "### Comment by %s",
		markdownNone: "none", markdownYes: "yes", markdownNo: "no",
	},
	"ja": {
		reviews: "プルリクエストレビュー", open: "オープンPR", search: "PRを検索", results: "%d件のオープンPR", read: "読む", back: "戻る", openPR: "Bitbucketで開く", approve: "承認", unapprove: "承認を取り消す",
		author: "作成者", reviewers: "レビュアー", description: "説明", comments: "ディスカッション", noPRs: "オープンなプルリクエストはありません。", missingConfig: "設定 › 拡張機能でBitbucketインスタンスURLと個人アクセストークンを設定してください。", more: "さらに読み込む",
		focusFilter: "絞り込み", focusAll: "すべて", focusNeedsReview: "レビュー待ち", focusApproved: "承認済み",
		activeFocusFilter:       "絞り込み：%s・読み込み済みPRで%d件一致",
		clearFocusFilter:        "絞り込みを解除",
		noFocusMatches:          "読み込み済みPRにこの絞り込みと一致するPRはありません。",
		noFocusMatchesMorePages: "読み込み済みPRに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		noQueryMatches:          "読み込み済みPRにこの検索と一致するPRはありません。",
		noQueryMatchesMorePages: "読み込み済みPRに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか検索を解除してください。",
		showMarkdown:            "Markdownレビュー概要を表示", hideMarkdown: "Markdownレビュー概要を隠す", markdownTitle: "Markdownレビュー概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "#%d: %s", markdownHeaderUntitled: "#%d",
		markdownStatus: "ステータス：%s", markdownBranches: "ブランチ：%s → %s", markdownAuthor: "作成者：%s",
		markdownReviewers:    "レビュアー：%s",
		markdownReviewerItem: "%s（承認：%s、状態：%s）",
		markdownDescription:  "## 説明", markdownCommentsSection: "## コメント", markdownCommentBy: "### コメント：%s",
		markdownNone: "なし", markdownYes: "はい", markdownNo: "いいえ",
	},
	"zh-Hans": {
		reviews: "代码评审", open: "打开的 PR", search: "搜索 PR", results: "%d 个打开的 PR", read: "阅读", back: "返回", openPR: "在 Bitbucket 中打开", approve: "批准", unapprove: "取消批准",
		author: "作者", reviewers: "审查人", description: "描述", comments: "讨论", noPRs: "没有打开的 PR。", missingConfig: "先在「设置 › 扩展」中填写 Bitbucket 实例地址和个人访问令牌。", more: "加载更多",
		focusFilter: "按聚焦筛选", focusAll: "全部", focusNeedsReview: "待评审", focusApproved: "已批准",
		activeFocusFilter:       "当前筛选：%s · 当前已加载 PR 中匹配 %d 条",
		clearFocusFilter:        "清除聚焦筛选",
		noFocusMatches:          "当前已加载 PR 中没有符合此筛选的 PR。",
		noFocusMatchesMorePages: "当前已加载 PR 中没有符合此筛选的 PR；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		noQueryMatches:          "当前已加载 PR 中没有符合此搜索的 PR。",
		noQueryMatchesMorePages: "当前已加载 PR 中没有符合此搜索的 PR；服务端可能还有未加载的页面，可加载更多或清除搜索。",
		showMarkdown:            "显示 Markdown 评审简报", hideMarkdown: "收起 Markdown 评审简报", markdownTitle: "Markdown 评审简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 评审简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "#%d: %s", markdownHeaderUntitled: "#%d",
		markdownStatus: "状态：%s", markdownBranches: "分支：%s → %s", markdownAuthor: "作者：%s",
		markdownReviewers:    "评审人：%s",
		markdownReviewerItem: "%s（批准：%s，状态：%s）",
		markdownDescription:  "## 描述", markdownCommentsSection: "## 评论", markdownCommentBy: "### 评论：%s",
		markdownNone: "无", markdownYes: "是", markdownNo: "否",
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
