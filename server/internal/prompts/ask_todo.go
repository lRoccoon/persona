package prompts

import (
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const maxAskTodoBodyBytes = 800

var (
	contextLeadRe  = lazyre.New(`^<` + compat.ContextPattern() + `\b`)
	contextCloseRe = lazyre.New(`</` + compat.ContextPattern() + `>`)
)

// CleanPromptTitle returns the first nonempty prompt line after any injected context block.
func CleanPromptTitle(prompt string) string {
	s := strings.TrimSpace(prompt)
	if _, end := compat.FindLeadingContextBlocks(s); end > 0 {
		s = s[end:]
	} else if contextLeadRe.MatchString(s) {
		if loc := contextCloseRe.FindStringIndex(s); loc != nil {
			s = s[loc[1]:]
		} else if endTagIdx := strings.Index(s, ">"); endTagIdx != -1 {
			s = s[endTagIdx+1:]
		} else {
			s = ""
		}
	}
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !contextLeadRe.MatchString(trimmed) {
			return trimmed
		}
	}
	return ""
}

// QuestionLine is the briefing's single-line projection of all questions on an interaction.
func QuestionLine(ix proto.Interaction) string {
	var questions []string
	for _, q := range ix.Questions {
		questions = append(questions, strings.TrimSpace(q.Question))
	}
	return strings.Join(questions, " / ")
}

// AskTodoNotes renders the existing localized notes for a question that became a todo.
func AskTodoNotes(l i18n.Lang, loc *time.Location, ix proto.Interaction) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-ask_todo.notes_asked", i18n.Args{"conversation": ix.SessionTitle,
		"when": ix.CreatedAt.In(loc).Format("01-02 15:04")}))
	if fallback := wire.ContextViewFallback(ix.ContextView); fallback != "" {
		b.WriteString("\n\n")
		b.WriteString(fallback)
	}
	for _, q := range ix.Questions {
		b.WriteString("\n\n")
		if len(ix.Questions) > 1 {
			b.WriteString(i18n.T(l, "assistant-ask_todo.notes_question", i18n.Args{"question": strings.TrimSpace(q.Question)}))
			b.WriteString("\n")
		}
		body := strings.TrimSpace(q.Body)
		if q.BodyFormat == "markdown" {
			body = textfmt.PlainDisplayMarkdown(body)
		}
		if body != "" {
			b.WriteString(textfmt.ClipBytes(body, maxAskTodoBodyBytes))
			b.WriteString("\n\n")
		}
		key := "assistant-ask_todo.notes_options"
		if q.MultiSelect {
			key = "assistant-ask_todo.notes_options_multi"
		}
		b.WriteString(i18n.T(l, key))
		for _, o := range q.Options {
			b.WriteString("\n")
			if d := strings.TrimSpace(o.Description); d != "" {
				b.WriteString(i18n.T(l, "assistant-ask_todo.notes_option_described", i18n.Args{"label": strings.TrimSpace(o.Label), "description": d}))
			} else {
				b.WriteString(i18n.T(l, "assistant-ask_todo.notes_option", i18n.Args{"label": strings.TrimSpace(o.Label)}))
			}
		}
	}
	b.WriteString("\n\n")
	b.WriteString(i18n.T(l, "assistant-ask_todo.notes_how"))
	return b.String()
}
