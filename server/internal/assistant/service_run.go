package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/db"
)

// Run runs what the assistant does on its own until ctx ends: the scheduled tasks, closing finished tasks' agents, the
// knowledge base.
func (s *Service) Run(ctx context.Context) {
	runCtx := ctx
	s.running.Store(&runCtx)
	// Everything below is the assistant's own work, not a request: it borrows from the background pool, so a stuck
	// loop cannot take the connections requests need (#18578). s.running stays unmarked for the work requests start.
	ctx = db.Background(ctx)
	s.runModuleJobs(ctx)
	go s.a2aLoop(ctx)
	go s.externalInboxLoop(ctx)
	go s.resourceLoop(ctx)
	go s.transcriptionReadyLoop(ctx)
	go s.healthReminders(ctx)
	recoverCtx, cancel := context.WithTimeout(ctx, taskFailTimeout)
	if err := s.recoverTaskStarts(recoverCtx, s.tasks.recoverBefore); err != nil {
		s.logf("recover interrupted task starts: %v", err)
	}
	s.recoverSendsOut(recoverCtx) // sends of more for accepted tasks the manager before this one left out (tasks_sends_out.go)
	s.recoverManagerApprovalJournals()
	s.recoverIdleArchiveAudit(recoverCtx)
	s.recoverHeldTodoWork(recoverCtx)
	cancel()
	s.fleet.mcpOps.Start(ctx, mcpdedup.StoreOf(s.store()), s.logf)
	if !s.schedule().RestoreDelayedWaits(ctx) {
		go s.schedule().DelayedWaitsRecoveryLoop(ctx) // usage-limit retries, pending dispatches and task receipt rechecks left by the previous manager
	}
	go s.failedStartBatchRecoveryLoop(ctx) // deferred leader failures, including when every failed to-do is closed
	go s.taskCloseLoop(ctx)                // the agents of finished tasks (tasks_close.go)
	go s.projectReviewLoop(ctx)            // owner input and task events to the configured review session (project_review.go)
	go s.runSuperviseLoop(ctx)             // immediate startup sweep, then periodic superviseLoop (supervise_signals.go)
	go s.autopullIdleDirectionsLoop(ctx)   // opt-in model_led idle direction autopull (orchestration_autopull.go)
	go s.runWorkLoop(ctx)                  // immediate startup sweep, then periodic workLoop (agents_work_tick.go)
	go s.clubAgentRunLoop(ctx)             // personal Agent runs followed on to-dos (club_agent_runs.go)
	go s.replyLoop(ctx)                    // questions the user looked at and left unanswered (agents_reply.go)
	go s.nudgeLoop(ctx)                    // the Lark bot's cards left unanswered (the lark module's nudge.go)
	go s.sourceReportLoop(ctx)             // the reports back to where a todo was asked (todo_source.go)
	s.startTodoReminders(ctx)              // the shared reminder loop (todo_plan.go)
	go s.urgentLoop(ctx)                   // urgent calls' retries and reminders (urgent_call_loop.go)
	go s.attentionLoop(ctx)                // the attention mode's end (attention.go)
	go s.channelLoop(ctx)                  // the channels' runs that lost their watcher (channels.go)
	go s.memoryDreamLoop(ctx)              // consolidating assistant memory, off by default
	go s.mainAutoRotateLoop(ctx)           // archiving idle main chats with a summary handoff, off by default
	go s.autoFreshSegmentLoop(ctx)         // opt-in idle fresh_segment rotation keeping logical IDs, off by default
	go s.memoryMergeLoop(ctx)              // telling the user what the node merged into the one memory (memory_merge.go)
	go s.viewsComp().ViewActionLoop(ctx)   // durable card reply outbox
	go s.viewsComp().PagesLoop(ctx)        // the taps on pages and the pages' upkeep (views/pages_actions.go)
	go s.rulebookViewLoop(ctx)             // the managed rulebooks' copies on computers (rulebook_materialize.go)
	go s.acceptLoop(ctx)                   // "Please verify" cards that did not go out, and reminders each morning (acceptance.go)
	go s.admissionQueueLoop(ctx)           // plan tasks the admission gate parked: timed retries until they start or time out (task_queue.go)
	go s.placementFallbackLoop(ctx)        // plan tasks waiting for automatic machine placement (placement_queue.go)
	// The leaders' tasks that got stuck (leader_reports.go).
	go s.leaderReportsLoop(ctx)
	go s.models().UpkeepLoop(ctx) // launchers' health, reference prices (models)
	go s.repoMirrorSyncLoop(ctx)  // opt-in low-frequency managed bare repository mirrors (repo_mirrors.go)
	go s.instructionsLoop(ctx)    // the CLAUDE.md on the assistant's machine (start.go)
	go s.searchLoop(ctx)          // the chat search index (search_index.go)
	go s.historyLoop(ctx)         // durable assistant history, on by default
	go s.machineHandoffsLoop(ctx)
	go s.interactiveTurnsLoop(ctx) // accepted app starts and Inbox handoffs
	go s.undeliveredLoop(ctx)      // the owner's messages that could not go in (undelivered.go)
	go s.captureLoop(ctx)          // sorting and filing quick captures (capture_sort.go)
	go s.healthTellLoop(ctx)
	go s.schedule().FailureNoticeLoop(ctx) // retrying scheduled failure/recovery notices (schedule_failure_notices.go)
	go s.schedule().WakeOnLoop(ctx)        // follow-ups that wait for a reply in a chat (schedule_wake_on.go)
	go s.commandGate.Run(ctx)
	s.kernel.StartLoops(ctx) // the loops the modules registered through the kernel (kernel/seam: the knowledge base's)
	s.schedule().ScheduleLoop(ctx)
	s.todoViewsStop() // the To-dos view's timers (todo_view_push.go)
	s.stopIdleArchiveAuditRetry()
	s.drainInflight(s.shutdownDrainBudget())
}

// runSuperviseLoop executes one catch-up sweep immediately on startup so a newly promoted slot does not wait a full
// superviseTick (30 s) before checking pending signals, parked watches, and held relays, then enters superviseLoop.
func (s *Service) runSuperviseLoop(ctx context.Context) {
	s.turnOf(ctx, "")
	if ctx.Err() == nil && !s.hello(ctx).Assistant.Standby {
		now := time.Now()
		s.pruneExpiredAgentSendWaits(now)
		s.sweepAgentSendReplyWaits(now)
		s.rehomeLeaderlessWorkers(ctx)
		s.handOverFormerMainTasks(ctx)
		s.backgroundStranded(ctx)
		s.superviseWatch(ctx, now)
		s.drainHeldRelays(ctx, now)
	}
	s.superviseLoop(ctx)
}

// runWorkLoop runs one catch-up tick immediately on startup when active before entering the periodic workLoop.
func (s *Service) runWorkLoop(ctx context.Context) {
	if ctx.Err() == nil && !s.hello(ctx).Assistant.Standby {
		s.checkToolLoops(ctx)
		if s.workActive(ctx) {
			s.workTick(ctx, time.Now())
		}
	}
	s.workLoop(ctx)
}
