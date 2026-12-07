package devices

import (
	"context"
	"sync"
	"time"
)

// Telling the owner that an automatic update failed (#24921). With Update computers automatically on, the manager
// updates the computers by itself (updateNodes, updateOnConnect, a queued update on the next connection); an attempt
// that failed was shown only on the machine's card and in the log, so an owner who did not open Computers never
// learned that a computer stayed on its old build.
//
// Every failed automatic attempt is final: none is retried by itself (deploy.go updateOnConnect), and an attempt that
// only stopped waiting (errAutoDeployDeferred, a queued one, the release site away) records no failure. So the owner
// is told when such a record is kept, once per machine and target build: the marker node.deploy_notice.<id> keeps the
// last target told, across hub restarts, so a second failure of the same build (the second attempt after a success,
// #24544) tells nothing more, and a success needs no word. A Redeploy's failure is not told: the person who pressed it
// is watching the card. Neither is one cut short by the manager stopping.

// deployNoticeState is the last target told for one machine; mu is held across the Store's read and write so two
// outcomes cannot both tell.
type deployNoticeState struct {
	mu   sync.Mutex
	told string
}

// deployNoticeRecord is the marker kept in the Store.
type deployNoticeRecord struct {
	Target string    `json:"target"`
	At     time.Time `json:"at"`
}

func (m *Machine) deployNoticeKey() string { return "node.deploy_notice." + m.cfg.ID }

// tellAutoUpdateFailed tells the owner of record, a deploy outcome just kept, when it is an automatic update that
// failed and its target was not told for this machine yet (Options.NodeUpdateFailed).
func (m *Machine) tellAutoUpdateFailed(ctx context.Context, record nodeDeployRecord) {
	tell := m.d.opts.NodeUpdateFailed
	if tell == nil || ctx.Err() != nil || !record.Auto || record.State != "failed" || record.Target == "" {
		return
	}
	if !m.claimDeployNotice(ctx, record.Target) {
		return
	}
	m.d.logf("[%s] automatic update from %s to %s failed: telling the owner", m.cfg.ID, record.From, record.Target)
	tell(m.cfg.ID, m.name(), record.From, record.Target)
}

// claimDeployNotice reports whether target is still to be told for this machine, and marks it told. A marker that
// cannot be read or written does not stop the notice: a word too many beats a failure nobody hears of.
func (m *Machine) claimDeployNotice(ctx context.Context, target string) bool {
	n := &m.deployNotice
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.told == target {
		return false
	}
	if st := m.d.opts.Store; st != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var told deployNoticeRecord
		found, err := st.Setting(ctx, m.deployNoticeKey(), &told)
		switch {
		case err != nil:
			m.d.logf("[%s] read the last update notice: %v", m.cfg.ID, err)
		case found && told.Target == target:
			n.told = target
			return false
		}
		if err := st.PutSetting(ctx, m.deployNoticeKey(), deployNoticeRecord{Target: target, At: time.Now().UTC()}); err != nil {
			m.d.logf("[%s] keep the update notice: %v", m.cfg.ID, err)
		}
	}
	n.told = target
	return true
}
