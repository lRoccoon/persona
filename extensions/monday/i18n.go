package main

import "strings"

type texts struct {
	items, boards, noBoards, noItems, create, back, more, missingConfig string
	name, status, open, review, update, column, label                   string
	boardsTruncated, labelsTruncated                                    string
	columnUnavailable, noStatusColumn                                   string
	focusFilter, focusAll, focusRecent, focusStale                      string
	activeFocusFilter, clearFocusFilter                                 string
	noFocusMatches, noFocusMatchesMore, nextPageUnavailable             string
	showMarkdown, hideMarkdown, markdownTitle                           string
	markdownTruncated, markdownTitleTruncated                           string
	markdownHeader, markdownHeaderUntitled                              string
	markdownBoard, markdownItemID, markdownCreated, markdownUpdated     string
	markdownColumns, markdownColumnLine, markdownNone                   string
}

var locales = map[string]*texts{
	"en": {
		items: "monday items", boards: "Boards", noBoards: "No accessible boards.", noItems: "No items in this board.", create: "Create item", back: "Back", more: "Load more", missingConfig: "Set the monday personal V2 API token in Settings › Extensions first.",
		name: "Title", status: "Status", open: "Open in monday", review: "Review", update: "Update status", column: "Status column ID", label: "Existing label",
		boardsTruncated:   "Only the first %d boards are shown.",
		labelsTruncated:   "Only the first %d status labels are shown. The current label stays selected.",
		columnUnavailable: "The status column changed. Reopen the item and try again.",
		noStatusColumn:    "This board has no status column.",
		focusFilter:       "Filter by focus", focusAll: "All", focusRecent: "Recent", focusStale: "Stale",
		activeFocusFilter:   "Focus filter: %s · %d matching items among loaded items",
		clearFocusFilter:    "Clear focus filter",
		noFocusMatches:      "No loaded items match this filter.",
		noFocusMatchesMore:  "No loaded items match this filter; more items may exist on the server. Load more or clear the filter.",
		nextPageUnavailable: "The next page state exceeds the page state limit; narrow the list before loading more.",
		showMarkdown:        "Show Markdown brief", hideMarkdown: "Hide Markdown brief", markdownTitle: "Markdown work item brief",
		markdownTruncated:      "Showing %d of %d lines; the Markdown brief stops at the 2000-character and 2000-byte limit.",
		markdownTitleTruncated: "The item title was shortened at the 1800-character and 1800-byte limit.",
		markdownHeader:         "# Item #%d: %s", markdownHeaderUntitled: "# Item #%d",
		markdownBoard: "Board: %s", markdownItemID: "Item ID: %d", markdownCreated: "Created: %s", markdownUpdated: "Updated: %s",
		markdownColumns: "## Column values", markdownColumnLine: "- %s: %s", markdownNone: "none",
	},
	"ja": {
		items: "monday作業項目", boards: "ボード", noBoards: "アクセスできるボードはありません。", noItems: "このボードに項目はありません。", create: "項目を作成", back: "戻る", more: "さらに読み込む", missingConfig: "設定 › 拡張機能でmonday個人V2APIトークンを設定してください。",
		name: "タイトル", status: "ステータス", open: "mondayで開く", review: "確認", update: "ステータスを更新", column: "ステータス列ID", label: "既存のラベル",
		boardsTruncated:   "最初の%d件のボードのみ表示しています。",
		labelsTruncated:   "ステータスラベルは最初の%d件のみ表示しています。現在のラベルは選択されたままです。",
		columnUnavailable: "ステータス列が変更されました。項目を開き直してからもう一度お試しください。",
		noStatusColumn:    "このボードにはステータス列がありません。",
		focusFilter:       "絞り込み", focusAll: "すべて", focusRecent: "最近", focusStale: "要フォロー",
		activeFocusFilter:   "絞り込み：%s・読み込み済み項目で%d件一致",
		clearFocusFilter:    "絞り込みを解除",
		noFocusMatches:      "読み込み済み項目にこの絞り込みと一致する項目はありません。",
		noFocusMatchesMore:  "読み込み済み項目に一致するものはありません。サーバーに未読み込みのページがある可能性があります。さらに読み込むか絞り込みを解除してください。",
		nextPageUnavailable: "次のページの状態がページ状態の上限を超えています。さらに読み込む前に一覧を絞り込んでください。",
		showMarkdown:        "Markdown作業項目概要を表示", hideMarkdown: "Markdown作業項目概要を隠す", markdownTitle: "Markdown作業項目概要",
		markdownTruncated:      "%d/%d行のみエクスポートしました。Markdownの上限は2000文字・2000バイトです。",
		markdownTitleTruncated: "タイトルは1800文字・1800バイトの上限で短縮しました。",
		markdownHeader:         "# 作業項目#%d：%s", markdownHeaderUntitled: "# 作業項目#%d",
		markdownBoard: "ボード：%s", markdownItemID: "項目ID：%d", markdownCreated: "作成日時：%s", markdownUpdated: "更新日時：%s",
		markdownColumns: "## 列の値", markdownColumnLine: "- %s：%s", markdownNone: "なし",
	},
	"zh-Hans": {
		items: "monday 工作项", boards: "看板", noBoards: "没有可访问的 board。", noItems: "这个 board 里没有工作项。", create: "创建工作项", back: "返回", more: "加载更多", missingConfig: "先在「设置 › 扩展」中填写 monday 个人 V2 API token。",
		name: "标题", status: "状态", open: "在 monday 中打开", review: "预览", update: "更新状态", column: "状态列 ID", label: "已有标签",
		boardsTruncated:   "仅显示前 %d 个 board。",
		labelsTruncated:   "仅显示前 %d 个状态标签，当前标签仍保持选中。",
		columnUnavailable: "状态列已变化，请重新打开工作项后再试。",
		noStatusColumn:    "这个 board 没有状态列。",
		focusFilter:       "按聚焦筛选", focusAll: "全部", focusRecent: "近期活跃", focusStale: "待跟进",
		activeFocusFilter:   "当前筛选：%s · 当前已加载工作项中匹配 %d 条",
		clearFocusFilter:    "清除聚焦筛选",
		noFocusMatches:      "当前已加载工作项中没有符合此筛选的工作项。",
		noFocusMatchesMore:  "当前已加载工作项中没有符合此筛选的工作项；服务端可能还有未加载的页面，可加载更多或清除筛选。",
		nextPageUnavailable: "下一页状态超过页面状态上限；请先缩小列表范围再加载更多。",
		showMarkdown:        "显示 Markdown 工作项简报", hideMarkdown: "收起 Markdown 工作项简报", markdownTitle: "Markdown 工作项简报",
		markdownTruncated:      "仅导出 %d/%d 行：Markdown 工作项简报上限为 2000 字符与 2000 字节。",
		markdownTitleTruncated: "标题已按 1800 字符与 1800 字节上限缩短。",
		markdownHeader:         "# 工作项 #%d：%s", markdownHeaderUntitled: "# 工作项 #%d",
		markdownBoard: "看板：%s", markdownItemID: "工作项 ID：%d", markdownCreated: "创建时间：%s", markdownUpdated: "更新时间：%s",
		markdownColumns: "## 列值", markdownColumnLine: "- %s：%s", markdownNone: "无",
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
