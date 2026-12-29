// Persona: layer application

package approvaldurable

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecoveryPort is the resolve flow plus the bounded history read the recovery
// finalizer needs. The root's resolvePort implements it; it is a local seam, not
// the capped Host.
type RecoveryPort interface {
	ResolvePort
	HistoryTimeout() time.Duration
}

// FinishRecoveredEntry closes only the journal's occurrence. A different live
// occurrence is never claimed. With no matching live card, the cards' lock stays
// held through the strict database write so restoreInteractions cannot validate a
// pending snapshot and then reinstall it after recovery closes it. A live owner
// claim wins over restart-generated delivery text; recovery then retries after
// that claim's honest outcome is durable instead of writing a competing
// cancellation or blocking the complete delivery batch forever.
func (f *journalFlow) FinishRecoveredEntry(p RecoveryPort, entry JournalEntry) error {
	current, found, err := f.Current(p, context.Background(), entry)
	if err != nil || !found {
		return err
	}
	if current.Finalized {
		return nil
	}
	entry = current
	id := entry.ID
	historyStatus, journalStatus, text, restartCancelled := RecoveredOutcome(entry)
	r := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
	if journalStatus == "denied" {
		allow := false
		r = proto.Resolution{Allow: &allow, Reason: "assistant_restarted"}
	}
	if historyStatus == "expired" {
		// Match live finishPrepared expiry semantics. Persisting the synthetic
		// restart dismissal here would replay an expired card as merely dismissed.
		r = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
	}
	by := cardanswer.EndedBy(historyStatus, &r)
	if restartCancelled {
		by = db.EndedByCleared
	}
	finalize := false
	card, ix, what, err := p.Cards().Recover(id, entry.MatchesStored, historyStatus, journalStatus, by, text, r, func() (err error) {
		entry, finalize, err = f.closeAbsent(p, entry, historyStatus, journalStatus, by, r)
		return err
	})
	if err != nil {
		return fmt.Errorf("close recovered interaction %s: %w", id, err)
	}
	switch what {
	case cardbook.RecoverAbsent:
		if !finalize {
			return nil
		}
		return f.Finalized(p, context.Background(), entry)
	case cardbook.RecoverPrepared:
		end := cardbook.NewEnding(historyStatus, "", text).With(r).Reported(journalStatus).By(by)
		if !(ResolveFlow{}).End(p, card, end) {
			return fmt.Errorf("interaction %s: %w", id, cardbook.ErrBeingAnswered)
		}
	case cardbook.RecoverInstalled:
		_ = ResolveFlow{}.Publish(p, card, historyStatus)
	}
	if err := p.RecordEndOccurrenceStrictBy(ix, historyStatus, by, &r); err != nil {
		return err
	}
	return f.Finalized(p, context.Background(), entry)
}

// closeAbsent closes the record of a journaled approval that is not pending, or adopts the end it already has. It runs
// under the cards' lock (cardbook.Recover), so a restore cannot bring back what it closes. finalize says the entry is
// done with.
func (f *journalFlow) closeAbsent(p RecoveryPort, entry JournalEntry, historyStatus, journalStatus, by string, r proto.Resolution) (JournalEntry, bool, error) {
	candidate := entry.JournalInteraction()
	if recorder, ok := p.Store().(interactionRecorder); ok {
		ctx, cancel := context.WithTimeout(context.Background(), p.HistoryTimeout())
		rec, err := recorder.InteractionRecord(ctx, entry.ID)
		cancel()
		if err != nil {
			return entry, false, err
		}
		if rec != nil && entry.MatchesStored(rec.Interaction) {
			// Use the complete stored call: a tombstone has no tool arguments on purpose, and is no other fingerprint.
			candidate = rec.Interaction
			if rec.Status != "pending" {
				matches := rec.Status == historyStatus
				if rec.Status == "resolved" {
					matches = cardpolicy.RecoveredTerminalStatus(rec.Interaction, rec.Status, rec.Resolution) == journalStatus
				}
				if !matches && !(journalStatus == "failed" && rec.Status == "cancelled") {
					if entry, err = f.AdoptRecoveredTerminal(p, context.Background(), entry, rec.Interaction, rec.Status, rec.Resolution); err != nil {
						return entry, false, err
					}
				}
				return entry, true, nil
			}
		}
	}
	if err := p.RecordEndOccurrenceStrictBy(candidate, historyStatus, by, &r); err != nil {
		return entry, false, err
	}
	return entry, true, nil
}
