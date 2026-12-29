package kb

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const WorkerShareTag = "shared_with_workers"

func SharedRemember(item *Item) bool {
	return IsUserRemember(item) && item.Source == UserWriter && slices.Contains(item.Tags, WorkerShareTag) && len(item.SensitiveCategories) == 0 && !DocSensitive(SensitivityOfItem(item))
}

// A different source coordinate prevents an earlier private revision from
// becoming visible when a later version is explicitly shared.
func RememberSource(item *Item) string {
	if SharedRemember(item) {
		return "shared:" + sourceDigest([]byte(item.Content))[:24] + ":" + item.ID
	}
	return "remember-" + item.ID
}

// MatchesRememberSource accepts digest-free coordinates only while the
// document is still shared. A versioned reference must name this exact body.
func MatchesRememberSource(item *Item, ref string) bool {
	return IsUserRemember(item) && (ref == RememberSource(item) || ref == "shared:"+item.ID && SharedRemember(item))
}

// PublishRemember records the current document revision for the primary memory writer. The document itself is the
// durable source; the receipt carries only its identity and content digest. Calling it again for an unchanged
// revision is idempotent. The caller commits PutUserDoc first.
func (e *Engine) PublishRemember(docID string) error {
	item, ok := e.Store.Item(KindDoc, docID)
	if !ok || !IsUserRemember(item) {
		return ErrNotFound
	}
	if item.Revision <= 0 {
		return errors.New("memory_remember document has no revision")
	}
	body := []byte(item.Content)
	if len(body) == 0 || len(body) > kbwire.RetainContentMost {
		return errors.New("memory_remember document body is empty or too large")
	}
	at := item.ModifiedAt
	if at.IsZero() {
		at = time.Now()
	}
	at = at.In(e.Store.Zone())
	revision := fmt.Sprintf("%020d", item.Revision)
	ref := kbwire.DurableSourceRef{
		Kind: kbwire.SourceRemember, DocID: kbwire.DocID(item.ID), Revision: item.Revision,
		SourceID: kbwire.SourceID(RememberSource(item)), SourceRevision: kbwire.SourceRevision(revision),
		// The event ID also includes modification time to distinguish recreated files.
		SourceEpoch: "remember", Digest: sourceDigest(body), ObservedAt: at,
	}
	return e.Store.publishSourceEvent(kbwire.DurableEvent{
		EventID: sourceEventID(ref), Kind: kbwire.SourceUpdated, ObservedAt: at,
		SourceRefs: []kbwire.DurableSourceRef{ref},
	})
}

// ReadRememberRef reloads and verifies an explicit remember source. A changed revision is superseded: the next event
// carries the newer body and revision. Categories come from the document's monotonic sensitive tagging.
func (s *Store) ReadRememberRef(ref kbwire.DurableSourceRef) (*Item, []byte, kbwire.SourceAvailability, error) {
	if ref.Kind != kbwire.SourceRemember || ref.DocID == "" || ref.Revision <= 0 || SafeID(string(ref.DocID)) != string(ref.DocID) || ref.Digest == "" {
		return nil, nil, kbwire.SourceUnverified, nil
	}
	if known, err := s.hasSourceRef(ref); !known || err != nil {
		return nil, nil, kbwire.SourceUnverified, err
	}
	item, ok := s.Item(KindDoc, string(ref.DocID))
	if !ok || !IsUserRemember(item) {
		return item, nil, kbwire.SourceUnavailable, nil
	}
	body := []byte(item.Content)
	if string(ref.SourceID) != RememberSource(item) || item.Revision != ref.Revision || sourceDigest(body) != ref.Digest {
		return item, body, kbwire.SourceSuperseded, nil
	}
	return item, body, kbwire.SourceAvailable, nil
}
