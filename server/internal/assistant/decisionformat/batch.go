package decisionformat

import (
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ClipCallbackLabel keeps a batch callback label within its byte budget.
func ClipCallbackLabel(label string, maxBytes int) string {
	s := strings.TrimSpace(textfmt.OneLine(label))
	if s == "" || maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	budget := maxBytes - len(ellipsis)
	if budget <= 0 {
		return ""
	}
	end := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > budget {
			break
		}
		end = next
	}
	trimmed := strings.TrimSpace(s[:end])
	if trimmed == "" {
		return ""
	}
	return trimmed + ellipsis
}

// FormatBatchGroupLabel turns a raw group label (often a full PR/MR URL from pendingDecisionGroups)
// into a concise mobile-friendly heading without mid-URL slicing.
func FormatBatchGroupLabel(raw string) string {
	s := strings.TrimSpace(textfmt.OneLine(raw))
	if s == "" {
		return ""
	}
	prefix := ""
	if i := strings.Index(s, ": http"); i > 0 {
		prefix = strings.TrimSpace(s[:i]) + ": "
		s = strings.TrimSpace(s[i+2:])
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			segs := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
			n := len(segs)
			switch {
			case n >= 4 && segs[n-2] == "merge_requests":
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return ClipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" !"+segs[n-1], 60)
				}
			case n >= 4 && (segs[n-2] == "pull" || segs[n-2] == "issues"):
				repoSegs := segs[:n-2]
				if len(repoSegs) > 0 && repoSegs[len(repoSegs)-1] == "-" {
					repoSegs = repoSegs[:len(repoSegs)-1]
				}
				if len(repoSegs) >= 2 {
					return ClipWordSafe(prefix+repoSegs[len(repoSegs)-2]+"/"+repoSegs[len(repoSegs)-1]+" #"+segs[n-1], 60)
				}
			case n > 0:
				return ClipWordSafe(prefix+u.Host+"/…/"+segs[n-1], 60)
			default:
				return ClipWordSafe(prefix+u.Host, 60)
			}
		}
	}
	return ClipWordSafe(prefix+s, 60)
}

// AppendBoundedCollapsible attaches a collapsed detail panel only when detailSections is non-empty,
// dropping trailing sections at whole-section boundaries first and only trimming a single remaining
// section safely at line/tag boundaries so CardKit Markdown and <text_tag> stay valid within MaxBytes.
func AppendBoundedCollapsible(c *botcard.Card, l i18n.Lang, detailSections []string) {
	if len(detailSections) == 0 || len(c.Body.Elements) >= botcard.MaxElements {
		return
	}
	title := i18n.T(l, "assistant-reports.batch_details_title")
	baseBytes := len(c.JSON())
	minPanelBytes := botcard.ElementBytes(func(tmp *botcard.Card) { tmp.Panel(title, false, "x") })
	if baseBytes+minPanelBytes > botcard.MaxBytes {
		return
	}
	fits := func(md string) bool {
		if strings.TrimSpace(md) == "" {
			return false
		}
		return baseBytes+botcard.ElementBytes(func(tmp *botcard.Card) { tmp.Panel(title, false, md) }) <= botcard.MaxBytes
	}
	kept := slices.Clone(detailSections)
	for len(kept) > 0 {
		joined := strings.Join(kept, "\n\n")
		if fits(joined) {
			c.Panel(title, false, joined)
			return
		}
		if len(kept) == 1 {
			break
		}
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 1 {
		if trimmed := trimCollapsibleSectionSafe(kept[0], fits); trimmed != "" {
			c.Panel(title, false, trimmed)
		}
	}
}

func trimCollapsibleSectionSafe(section string, fits func(string) bool) string {
	if fits(section) {
		return section
	}
	lines := strings.Split(section, "\n")
	for len(lines) > 1 {
		lines = lines[:len(lines)-1]
		cand := CloseOpenMarkdown(strings.Join(lines, "\n"))
		if fits(cand) {
			return cand
		}
	}
	line := lines[0]
	for maxRunes := min(utf8.RuneCountInString(line)-1, 400); maxRunes >= 24; maxRunes = maxRunes * 3 / 4 {
		cand := SanitizeTruncatedMarkdown(ClipWordSafe(line, maxRunes))
		if strings.TrimSpace(cand) != "" && fits(cand) {
			return cand
		}
		if maxRunes <= 24 {
			break
		}
	}
	return ""
}

// SanitizeTruncatedMarkdown closes incomplete markup in a clipped card line.
func SanitizeTruncatedMarkdown(s string) string {
	if openIdx := strings.LastIndex(s, "<text_tag"); openIdx >= 0 {
		if !strings.Contains(s[openIdx:], "</text_tag>") {
			s = strings.TrimRight(s[:openIdx], " ·—-\t")
		}
	}
	if lt := strings.LastIndex(s, "<"); lt >= 0 && strings.LastIndex(s, ">") < lt {
		s = strings.TrimRight(s[:lt], " ·—-\t")
	}
	if lb := strings.LastIndex(s, "["); lb >= 0 {
		tail := s[lb:]
		rb := strings.Index(tail, "]")
		if rb < 0 {
			s = strings.TrimRight(s[:lb], " ·—-\t")
		} else if rest := tail[rb+1:]; strings.HasPrefix(rest, "(") && !strings.Contains(rest, ")") {
			s = strings.TrimRight(s[:lb], " ·—-\t")
		}
	}
	return CloseOpenMarkdown(strings.TrimSpace(s))
}
