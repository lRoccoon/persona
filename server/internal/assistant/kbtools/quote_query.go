package kbtools

import "strings"

// stripQuotedReply removes Markdown blockquote lines (including the
// "> Comment ..." reply headers) from a retrieval query. Only the text the
// user newly wrote is searched. If the whole message is a quote, callers fall
// back to the original query because the quote is then all there is.
//
// Credential and privacy screening must run on the original text before this
// function; stripping is retrieval-only and must not hide quoted credentials.
func stripQuotedReply(query string) string {
	var kept []string
	for _, line := range strings.Split(query, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") {
			continue
		}
		kept = append(kept, line)
	}
	stripped := strings.TrimSpace(strings.Join(kept, "\n"))
	if stripped == "" {
		return strings.TrimSpace(query)
	}
	return stripped
}
