// Package bulkretry answers the request to have many failed Inbox items processed again.
//
//persona:layer application
package bulkretry

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/i18n"
)

type skip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type result struct {
	Action    string             `json:"action"`
	Changed   []record.InboxItem `json:"changed"`
	IDs       []string           `json:"ids"`
	Unchanged []string           `json:"unchanged"`
	Skipped   []skip             `json:"skipped"`
	Failed    []string           `json:"failed"`
}

// Serve retries the targets, or with a filter what it matches. private and blocked say what is kept from the user's
// Agents (an item, a conversation on a machine), and schedule starts the work once something is queued.
func Serve(writer http.ResponseWriter, ctx context.Context, book *ledger.Book, targets []inboxreconcile.BulkTarget,
	filter *inboxreconcile.BulkFilter, asOf time.Time, limit int, rules ledger.RetryRules,
	private func(string) bool, blocked func(context.Context, string, string) bool, schedule func(context.Context)) {
	batch := book.RetryCandidates(targets, filter, limit, rules)
	if len(batch) > limit {
		apierr.Write(writer, http.StatusRequestEntityTooLarge, i18n.ErrEnglish("inbox-errors.bulk_limit"))
		return
	}
	for _, c := range batch {
		if link := c.Agent(); c.Found() && (private(c.ID()) || link != nil && blocked(ctx, link.MachineID, link.SessionID)) {
			c.Block()
		}
	}
	done := book.RetryMany(ctx, batch, filter != nil, asOf, time.Now().UTC(), rules)
	out := result{Action: "retry", Changed: append([]record.InboxItem{}, done.Changed()...), IDs: []string{},
		Unchanged: append([]string{}, done.Unchanged()...), Skipped: []skip{}, Failed: append([]string{}, done.Failed()...)}
	for _, it := range out.Changed {
		out.IDs = append(out.IDs, it.ID)
	}
	for _, s := range done.Skipped() {
		out.Skipped = append(out.Skipped, skip{s[0], s[1]})
	}
	if len(out.IDs) != 0 {
		schedule(ctx)
	}
	apierr.WriteJSON(writer, out)
}
