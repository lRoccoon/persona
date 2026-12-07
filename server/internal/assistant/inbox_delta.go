package assistant

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// GET /api/v1/inbox?since=<cursor> (#4740, docs/protocol/protocol.md "Inbox delta"): the items added or changed since
// the list the cursor names, and the ids gone from it, instead of the whole list.

const (
	inboxSnapshotsMax = inboxview.SnapshotsMax
	inboxSnapshotTTL  = inboxview.SnapshotTTL
)

type inboxShape struct {
	all, lean, owner, omitFolded bool
	lang                         i18n.Lang
}

func (s inboxShape) view() inboxview.Shape {
	return inboxview.NewShape(s.all, s.lean, s.owner, s.omitFolded, s.lang)
}

type inboxSnapshots struct{ view inboxview.Snapshots }

func (k *inboxSnapshots) cursor(sn *inboxview.Snapshot) string { return k.view.Cursor(sn) }

func (k *inboxSnapshots) find(cursor string, shape inboxShape, now time.Time) *inboxview.Snapshot {
	return k.view.Find(cursor, shape.view(), now)
}

func (k *inboxSnapshots) note(shape inboxShape, ids []string, raw [][]byte, now time.Time) *inboxview.Snapshot {
	return k.view.Note(shape.view(), ids, raw, now)
}

// writeInboxSince answers GET /api/v1/inbox?since=: the delta from the list since names, or the whole list, either with
// the cursor of the list now. Without the memo's bytes it answers the whole list as before, with no cursor (and every
// chain whole).
func (s *Service) writeInboxSince(w http.ResponseWriter, r *http.Request, shape inboxShape, since string) {
	shape.owner, shape.lang = fullRole(r), inboxResponseLang(w, r).Or(i18n.Default)
	var hints inboxview.Hints
	raws, ids, asOf, ok := s.inboxListBytes(shape, true, &hints)
	if !inboxListMemoOn || !ok {
		s.writeInboxList(w, r, shape.all, shape.omitFolded)
		return
	}
	if !s.projectInboxBytes(w, r, ids, hints, raws) {
		return
	}
	stored, known := s.inboxStoredSources(r.Context())
	var presence *assistantwire.InboxStoredSources
	if known {
		presence = &stored
	}
	k := &s.inbox.snapshots
	old := k.find(since, shape, asOf)
	now := k.note(shape, ids, raws, asOf)
	cursor := k.cursor(now)
	if old == nil {
		inboxview.WriteSince(w, raws, nil, cursor, false, asOf, s.inboxTriageJSON(), presence)
		return
	}
	changed, removed := inboxview.Difference(old.Items(), now.Items(), ids, raws)
	inboxview.WriteSince(w, changed, removed, cursor, true, asOf, s.inboxTriageJSON(), presence)
}
