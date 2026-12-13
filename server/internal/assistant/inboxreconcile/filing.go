package inboxreconcile

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// bulkBodyMax bounds a bulk filing request by its size, not by how many items it names (#31188): a section can hold
// thousands, and the work a request causes is bounded by the items the manager holds anyway (a filter's request already
// files all it picks). 8 MiB is about 70,000 listed ids with their versions.
const bulkBodyMax = 8 << 20

var errBulkTooMany = i18n.ErrEnglish("inbox-errors.bulk_limit")

// decodeBulkBody reads a bulk request body of at most bulkBodyMax bytes into in. A body over it is answered 413
// bulk_limit; any other failure is left to the caller (false, err).
func decodeBulkBody(w http.ResponseWriter, r *http.Request, in any) (tooLarge bool, err error) {
	err = json.NewDecoder(http.MaxBytesReader(w, r.Body, bulkBodyMax)).Decode(in)
	var over *http.MaxBytesError
	if errors.As(err, &over) {
		apierr.Write(w, http.StatusRequestEntityTooLarge, errBulkTooMany)
		return true, err
	}
	return false, err
}

// BulkTarget names one item and optional optimistic version in a bulk inbox filing request.
type BulkTarget struct {
	id      string
	version string
}

func (t BulkTarget) ID() string      { return t.id }
func (t BulkTarget) Version() string { return t.version }

// BulkFilter selects open items by source/account/tier/kind in a bulk inbox filing request.
type BulkFilter struct {
	sources string
	source  string
	account string
	tier    string
	kinds   []string
}

func (f BulkFilter) Sources() string { return f.sources }
func (f BulkFilter) Source() string  { return f.source }
func (f BulkFilter) Account() string { return f.account }
func (f BulkFilter) Tier() string    { return f.tier }
func (f BulkFilter) Kinds() []string { return f.kinds }

// MatchItem reports whether an item's attributes satisfy this bulk filter.
func (f *BulkFilter) MatchItem(open, hasConnector bool, source, account, tier, kind string) bool {
	return MatchBulkItem(open, hasConnector, source, account, tier, kind, f.sources, f.source, f.account, f.tier, f.kinds)
}

// DoneHandler returns the HTTP handler for POST /api/v1/inbox/done.
func DoneHandler(up func(http.ResponseWriter, *http.Request) bool, run func(http.ResponseWriter, *http.Request, []BulkTarget, bool, time.Time)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !up(w, r) {
			return
		}
		if done, raw, ok := DecodeBulkDone(w, r); ok {
			run(w, r, raw, done, time.Now())
		}
	}
}

// BulkHandler returns the HTTP handler for POST /api/v1/inbox/bulk.
func BulkHandler(up func(http.ResponseWriter, *http.Request) bool, run func(http.ResponseWriter, *http.Request, string, []BulkTarget, *BulkFilter, time.Time, time.Time)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !up(w, r) {
			return
		}
		if action, raw, rf, asOf, ok := DecodeBulkRequest(w, r); ok {
			run(w, r, action, raw, rf, asOf, time.Now())
		}
	}
}

// DecodeBulkDone validates a POST /api/v1/inbox/done body and writes HTTP errors on failure.
func DecodeBulkDone(w http.ResponseWriter, r *http.Request) (done bool, targets []BulkTarget, ok bool) {
	var in struct {
		Done  *bool `json:"done"`
		Items []struct {
			ID      string `json:"id"`
			Version string `json:"version,omitempty"`
		} `json:"items"`
	}
	if tooLarge, err := decodeBulkBody(w, r, &in); tooLarge {
		return false, nil, false
	} else if err != nil || in.Done == nil {
		apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.bulk_done_required"))
		return false, nil, false
	}
	out := make([]BulkTarget, len(in.Items))
	for i, it := range in.Items {
		out[i] = BulkTarget{id: it.ID, version: it.Version}
	}
	return *in.Done, out, true
}

// DecodeBulkRequest validates a POST /api/v1/inbox/bulk body and writes HTTP errors on failure.
func DecodeBulkRequest(w http.ResponseWriter, r *http.Request) (action string, targets []BulkTarget, filter *BulkFilter, asOf time.Time, ok bool) {
	var in struct {
		Action string `json:"action"`
		Items  []struct {
			ID      string `json:"id"`
			Version string `json:"version,omitempty"`
		} `json:"items"`
		IDs    []string `json:"ids"`
		Filter *struct {
			Sources string   `json:"sources,omitempty"`
			Source  string   `json:"source,omitempty"`
			Account string   `json:"account,omitempty"`
			Tier    string   `json:"tier,omitempty"`
			Kinds   []string `json:"kinds,omitempty"`
		} `json:"filter"`
		AsOf time.Time `json:"as_of"`
	}
	if tooLarge, err := decodeBulkBody(w, r, &in); tooLarge {
		return "", nil, nil, time.Time{}, false
	} else if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return "", nil, nil, time.Time{}, false
	}
	for _, id := range in.IDs {
		in.Items = append(in.Items, struct {
			ID      string `json:"id"`
			Version string `json:"version,omitempty"`
		}{ID: id})
	}
	switch {
	case in.Action != "done" && in.Action != "dismiss" && in.Action != "reopen":
		apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.bulk_action"))
		return "", nil, nil, time.Time{}, false
	case in.Filter != nil && len(in.Items) > 0, in.Filter == nil && in.Items == nil:
		apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.bulk_targets"))
		return "", nil, nil, time.Time{}, false
	case in.Filter != nil && (in.Action == "reopen" || in.AsOf.IsZero() || !ValidBulkTier(in.Filter.Tier)):
		apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.bulk_filter"))
		return "", nil, nil, time.Time{}, false
	}
	out := make([]BulkTarget, len(in.Items))
	for i, it := range in.Items {
		out[i] = BulkTarget{id: it.ID, version: it.Version}
	}
	if in.Filter != nil {
		filter = &BulkFilter{sources: in.Filter.Sources, source: in.Filter.Source, account: in.Filter.Account, tier: in.Filter.Tier, kinds: in.Filter.Kinds}
	}
	return in.Action, out, filter, in.AsOf, true
}

// ValidBulkTier reports whether tier is a supported inbox bulk filter tier.
func ValidBulkTier(tier string) bool {
	switch tier {
	case "", "action", "fyi", "noise", "untriaged":
		return true
	}
	return false
}

// MatchBulkItem reports whether an item's attributes satisfy a bulk filter.
func MatchBulkItem(open, hasConnector bool, source, account, tier, kind, fSources, fSource, fAccount, fTier string, fKinds []string) bool {
	if tier == "" {
		tier = "untriaged"
	}
	return open && (fSources == "all" || !hasConnector) && (fSource == "" || source == fSource) &&
		(fAccount == "" || account == fAccount) && (fTier == "" || tier == fTier) &&
		(len(fKinds) == 0 || slices.Contains(fKinds, kind))
}

// DoneResult builds the structured InboxReconcileResult for action="done".
func DoneResult(req ParsedRequest, changed bool, doneBy, version, reconcileID string) assistantwire.InboxReconcileResult {
	res := assistantwire.InboxReconcileResult{
		Action:      assistantwire.InboxReconcileDone,
		ItemID:      req.ItemID(),
		Changed:     changed,
		Done:        true,
		DoneBy:      doneBy,
		Version:     version,
		ReconcileID: assistantwire.InboxReconcileID(reconcileID),
	}
	if changed {
		res.Reason = req.Reason()
		res.Evidence = req.PrimaryEvidence()
		if reconcileID != "" {
			res.Undo = &assistantwire.InboxReconcileUndoHandle{
				Action:      assistantwire.InboxReconcileUndo,
				ItemID:      req.ItemID(),
				ReconcileID: assistantwire.InboxReconcileID(reconcileID),
			}
		}
	}
	return res
}

// InboxTaskIDs converts typed ExternalInboxItemID values to raw string IDs.
func InboxTaskIDs(ids []assistantwire.ExternalInboxItemID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

// PrepareTaskFiling builds bulk targets and lookup maps for FileTaskInbox.
func PrepareTaskFiling(task assistantwire.TaskID, items []assistantwire.TaskInboxArchive) ([]BulkTarget, map[string]string, map[string]string) {
	targets := make([]BulkTarget, 0, len(items))
	related, archives := map[string]string{}, map[string]string{}
	for _, item := range items {
		id := string(item.ID)
		targets = append(targets, BulkTarget{id: id, version: string(item.Version)})
		related[id], archives[id] = string(task), string(item.ArchiveID)
	}
	return targets, related, archives
}

// FailedTaskFiling returns a TaskInboxFiling marking every requested item failed.
func FailedTaskFiling(items []assistantwire.TaskInboxArchive) assistantwire.TaskInboxFiling {
	out := assistantwire.TaskInboxFiling{Failed: make([]assistantwire.ExternalInboxItemID, len(items))}
	for i, item := range items {
		out.Failed[i] = item.ID
	}
	return out
}

// MapTaskFiling converts bulk filing string outcomes into typed TaskInboxFiling IDs.
func MapTaskFiling(failed, skipped, changed []string) assistantwire.TaskInboxFiling {
	var out assistantwire.TaskInboxFiling
	for _, id := range failed {
		out.Failed = append(out.Failed, assistantwire.ExternalInboxItemID(id))
	}
	for _, id := range skipped {
		out.Skipped = append(out.Skipped, assistantwire.ExternalInboxItemID(id))
	}
	for _, id := range changed {
		out.Changed = append(out.Changed, assistantwire.ExternalInboxItemID(id))
	}
	return out
}

// UndoResult builds the structured InboxReconcileResult for action="undo".
func UndoResult(req ParsedRequest, changed bool, version string) assistantwire.InboxReconcileResult {
	return assistantwire.InboxReconcileResult{
		Action:  assistantwire.InboxReconcileUndo,
		ItemID:  req.ItemID(),
		Changed: changed,
		Done:    false,
		Version: version,
	}
}

// MatchLatestDone reports whether a ChainDone entry matches doneAt and returns its ID and By fields.
func MatchLatestDone(doneAt *time.Time, entryID, entryBy string, entryAt time.Time) (id, by string, matches bool) {
	if doneAt == nil {
		return "", "", false
	}
	return entryID, entryBy, entryAt.Equal(*doneAt)
}
