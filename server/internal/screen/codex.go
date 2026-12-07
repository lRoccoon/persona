package screen

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Codex's TUI (codex-cli 0.153 / 0.163 / 0.172 / 0.174+, a compatible CLI alike) read off its screen: which view has the keyboard, what its input
// box holds, and the two dialogs Persona answers from the phone — an approval ("Would you like to run the following
// command?") and request_user_input's question overlay ("Question 1/2"). Layouts are the ones recorded in
// testdata/codex-*; docs/integrations/codex.md "Questions and approvals".

// Views of a Codex screen.
const (
	CodexComposer   = "composer"       // the input box has the keyboard
	CodexApproval   = "approval"       // an approval with numbered options
	CodexQuestion   = "question"       // request_user_input's overlay (Plan mode)
	CodexAsyncPane  = "async_question" // 0.163's async questions, opened over the input box (⇧← / ⇧→)
	CodexTranscript = "transcript"     // the Ctrl+T pager (0.153): a pending dialog stays hidden under it
	CodexDialog     = "dialog"         // any other choice (trust, a picker): its keys are not ours to guess
	CodexUnknown    = ""
)

// CodexScreen is what a Codex screen shows at the bottom.
type CodexScreen struct {
	View string
	// Draft is what the input box holds (View composer): typed at the computer, a `/command` or an `@file` being picked.
	// "" when the box shows its placeholder.
	Draft    string
	Approval *CodexApprovalDialog
	Question *CodexQuestionDialog
	// Queued are the messages waiting to go in once the running step ends ("↳ …" under the input preview).
	Queued     []string
	Working    bool // the active turn or compaction indicator near the composer
	Compacting bool // the terminal is compacting context
	AsyncReady bool // the native queued-question footer offers Shift+Left
}

// CodexApprovalDialog is "Would you like to …?" with the command, edits or permissions it is about and its options.
type CodexApprovalDialog struct {
	Title   string // "Would you like to run the following command?"
	Reason  string // "Reason: …" without the label
	Command string // the "$ …" lines, joined back where the pane wrapped them
	Detail  string // other lines between the title and the options (edits, permissions, environment)
	Options []CodexOption
	// Rev hashes what it asks: the node checks it again right before pressing a key.
	Rev string
}

// CodexOption is a numbered option of a Codex dialog.
type CodexOption struct {
	Key         string // its number, which picks it
	Label       string // without the "(y)" shortcut hint
	Description string // request_user_input's second column
	Selected    bool   // the › row
}

// Approval option roles (CodexApprovalDialog.Role).
const (
	RoleAllow   = "allow"   // this once
	RoleSession = "session" // and don't ask again in this session (a command, these files, a host)
	RoleAlways  = "always"  // and don't ask again for commands starting with … / this host in the future
	RoleDecline = "decline" // no, and continue without it
	RoleCancel  = "cancel"  // no, and tell Codex what to do differently: the turn stops
)

// Role says what an approval option does, from Codex's wording (tui/src/bottom_pane/approval_overlay.rs, the same in
// 0.153 and 0.163); "" for one Persona does not offer (block a host, strict auto review).
func (o CodexOption) Role() string {
	l := strings.ToLower(o.Label)
	switch {
	case strings.HasPrefix(l, "yes, proceed"), strings.HasPrefix(l, "yes, just this once"),
		strings.HasPrefix(l, "yes, grant these permissions for this turn"), strings.HasPrefix(l, "yes, provide the requested info"):
		return RoleAllow
	case strings.HasPrefix(l, "yes, and don't ask again for commands that start with"),
		strings.HasPrefix(l, "yes, and allow this host in the future"):
		return RoleAlways
	case strings.HasPrefix(l, "yes, and"), strings.HasPrefix(l, "yes, grant these permissions for this session"):
		if strings.Contains(l, "session") || strings.Contains(l, "conversation") || strings.Contains(l, "these files") {
			return RoleSession
		}
	case strings.HasPrefix(l, "no, and tell codex what to do differently"),
		strings.HasPrefix(l, "no, and tell trae cli what to do differently"),
		strings.HasPrefix(l, "cancel this request"):
		return RoleCancel
	case strings.HasPrefix(l, "no, continue without"), strings.HasPrefix(l, "no, but continue without"):
		return RoleDecline
	}
	return ""
}

// Role finds the dialog's option with role, or nil.
func (d *CodexApprovalDialog) Role(role string) *CodexOption {
	for i := range d.Options {
		if d.Options[i].Role() == role {
			return &d.Options[i]
		}
	}
	return nil
}

// CodexQuestionDialog is request_user_input's overlay on its current question.
type CodexQuestionDialog struct {
	Index, Total int // "Question 1/2"
	Question     string
	Options      []CodexOption
	// Notes: the notes field under the options is open (tab, or None of the above picked), maybe with text in it.
	Notes     bool
	NotesText string
}

// Other is the overlay's free-text option ("None of the above"), or nil.
func (q *CodexQuestionDialog) Other() *CodexOption {
	for i := range q.Options {
		if strings.HasPrefix(strings.ToLower(q.Options[i].Label), "none of the above") {
			return &q.Options[i]
		}
	}
	return nil
}

// Selected is the option the cursor is on, or nil.
func (q *CodexQuestionDialog) Selected() *CodexOption {
	for i := range q.Options {
		if q.Options[i].Selected {
			return &q.Options[i]
		}
	}
	return nil
}

// CodexPlaceholder is the empty input box's text: on a screen read without colors it is not a draft.
const CodexPlaceholder = "Ask Codex to do anything"

// CodexStatusRow: rows are Codex's status row under its box (the model, then " · " and the directory: ~, /… or C:\…),
// on one row or the rows a narrow pane wrapped it onto. As in codexStatusStart, the first holds the model and its
// separator. Without its "? for shortcuts" row under it (Codex hides that while the box holds text) a read cannot tell
// it from a draft line that looks the same, so ReadCodex keeps it in the draft; a caller that knows what the box should
// hold may set it aside (node codexBoxShows).
func CodexStatusRow(rows ...string) bool {
	if len(rows) == 0 {
		return false
	}
	first := strings.TrimSpace(rows[0])
	if strings.HasPrefix(first, "·") || !strings.Contains(first, " ·") {
		return false
	}
	return codexStatusRE.MatchString(strings.Join(rows, " "))
}

// CodexStatusWrapRows is how many rows the status row may take once a narrow pane wraps it.
const CodexStatusWrapRows = codexStatusWrapRows

var (
	codexOptionRE       = lazyre.New(`^(\s*)([›❯]\s+)?(\d+)\.\s+(\S.*)$`)
	codexShortcutRE     = lazyre.New(`\s+\((?:[a-z]|esc)\)$`)
	codexQuestionRE     = lazyre.New(`^\s*Question (\d+)/(\d+)\b`)
	codexColumnsRE      = lazyre.New(`^(.*?\S)\s{2,}(\S.*)$`)
	codexNumberedRE     = lazyre.New(`^[›❯]\s*\d+\.\s`)
	codexStatusRE       = lazyre.New(`^\s*[^\s›»❯•◦◆✔✗■>─━·].*\s·\s(?:~(?:[/\\]|\s|$)|/|[A-Za-z]:[/\\])`)
	codexWarningRE      = lazyre.New(`(?:^|\s)⚠\s+\d+\s+warnings?\s+·\s+f2 to view$`)
	codexGoalHintRE     = lazyre.New(`^(?:pursuing goal|goal achieved|goal paused)\s+\([^)]+\)(?:\s+·.*)?$`)
	codexDialogFooterRE = lazyre.New(`\b(?:to (?:confirm|cancel)|esc cancel|enter (?:to )?(?:confirm|submit))\b`)
)

// A TRAE CLI composer can hold a draft beginning with an option number. Its prompt sits directly
// below the composer rule, and its continuation rows must not be other options or picker controls.
var traexNumberedDraftRE = lazyre.New(`^❯[ \t]+\d+\.(?:[ \t]|$)`)
var traexSolidRuleRE = lazyre.New(`^[─━]{4,}$`)

func traexNumberedDraft(plain []string, i, end int) bool {
	if i == 0 || !traexNumberedDraftRE.MatchString(plain[i]) {
		return false
	}
	rule := strings.TrimSpace(plain[i-1])
	if !traexSolidRuleRE.MatchString(rule) && !labeledRE.MatchString(rule) {
		return false
	}
	// Without a bottom border, additional rows could be picker descriptions.
	if end == len(plain) || !solidRE.MatchString(plain[end]) {
		return len(withoutBlankTail(plain[i+1:end])) == 0
	}
	// Another option or a picker hint beneath the cursor rules out a numbered draft.
	for _, row := range plain[i+1 : end] {
		if numberedRE.MatchString(row) || selectedRE.MatchString(row) || angleNumberedFooterRE.MatchString(row) || footerRE.MatchString(row) {
			return false
		}
	}
	return true
}

// ReadCodex reads a Codex screen, best read with its colors: without them a draft the user typed cannot be told from
// the box's dim placeholder beyond the known placeholder texts.
func ReadCodex(screen string) CodexScreen {
	raw := strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n")
	plain := make([]string, len(raw))
	for i, l := range raw {
		plain[i] = strings.TrimRight(strings.ReplaceAll(Plain(l), "\u00a0", " "), " ")
	}
	for len(plain) > 0 && strings.TrimSpace(plain[len(plain)-1]) == "" {
		plain, raw = plain[:len(plain)-1], raw[:len(raw)-1]
	}
	if len(plain) == 0 {
		return CodexScreen{}
	}
	last := strings.ToLower(strings.Join(strings.Fields(lastText(plain, 3)), " ")) // a footer the pane wrapped reads whole
	if strings.Contains(strings.Join(plain[:min(3, len(plain))], "\n"), "T R A N S C R I P T") && strings.Contains(last, "q to quit") {
		return CodexScreen{View: CodexTranscript}
	}
	if codexDialogFooterRE.MatchString(last) || strings.Contains(last, "clear notes") ||
		strings.Contains(strings.Join(plain[max(0, len(plain)-80):], "\n"), "Implement this plan?") {
		// Footer-like text above the composer, or in a Markdown quote, does not own the keyboard.
		live := plain[dialogTop(plain):]
		rows := strings.Split(lastText(live, 3), "\n")
		for i, row := range rows {
			if isBlockquote(row) {
				rows[i] = ""
			}
		}
		footer := strings.ToLower(strings.Join(strings.Fields(strings.Join(rows, " ")), " "))
		if a := codexApproval(live); a != nil {
			return CodexScreen{View: CodexApproval, Approval: a}
		}
		if q := codexQuestion(live); q != nil {
			return CodexScreen{View: CodexQuestion, Question: q}
		}
		if strings.Contains(footer, "confirm") && strings.Contains(footer, "cancel") {
			return CodexScreen{View: CodexDialog}
		}
	}
	if strings.Contains(last, "main prompt") {
		return CodexScreen{View: CodexAsyncPane, Question: codexAsyncQuestion(plain), Compacting: strings.Contains(strings.Join(plain, "\n"), "Compacting context")}
	}
	i, draftEnd, picker := codexBoxBounds(plain)
	if picker {
		return CodexScreen{View: CodexDialog}
	}
	if i >= 0 {
		footerStart := codexFooterStart(plain, i, draftEnd)
		s := CodexScreen{View: CodexComposer, Draft: codexDraft(raw, plain, i, draftEnd, footerStart, colorless(screen))}
		s.Compacting = strings.Contains(strings.Join(plain[max(0, i-30):i], "\n"), "Compacting context")
		footer := strings.Join(plain[max(0, i-5):i], "\n")
		s.AsyncReady = strings.Contains(footer, "? 1 question") && (strings.Contains(footer, "⇧← to answer") || strings.Contains(footer, "shift+← to answer"))
		for _, l := range plain[max(0, i-30):i] {
			t := strings.TrimSpace(l)
			body, ok := strings.CutPrefix(t, "• ")
			if !ok {
				body, ok = strings.CutPrefix(t, "◦ ")
			}
			if ok && (strings.Contains(body, "esc to interrupt") || strings.HasPrefix(body, "Compacting context")) {
				s.Working = true
			}
		}
		for _, l := range plain[footerStart:] {
			if strings.Contains(strings.ToLower(l), "tab to queue message") || traexFooterAction(l, "esc to interrupt") {
				s.Working = true
			}
		}
		for _, l := range plain[max(0, i-30):i] {
			if t := strings.TrimSpace(l); strings.HasPrefix(t, "↳ ") {
				s.Queued = append(s.Queued, strings.TrimPrefix(t, "↳ "))
			}
		}
		return s
	}
	if Choosing(strings.Join(plain, "\n")) {
		return CodexScreen{View: CodexDialog}
	}
	return CodexScreen{}
}

// lastText is the last n non-blank lines, joined in order.
func lastText(lines []string, n int) string {
	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			out = append([]string{lines[i]}, out...)
		}
	}
	return strings.Join(out, "\n")
}

// Codex uses › or » (/goal) and TRAE CLI uses ❯.
func isCodexPromptRow(l string) bool {
	rest := trimCodexPrompt(l)
	return rest != l && (rest == "" || strings.HasPrefix(rest, " "))
}

func trimCodexPrompt(s string) string {
	for _, glyph := range []string{"›", "»", "❯"} {
		if rest, ok := strings.CutPrefix(s, glyph); ok {
			return rest
		}
	}
	return s
}

// codexBoxBounds finds a prompt at column zero with only continuation rows below it.
// A ruled box ends at its bottom rule. Inside one, a picker cursor can be hidden
// from Choosing, which stops at that same rule.
func codexBoxBounds(plain []string) (prompt, draftEnd int, picker bool) {
	end := codexDraftEnd(plain)
	for i := end - 1; i >= 0; i-- {
		l := plain[i]
		if !isCodexPromptRow(l) {
			// Older TRAE versions can put an unindented status directly below the prompt.
			if i == len(plain)-1 && i > 0 && strings.HasPrefix(plain[i-1], "❯") && CodexStatusRow(l) && !numberedRE.MatchString(l) {
				continue
			}
			if (l != "" && l[0] != ' ') || selectedRE.MatchString(l) {
				break
			}
			continue
		}
		traex := strings.HasPrefix(l, "❯")
		hasTop := i > 0 && (solidRE.MatchString(plain[i-1]) || traex && labeledRE.MatchString(plain[i-1]))
		if end < len(plain) && !hasTop && !(i == 0 && end+1 < len(plain)) {
			break // neither a top rule nor a clipped box with a recognized footer
		}
		if selectedRE.MatchString(l) || codexNumberedRE.MatchString(l) || traexNumberedDraftRE.MatchString(l) {
			draftRows := end
			if end == len(plain) {
				draftRows = codexFooterStart(plain, i, end)
			}
			if !traexNumberedDraft(plain, i, draftRows) {
				return -1, -1, traex && end < len(plain)
			}
		} else if traex && end == len(plain) {
			// A bare ❯ without composer chrome can also be a shell or a menu cursor.
			if hasDialogFooter(plain[i+1:], false) || (!hasTop && codexFooterStart(plain, i, end) == end) {
				break
			}
		}
		return i, end, false
	}
	return -1, -1, false
}

// codexDraftEnd finds a bottom rule followed only by status or shortcut rows.
// Older layouts have no bottom rule; their draft and footer share the same block.
func codexDraftEnd(plain []string) int {
	minRule := max(1, len(plain)-1-(codexStatusWrapRows+1))
	for i := len(plain) - 1; i >= minRule; i-- {
		if selectedRE.MatchString(plain[i]) {
			break
		}
		if solidRE.MatchString(plain[i]) {
			if i+1 == len(plain) || codexRuledFooter(plain[i+1:]) {
				return i
			}
			break
		}
	}
	return len(plain)
}

func codexRuledFooter(footer []string) bool {
	if len(footer) == 0 || len(footer) > codexStatusWrapRows+1 {
		return false
	}
	for _, l := range footer {
		if strings.TrimSpace(l) == "" || selectedRE.MatchString(l) || isHistory(l) || solidRE.MatchString(l) ||
			strings.HasPrefix(strings.TrimSpace(l), "◦ ") {
			return false
		}
	}
	if len(footer) == 1 && codexRuledFooterHint(footer[0]) {
		return true
	}
	if codexRuledStatus(footer) {
		return true
	}
	if len(footer) >= 2 && codexRuledFooterHint(footer[len(footer)-1]) && codexRuledStatus(footer[:len(footer)-1]) {
		return true
	}
	return false
}

func codexRuledFooterHint(line string) bool {
	if codexFooterHint(line) {
		return true
	}
	last := strings.ToLower(strings.TrimSpace(line))
	return last == "← for agents" ||
		strings.HasPrefix(last, "plan mode") ||
		last == "? / esc close"
}

func codexRuledStatus(rows []string) bool {
	if len(rows) == 0 || len(rows) > codexStatusWrapRows {
		return false
	}
	first := strings.TrimSpace(rows[0])
	if first == "" || strings.HasPrefix(first, "·") || numberedRE.MatchString(rows[0]) {
		return false
	}
	indented := strings.HasPrefix(rows[0], "  ")
	joined := rows[0]
	for _, l := range rows[1:] {
		if indented && !strings.HasPrefix(l, "  ") {
			return false
		}
		if codexDialogFooterRE.MatchString(strings.ToLower(l)) || footerRE.MatchString(l) {
			return false
		}
		joined += " " + strings.TrimSpace(l)
	}
	return codexStatusRE.MatchString(joined)
}

// TRAE puts its permission mode before the shortcut hints. Match whole footer
// segments so a path, title or draft mentioning a shortcut does not become a hint.
func traexFooterAction(line string, actions ...string) bool {
	mode, hints, ok := strings.Cut(strings.ToLower(strings.TrimSpace(line)), " · ")
	if !ok || !(strings.HasSuffix(mode, "(shift+tab to cycle)") || strings.HasPrefix(mode, "☢ ")) {
		return false
	}
	for hint := range strings.SplitSeq(hints, " · ") {
		if slices.Contains(actions, hint) {
			return true
		}
	}
	return false
}

func codexFooterHint(line string) bool {
	last := strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(last, "? for shortcuts") ||
		strings.HasPrefix(last, "← for agents · ? for shortcuts") ||
		strings.HasPrefix(last, "tab to queue message") ||
		strings.HasPrefix(last, "← for agents · tab to queue message") ||
		traexFooterAction(last, "? for shortcuts", "← for agents", "tab to queue message", "esc to interrupt") ||
		codexGoalHintRE.MatchString(last) ||
		codexWarningRE.MatchString(line)
}

func codexSingleRowFooter(line string) bool {
	if !codexStatusRE.MatchString(line) {
		return false
	}
	return codexWarningRE.MatchString(line) || strings.Contains(strings.ToLower(line), " · tab to queue message")
}

// codexFooterStart returns the index where the composer's recognized footer begins, or len(plain) if none.
func codexFooterStart(plain []string, i, draftEnd int) int {
	if draftEnd < len(plain) {
		return draftEnd + 1
	}
	end := len(plain)
	if strings.HasPrefix(plain[i], "❯") && end > i+1 && !numberedRE.MatchString(plain[end-1]) && CodexStatusRow(plain[end-1]) {
		return end - 1 // older TRAE draws only the model and directory below its prompt
	}
	if end > i+1 && codexSingleRowFooter(plain[end-1]) {
		// 0.166+ can draw one status row with a warning or active-turn queue hint and no second footer row (#2133).
		return end - 1
	}
	if end > i+2 && codexFooterHint(plain[end-1]) {
		// Match the status/path and shortcut/queue footer together at the bottom, not model names or hint text
		// inside a multiline draft. Real text above the footer remains protected from remote input.
		if s := codexStatusStart(plain, i, end-1); s >= 0 {
			return s
		}
	}
	return end
}

// codexDraft is the box's text that is not its dim placeholder: the prompt row and the rows right under it (a draft of
// several lines), up to the bottom rule or recognized footer. TRAE preserves blank lines within a draft.
func codexDraft(raw, plain []string, i, draftEnd, footerStart int, noColor bool) string {
	var rows []string
	traex := strings.HasPrefix(plain[i], "❯")
	end := draftEnd
	if end == len(plain) {
		end = footerStart
	}
	for k := i; k < end; k++ {
		if k > i {
			if strings.TrimSpace(plain[k]) == "" {
				if end == len(plain) && !traex {
					break
				}
				rows = append(rows, "")
				continue
			}
			if !strings.HasPrefix(plain[k], "  ") && !traex {
				break
			}
		}
		text := plain[k]
		if k == i {
			text = trimCodexPrompt(text)
		}
		if !noColor {
			text = undimmed(raw[k])
			if k == i {
				text = trimCodexPrompt(strings.TrimLeft(text, " "))
			}
		}
		if t := strings.TrimSpace(text); t != "" {
			rows = append(rows, t)
		}
	}
	draft := strings.TrimRight(strings.Join(rows, "\n"), "\n")
	if noColor && !traex {
		// PlainScreen loses dim styling; compare complete placeholder text, including wrapped rows.
		switch joinWrapped(rows) {
		case CodexPlaceholder, "Ask a follow-up question":
			return ""
		}
	}
	return draft
}

// codexStatusWrapRows is how many rows a status row may take once the pane wraps it (model · path · thread title ·
// profile on a narrow pane).
const codexStatusWrapRows = 4

// codexStatusStart is the first row of the status row that ends right above hint, or -1. A status row wider than
// the pane wraps onto indented rows, so it is matched with those rows joined back, which also covers a wrap that
// falls before the path. Rows at or above the › row at i are never part of it. The status row starts with the model
// and its separator, so a row that starts with a separator (a continuation) or has none cannot start it: a draft
// line such as "some text" above "· /work/example" stays a draft.
func codexStatusStart(plain []string, i, hint int) int {
	for k := hint - 1; k > i && k >= hint-codexStatusWrapRows; k-- {
		t := strings.TrimSpace(plain[k])
		if t == "" || !strings.HasPrefix(plain[k], "  ") {
			return -1
		}
		if strings.HasPrefix(t, "·") || !strings.Contains(t, " ·") {
			continue
		}
		joined := plain[k]
		for _, l := range plain[k+1 : hint] {
			joined += " " + strings.TrimSpace(l)
		}
		if codexStatusRE.MatchString(joined) {
			return k
		}
	}
	return -1
}

// undimmed is a colored row's text without its dim runs.
func undimmed(line string) string {
	var b strings.Builder
	for _, r := range sgrRuns(line) {
		if !r.dim {
			b.WriteString(r.text)
		}
	}
	return strings.ReplaceAll(Plain(b.String()), " ", " ")
}

// codexOptions reads numbered rows from start on: label (and description in a second column), the shortcut hint
// dropped, rows the pane wrapped joined back. It stops at the first row that is neither an option nor its wrap.
func codexOptions(plain []string, start int, columns bool) (opts []CodexOption, end int) {
	end = start
	indent := -1
	for k := start; k < len(plain); k++ {
		l := plain[k]
		if m := codexOptionRE.FindStringSubmatch(l); m != nil {
			o := CodexOption{Key: m[3], Label: m[4], Selected: m[2] != ""}
			if columns {
				if c := codexColumnsRE.FindStringSubmatch(o.Label); c != nil {
					o.Label, o.Description = c[1], c[2]
				}
			}
			opts = append(opts, o)
			indent = len([]rune(l)) - len([]rune(strings.TrimLeft(l, " ")))
			end = k + 1
			continue
		}
		t := strings.TrimSpace(l)
		lead := len([]rune(l)) - len([]rune(strings.TrimLeft(l, " ")))
		if len(opts) > 0 && t != "" && lead > indent+2 {
			o := &opts[len(opts)-1]
			if o.Description != "" {
				o.Description = joinWrapped([]string{o.Description, t})
			} else {
				o.Label = joinWrapped([]string{o.Label, t})
			}
			end = k + 1
			continue
		}
		break
	}
	for i := range opts {
		opts[i].Label = codexShortcutRE.ReplaceAllString(opts[i].Label, "")
	}
	return opts, end
}

// codexApproval reads the approval above the footer: its title, then reason / command / other lines, then the options.
func codexApproval(plain []string) *CodexApprovalDialog {
	if i, _, _ := codexBoxBounds(plain); i >= 0 {
		return nil // a visible composer means any approval title belongs to history
	}
	title := -1
	for i := len(plain) - 1; i >= 0 && i >= len(plain)-80; i-- {
		if codexQuestionRE.MatchString(plain[i]) {
			return nil // the current question owns the numbered options below it
		}
		t := strings.TrimSpace(plain[i])
		if strings.HasPrefix(t, "Would you like to") || strings.HasPrefix(t, "Do you want to") || t == "Implement this plan?" {
			title = i
			break
		}
	}
	if title < 0 {
		return nil
	}
	d := &CodexApprovalDialog{}
	k := title
	var titleRows []string
	for ; k < len(plain); k++ {
		titleRows = append(titleRows, strings.TrimSpace(plain[k]))
		if strings.HasSuffix(plain[k], "?") {
			k++
			break
		}
	}
	d.Title = joinWrapped(titleRows)
	first := -1
	for i := k; i < len(plain); i++ {
		if codexOptionRE.MatchString(plain[i]) {
			first = i
			break
		}
	}
	if first < 0 {
		return nil
	}
	var reason, command, detail []string
	field := ""
	for _, l := range plain[k:first] {
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			field = ""
		case strings.HasPrefix(t, "Reason: "):
			field, reason = "reason", append(reason, strings.TrimPrefix(t, "Reason: "))
		case strings.HasPrefix(t, "$ ") && field != "command":
			field, command = "command", append(command, strings.TrimPrefix(t, "$ "))
		case field == "reason":
			reason = append(reason, t)
		case field == "command":
			command = append(command, t)
		default:
			detail = append(detail, strings.TrimRight(strings.TrimPrefix(l, "  "), " "))
		}
	}
	d.Reason, d.Command = joinWrapped(reason), strings.Join(command, "")
	d.Detail = strings.Join(detail, "\n")
	d.Options, _ = codexOptions(plain, first, false)
	if len(d.Options) < 2 {
		return nil
	}
	h := sha256.New()
	h.Write([]byte(d.Title + "\x00" + d.Reason + "\x00" + d.Command + "\x00" + d.Detail))
	for _, o := range d.Options {
		h.Write([]byte("\x00" + o.Key + "\x00" + o.Label))
	}
	d.Rev = hex.EncodeToString(h.Sum(nil))[:12]
	return d
}

// codexQuestion reads request_user_input's overlay: "Question i/n", the question, its options in two columns, and the
// notes field when open.
func codexQuestion(plain []string) *CodexQuestionDialog {
	top := -1
	var m []string
	for i := len(plain) - 1; i >= 0 && i >= len(plain)-60; i-- {
		if m = codexQuestionRE.FindStringSubmatch(plain[i]); m != nil {
			top = i
			break
		}
	}
	if top < 0 {
		return nil
	}
	q := &CodexQuestionDialog{}
	q.Index, _ = strconv.Atoi(m[1])
	q.Total, _ = strconv.Atoi(m[2])
	k := top + 1
	var rows []string
	for ; k < len(plain) && !codexOptionRE.MatchString(plain[k]); k++ {
		if t := strings.TrimSpace(plain[k]); t != "" {
			rows = append(rows, t)
		}
	}
	q.Question = joinWrapped(rows)
	var end int
	q.Options, end = codexOptions(plain, k, true)
	for _, l := range plain[end:] {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "›") {
			q.Notes = true
			if s := strings.TrimSpace(strings.TrimPrefix(t, "›")); s != "Add notes" && s != "Type your answer (optional)" {
				q.NotesText = s
			}
		}
	}
	if strings.Contains(lastText(plain, 1), "clear notes") {
		q.Notes = true
	}
	if len(q.Options) == 0 || q.Total == 0 {
		return nil
	}
	return q
}

// codexFirstOptionRE is a Codex picker's first option, under the cursor or not ("› 1. Switch to …", "  1. Keep …").
var codexFirstOptionRE = lazyre.New(`^[ \t]*(?:[❯›>][ \t]*)?1\.[ \t]+\S`)

// CodexDialogHead is the first line of the dialog at the bottom of a Codex screen (View CodexDialog: a picker such as
// "Approaching rate limits", which lists its options under a paragraph of its own): the first line of that paragraph,
// "" when none shows. DialogHead reads Claude Code's dialogs, framed by rules Codex does not draw, and so would give a
// line of the conversation above it.
func CodexDialogHead(screen string) string {
	if ReadCodex(screen).View != CodexDialog {
		return ""
	}
	lines := dialogLines(screen)
	lines = lines[dialogTop(lines):]
	opt := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if codexFirstOptionRE.MatchString(lines[i]) && (!isBlockquote(lines[i]) || angleNumberedCursor(lines, i)) {
			opt = i
			break
		}
	}
	i := opt - 1
	for i >= 0 && strings.TrimSpace(lines[i]) == "" {
		i--
	}
	if opt < 0 || i < 0 {
		return ""
	}
	for i > 0 && strings.TrimSpace(lines[i-1]) != "" {
		i--
	}
	// the dialog's own text is indented; a row at the edge is the conversation's ("• Ran …"): no paragraph of its own
	if l := lines[i]; l[0] != ' ' {
		return ""
	}
	return strings.TrimSpace(lines[i])
}

// codexAsyncQuestion only accepts the native single-question choice pane. Unknown
// layouts and multiple questions remain on the idle fallback. The final Other
// row is the native inline answer editor.
func codexAsyncQuestion(plain []string) *CodexQuestionDialog {
	// Narrow terminal panes wrap the native footer across several rows. Accept
	// only the known complete footer, never an editor or arbitrary trailing text.
	footerStart := -1
	for i := len(plain) - 1; i >= max(0, len(plain)-4); i-- {
		if strings.HasPrefix(strings.TrimSpace(plain[i]), "enter submit") {
			footerStart = i
			break
		}
	}
	if footerStart < 0 {
		return nil
	}
	footer := strings.Join(strings.Fields(strings.Join(plain[footerStart:], " ")), " ")
	switch footer {
	case "enter submit ⌃] skip ⇧→ main prompt", "enter submit ^] skip shift+→ main prompt",
		"enter submit ⌃] skip shift+→ main prompt", "enter submit ^] skip ⇧→ main prompt":
	default:
		return nil
	}

	top := -1
	for i := len(plain) - 2; i >= 0; i-- {
		if strings.TrimSpace(plain[i]) == "• Queued follow-up inputs" {
			top = i + 1
			break
		}
	}
	if top < 0 {
		return nil
	}
	k := top
	var rows []string
	for ; k < len(plain) && !codexOptionRE.MatchString(plain[k]); k++ {
		if t := strings.TrimSpace(plain[k]); t != "" {
			rows = append(rows, t)
		}
	}
	opts, end := codexOptions(plain, k, false)
	if len(rows) == 0 || len(opts) == 0 || end > footerStart {
		return nil
	}
	for _, row := range plain[end:footerStart] {
		if strings.TrimSpace(row) != "" {
			return nil
		}
	}
	return &CodexQuestionDialog{Index: 1, Total: 1, Question: joinWrapped(rows), Options: opts}
}
