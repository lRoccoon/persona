package devices

// Legacy node deployment compatibility for nodes that do not announce session_host_v1.
//
// Every legacy idle-wait, draining, busy-retry and Claude-only runner-counting
// confirmation path is isolated in this file so that the entire file can be
// deleted once every node runs session_host_v1 (E2).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// Package-level drain durations overridden by legacy drain tests.
var (
	nodeUpdateDrainDisconnectGrace = 30 * time.Second
	nodeUpdateDrainMaxWait         = 2 * time.Hour
)

func legacyInitialDeployPhase(info proto.NodeInfo) string {
	if nodeHas(info, nodeproto.NodeHotUpdate) {
		return "switching"
	}
	return "waiting_idle"
}

func matchesDrainingInfo(record nodeDeployRecord, info proto.NodeInfo) bool {
	if info.UpdateDraining == nil || info.UpdateDraining.ID == "" {
		return false
	}
	if record.TransactionID != "" {
		return string(info.UpdateDraining.ID) == record.TransactionID
	}
	return info.UpdateDraining.Target != "" && info.UpdateDraining.Target == record.Target
}

// nodeUpdateDraining records that a legacy resident node is draining active work for an accepted update transaction.
func (m *Machine) nodeUpdateDraining(params json.RawMessage) {
	var draining proto.NodeUpdateDraining
	if json.Unmarshal(params, &draining) != nil || draining.ID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.info.UpdateDraining = &draining
	if w := m.deployWatch; w != nil && (w.id == "" || w.id == string(draining.ID)) {
		select {
		case w.draining <- struct{}{}:
		default:
		}
	}
}

// nodeUpdateHandover wakes a legacy draining deployment when the resident announces exec/restart handover.
func (m *Machine) nodeUpdateHandover(params json.RawMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodeUpdateHandoverLocked(params)
}

func (m *Machine) nodeUpdateHandoverLocked(params json.RawMessage) {
	var p struct {
		ID string `json:"id"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &p)
	}
	if m.info.UpdateDraining != nil && (p.ID == "" || string(m.info.UpdateDraining.ID) == p.ID) {
		m.info.UpdateDraining = nil
	}
	if w := m.deployWatch; w != nil && (p.ID == "" || w.id == "" || w.id == p.ID) {
		select {
		case w.handover <- struct{}{}:
		default:
		}
	}
}

func (d *Devices) updateHandoffGrace() time.Duration {
	if d.opts.UpdateHandoffGrace == nil {
		return time.Duration(proto.DefaultNodeUpdateHandoffGraceSeconds) * time.Second
	}
	grace := d.opts.UpdateHandoffGrace()
	if grace < 0 {
		return 0
	}
	if max := time.Duration(proto.MaxNodeUpdateHandoffGraceSeconds) * time.Second; grace > max {
		return max
	}
	return grace
}

// endUpdateHandoff reopens admission after a failed or completed legacy deployment. The flag is unknown to older nodes;
// newer ones resume their own headless admission too. The old transport may already be gone, so this is best effort.
func (m *Machine) endUpdateHandoff() {
	m.mu.Lock()
	was := m.updateHandoff
	m.updateHandoff = false
	m.mu.Unlock()
	if !was {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.call(ctx, "sessions.list", map[string]any{"update_handoff": false}, nil)
}

// legacyNodeUpdate runs the pre-session_host_v1 deploy flow: waiting for idle,
// retrying node_update_busy, draining active work and confirming via runner counts.
func (m *Machine) legacyNodeUpdate(ctx context.Context, bin string, record *nodeDeployRecord, resuming bool) error {
	m.mu.Lock()
	already := resuming && m.online && replacementProcessReady(m.info, record, nil, m.peer, "")
	resumingDrain := !already && record.Phase == "draining" && matchesDrainingInfo(*record, m.info)
	peer := m.peer
	preVersion := m.info.Version
	drainingID := ""
	if resumingDrain && m.info.UpdateDraining != nil {
		drainingID = string(m.info.UpdateDraining.ID)
	}
	m.mu.Unlock()
	if already {
		return m.confirmNodeDeployment(ctx, record, nil, nil, "", false)
	}
	if resumingDrain {
		txID := cmp.Or(record.TransactionID, drainingID)
		if txID != "" {
			record.TransactionID = txID
		}
		watch := newNodeDeployWatch(txID, record.Target)
		clearWatch := m.setDeployWatch(watch)
		defer clearWatch()
		return m.waitNodeDrain(ctx, record, watch, peer, preVersion)
	}
	grace := m.d.updateHandoffGrace()
	var handoffDeadline time.Time
	if grace > 0 {
		handoffDeadline = time.Now().Add(grace)
	}
	defer m.endUpdateHandoff()
	for {
		record.TransactionID = ""
		m.mu.Lock()
		hot := nodeHas(m.info, nodeproto.NodeHotUpdate)
		m.mu.Unlock()
		if !hot {
			if err := m.deploymentPhase(ctx, record, "waiting_idle"); err != nil {
				return err
			}
			if err := m.waitNodeIdle(ctx, handoffDeadline); err != nil {
				return err
			}
		}
		// A legacy hot-update node bounds Starting and admitted RPC waits inside commit;
		// it must refuse with node_update_busy before switching if those cannot drain.
		// Natural idle has no deadline. After the configured grace, new headless turns are refused while current work
		// drains. Each transfer RPC is bounded by progress (nodeUpdateTransferStep) rather than a short total wall-clock
		// deadline so slow links that keep advancing chunks are not cut off, and commit keeps its full deployCommitWait
		// budget for first-run scans and signing.
		outcome, err := m.transferAndCommitNodeUpdate(ctx, bin, record, int(grace/time.Second))
		var remote *rpc.Error
		if errors.As(err, &remote) && remote.Code == proto.CodeNodeUpdateBusy {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(m.deployRetry):
			}
			continue
		}
		if err != nil {
			return err
		}
		defer outcome.clearWatch()
		if outcome.drainCapable && !outcome.commitLost {
			return m.waitNodeDrain(ctx, record, outcome.watch, outcome.commitPeer, outcome.preVersion)
		}
		return m.confirmNodeDeployment(ctx, record, outcome.watch, outcome.commitPeer, outcome.preVersion, outcome.drainCapable && outcome.commitLost)
	}
}

func (m *Machine) waitNodeIdle(ctx context.Context, handoffDeadline time.Time) error {
	for {
		handoff := !handoffDeadline.IsZero() && !time.Now().Before(handoffDeadline)
		if handoff {
			m.mu.Lock()
			m.updateHandoff = true
			m.mu.Unlock()
		}
		busy, err := m.nodeUpdateBusy(ctx, handoff)
		if err != nil {
			return err
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.deployRetry):
		}
	}
}

type nodeCommitOutcome struct {
	watch        *nodeDeployWatch
	clearWatch   func()
	commitPeer   *rpc.Peer
	preVersion   string
	drainCapable bool
	commitLost   bool
}

func (m *Machine) transferAndCommitNodeUpdate(ctx context.Context, bin string, record *nodeDeployRecord, handoffGraceSeconds int) (nodeCommitOutcome, error) {
	var hot, drainCapable bool
	peer, preVersion, txID, abort, err := m.uploadNodeUpdateBinary(ctx, bin, record, func() {
		hot = nodeHas(m.info, nodeproto.NodeHotUpdate)
		drainCapable = !hot && nodeHas(m.info, nodeproto.NodeUpdateDrain)
		record.HotUpdate = hot
		if hot {
			record.RunnersBefore = len(m.info.Runners)
		}
	})
	if err != nil {
		return nodeCommitOutcome{}, err
	}
	committed := false
	defer func() {
		if !committed {
			abort()
			if hot {
				m.exitSwitching()
			}
		}
	}()
	record.TransactionID = txID
	nextPhase := "restarting"
	if hot {
		nextPhase = "switching"
	} else if drainCapable {
		nextPhase = "draining"
	}
	if err := m.deploymentPhase(ctx, record, nextPhase); err != nil {
		return nodeCommitOutcome{}, err
	}
	// Preflight, draining, or handover events can arrive as soon as the node writes the commit reply.
	watch := newNodeDeployWatch(txID, record.Target)
	clearWatch := m.setDeployWatch(watch)
	commit, cancelCommit := context.WithTimeout(ctx, deployCommitWait())
	// An explicit zero grace keeps the resident waiting for natural idle.
	_, err = buswire.Call(commit, peer, devicewire.NodeUpdateCommitMethod, proto.NodeUpdateCommitParams{
		ID: txID, HandoffGraceSeconds: &handoffGraceSeconds,
	})
	cancelCommit()
	commitLost := false
	if err != nil {
		if ctx.Err() != nil {
			clearWatch()
			return nodeCommitOutcome{}, ctx.Err()
		}
		var remote *rpc.Error
		if errors.As(err, &remote) {
			clearWatch()
			return nodeCommitOutcome{}, explain(i18n.Err("devices-deploy.install_update_failed", i18n.Args{"err": err.Error()}), err)
		}
		// A lost commit response is ambiguous: the node may already have
		// replaced itself. Never report success until it reconnects and confirms.
		commitLost = true
		m.d.logf("[%s] node update commit response lost, checking reconnect: %v", m.cfg.ID, err)
	}
	committed = true
	return nodeCommitOutcome{
		watch:        watch,
		clearWatch:   clearWatch,
		commitPeer:   peer,
		preVersion:   preVersion,
		drainCapable: drainCapable,
		commitLost:   commitLost,
	}, nil
}

// waitNodeDrain waits while a drain-capable legacy resident node drains active work before handover.
// The 2-minute confirmation timer does not start until handover (node.restarting) or a sustained disconnect.
func (m *Machine) waitNodeDrain(ctx context.Context, record *nodeDeployRecord, watch *nodeDeployWatch, commitPeer *rpc.Peer, preVersion string) error {
	poll := nodeUpdateConfirmPoll
	if poll <= 0 {
		poll = time.Second
	}
	var maxDeadline <-chan time.Time
	if nodeUpdateDrainMaxWait > 0 {
		t := time.NewTimer(nodeUpdateDrainMaxWait)
		defer t.Stop()
		maxDeadline = t.C
	}
	lastPeer := commitPeer
	var disconnectedSince time.Time
	for {
		select {
		case err := <-watch.failed:
			return err
		case <-watch.handover:
			if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
				return err
			}
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		default:
		}
		m.mu.Lock()
		peer, online, info := m.peer, m.online, m.info
		m.mu.Unlock()
		peerDead := peer == nil
		if peer != nil {
			select {
			case <-peer.Done():
				peerDead = true
			default:
			}
		}
		if online && !peerDead && replacementProcessReady(info, record, commitPeer, peer, preVersion) {
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		}
		if !online || peerDead {
			if disconnectedSince.IsZero() {
				disconnectedSince = time.Now()
			}
			if time.Since(disconnectedSince) >= nodeUpdateDrainDisconnectGrace {
				if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
					return err
				}
				return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
			}
		} else {
			disconnectedSince = time.Time{}
			if lastPeer != nil && peer != lastPeer {
				if matchesDrainingInfo(*record, info) {
					lastPeer = peer
				} else {
					return i18n.Err("devices-deploy.rolled_back")
				}
			}
		}
		timer := time.NewTimer(poll)
		select {
		case err := <-watch.failed:
			timer.Stop()
			return err
		case <-watch.handover:
			timer.Stop()
			if err := m.deploymentPhase(ctx, record, "restarting"); err != nil {
				return err
			}
			return m.confirmNodeDeployment(ctx, record, watch, commitPeer, preVersion, false)
		case <-watch.draining:
			timer.Stop()
		case <-maxDeadline:
			timer.Stop()
			return i18n.Err("devices-deploy.drain_timeout")
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *Machine) confirmNodeDeployment(ctx context.Context, record *nodeDeployRecord, watch *nodeDeployWatch, commitPeer *rpc.Peer, preVersion string, allowDrainFallback bool) error {
	if record.HotUpdate {
		defer m.exitSwitching()
	}
	var preflightFailed <-chan error
	if watch != nil {
		preflightFailed = watch.failed
	}
	select {
	case err := <-preflightFailed:
		return err
	default:
	}
	phase := "confirming"
	if record.HotUpdate {
		phase = "switching"
	}
	if err := m.deploymentPhase(ctx, record, phase); err != nil {
		return err
	}
	timeout := nodeUpdateConfirmTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	poll := nodeUpdateConfirmPoll
	if poll <= 0 {
		poll = time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastConfirmErr error
	for {
		m.mu.Lock()
		peer, online, info := m.peer, m.online, m.info
		m.mu.Unlock()
		// Reattachment may finish after the replacement connects. Refresh its evidence
		// instead of waiting on the initial handshake snapshot until the watchdog fires.
		if (record.HotUpdate || nodeHas(info, nodeproto.SessionHost)) && online && peer != nil &&
			info.Version == record.Target && legacyReplacementProblem(info, record, commitPeer, peer, preVersion) != nil {
			query, qcancel := context.WithTimeout(deadline, 10*time.Second)
			refreshed, err := buswire.Call(query, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{})
			qcancel()
			if err == nil && refreshed.Version != "" {
				m.mu.Lock()
				if m.peer == peer && m.online {
					m.info, info = refreshed, refreshed
				} else {
					online = false
				}
				m.mu.Unlock()
				m.d.changed()
			}
		}
		if online && peer != nil && info.Version == record.Target && !samePreviousInstance(info, *record) {
			if err := terminalLegacyHandoverFailure(info, record); err != nil {
				return err
			}
		}
		if online && peer != nil && replacementProcessReady(info, record, commitPeer, peer, preVersion) {
			if err := m.d.CheckDevelopmentTarget(ctx, record.Development); err != nil {
				return err
			}
			if err := confirmNodeUpdate(deadline, peer, record.Target); err == nil {
				return nil
			} else {
				lastConfirmErr = err
			}
		} else {
			lastConfirmErr = nil
			if allowDrainFallback && watch != nil && online && peer != nil && matchesDrainingInfo(*record, info) {
				cancel()
				if err := m.deploymentPhase(ctx, record, "draining"); err != nil {
					return err
				}
				return m.waitNodeDrain(ctx, record, watch, peer, preVersion)
			}
		}
		timer := time.NewTimer(poll)
		select {
		case err := <-preflightFailed:
			timer.Stop()
			return err
		case <-deadline.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.mu.Lock()
			finalPeer, finalOnline, finalInfo := m.peer, m.online, m.info
			m.mu.Unlock()
			return legacyConfirmTimeoutError(finalInfo, finalOnline, record, commitPeer, finalPeer, preVersion, lastConfirmErr)
		case <-timer.C:
		}
	}
}

func legacyReplacementProcessReady(info proto.NodeInfo, record *nodeDeployRecord, commitPeer, peer *rpc.Peer, preVersion string) bool {
	return legacyReplacementProblem(info, record, commitPeer, peer, preVersion) == nil
}

// legacyReplacementProblem returns nil when info on peer proves a healthy replacement process running
// record.Target for a deploy that started on a pre-session_host_v1 predecessor, or a localized reason why
// confirmation must still be withheld.
func legacyReplacementProblem(info proto.NodeInfo, record *nodeDeployRecord, commitPeer, peer *rpc.Peer, preVersion string) error {
	if record == nil || record.Target == "" {
		return i18n.Err("devices-deploy.not_confirmed")
	}
	if info.Version == "" {
		return i18n.Err("devices-deploy.not_confirmed_version_empty", i18n.Args{"target": record.Target})
	}
	if info.Version != record.Target {
		return i18n.Err("devices-deploy.not_confirmed_version", i18n.Args{"version": info.Version, "target": record.Target})
	}
	if record.PreviousInstance != "" {
		if info.Instance.Valid() {
			if info.Instance.ID == record.PreviousInstance {
				return i18n.Err("devices-deploy.not_confirmed_instance_unchanged")
			}
		} else if record.HotUpdate || nodeHas(info, nodeproto.NodeHotUpdate) || nodeHas(info, nodeproto.SessionHost) || nodeHas(info, nodeproto.NodeInstance) {
			return i18n.Err("devices-deploy.not_confirmed_instance_missing")
		} else if commitPeer != nil && peer == commitPeer {
			return i18n.Err("devices-deploy.not_confirmed_same_connection")
		} else if preVersion != "" && info.Version == preVersion {
			return i18n.Err("devices-deploy.not_confirmed_instance_missing")
		}
	} else if preVersion != "" && preVersion == record.Target {
		if !info.Instance.Valid() {
			return i18n.Err("devices-deploy.not_confirmed_instance_missing")
		}
		if commitPeer != nil && peer == commitPeer {
			return i18n.Err("devices-deploy.not_confirmed_same_connection")
		}
	}
	return hotUpdateProblem(info, record)
}

// Legacy hot-update and legacy-to-session-host bridge check: no confirmation is sent on
// missing, partial, or mismatched runner-counter or handover evidence, leaving the watchdog
// armed to restore the old binary. When a pre-session_host_v1 predecessor upgrades to a
// session_host_v1 successor (which no longer announces node_hot_update_v1), session_host_v1
// satisfies the capability check and a nil handover report is allowed because the legacy
// predecessor wrote no v2 handover snapshot.
func hotUpdateReady(info proto.NodeInfo, record *nodeDeployRecord) bool {
	return hotUpdateProblem(info, record) == nil
}

func hotUpdateProblem(info proto.NodeInfo, record *nodeDeployRecord) error {
	hot := nodeHas(info, nodeproto.NodeHotUpdate) || record != nil && record.HotUpdate
	if hot {
		if !nodeHas(info, nodeproto.NodeHotUpdate) && !nodeHas(info, nodeproto.SessionHost) {
			return i18n.Err("devices-deploy.not_confirmed_capability_missing", i18n.Args{"capability": nodeproto.NodeHotUpdate + " / " + nodeproto.SessionHost})
		}
		if !info.Instance.Valid() {
			return i18n.Err("devices-deploy.not_confirmed_instance_missing")
		}
		if record != nil && record.HotUpdate {
			if record.PreviousInstance == "" {
				return i18n.Err("devices-deploy.not_confirmed_instance_missing")
			}
			if info.Instance.ID == record.PreviousInstance {
				return i18n.Err("devices-deploy.not_confirmed_instance_unchanged")
			}
		}
		if info.Handover != nil {
			if verr := verifySessionHostHandover(info, record); verr != nil {
				return i18n.Err("devices-deploy.not_confirmed_handover_failed", i18n.Args{"err": describeHandoverFailure(verr)})
			}
		}
		if info.RunnersBefore == nil || info.RunnersReattached == nil {
			return i18n.Err("devices-deploy.not_confirmed_runners_missing")
		}
		before, attached := *info.RunnersBefore, *info.RunnersReattached
		if before < 0 || before != attached {
			return i18n.Err("devices-deploy.not_confirmed_runners_mismatch", i18n.Args{"before": before, "reattached": attached})
		}
		if record != nil && record.HotUpdate && before < record.RunnersBefore {
			return i18n.Err("devices-deploy.not_confirmed_runners_dropped", i18n.Args{"before": before, "expected": record.RunnersBefore})
		}
		return nil
	}
	if nodeHas(info, nodeproto.SessionHost) {
		if !info.Instance.Valid() {
			return i18n.Err("devices-deploy.not_confirmed_instance_missing")
		}
		if info.Handover != nil {
			if err := legacySessionHostHandoverProblem(info.Handover); err != nil {
				return err
			}
		}
		if info.RunnersBefore != nil || info.RunnersReattached != nil {
			if info.RunnersBefore == nil || info.RunnersReattached == nil {
				return i18n.Err("devices-deploy.not_confirmed_runners_missing")
			}
			before, attached := *info.RunnersBefore, *info.RunnersReattached
			if before < 0 || before != attached {
				return i18n.Err("devices-deploy.not_confirmed_runners_mismatch", i18n.Args{"before": before, "reattached": attached})
			}
		}
		return nil
	}
	return nil
}

// legacySessionHostHandoverProblem validates an optional node.info.handover reported by a
// session_host_v1 successor replacing a legacy predecessor that had neither session_host_v1
// nor node_hot_update_v1. A nil report is expected (the predecessor wrote no v2 snapshot),
// while any reported failure, missing/unexpected entry, or digest/count mismatch still
// withholds confirmation.
func legacySessionHostHandoverProblem(rep *sessionhost.Report) error {
	if rep == nil {
		return nil
	}
	fail := func(code, fallback string) error {
		r := *rep
		if r.Cause == "" {
			r.Cause = fallback
		}
		return i18n.Err("devices-deploy.not_confirmed_handover_failed", i18n.Args{
			"err": describeHandoverFailure(&handoverDeployError{code: code, report: r, hasReport: true}),
		})
	}
	switch rep.Outcome {
	case sessionhost.OutcomeCommitted:
	case sessionhost.OutcomeRolledBack:
		if rep.FailedStage != "" {
			return fail("outcome_not_committed", fmt.Sprintf("handover rolled back at %s", rep.FailedStage))
		}
	default:
		return fail("outcome_not_committed", fmt.Sprintf("handover outcome %q is not committed", rep.Outcome))
	}
	if rep.DigestBefore != "" || rep.DigestAfter != "" {
		if !validHandoverDigest(rep.DigestBefore) || !validHandoverDigest(rep.DigestAfter) {
			return fail("digest_invalid", "handover digest must use sha256:<64 hex>")
		}
		if rep.DigestBefore != rep.DigestAfter {
			return fail("digest_mismatch", fmt.Sprintf("handover digest mismatch: before %s != after %s", rep.DigestBefore, rep.DigestAfter))
		}
	}
	if len(rep.Missing) > 0 {
		return fail("sessions_missing", fmt.Sprintf("handover missing %d session(s)", len(rep.Missing)))
	}
	if len(rep.Unexpected) > 0 {
		return fail("sessions_unexpected", fmt.Sprintf("handover reported %d unexpected session(s)", len(rep.Unexpected)))
	}
	if rep.Before < 0 || rep.Reattached < 0 || rep.Finished < 0 || rep.Before != rep.Reattached+rep.Finished {
		return fail("count_mismatch", fmt.Sprintf("handover count mismatch: before=%d reattached=%d finished=%d", rep.Before, rep.Reattached, rep.Finished))
	}
	return nil
}

func terminalLegacyHandoverFailure(info proto.NodeInfo, record *nodeDeployRecord) error {
	if info.Handover == nil || info.Handover.Outcome == "" {
		return nil
	}
	if record != nil && record.HotUpdate {
		if verr := verifySessionHostHandover(info, record); verr != nil && verr.terminal {
			reason := i18n.Err("devices-deploy.not_confirmed_handover_failed", i18n.Args{"err": describeHandoverFailure(verr)})
			return i18n.Err("devices-deploy.not_confirmed_why", i18n.Args{"why": reason})
		}
		return nil
	}
	if nodeHas(info, nodeproto.SessionHost) {
		if reason := legacySessionHostHandoverProblem(info.Handover); reason != nil {
			return i18n.Err("devices-deploy.not_confirmed_why", i18n.Args{"why": reason})
		}
	}
	return nil
}

func describeHandoverFailure(verr *handoverDeployError) string {
	var parts []string
	if verr.code != "" {
		parts = append(parts, verr.code)
	}
	rep := verr.report
	if verr.hasReport {
		if rep.Before > 0 || rep.Reattached > 0 || rep.Finished > 0 || verr.code == "count_mismatch" {
			parts = append(parts, fmt.Sprintf("before=%d reattached=%d finished=%d", rep.Before, rep.Reattached, rep.Finished))
		}
		if len(rep.Missing) > 0 {
			parts = append(parts, fmt.Sprintf("missing=%d", len(rep.Missing)))
		}
		if len(rep.Unexpected) > 0 {
			parts = append(parts, fmt.Sprintf("unexpected=%d", len(rep.Unexpected)))
		}
		if rep.Cause != "" {
			parts = append(parts, strings.TrimRight(strings.TrimSpace(rep.Cause), ".;"))
		}
	}
	if len(parts) == 0 {
		return "handover verification failed"
	}
	return strings.Join(parts, ", ")
}

func legacyConfirmTimeoutError(info proto.NodeInfo, online bool, record *nodeDeployRecord, commitPeer, peer *rpc.Peer, preVersion string, lastConfirmErr error) error {
	if record == nil || record.Target == "" {
		return i18n.Err("devices-deploy.not_confirmed")
	}
	peerDead := peer == nil
	if peer != nil {
		select {
		case <-peer.Done():
			peerDead = true
		default:
		}
	}
	var reason error
	if !online || peerDead {
		reason = i18n.Err("devices-deploy.not_confirmed_offline")
	} else if problem := legacyReplacementProblem(info, record, commitPeer, peer, preVersion); problem != nil {
		reason = problem
	} else if lastConfirmErr != nil {
		reason = i18n.Err("devices-deploy.not_confirmed_confirm_failed", i18n.Args{"err": lastConfirmErr.Error()})
	}
	if reason == nil {
		return i18n.Err("devices-deploy.not_confirmed")
	}
	return i18n.Err("devices-deploy.not_confirmed_why", i18n.Args{"why": reason})
}
