package main

import "strings"

type texts struct {
	reviews, open, noPRs, chooseRepo, back, more, missingConfig, openPR, approve, comment string
	author, description, comments, noComments, review, body, save                         string
	truncated, truncatedEmpty                                                             string
	focusFilter, focusAll, focusReady, focusDraft                                         string
	activeFocusFilter, clearFocusFilter                                                   string
	noFocusMatches, noFocusMatchesMorePages, filteredTruncated, nextPageUnavailable       string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated, markdownTitleTruncated  string
	markdownHeader, markdownHeaderUntitled                                                string
	markdownStatus, markdownDraft, markdownYes, markdownNo                                string
	markdownBranches, markdownAuthor, markdownReviewers, markdownUpdated, markdownNone    string
	markdownDescription, markdownCommentsSection, markdownCommentBy                       string
}

var locales = map[string]*texts{
	"en": {
		reviews: "Pull request reviews", open: "Open PRs", noPRs: "No open pull requests in this repository.", chooseRepo: "Enter owner/repo in search to browse open pull requests.", back: "Back", more: "Load more", missingConfig: "Set the Gitea instance URL and personal access token in Settings › Extensions first.",
		openPR: "Open in Gitea", approve: "Approve", comment: "Add comment", author: "Author", description: "Description", comments: "Discussion", noComments: "No comments.", review: "Review", body: "Comment", save: "Post comment",
		truncated:      "Only the first %d items are shown. Narrow the list in Gitea to see the rest.",
		truncatedEmpty: "More items exist beyond the page limit, but none fit on this page. Narrow the list in Gitea to see them.",
		focusFilter:    "Filter by focus", focusAll: "All", focusReady: "Ready", focusDraft: "Draft",
		activeFocusFilter:       "Focus filter: %s · %d matching pull requests among loaded pull requests",
		clearFocusFilter:        "Clear focus filter",
		noFocusMatches:          "No loaded pull requests match this filter.",
		noFocusMatchesMorePages: "No loaded pull requests match this filter; more pull requests may exist on the server. Load more or clear the filter.",
		filteredTruncated:       "Only the first %d loaded pull requests are checked; narrow the filter or load more to check any remaining pull requests.",
		nextPageUnavailable:     "The next page state exceeds the page state limit; narrow the list before loading more.",
		showMarkdown:            "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown pull request brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "The pull request title was shortened at the 1800-character and 1800-byte limit.",
		markdownHeader:         "# %d: %s", markdownHeaderUntitled: "# %d",
		markdownStatus: "Status: %s", markdownDraft: "Draft: %s", markdownYes: "yes", markdownNo: "no",
		markdownBranches: "Branches: %s → %s", markdownAuthor: "Author: %s", markdownReviewers: "Reviewers: %s",
		markdownUpdated: "Updated: %s", markdownNone: "none",
		markdownDescription: "## Description", markdownCommentsSection: "## Comments", markdownCommentBy: "### Comment by %s",
	},
	"ja": {
		reviews: "プルリクエストレビュー", open: "オープンPR", noPRs: "このリポジトリにオープンなプルリクエストはありません。", chooseRepo: "検索欄にowner/repoを入力してオープンPRを表示します。", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でGiteaインスタンスURLと個人アクセストークンを設定してください。",
		openPR: "Giteaで開く", approve: "承認", comment: "コメントを追加", author: "作成者", description: "説明", comments: "ディスカッション", noComments: "コメントはありません。", review: "確認", body: "コメント", save: "コメントを投稿",
		truncated:      "最初の%d件のみ表示しています。残りはGiteaで絞り込んでください。",
		truncatedEmpty: "ページ上限を超える項目がありますが、このページには表示できません。Giteaで絞り込んでください。",
		focusFilter:    "絞り込み", focusAll: "すべて", focusReady: "レビュー待ち", focusDraft: "下書き",
		activeFocusFilter:       "絞り込み：%s・読み込み済みPRで%d件一致",
		clearFocusFilter:        "絞り込みを解除",
		noFocusMatches:          "読み込み済みPRにこの絞り込みと一致するPRはありません。",
		noFocusMatchesMorePages: "読み込み済みPRに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated:       "読み込み済みPRの先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		nextPageUnavailable:     "次のページの状態がページ状態の上限を超えています。さらに読み込む前に一覧を絞り込んでください。",
		showMarkdown:            "Markdownレビュー概要を表示", hideMarkdown: "Markdownレビュー概要を隠す", markdownTitle: "Markdownレビュー概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# %d：%s", markdownHeaderUntitled: "# %d",
		markdownStatus: "ステータス：%s", markdownDraft: "下書き：%s", markdownYes: "はい", markdownNo: "いいえ",
		markdownBranches: "ブランチ：%s → %s", markdownAuthor: "作成者：%s", markdownReviewers: "レビュアー：%s",
		markdownUpdated: "更新日時：%s", markdownNone: "なし",
		markdownDescription: "## 説明", markdownCommentsSection: "## コメント", markdownCommentBy: "### コメント：%s",
	},
	"zh-Hans": {
		reviews: "代码评审", open: "打开的 PR", noPRs: "这个仓库里没有打开的 PR。", chooseRepo: "在搜索框输入 owner/repo 查看打开的 PR。", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Gitea 实例地址和个人访问令牌。",
		openPR: "在 Gitea 中打开", approve: "批准", comment: "添加评论", author: "作者", description: "描述", comments: "讨论", noComments: "暂无评论。", review: "预览", body: "评论", save: "发表评论",
		truncated:      "仅显示前 %d 项；请在 Gitea 中缩小范围查看其余内容。",
		truncatedEmpty: "还有超出分页上限的项目，但本页无法显示；请在 Gitea 中缩小范围查看。",
		focusFilter:    "按聚焦筛选", focusAll: "全部", focusReady: "待评审", focusDraft: "草稿",
		activeFocusFilter:       "当前筛选：%s · 当前已加载 PR 中匹配 %d 条",
		clearFocusFilter:        "清除聚焦筛选",
		noFocusMatches:          "当前已加载 PR 中没有符合此筛选的 PR。",
		noFocusMatchesMorePages: "当前已加载 PR 中没有符合此筛选的 PR；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated:       "当前已加载 PR 中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余 PR。",
		nextPageUnavailable:     "下一页状态超过页面状态上限；请先缩小列表范围再加载更多。",
		showMarkdown:            "显示 Markdown 评审简报", hideMarkdown: "收起 Markdown 评审简报", markdownTitle: "Markdown 评审简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 评审简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# %d：%s", markdownHeaderUntitled: "# %d",
		markdownStatus: "状态：%s", markdownDraft: "草稿：%s", markdownYes: "是", markdownNo: "否",
		markdownBranches: "分支：%s → %s", markdownAuthor: "作者：%s", markdownReviewers: "评审人：%s",
		markdownUpdated: "更新时间：%s", markdownNone: "无",
		markdownDescription: "## 描述", markdownCommentsSection: "## 评论", markdownCommentBy: "### 评论：%s",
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
