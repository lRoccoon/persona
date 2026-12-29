package main

import (
	"context"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

// The experimental method uses the retain coordinate without any source text.
// Keep the provider document and operation lineage for explicit erasure.
func (e *engine) supersedeSummary(ctx context.Context, p ext.MemoryRetainParams) (ext.MemoryRetainResult, error) {
	src := sourceRef(p.SourceRef)
	kind, id, ok := strings.Cut(src.ID, ":")
	private := p.Visibility == "private" && p.Scope == (ext.MemoryRetainScope{Kind: "global", ID: "main"})
	shared := kind == "project" && p.Visibility == "shared" && p.Scope == (ext.MemoryRetainScope{Kind: "project", ID: id})
	if !ok || !validCoordinate(id) || !src.valid() || !validCoordinate(p.OperationID) ||
		!private && !shared || p.Space != "main" || p.SpaceID != p.Space || p.DatasetID != e.cfg.DatasetID ||
		p.Content != "" || p.Context != "" || len(p.Categories) != 0 ||
		(p.Topic != "" && (kind != "topic" || p.Topic != id)) ||
		!supportedSummaryKind(kind) ||
		(kind == "project" && p.Project != id) || (kind != "project" && p.Project != "") ||
		(kind == "person") != (src.Segment == "") {
		return ext.MemoryRetainResult{}, errDenied
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, partition{p.OwnerID, p.SpaceID, p.DatasetID}, true)
	if err != nil {
		return ext.MemoryRetainResult{}, err
	}
	defer b.close()
	if err := b.readable(); err != nil {
		return ext.MemoryRetainResult{}, err
	}
	key := src.documentID()
	retire := func(d *documentRecord) bool {
		if d.Purged || d.Superseded || d.Source.ID != src.ID || d.Source.Segment != src.Segment ||
			d.Source.Revision > src.Revision || d.Scope != scope(p.Scope) || canonicalVisibility(d.Visibility) != p.Visibility {
			return false
		}
		d.Superseded = true
		return true
	}
	changed := false
	if d, found := b.state.Documents[key]; found && retire(&d) {
		b.state.Documents[key] = d
		changed = true
	}
	// Both async submission and synchronous readback reload this intent under
	// the bank lock. A late completion must keep the superseded flag.
	if in := b.state.Intent; in != nil && in.DocumentID == key && in.Document != nil && retire(in.Document) {
		changed = true
	}
	if changed {
		b.state.Generation++
		if err := b.save(); err != nil {
			return ext.MemoryRetainResult{}, err
		}
		if b.changed != nil {
			b.changed("retain_superseded")
		}
	}
	return ext.MemoryRetainResult{OperationID: p.OperationID, Status: "complete", DocumentID: key, Revision: src.Revision}, nil
}

func supportedSummaryKind(kind string) bool {
	switch kind {
	case "project", "person", "chat", "topic", "doc", "meeting", "event", "recording":
		return true
	}
	return false
}
