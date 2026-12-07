package memoryapp

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// The bounds of the optional applicability triple, as memory.schema.json states
// them. A block that breaks one of these, or carries an unknown enum, makes the
// entry drop alone (Validate), exactly like the entry's other rule violations.
const (
	applicabilityPlacesMost    = 32
	applicabilityExecutorsMost = 4
	placeNameMost              = 128
	whenEndRefMost             = 128
	whenEndLabelMost           = 128
)

var (
	// entryIDPattern and entrySpacePattern are the schema's id and space-slug
	// shapes, compiled lazily like the rest of the server's regexes.
	entryIDPattern    = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	entrySpacePattern = lazyre.New(`^[a-z0-9][a-z0-9-]{0,63}$`)
	whenDatePattern   = lazyre.New(`^[0-9]{4}(-[0-9]{2})?(-[0-9]{2})?$`)
)

// executorRoles are the closed who-dimension roles (MemoryWho.executors enum).
var executorRoles = map[string]bool{
	"main": true, "leader": true, "worker": true, "background": true,
}

// endEvents are the closed when-end events (MemoryWhenEnd.event enum).
var endEvents = map[string]bool{
	"todo_closed": true,
}

// Validate runs every MemoryEntry rule (the scalar bounds and the optional
// applicability blocks) and returns the decoded triple. It is the entry
// boundary's single validation call: ok is false when the entry is not active or
// breaks any schema rule, so the caller drops that one entry alone, never the
// page. The normalized text/tags mapping stays in the assistant root package,
// which owns its assembler DTO.
func Validate(w wire.MemoryEntry) (*proto.AssistantEntryWhere, *proto.AssistantEntryWho, *proto.AssistantEntryWhen, bool) {
	text := strings.TrimSpace(w.Text)
	switch {
	case w.Status != "active", !entryIDPattern.MatchString(w.ID), text == "",
		utf8.RuneCountInString(w.Text) > EntryTextMost,
		w.OriginSpace != "" && !entrySpacePattern.MatchString(w.OriginSpace),
		len(w.Categories) > EntryCategoriesMost, w.Rank < 0, w.Rank > EntryRankMost:
		return nil, nil, nil, false
	}
	return Decode(w)
}

// Decode validates and maps the optional where/who/when blocks of a
// memory.entries entry (H1). All three absent yields nil blocks and ok, so an
// extension without the feature maps exactly as before. A present block that is
// malformed, over its schema bounds or carries an unknown enum makes ok false:
// the caller drops that one entry while the page and its siblings survive (the
// interface's per-entry rule). The blocks are decoded only; nothing here filters
// by them.
func Decode(w wire.MemoryEntry) (*proto.AssistantEntryWhere, *proto.AssistantEntryWho, *proto.AssistantEntryWhen, bool) {
	if w.Where == nil && w.Who == nil && w.When == nil {
		return nil, nil, nil, true
	}
	where, ok := whereOf(w.Where)
	if !ok {
		return nil, nil, nil, false
	}
	who, ok := whoOf(w.Who)
	if !ok {
		return nil, nil, nil, false
	}
	when, ok := whenOf(w.When)
	if !ok {
		return nil, nil, nil, false
	}
	return where, who, when, true
}

// whereOf validates the where block and maps it to the proto contract.
func whereOf(in *wire.MemoryWhere) (*proto.AssistantEntryWhere, bool) {
	if in == nil {
		return nil, true
	}
	mode := proto.AssistantEntryApplicabilityMode(in.Mode)
	if !mode.Valid() || len(in.Places) > applicabilityPlacesMost || len(in.Excluded) > applicabilityPlacesMost {
		return nil, false
	}
	out := &proto.AssistantEntryWhere{Mode: mode}
	for _, set := range []struct {
		src []wire.MemoryPlaceRef
		dst *[]proto.AssistantEntryPlace
	}{{in.Places, &out.Places}, {in.Excluded, &out.Excluded}} {
		for _, p := range set.src {
			kind := proto.AssistantEntryPlaceKind(p.Kind)
			if !kind.Valid() || !entryIDPattern.MatchString(p.ID) || utf8.RuneCountInString(p.Name) > placeNameMost {
				return nil, false
			}
			*set.dst = append(*set.dst, proto.AssistantEntryPlace{Kind: kind, ID: proto.AssistantEntryPlaceID(p.ID), Name: p.Name})
		}
	}
	return out, true
}

// whoOf validates the who block and maps it to the proto contract.
func whoOf(in *wire.MemoryWho) (*proto.AssistantEntryWho, bool) {
	if in == nil {
		return nil, true
	}
	mode := proto.AssistantEntryApplicabilityMode(in.Mode)
	if !mode.Valid() || len(in.Executors) > applicabilityExecutorsMost {
		return nil, false
	}
	for _, role := range in.Executors {
		if !executorRoles[role] {
			return nil, false
		}
	}
	return &proto.AssistantEntryWho{Mode: mode, Executors: slices.Clone(in.Executors)}, true
}

// whenOf validates the when block and maps it to the proto contract, including
// the date shapes and the closed end-event enum.
func whenOf(in *wire.MemoryWhen) (*proto.AssistantEntryWhen, bool) {
	if in == nil {
		return nil, true
	}
	mode := proto.AssistantEntryApplicabilityMode(in.Mode)
	if !mode.Valid() || !dateOK(in.Start) {
		return nil, false
	}
	out := &proto.AssistantEntryWhen{Mode: mode, Start: in.Start}
	if in.End == nil {
		return out, true
	}
	end := in.End
	if !dateOK(end.Date) || utf8.RuneCountInString(end.Ref) > whenEndRefMost ||
		utf8.RuneCountInString(end.Label) > whenEndLabelMost {
		return nil, false
	}
	if end.Date == "" && end.Event == "" {
		return nil, false
	}
	if end.Event != "" && !endEvents[end.Event] {
		return nil, false
	}
	out.End = &proto.AssistantEntryWhenEnd{Date: end.Date, Event: end.Event, Ref: end.Ref, Label: end.Label}
	return out, true
}

// dateOK reports whether s is empty or a calendar date at day (YYYY-MM-DD),
// month (YYYY-MM) or year (YYYY) precision with a real calendar value. The
// schema pattern checks the shape; time.Parse checks the calendar (for example
// 2026-13 or 2026-02-30).
func dateOK(s string) bool {
	if s == "" {
		return true
	}
	if !whenDatePattern.MatchString(s) {
		return false
	}
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}
