package main

import "strings"

type texts struct {
	bookmarks, recent, archive, noBookmarks, create, back, more, missingConfig string
	title, url, notes, tags, open, review                                      string
	truncated, truncatedEmpty, pageLimit                                       string

	focusFilter, focusAll, focusUnread, focusAnnotated              string
	activeFocusFilter, clearFocusFilter                             string
	noFocusMatches, noFocusMatchesMorePages, filteredTruncated      string
	showMarkdown, hideMarkdown, markdownTitle, markdownTruncated    string
	markdownTitleTruncated                                          string
	markdownHeader, markdownHeaderUntitled, markdownUntitled        string
	markdownURL, markdownReadLater, markdownPrivate, markdownStatus string
	markdownTags, markdownSaved, markdownNotes, markdownNone        string
}

var locales = map[string]*texts{
	"en": {
		bookmarks: "Pinboard bookmarks", recent: "Recent", archive: "Archive", noBookmarks: "No bookmarks in this view.", create: "Add read-later", back: "Back", more: "Load more", missingConfig: "Set the Pinboard API token in Settings › Extensions first.",
		title: "Title", url: "HTTPS URL", notes: "Notes", tags: "Tags (space-separated)", open: "Open bookmark", review: "Review",
		truncated:      "Only the first %d bookmarks are shown. Search or filter to narrow the list.",
		truncatedEmpty: "More bookmarks exist beyond the display limit, but none are visible on this page. Search or filter to narrow the list.",
		pageLimit:      "Reached the archive page limit. Search or filter to find older bookmarks.",
		focusFilter:    "Focus filter", focusAll: "All", focusUnread: "Read later", focusAnnotated: "Annotated",
		activeFocusFilter:       "Focus filter: %s · %d matching bookmarks among loaded bookmarks",
		clearFocusFilter:        "Clear focus filter",
		noFocusMatches:          "No loaded bookmarks match this filter.",
		noFocusMatchesMorePages: "No loaded bookmarks match this filter; more bookmarks may exist on the server. Load more or clear the filter.",
		filteredTruncated:       "Only the first %d loaded bookmarks are checked; narrow the filter or load more to check any remaining bookmarks.",
		showMarkdown:            "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown bookmark brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "Title shortened to the 1800-character and 1800-byte limit.",
		markdownHeader:         "# %s", markdownHeaderUntitled: "# %s", markdownUntitled: "Untitled",
		markdownURL: "URL: %s", markdownReadLater: "Read later: %s", markdownPrivate: "Private: %s",
		markdownStatus: "Read later: %s | Private: %s", markdownTags: "Tags: %s", markdownSaved: "Saved: %s",
		markdownNotes: "## Notes", markdownNone: "none",
	},
	"ja": {
		bookmarks: "Pinboardブックマーク", recent: "最近", archive: "アーカイブ", noBookmarks: "この表示にブックマークはありません。", create: "あとで読むに追加", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でPinboard APIトークンを設定してください。",
		title: "タイトル", url: "HTTPS URL", notes: "メモ", tags: "タグ（空白区切り）", open: "ブックマークを開く", review: "確認",
		truncated:      "最初の%d件のみ表示しています。検索またはフィルターで絞り込んでください。",
		truncatedEmpty: "表示上限を超えるブックマークがありますが、このページには表示できません。検索またはフィルターで絞り込んでください。",
		pageLimit:      "アーカイブのページ上限に達しました。検索またはフィルターで古いブックマークを探してください。",
		focusFilter:    "絞り込み", focusAll: "すべて", focusUnread: "あとで読む", focusAnnotated: "メモあり",
		activeFocusFilter:       "絞り込み：%s・読み込み済みブックマークで%d件一致",
		clearFocusFilter:        "絞り込みを解除",
		noFocusMatches:          "読み込み済みブックマークにこの絞り込みと一致するものはありません。",
		noFocusMatchesMorePages: "読み込み済みブックマークに一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		filteredTruncated:       "読み込み済みブックマークの先頭%d件までを確認しています。絞り込みを狭めるか、さらに読み込んで残りを確認してください。",
		showMarkdown:            "Markdownブックマーク概要を表示", hideMarkdown: "Markdownブックマーク概要を隠す", markdownTitle: "Markdownブックマーク概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# %s", markdownHeaderUntitled: "# %s", markdownUntitled: "無題",
		markdownURL: "URL：%s", markdownReadLater: "あとで読む：%s", markdownPrivate: "非公開：%s",
		markdownStatus: "あとで読む：%s | 非公開：%s", markdownTags: "タグ：%s", markdownSaved: "保存日時：%s",
		markdownNotes: "## メモ", markdownNone: "なし",
	},
	"zh-Hans": {
		bookmarks: "Pinboard 书签", recent: "最近", archive: "归档", noBookmarks: "这个视图里没有书签。", create: "添加稍后读", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 Pinboard API token。",
		title: "标题", url: "HTTPS URL", notes: "备注", tags: "标签（空格分隔）", open: "打开书签", review: "预览",
		truncated:      "仅显示前 %d 个书签；请搜索或筛选以缩小范围。",
		truncatedEmpty: "还有超出显示上限的书签，但本页无法展示；请搜索或筛选以缩小范围。",
		pageLimit:      "已达归档分页上限；请搜索或筛选以查找更早的书签。",
		focusFilter:    "聚焦筛选", focusAll: "全部", focusUnread: "稍后读", focusAnnotated: "有笔记",
		activeFocusFilter:       "当前筛选：%s · 当前已加载书签中匹配 %d 条",
		clearFocusFilter:        "清除聚焦筛选",
		noFocusMatches:          "当前已加载书签中没有符合此筛选的书签。",
		noFocusMatchesMorePages: "当前已加载书签中没有符合此筛选的书签；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		filteredTruncated:       "当前已加载书签中仅检查前 %d 条；请缩小筛选范围或加载更多以检查其余书签。",
		showMarkdown:            "显示 Markdown 书签简报", hideMarkdown: "收起 Markdown 书签简报", markdownTitle: "Markdown 书签简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 书签简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# %s", markdownHeaderUntitled: "# %s", markdownUntitled: "无标题",
		markdownURL: "链接：%s", markdownReadLater: "稍后读：%s", markdownPrivate: "私密：%s",
		markdownStatus: "稍后读：%s | 私密：%s", markdownTags: "标签：%s", markdownSaved: "收藏时间：%s",
		markdownNotes: "## 笔记", markdownNone: "无",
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
