package kbtools

import (
	"testing"
)

func TestStripQuotedReplyKeepsOnlyNewText(t *testing.T) {
	in := "> Comment on the alarm:\n> the old alert used to fire nightly\n\nwhere is the alarm configured?"
	got := stripQuotedReply(in)
	if got != "where is the alarm configured?" {
		t.Fatalf("stripped query = %q", got)
	}
}

func TestStripQuotedReplyHandlesIndentedQuoteAndCRLF(t *testing.T) {
	in := "  > quoted line one\r\n  > quoted line two\r\nnew question"
	if got := stripQuotedReply(in); got != "new question" {
		t.Fatalf("stripped query = %q", got)
	}
}

func TestStripQuotedReplyFallsBackWhenAllQuoted(t *testing.T) {
	in := "> only a quoted reply"
	if got := stripQuotedReply(in); got != in {
		t.Fatalf("fallback = %q, want original %q", got, in)
	}
}

func TestStripQuotedReplyKeepsNonQuoteLines(t *testing.T) {
	in := "first line\nsecond line\n> quote\nthird line"
	got := stripQuotedReply(in)
	if got != "first line\nsecond line\nthird line" {
		t.Fatalf("stripped query = %q", got)
	}
}
