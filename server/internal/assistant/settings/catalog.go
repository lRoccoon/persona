package settings

import (
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

const PromptWorkerSlimKey = "assistant.prompt_worker_slim"

// ManagerEntry gives a manager setting its catalog description. The owner binds the key to the supported actions.
func ManagerEntry(key string, actions []string) assistantwire.Setting {
	entry, ok := managerCatalog()[key]
	if !ok {
		panic(fmt.Sprintf("no settings catalog entry for %q", key))
	}
	entry.Key, entry.Actions = key, actions
	return entry
}

var managerCatalog = sync.OnceValue(func() map[string]assistantwire.Setting {
	return map[string]assistantwire.Setting{
		"assistant.outbound_privacy": {
			Title: "Outbound privacy screening",
			About: "how Persona checks content before using an existing external send authorization",
			Value: `"rules_only", "model_only" or "rules_and_model" (default)`,
		},
		"assistant.outbound_identity": {
			Title: "Outward-message identity",
			About: "default Lark message sender; bot preserves existing behavior; changing it never broadens a standing message grant",
			Value: `"bot" or "user"; only supported identity-aware transports use this setting`,
		},
		"modules": {
			Title: "Built-in modules",
			About: "built-in feature modules switched off, and the opt-in ones switched on; a change applies when the manager next starts, not to the running process",
			Value: `{"disabled": ["<module id>", …], "enabled": ["<opt-in module id>", …]}; null or empty lists restore the default: every compiled-in module but the opt-in ones (execution-pools)`,
		},
		"assistant.standing_authorizations": {
			Title: "Standing authorizations",
			About: "user-confirmed computer/directory actions or exact outward-message scopes; only the main conversation may set them, and every change requires the user’s own permission approval",
			Value: "{revision, authorizations: [{id?, machine_id, directory, actions, conditions, quote, source, reversible, messages?}]}; messages: {channel: larkcli, target: exact oc_ chat or empty for all chats, scenario: inbox_reply or assistant_message, identity: bot or user}; message grants require actions [send], reversible true, empty conditions/computer/directory. Get first; retain existing entries unchanged or remove them; omit id for new grants; granted_at is set by the server",
		},
		"assistant.notes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_notes"),
			About: "what Persona knows about the user (" + i18n.T(i18n.Default, "assistant-settings_tool.label_notes_path") + "), Markdown appended to the assistant's instructions; new conversations read it",
			Value: "a string (Markdown; the whole text)",
		},
		"assistant.prompt_runtime_slim": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_runtime_slim"),
			About: "off by default; enable shorter Assistant instructions tailored to the active runtime. Applies when the conversation loads its instructions again",
			Value: "true or false",
		},
		"assistant.conversation_topics_context": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_conversation_topics_context"),
			About: "off by default; when on, each turn's context and compaction recovery list the conversation's open topics. " +
				"The topics bar and topic organization work either way. Applies from the next turn",
			Value: "true or false",
		},
		"assistant.main_tasks_quiet": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_main_tasks_quiet"),
			About: "on (the default): tasks the main conversation opens (task_plan, agent_start) send no pushes, stay off the Live Activity and " +
				"task badges, and the main conversation is told when one is done, waits for the user or fails instead; off: they notify like any agent. " +
				"Applies to tasks opened from now on",
			Value: "true or false",
		},
		"assistant.approval_mirror_main": {
			Title: "Show approvals in the main chat",
			About: "on (the default): a non-private approval for a change in another Assistant conversation also appears in the main conversation; " +
				"read-only requests stay in their original conversation, and answering either copy of a routed request resolves the same request. Off applies to new cards. Agent, private and health conversations are unchanged",
			Value: "true or false",
		},
		"assistant.approval_plain_explain": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_approval_plain_explain"),
			About: "Off by default. When on, the Sorting model receives the tool name and arguments of hard-to-summarize Web approvals to explain their effects.",
			Value: "true or false",
		},
		PromptWorkerSlimKey: {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_worker_slim"),
			About: "Off by default. When on, newly started task workers receive shorter instructions tailored to their assignment.",
			Value: "true or false",
		},
		"assistant.start_requested_tasks": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_start_requested_tasks"),
			About: "on (the default): task_plan tasks marked user_requested (the user asked for that very task in this turn) start at once " +
				"instead of waiting for " + i18n.T(i18n.Default, "assistant-settings_tool.label_plan_start") + " on the plan card; off: only read-only tasks and remembered kinds start without asking",
			Value: "true or false",
		},
		"assistant.supervised_tasks_quiet_unread": {
			Title: "Keep supervised task sessions out of Unread",
			About: "off (the default): supervised task sessions (agent_start / task_plan) appear in Unread as usual. " +
				"on: treat assistant/leader-dispatched supervised task sessions as digested by their supervisor so they stay out of Unread and finished-turn pushes unless escalated (needs_you) or replied to directly by the owner",
			Value: "true or false",
		},
		"assistant.idle_auto_compact": {
			Title: "Compact idle conversations",
			About: "on (the default): compact an idle conversation when the idle time and context size thresholds are both reached. " +
				"Antigravity assistant chats (the main chat and leader chats among them) follow it and the two settings below too",
			Value: "true or false",
		},
		"assistant.idle_auto_compact_minutes": {
			Title: "Idle time before compaction",
			About: "minimum idle time before automatic compaction; 30 minutes by default",
			Value: "a whole number from 1 to 1440",
		},
		"assistant.idle_auto_compact_tokens": {
			Title: "Context size before compaction",
			About: "minimum context size before idle automatic compaction; 300000 tokens by default. Once saved, it is also the size " +
				"at which the main chat is compacted before its idle process is let go (assistant.idle_release_minutes), " +
				"whatever assistant.idle_auto_compact says; never saved, that compaction stays at 75% of the conversation's window. " +
				"Does not control post-turn main-chat auto-compaction (use assistant.main_auto_compact_tokens instead)",
			Value: "a whole number from 10000 to 10000000",
		},
		"assistant.main_auto_compact_tokens": {
			Title: "Post-turn compaction threshold for the main chat",
			About: "0 (the default): post-turn auto-compaction of the main chat triggers at 75% of the effective compaction window " +
				"(the smaller of context_window and assistant.main_compact_window, or context_window when main_compact_window is 0). " +
				"Set a token count to override that threshold explicitly, or 0 to restore the 75% default. " +
				"Independent of assistant.idle_auto_compact_tokens, which governs idle-time and pre-release compaction",
			Value: "0 (default 75% of effective window), or a whole number from 10000 to 10000000",
		},
		"assistant.agy_idle_auto_compact": {
			Title: "Compact idle Antigravity sessions",
			About: "on (the default): proactively compact Persona-managed Antigravity sessions once both their idle time and context size thresholds are reached. " +
				"Task agents use assistant.agy_idle_auto_compact_minutes and _tokens. Antigravity assistant chats (including the main chat and leader chats) " +
				"use assistant.idle_auto_compact, assistant.idle_auto_compact_minutes and _tokens, like other main chats. Off stops both",
			Value: "true or false",
		},
		"assistant.agy_idle_auto_compact_minutes": {
			Title: "Antigravity task agent idle time before compaction",
			About: "An Antigravity task agent must be idle for at least this long before automatic compaction. The default is 10 minutes. " +
				"Antigravity assistant chats use assistant.idle_auto_compact_minutes instead",
			Value: "a whole number from 1 to 1440",
		},
		"assistant.agy_idle_auto_compact_tokens": {
			Title: "Antigravity task agent context size before compaction",
			About: "An Antigravity task agent needs at least this much context before automatic compaction. The default is 200,000 tokens. " +
				"Antigravity assistant chats use assistant.idle_auto_compact_tokens instead",
			Value: "a whole number from 10000 to 10000000",
		},
		"assistant.idle_release_minutes": {
			Title: "Main chat stays loaded when idle",
			About: "how long the main chat's process stays loaded after its last activity before it is let go (it resumes on the " +
				"next message); 20 minutes by default. Just before, it is compacted when its context is large (assistant.idle_auto_compact_tokens " +
				"once saved). Kept below an hour so that compaction still reads the prompt cache. Applies from the main chat's next message",
			Value: "a whole number of minutes from 5 to 55",
		},
		"assistant.readonly_mode": {
			Title: "Read-only task protection",
			About: "sandbox (the default) keeps current runtime protection: Codex uses a read-only sandbox, while Claude uses " +
				"bypassPermissions and a first-message read-only instruction. prompt keeps the instruction without forcing plan " +
				"mode or a read-only sandbox; normal launcher permissions still apply. Instructions are not a security boundary. " +
				"Applies to new task starts and retries, not running agents. Switch back to sandbox to restore the default",
			Value: "sandbox or prompt",
		},
		"assistant.orchestration_policy": {
			Title: "Task orchestration policy",
			About: "guided (the default) keeps step-by-step workflow instructions and strict ceremony checks. " +
				"model_led keeps all safety, ownership, delivery-gate, and anti-runaway guardrails while replacing " +
				"tactical workflow scripts with concise principles, softening non-safety ceremony refusals into advisories, " +
				"and surfacing unstarted backlog after task closeout. When switching to model_led, read assistant.model_led_bundle " +
				"to preview recommended companion settings and bound project directories for tasks.trust, then submit the owner's " +
				"chosen subset in one atomic changes batch card. Switch back to guided to restore the default",
			Value: "guided or model_led",
		},
		ModelLedBundleKey: {
			Title: "Model-led recommended enablement bundle",
			About: "read-only preview of recommended companion settings (agent_card_supervision=supervised, task_lessons=true, " +
				"auto_supervision_mode=all, autopull_idle_directions=true, supervision_batch_minutes=15) and unbound project " +
				"directories for tasks.trust when switching to or tuning assistant.orchestration_policy=model_led. Already-met " +
				"settings and already-trusted directories are automatically skipped. Submit selected changes via persona_settings " +
				"changes (action=\"batch\") so the owner confirms them on one atomic approval card",
			Value: "read-only (action=\"get\")",
		},
		"assistant.max_rework_rounds": {
			Title: "Maximum rework rounds",
			About: "how many consecutive stalled or low-ROI rework rounds a task may take before escalating to needs_user, " +
				"and the round at which model_led begins adding rework ROI reminders. 2 by default; always capped at 10 (the " +
				"hard overall rework safety valve). Applies to subsequent task reviews",
			Value: "a whole number from 1 to 10",
		},
		"assistant.autopull_idle_directions": {
			Title: "Idle direction autopull",
			About: "off by default (false). Active only when assistant.orchestration_policy is model_led: periodically scans " +
				"active directions with open capacity and quietly wakes idle direction leaders that have unattended-eligible " +
				"ready to-dos. Skips during usage-limit cooldowns or when execution nodes lack headroom, stays quiet during " +
				"todos_v2_quiet_hours, and never bypasses P0 owner-approval gates",
			Value: "true or false",
		},
		"assistant.autopull_replenish_idle_directions": {
			Title: "Idle direction autopull replenishment",
			About: "off by default (false). Active only when assistant.orchestration_policy is model_led, " +
				"auto_supervision_mode is all, and assistant.autopull_idle_directions is true: quietly wakes " +
				"idle repo-bound direction leaders with zero active agents and zero unattended-eligible ready to-dos " +
				"(at most once per 24h per direction, with exponential quality backoff) to run a read-only repo scan " +
				"and create 2-3 strictly internal ready engineering to-dos. Never triggers for non-repo directions, " +
				"stays quiet during todos_v2_quiet_hours, and never permits outbound messages, production releases, " +
				"spending, or P0 approval bypass",
			Value: "true or false",
		},
		"assistant.task_workspace_preference": {
			Title: "Task workspace preference",
			About: "prefer-existing (default) reuses a free task directory. prefer-new isolates writable Git tasks. Read-only tasks use their original directory. Busy Git directories use a new workspace. Explicit choices take precedence. New workspaces follow naming rules on supported computers",
			Value: "prefer-existing or prefer-new",
		},
		"assistant.recording_audio_days": {
			Title: "Keep recording audio",
			About: "how many days recording audio is kept: the phone and watch delete their local recordings (audio and their " +
				"copy of the text) older than this; the hub keeps no meeting audio past its minutes. 14 by default. " +
				"The text in the knowledge base follows assistant.recording_text_days",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.recording_text_days": {
			Title: "Keep recording text",
			About: "how many days a recording's text stays in the knowledge base (kind recordings): its transcript, summary and " +
				"live log, whether a phone, a watch or an extension wrote it (meeting notes, imported transcripts). Past it the " +
				"text is deleted; minutes follow assistant.minutes_days. 0 (or forever) keeps it until the user deletes it, " +
				"which is the default",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.recording_days": {
			Title: "Keep recording audio (old name)",
			About: "old name of assistant.recording_audio_days, kept for compatibility: reads and sets the same value",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.minutes_days": {
			Title: "Keep meeting minutes",
			About: "how many days a meeting recording's minutes stay in the knowledge base. Past a finite " +
				"assistant.recording_text_days its transcript, summary and live log are deleted and only the minutes (and the " +
				"recording's metadata) stay, still searchable and readable with kb_get, until this many days after the meeting; " +
				"then the rest goes too. Never fewer than assistant.recording_text_days (forever while the text is kept " +
				"forever). 0 (or forever) keeps minutes until the user deletes them, which is the default",
			Value: "0 or forever, or a whole number of days, 1–3650",
		},
		"assistant.kb_topics": {
			Title: "Organize knowledge points by topic",
			About: "on (the default): the knowledge base pulls durable knowledge (concepts, decisions, practices, pitfalls, facts, open " +
				"questions) out of the projects' timelines and the chats' summaries and files it by topic (kind topics), a few model calls " +
				"a round on the knowledge base's model; off: no more calls, the topics already written stay",
			Value: "true or false",
		},
		"assistant.main_background_folded": {
			Title: "Fold background rounds",
			About: "on (the default): in the apps, a main-conversation round the user did not start (another conversation's " +
				"conversation_send / conversation_new message, a scheduled task or follow-up) is one line that opens on request, and " +
				"a scheduled task's prompt is not shown; rounds that asked or told the user something (ask_user, notify_user, a " +
				"task_review verdict card) stay shown. Off: every round is shown in full. Display only: what runs is unchanged",
			Value: "true or false",
		},
		"assistant.fold_routine_relay_replies": {
			Title: "Fold routine relay replies",
			About: "off by default. When background rounds are folded in the main chat, keep routine replies from other conversations in their expandable round and skip their ordinary finished notification. Explicit owner notifications and errors retain their normal behavior.",
			Value: "true or false",
		},
		"assistant.main_compact_window": {
			Title: "Compaction window for the main chat and leader conversations",
			About: "400000 (the default): the main conversation and each leader conversation (a direction's lead, " +
				"assistant.leaders) are compacted at about this many tokens (and sent /compact when idle at 75% of it) instead " +
				"of their model's whole window, when they run on a launcher Persona manages that declares a larger one; fewer " +
				"tokens re-read every turn and rewritten after a long pause, while early details stay in the task ledger and the " +
				"old conversation. 0: the launcher's window, as for every other conversation and Agent. Applies from each one's " +
				"next message while it is idle. On Antigravity every Assistant conversation, not only these, also compacts " +
				"silently between turns at this size",
			Value: "0, or a whole number of tokens, 100000–10000000",
		},
		"assistant.recent_task_chats": {
			Title: "Show scheduled task chats in Recent",
			About: "off (the default): the sidebar's Recent in the apps leaves out the chats a scheduled task or the background " +
				"supervisor started (they stay in All chats and under Scheduled Tasks); on: Recent lists them by last activity with " +
				"the user's other chats, within its usual count. One value for all of the user's devices. Display only: what runs " +
				"is unchanged",
			Value: "true or false",
		},
		"assistant.meeting_attendance_default": {
			Title: "Persona in recorded meetings",
			About: "the role a meeting recording on the phone pre-selects (the user can still change it when it starts): off (the " +
				"default) only records and makes minutes afterwards; listener follows the meeting in a session and answers questions " +
				"on the phone's screen; participant also says the answers aloud. Applies to recordings started from now on",
			Value: "off, listener or participant",
		},
		"assistant.meeting_transcription_default": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_meeting_transcription_default"),
			About: prompts.RenderMeetingTranscriptionSetting(),
			Value: "device or hub",
		},
		"assistant.delivery_gate": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_delivery_gate"),
			About: "merged (the default): supervised tasks with linked PR(s) or GitHub issue(s) stay open until the PR is merged " +
				"and linked issue(s) are closed (unless explicitly PR-only/draft-only or outcome cannot). off: close strictly on " +
				"done_when with no delivery gate. live: also require the change to be deployed and live on the running hub " +
				"(equivalent to assistant.done_needs_delivery=true). Applies from the next judgment / review",
			Value: "off, merged or live",
		},
		"assistant.done_needs_delivery": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_done_needs_delivery"),
			About: "legacy boolean alias for assistant.delivery_gate: true sets delivery_gate to live (close only once live and " +
				"checked, and hand the delivery standard to the agent); false sets delivery_gate to off (no delivery gate). " +
				"Prefer assistant.delivery_gate (off / merged / live). Either way the judge never closes a supervised task: delivery " +
				"waits for its supervisor's task_review. Applies from the next judgment / task",
			Value: "true or false",
		},
		"assistant.review_sample_percent": {
			Title: "Share of finished tasks to spot-check",
			About: "100 (the default): the done judge adds no per-criterion check. Below 100 it also checks each done_when criterion " +
				"and the delivery as evidence for review. Passing, failing, sampled and unsampled work all stay open as delivered, " +
				"awaiting their supervisor's task_review; the judge never accepts or closes a task. Applies from the next judgment on",
			Value: "a whole number, 0–100",
		},
		"assistant.leaders": {
			Title: "Leader conversations",
			About: "empty (the default): ordinary conversations use main for supervision. A direction lead supervises the tasks it " +
				"plans or starts, and Agents explicitly assigned to it: ordinary signals, question cards, failed starts, retries, " +
				"task_review and cancellation stay with that lead. Only needs_user escalations go to the main conversation. " +
				"Main supervises its own tasks; explicit agent_transfer assignments persist across manager restarts",
			Value: "the whole list of leader conversation ids (conversations_list), [] for none",
		},
		"assistant.briefing_waits": {
			Title: "Briefing wait rows",
			About: "thresholds for the deterministic per-direction wait rows in morning/evening facts. Defaults come from the existing " +
				"supervision floors: stalled_minutes=20 (superviseStallMin), silent_minutes=120 (superviseSilentMin), " +
				"orphan_minutes=10 (orphanOfflineAfter), card_minutes=3 (superviseNeedsAfter); max_rows=15 bounds only non-owner " +
				"rows per direction, and every owner-wait row is kept. These values do not change supervision notifications",
			Value: "the whole object {stalled_minutes, silent_minutes, orphan_minutes, card_minutes, max_rows}; minutes 1–10080, max_rows 1–100; null restores the defaults",
		},
		"assistant.weekly_review": {
			Title: "Weekly review",
			About: "whether Persona prepares a review of the owner's last seven days on its own each week, on which weekday and at " +
				"what local time, and which sources it may read; a review asked for by hand is prepared either way",
			Value: "the whole object {enabled, weekday 1 (Monday)–7 (Sunday), time \"HH:MM\", sources {todos, assistant}}; null restores the defaults (off, Friday 17:00, every source)",
		},
		"assistant.progress_away_hours": {
			Title: "Summary when I come back",
			About: "after how many hours away Persona sums up, when you come back, what became of your messages and tasks (Task Workspace)",
			Value: "hours: 0 (off) or 0.5–24; null restores the default, 2",
		},
		modapi.OwnerWordsTriageEnabledKey: {
			Title: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_title"),
			About: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_about"),
			Value: i18n.T(i18n.En, "assistant-settings_tool.owner_words_triage_value"),
		},
		"assistant.interject_background": {
			Title: "Follow-up messages while replying",
			About: "false (the default, Queue): a message the user sends while the assistant is still replying waits in queue on runtimes " +
				"(such as Antigravity) or until the foreground command or subagent ends in a Claude conversation; true (Send immediately): " +
				"follow-ups steer into the active turn at once on Antigravity (falling back to queue if options changed or an approval is open), " +
				"and on Claude Code 2.1.139 or later move foreground work to the background (it keeps running and reports when done) so " +
				"the message is answered at once. " +
				"Either way, a message the user sends into a round they did not start (supervision, a scheduled task or follow-up, another " +
				"conversation's message, a task's notice) preempts that round at once. " +
				"Applies from the next message",
			Value: "true or false",
		},
		"assistant.claude_interactive": {
			Title: "Run Claude chats in interactive Claude Code",
			About: "off (the default): Claude assistant conversations run Claude Code in print mode (claude -p), as always. on: they run " +
				"the real interactive Claude Code in a private terminal on their computer instead, with the same instructions, tools, " +
				"permission mode and settings. Why: people report that on a Claude subscription print mode uses the 5-hour limit faster " +
				"than interactive use (Anthropic does not document this). Risk: Persona then drives a program made for a person, which " +
				"Anthropic may treat as a different kind of use than it is; an account restriction is possible. Changes: replies show " +
				"a block at a time instead of word by word; images reach Claude as files it reads; cancelling a queued message or Send " +
				"now is not available. Needs tmux on that computer; when the interactive start fails the conversation runs in print mode " +
				"and says why (Settings › Assistant › Runs on), trying again 10 minutes later. Applies to each conversation's next " +
				"start; a running idle one restarts with its next message",
			Value: "true or false",
		},
		"assistant.load_all_tools": {
			Title: "Load every Persona tool up front",
			About: "off (the default): only the Persona tools conversations use often are sent in full with every request; the " +
				"others are listed by name and loaded with ToolSearch when needed, which keeps every request smaller. on: every " +
				"Persona tool is sent in full with every request, as before. Applies at once: running conversations are sent their " +
				"new tool list and new ones start with it (a conversation on a computer whose Persona is older than tool refresh " +
				"keeps its tools until its process restarts)",
			Value: "true or false",
		},
		"assistant.tool_folding": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding"),
			About: "off (the default): the manager marks tools with the established core/leader loading rule and the tool reply is " +
				"unchanged. on (ST1, staged rollout): the manager decides per conversation scene with the shared toolfold policy " +
				"(a small fixed core set per scene; coding Agents are marked too) and marks the reply with folding; the protocol " +
				"meta-tools (persona_tools_search / persona_tool_call) and the personad mcp advertisement ship in the following " +
				"stage. assistant.load_all_tools=true still forces every tool direct. Applies at once: running conversations are " +
				"sent their new tool list",
			Value: "true or false",
		},
		"assistant.tool_folding_sensitive": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_tool_folding_sensitive"),
			About: "exclude (the default): high-sensitivity S2 tools (privileged execution, credential stores, network operations, " +
				"desktop/device control, endpoint probing; an exact reviewed table, never name heuristics) are excluded by default " +
				"from unrelated scenes' tool lists, search and calls once the ST4 visibility wiring lands; Main and Leader fold " +
				"them but keep them discoverable, and an explicit allowlist can reopen a tool. fold: S2 tools are only folded behind " +
				"the discovery meta-tools. Orthogonal to assistant.tool_folding so it can be rolled back independently. ST1 stores " +
				"and validates the value only",
			Value: "exclude or fold (default exclude)",
		},
		"assistant.agent_tasks": {
			Title: "Every Agent Persona starts is a supervised task",
			About: "off (the default): assistant-dispatched task_plan, agent_start and agent_send task work is still supervised by its planning lead or main. " +
				"on: manually linked user to-dos and reporting-Agent compatibility are supervised too; an Agent opened by hand on the Agents " +
				"page is not adopted merely because it did work. Agents started by hand in a terminal are left alone. Costs model calls " +
				"(the done judge, supervision turns). Applies from the next start, turn end and report",
			Value: "true or false",
		},
		"assistant.task_lessons": {
			Title: "Learn from finished tasks",
			About: "off (the default): nothing is learned from accepted tasks. on: when the supervisor accepts a task that needed " +
				"corrections (a rework round, a criterion not met, the user's answer to one of its questions, a scope change, far " +
				"more time than estimated), a background model (Information processing) writes up to three lessons for the task's " +
				"project (a mistake that came back, background the user had to add, a step that wasted time, a better way to work), " +
				"and every new Agent of that project gets the most repeated ones before its first prompt. A smooth task makes no " +
				"model call. The user sees, edits and deletes the lessons on the project's page in Knowledge; a deleted one is not " +
				"learned again. Applies from the next acceptance and the next new Agent",
			Value: "true or false",
		},
		"assistant.memory_dreaming": {
			Title: "Consolidate preferences into memory",
			About: "off (the default, or follows manager.json's assistant.memory_dreaming until changed here): nothing runs in the background. " +
				"on: while the main chat on a personal computer is idle, a background pass (at most once a day, using the Information processing model) " +
				"summarizes durable preferences and explicit corrections from recent user messages into an editable dreaming.md note in Memory, " +
				"excluding Health, other chats, tool output, and automated messages. Turning off stops future passes while keeping existing notes. " +
				"Applies from the next idle check",
			Value: "true or false",
		},
		"assistant.close_ended_terminals": {
			Title: "Close an Agent's terminal when it ends",
			About: "off (the default): an Agent's terminal tab stays open after it stops, with the shell it ran in, until the user " +
				"closes it. on: when an Agent Persona started ends, Persona closes the tab it opened for it, the way Archive and " +
				"close does: when its task is done or cancelled (an idle Agent), when it is stopped for being idle (idle_close_hours), " +
				"and when it quits by itself or is told to (/exit). " +
				"Never closed: a busy Agent (working, waiting for an answer, background work, subagents or workflows running, a " +
				"/loop, queued messages, a server it runs), one the user stopped with Stop, and " +
				"terminals Persona did not open. The conversation is kept and can be resumed in a new tab. Applies from the next " +
				"Agent that ends",
			Value: "true or false",
		},
		"assistant.agent_card_supervision": {
			Title: "Which Agents go to a supervisor first",
			About: "controls which ordinary Agents' questions, tool permissions, plans and terminal dialogs go to a supervising " +
				"conversation first before reaching the user. main_only (the default): only ordinary Agents on an open supervised " +
				"to-do originated by Persona's main conversation go to a supervisor first; manual standalone Agents and Agents " +
				"started by other conversations go straight to the user. supervised: any ordinary Agent on an open supervised " +
				"to-do (main, direction leads, live side conversations) goes to its supervisor first; standalone Agents go " +
				"straight to the user. all: every ordinary Agent goes to a supervisor first (supervised tasks via their " +
				"supervisor, standalone Agents' ordinary permissions/questions via the main conversation). off: no ordinary " +
				"Agent goes to a supervisor first (every ordinary Agent's card goes straight to the user; also skips question " +
				"delegation). Narrowing the scope hands over cards a supervisor is currently holding outside the new scope. " +
				"Unchanged in every scope: the assistant's own conversations' internal cards keep their reviewer, and owner-only " +
				"cards always reach the user. Applies from the next card",
			Value: "off, main_only, supervised or all",
		},
		"assistant.agent_cards_to_owner": {
			Title: "Agents' cards come straight to me",
			About: "older on/off form of assistant.agent_card_supervision: reads true only when the scope is off; true sets the " +
				"scope to off (every ordinary Agent's card goes straight to the user, releasing held cards), false sets it to " +
				"main_only (the default). Prefer assistant.agent_card_supervision (off / main_only / supervised / all). " +
				"Applies from the next card",
			Value: "true or false",
		},
		"assistant.inbox_signals": {
			Title: "Tell a task's supervisor about new Inbox messages on it",
			About: "off (the default): an Inbox message the AI twin's judge links to a task only reaches the twin's handling chat " +
				"(and a message card once it drafts a reply). on: new messages from other people linked to a supervised task also " +
				"reach the task's supervisor (its leader conversation, else the main conversation) as an inbox entry of the next " +
				"supervision message, several collapsed into one per task with their count. Needs the Inbox AI twin, which makes the " +
				"link; Persona's own sends, bot chats and tasks waiting for the user's decision never raise one. Costs supervisor " +
				"turns. Applies from the next new message",
			Value: "true or false",
		},
		"assistant.auto_supervision_mode": {
			Title: "Automatic supervision messages",
			About: "all (the default): the assistant sends every follow-up message about supervised tasks on its own (they wake the " +
				"main conversation, a leader or the background supervisor, and each costs a model turn). outcomes: only the one-shot " +
				"ones a supervisor has to act on, when a task finishes for review, stops unfinished, fails, its Agent reports done, " +
				"blocked or a question, or a decision or the user's attention is needed; the routine checks while a task runs " +
				"(stalled, no progress, estimates, review nudges, schedule checks, the parked summary, PR and Inbox side signals) " +
				"are dropped, and those still waiting are withdrawn once. off: it sends none, queues none and schedules none, and " +
				"what was waiting is withdrawn once. Not affected: the task ledger and states, the user's own questions and " +
				"task_review, approval and permission cards, and the safety checks. A wider mode takes only what happens " +
				"afterwards. Applies at once",
			Value: "all, outcomes or off",
		},
		"assistant.supervision_triage": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_supervision_triage"),
			About: "off (the default) sends eligible routine reminders through ordinary delivery. on asks the Sorting model " +
				"whether each eligible reminder should wake the supervisor or wait for the morning and evening briefings. " +
				"Applies to new decisions as soon as the owner approves the change",
			Value: "true or false",
		},
		"assistant.prompt_context_dedup": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_prompt_context_dedup"),
			About: "off by default. On groups follow-up signals for the same task and skips repeating About Me notes when recovering after compaction",
			Value: "true or false",
		},
		"assistant.auto_supervision_messages": {
			Title: "Automatic supervision messages",
			About: "older on/off form of assistant.auto_supervision_mode: reads true unless the mode is off; true sets the mode " +
				"to all, false to off (withdrawing what was waiting once). Prefer assistant.auto_supervision_mode (all / outcomes / " +
				"off). Applies at once",
			Value: "true or false",
		},
		"inbox.todo_forward.enabled": {
			Title: "Auto-forward PR/Issue Inbox events to the bound to-do's Agent",
			About: "off (the default): Inbox ingestion performs zero automatic forwards to task Agents. on: incoming Inbox items " +
				"with an exact canonical GitHub PR or Issue URL bound to an open to-do's pr_url or todo_repositories are " +
				"deterministically forwarded (zero LLM calls) to that to-do's latest bound Agent (direct send if idle, queued if " +
				"working, resumed on non-user stops), wrapped in an untrusted-content envelope with self-author suppression and " +
				"idempotent deduplication; unavailable Agents fall back to the supervising conversation. Applies from the next " +
				"Inbox round",
			Value: "true or false",
		},
		"assistant.pr_events_route_to_agent": {
			Title: "Route PR events directly to the bound to-do Agent",
			About: "off (the default): pr_status keeps existing supervision behavior unchanged. on: new PR merge conflicts, current-head " +
				"CI failures, and current-head changes_requested or actionable review events on an open to-do route deterministically " +
				"to its bound Agent (direct send when idle, queued behind the current turn when working, or non-user resume when stopped), " +
				"deduplicated per event, with fallback to the supervisor wake path when no usable Agent is available",
			Value: "true or false",
		},
		"assistant.main_supervises_own_tasks": {
			Title: "The main chat supervises its own tasks",
			About: "compatibility only, whether off (the default) or on: the main conversation supervises every new task no leader " +
				"supervises and receives its supervision messages. The main conversation still hears of failed starts with no current " +
				"leader and of what an already configured background conversation hands to the user; that background only finishes its " +
				"previously assigned supervision notices, and no background conversation is created or selected for new work. Changing " +
				"the setting does not move existing notices or stop tasks",
			Value: "true or false",
		},
		"assistant.supervision_batch_minutes": {
			Title: "Routine supervision batching per recipient",
			About: "0 (the default) keeps the existing supervision gather and shared spacing. A nonzero interval batches routine signals independently for each final recipient conversation, anchored at that recipient's first routine signal. needs_you, ask, escalated, decide, decision_reply, park_decided, owner_cannot_answer, recheck, undecidable and failed bypass the batch after the existing 15-second gather; any one of them releases that recipient's whole digest. Due batches still use the recipient's existing busy queue",
			Value: "a whole number from 0 to 1440 minutes",
		},
		"assistant.question_timeout_minutes": {
			Title: "Agents go on when nobody answers a question",
			About: "0 (the default): an Agent's question waits until someone answers it, as before. A number of minutes: an " +
				"Agent's question (Claude Code's AskUserQuestion, Codex's request_user_input) that nobody has answered after that " +
				"long, or one minute before its card would go back to the terminal when that comes first, is answered for the " +
				"user: nobody answered, do not wait, go on with your best judgment and state the assumption you made. The card " +
				"closes as answered by the timeout, never as the user's answer or decision. Never applies to tool approvals, plans, " +
				"terminal dialogs, forms or passwords, the assistant's own questions, a question in a turn the user started, " +
				"or one of the user's six decisions (escalated to them, or classified so). Costs the Agent's turn going on. " +
				"Applies from the next check (every 30 seconds), to questions already waiting too",
			Value: "a whole number from 0 to 1440 minutes",
		},
		"assistant.background_supervisor_keeps_context": {
			Title: "The background supervisor keeps every round in context",
			About: "off (the default): each round of the background supervisor starts from its first turn, in the same conversation: " +
				"it reads its start brief and that round's supervision message, with only the tools supervision uses; what " +
				"earlier rounds settled is on the tasks (brief, scope changes, decisions, the last review). on: from the next " +
				"round, one long conversation again that keeps each later round in context, with all of the assistant's tools, " +
				"as before (rounds already run from the first " +
				"turn stay on their own branches, out of that context). Applies from the next round (one already running " +
				"finishes as it is)",
			Value: "true or false",
		},
		"assistant.main_handoff_skips_background": {
			Title: "A new main chat carries over only my own conversation",
			About: "off (the default): a new main conversation (New main chat, or the idle rotation) carries over the old " +
				"one's summary and its recent messages, whoever started each round. on: the recent messages it carries over " +
				"are only the owner's own exchanges; the rounds the owner did not start (supervision, other conversations' " +
				"messages, patrols, follow-ups, task notices) are left out, so the next conversation starts lighter. The " +
				"summary is carried over either way, and nothing is deleted. Applies from the next new main conversation",
			Value: "true or false",
		},
		"assistant.chat_reply_relay": {
			Title: "Tell chats where it wrote as me about new replies",
			About: "off (the default): nothing is passed on. on: after a conversation wrote into a Lark chat as the user, other " +
				"people's new messages in that chat are told to that conversation (once, at most every 10 minutes per chat), until " +
				"the owner personally speaks in that chat or mutes the chat via assistant.chat_reply_relay_muted_chats. Turning it off drops those still waiting in a conversation's queue",
			Value: "true or false",
		},
		"assistant.launcher": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_launcher"),
			About: "which launcher (model) new Persona conversations start with by default",
			Value: "a launcher name from this setting's get",
		},
		"assistant.limit_fallbacks": {
			Title: "Backup launchers for a usage limit",
			About: "[] (the default): a conversation a subscription's usage limit stops waits for the reset, and the main chat, the " +
				"leaders and the background supervisor are continued a minute after it, as before. A list of the assistant's " +
				"launchers, first choice first: when the limit stops the main chat, a leader, the background supervisor or a " +
				"side chat answering the owner, and it resets 10 minutes or more later, the conversation moves to the first " +
				"listed launcher it is not on that is not itself failing (launcher health) and that its role can run on, with " +
				"the usual summary of what went before, and goes on with the work there; a minute after the reset it moves " +
				"back to the launcher it was on, unless someone switched it meanwhile. Coding Agents and spaces are never " +
				"moved; a backup that meets its own limit waits for its reset. Once moved, a conversation keeps the launcher " +
				"and model it was moved to, as after any switch: a later change of the main chat's model setting applies to " +
				"the next new main chat, and the chat's own model menu still changes it",
			Value: "a JSON list of launcher names from this setting's get, at most 8; [] turns it off",
		},
		"assistant.rulebooks": {
			Title: "Managed rulebooks",
			About: "[] (the default): none. A JSON list of managed rulebooks (docs/assistant/rulebooks.md), each {slug, title, " +
				"description, groups, max_lines, max_bytes, snapshot_max_bytes, scope, audience {roles, project, inject_snapshot}, " +
				"writers {roles, app_ui}, header_notice, materialize {enabled, machine_id, target_slug}}: small sets of rules " +
				"kept as type rule entries, curated by an extension granted assistant.entries.write and read by every owner " +
				"conversation with rulebook_read. Roles are main, leader or leader:<slug>; writers.app_ui lets the owner's own " +
				"edits on the extension's screen be stored as theirs. Never a file path",
			Value: "the whole JSON list, at most 16; [] turns them off",
		},
		"assistant.factbooks": {
			Title: "Managed factbooks",
			About: "[] (the default): none. A JSON list of managed factbooks (docs/assistant/factbooks.md), each {slug, title, " +
				"description, scope {executor, machine, project, personal}, extension_self_write, allowed_extensions}: named " +
				"ledger scopes of type fact entries carrying a structured fact part {book, slot, kind, value, qual, vt {f,t,p,b}, " +
				"ch, fp, schema} and the tag factbook:<slug>. An extension granted assistant.entries.write may mirror and withdraw " +
				"a book's facts only when extension_self_write is true and, when allowed_extensions is set, its extension id is " +
				"listed; the hub stamps by with the authenticated extension id and trust agent. The hub stores the mirror only; " +
				"it interprets no fact semantics. Never a file path",
			Value: "the whole JSON list, at most 16; [] turns them off",
		},
		"assistant.machine_fallbacks": {
			Title: "Backup computers when offline",
			About: "[] (the default): automatic cross-machine failover is off; the main chat, direction leaders and default " +
				"scheduled routines stay on their configured computer while it is offline. An ordered list of non-work computer " +
				"IDs, first choice first: when the computer hosting the main chat or an active direction leader stays offline " +
				"longer than assistant.machine_fallback_minutes, Persona moves it to the first listed computer that is online, " +
				"not a work computer, and has a healthy launcher supporting supervision policy, carrying over persisted history " +
				"and summary and draining queued messages. Unbound default scheduled routines also fall back to the first " +
				"eligible online backup computer. Manual conversation changes are never overwritten (epoch fenced)",
			Value: "a JSON list of non-work computer IDs from this setting's get, at most 8; [] turns it off",
		},
		"assistant.machine_fallback_minutes": {
			Title: "Offline minutes before computer failover",
			About: "how many minutes a computer must stay offline before assistant.machine_fallbacks moves the main chat, " +
				"direction leaders or unbound default scheduled routines to a backup computer; 10 minutes by default",
			Value: "a whole number of minutes, 1–1440",
		},
		"model_profiles.bindings": {
			Title: "Model profile purpose and launcher bindings",
			About: "one model profile's purpose bindings and managed-launcher model fields; set atomically patches the named profile at the revision read for its approval card, without applying current settings or changing tiers",
			Value: `{"profile": id from model_profiles_list, "purposes": {purpose id: {provider, model, effort, permission_mode} | null}, "launchers": {launcher name: {model field: string | null}}}; a purpose object replaces that whole binding, null or {} inherits on the next switch; omitted launcher fields stay unchanged, null or "" clears to the launcher default on the next switch (model cannot be cleared)`,
		},
		"model_profiles.tiers": {
			Title: "Agent presets (the model profiles' tiers)",
			About: "the Agent presets: each model profile's named tiers, what agent_start / task_plan's tier and the New Agent " +
				"form's presets run on (launcher, model, effort) and when to use each; get lists every profile's, set adds, " +
				"changes or removes one tier, in every profile unless profiles names some (a switch then keeps it)",
			Value: ModelTiersValue,
		},
		"assistant.admission": {
			Title: "Execution Agent admission gate",
			About: "the lines an execution Agent's start is checked against on every computer: enabled, load_per_core (hard gate skipped on macOS, where load per core stays a selection tie-breaker), min_memory_bytes (defaults to 4 GiB on macOS, 2.5 GiB on a non-macOS hub, 2 GiB elsewhere; explicit overrides always win), " +
				"max_claude_procs, max_swap_percent (and the hub machine's own hub_* lines, per-machine overrides), and the per-direction cap. " +
				"direction_cap_by_direction keys are a supervisor conversation id or a direction's displayed name and win over " +
				"direction_cap_by_project, which wins over direction_cap. The global direction_cap defaults to 0 (unlimited); " +
				"only a positive value limits one direction. launcher_groups (none by default) caps " +
				"running tasks across launchers that share one budget, on every computer: each {name, launchers (exact launcher names), " +
				"cap}, a launcher in one group at most; a task held by a full group stays queued until it has room. " +
				"Get first and send the whole object",
			Value: "the full AdmissionSettings JSON object from get; a nil pointer keeps the code default, direction_cap accepts 0 (unlimited) or a positive cap, every other set line must be positive",
		},
		"assistant.dashboards": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_dashboards"),
			About: "whether conversations may draft dashboards with the page tool (pages the owner keeps in the sidebar with Keep on a preview card); " +
				"off by default; only the owner changes it, in Settings › Assistant",
			Value: "true or false",
		},
		"assistant.todos_v2_auto_seen": {
			Title: "Auto-clear unseen badge on completed tasks (todos_v2)",
			About: "controls whether autonomously completed to-dos auto-clear unseen badges under todos_v2=true: all_autonomous (default), subtasks (part_of children only), or off; no effect when todos_v2 is off",
			Value: "off, subtasks or all_autonomous",
		},
		"assistant.todos_v2_pending_review_sla_hours": {
			Title: "Pending review quiet SLA hours (todos_v2)",
			About: "how many hours pending_review tasks stay quiet in Working under todos_v2=true before escalating to Needs you: 0 (off, immediate Needs you), 12, 24 (default), or 48; no effect when todos_v2 is off",
			Value: "0, 12, 24 or 48",
		},
		"assistant.todos_v2_can_wait_sla_hours": {
			Title: "Can-wait decision aging SLA hours (todos_v2)",
			About: "how many hours non-critical can_wait decisions wait under todos_v2=true before aging into Needs you: 0 (off, never auto-escalate), 24, 48 (default), or 72; no effect when todos_v2 is off",
			Value: "0, 24, 48 or 72",
		},
		"assistant.todos_v2_fold_children": {
			Title: "Fold child tasks under parent goals (todos_v2)",
			About: "on (default): non-urgent child tasks fold under their top-level parent goal in todos_v2 board projection; off: show child tasks flat; no effect when todos_v2 is off",
			Value: "true or false",
		},
		"assistant.todos_v2_quiet_hours": {
			Title: "Quiet hours for routine notifications (todos_v2)",
			About: "optional 24-hour local-time quiet window (HH:MM-HH:MM, e.g. 22:00-08:00 or 13:00-15:00) under todos_v2=true during which routine non-card, non-P0, non-notify_user pushes downgrade to LevelP2; empty string disables quiet hours (default); P0, cards, approvals, and notify_user are never muted; no effect when todos_v2 is off",
			Value: `"" (off) or "HH:MM-HH:MM"`,
		},
		"assistant.todos_v2_digest_window_minutes": {
			Title: "Routine notification digest window in minutes (todos_v2)",
			About: "optional burst-coalescing window in minutes under todos_v2=true: 0 (off, default), 30, 60, or 120; follow-up routine non-card, non-P0, non-notify_user pushes for the same session/direction within the window downgrade to LevelP2; P0, cards, approvals, and notify_user are never muted; no effect when todos_v2 is off",
			Value: "0, 30, 60 or 120",
		},
		"assistant.memory_extension_standing_bytes": {
			Title: i18n.T(i18n.Default, "assistant-settings_tool.title_memory_extension_standing_bytes"),
			About: "how many bytes of the memory extension's standing (always-in-context) entries each conversation's standing context carries: " +
				"4096 (4 KB, the default), 8192 (8 KB) or 16384 (16 KB), in bytes of entry text; no other value is accepted. " +
				"It is the budget when the extension states none, and the most it may state when above 8192 (an extension's own " +
				"stated budget up to 8192 holds as before). Past it the most important entries are kept and the rest left out whole. " +
				"Applies from the next message, no restart; a larger choice adds up to that many bytes to every main-conversation snapshot",
			Value: "4096, 8192 or 16384 (bytes)",
		},
		"assistant.memory_entity_non_main": {
			Title: "Entity-mentioned memory in all own conversations",
			About: "off (the default): entity-triggered memory (non-sensitive entries whose project, repository, person, machine or " +
				"tool/service names are mentioned in the current message, plus compact communication-style notes) is attached only to the " +
				"main conversation, exactly as before. On: the same bounded (1536 bytes), ranked and sensitivity/scene-filtered entity " +
				"section is also attached to the owner's direction supervisor conversations, registered space/track conversations " +
				"(including the life space) and ordinary owner-owned non-main conversations, sharing the per-turn deduplication with the " +
				"standing section. Guest, meeting-room and non-owner-machine conversations never receive it; sensitive categories and " +
				"visibility rules are unchanged. Applies from the next message; turning it off restores main-only behavior at once.",
			Value: "true or false (default false)",
		},
	}
})

// directionPromptSettingPrefix exposes the existing direction notes through persona_settings. "prompt" is the
// assistant-facing name; the stored value and its delivery remain direction_notes.go's single source of truth.
const (
	directionPromptSettingPrefix           = "direction."
	directionPromptSettingSuffix           = ".prompt"
	directionAutoReviewPolicySettingSuffix = ".auto_review_policy"
)

// DirectionPromptKey names a direction note in the catalog.
func DirectionPromptKey(id string) string {
	return directionPromptSettingPrefix + id + directionPromptSettingSuffix
}

// DirectionPromptID recognizes the keys owned by direction notes.
func DirectionPromptID(key string) (string, bool) {
	if !strings.HasPrefix(key, directionPromptSettingPrefix) || !strings.HasSuffix(key, directionPromptSettingSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, directionPromptSettingPrefix), directionPromptSettingSuffix)
	return id, id != ""
}

// DirectionAutoReviewPolicyKey names a direction's automatic code-review policy in the catalog.
func DirectionAutoReviewPolicyKey(id string) string {
	return directionPromptSettingPrefix + id + directionAutoReviewPolicySettingSuffix
}

// DirectionAutoReviewPolicyID recognizes keys owned by direction automatic code-review policies.
func DirectionAutoReviewPolicyID(key string) (string, bool) {
	if !strings.HasPrefix(key, directionPromptSettingPrefix) || !strings.HasSuffix(key, directionAutoReviewPolicySettingSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, directionPromptSettingPrefix), directionAutoReviewPolicySettingSuffix)
	return id, id != ""
}

// CardTitleKeys maps static persona_settings keys to assistant-settings_tool i18n title keys.
var CardTitleKeys = map[string]string{
	"modules":                                       "title_modules",
	"assistant.standing_authorizations":             "title_standing_authorizations",
	"assistant.notes":                               "title_notes",
	"assistant.main_tasks_quiet":                    "title_main_tasks_quiet",
	"assistant.supervised_tasks_quiet_unread":       "title_supervised_tasks_quiet_unread",
	"assistant.idle_auto_compact":                   "title_idle_auto_compact",
	"assistant.idle_auto_compact_minutes":           "title_idle_auto_compact_minutes",
	"assistant.idle_auto_compact_tokens":            "title_idle_auto_compact_tokens",
	"assistant.main_auto_compact_tokens":            "title_main_auto_compact_tokens",
	"assistant.agy_idle_auto_compact":               "title_agy_idle_auto_compact",
	"assistant.agy_idle_auto_compact_minutes":       "title_agy_idle_auto_compact_minutes",
	"assistant.agy_idle_auto_compact_tokens":        "title_agy_idle_auto_compact_tokens",
	"assistant.idle_release_minutes":                "title_idle_release_minutes",
	"assistant.readonly_mode":                       "title_readonly_mode",
	"assistant.orchestration_policy":                "title_orchestration_policy",
	"assistant.leader_acceptance_prompt":            "title_leader_acceptance_prompt",
	"assistant.auto_review_focus_prompt":            "title_auto_review_focus_prompt",
	"assistant.max_rework_rounds":                   "title_max_rework_rounds",
	"assistant.autopull_idle_directions":            "title_autopull_idle_directions",
	"assistant.autopull_replenish_idle_directions":  "title_autopull_replenish_idle_directions",
	"assistant.task_workspace_preference":           "title_task_workspace_preference",
	modapi.OwnerWordsTriageEnabledKey:               "owner_words_triage_title",
	"assistant.start_requested_tasks":               "title_start_requested_tasks",
	"assistant.launcher":                            "title_launcher",
	"assistant.limit_fallbacks":                     "title_limit_fallbacks",
	"assistant.rulebooks":                           "title_rulebooks",
	"assistant.factbooks":                           "title_factbooks",
	"assistant.machine_fallbacks":                   "title_machine_fallbacks",
	"assistant.machine_fallback_minutes":            "title_machine_fallback_minutes",
	"assistant.recording_days":                      "title_recording_days",
	"assistant.recording_audio_days":                "title_recording_audio_days",
	"assistant.recording_text_days":                 "title_recording_text_days",
	"assistant.delivery_gate":                       "title_delivery_gate",
	"assistant.done_needs_delivery":                 "title_done_needs_delivery",
	"assistant.review_sample_percent":               "title_review_sample_percent",
	"assistant.leaders":                             "title_leaders",
	"assistant.briefing_waits":                      "title_briefing_waits",
	"assistant.background_supervisor_keeps_context": "title_background_supervisor_keeps_context",
	"assistant.main_handoff_skips_background":       "title_main_handoff_skips_background",
	"assistant.chat_reply_relay":                    "title_chat_reply_relay",
	"assistant.chat_reply_relay_muted_chats":        "title_chat_reply_relay_muted_chats",
	"assistant.interject_background":                "title_interject_background",
	"assistant.claude_interactive":                  "title_claude_interactive",
	"assistant.agent_tasks":                         "title_agent_tasks",
	"assistant.task_lessons":                        "title_task_lessons",
	"assistant.memory_dreaming":                     "title_memory_dreaming",
	"assistant.memory_entity_non_main":              "title_memory_entity_non_main",
	"assistant.close_ended_terminals":               "title_close_ended_terminals",
	"assistant.agent_card_supervision":              "title_agent_card_supervision",
	"assistant.agent_cards_to_owner":                "title_agent_cards_to_owner",
	"assistant.inbox_signals":                       "title_inbox_signals",
	"assistant.auto_supervision_messages":           "title_auto_supervision_messages",
	"assistant.auto_supervision_mode":               "title_auto_supervision_mode",
	"inbox.todo_forward.enabled":                    "title_inbox_todo_forward",
	"assistant.pr_events_route_to_agent":            "title_pr_events_route_to_agent",
	"assistant.main_supervises_own_tasks":           "title_main_supervises_own_tasks",
	"assistant.supervision_batch_minutes":           "title_supervision_batch_minutes",
	"assistant.question_timeout_minutes":            "title_question_timeout_minutes",
	"model_profiles.bindings":                       "title_model_bindings",
	"model_profiles.tiers":                          "title_model_tiers",
	"assistant.supervision_triage":                  "title_supervision_triage",
	"assistant.prompt_context_dedup":                "title_prompt_context_dedup",
	"assistant.approval_plain_explain":              "title_approval_plain_explain",
	PromptWorkerSlimKey:                             "title_prompt_worker_slim",
	"assistant.load_all_tools":                      "title_load_all_tools",
	"assistant.tool_folding":                        "title_tool_folding",
	"assistant.tool_folding_sensitive":              "title_tool_folding_sensitive",
	"assistant.meeting_transcription_default":       "title_meeting_transcription_default",
	"assistant.meeting_attendance_default":          "title_meeting_attendance_default",
	"assistant.minutes_days":                        "title_minutes_days",
	"assistant.kb_topics":                           "title_kb_topics",
	"assistant.main_background_folded":              "title_main_background_folded",
	"assistant.fold_routine_relay_replies":          "title_fold_routine_relay_replies",
	"assistant.main_compact_window":                 "title_main_compact_window",
	"assistant.memory_extension_standing_bytes":     "title_memory_extension_standing_bytes",
	"assistant.recent_task_chats":                   "title_recent_task_chats",
	"assistant.admission":                           "title_admission",
	"tasks.trust":                                   "title_task_trust",
	"assistant.dashboards":                          "title_dashboards",
}
