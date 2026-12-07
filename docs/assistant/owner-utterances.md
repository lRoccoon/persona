# The owner's own words as a queue

Step 2 of #22393 (#22402); the design is `docs/design/proposals/owner-utterances.md`, sections 4 to 6. The manager keeps
each line the owner wrote, the moment it learns of it, as a pending row of `owner_utterances`, so the triage (step 4,
#22829, "Triage" below) can sort it into a task of the Task Workspace. No screen or word in the apps changes yet.

Audience: nobody sees it directly. It serves the owner who works with many Agents at once, through the triage and the
progress conversation that come next (steps 4 and 5).

## What counts as the owner's words

The queue does not decide who wrote a line. Its two writers keep exactly what rules already on main keep as the owner's,
and nothing else (`server/internal/assistant/ownerwords`, wired in `server/internal/assistant/owner_agent_words.go`):

| Writer | When | The rule it reuses | Channel, source |
| --- | --- | --- | --- |
| A user line of a Persona conversation | when the chat search index reads it (`searchRead`, within seconds of the line for a working conversation), right after the index stores the page and under the same write fence | `chatsearch.IndexText`: not another session's (`From`), not a message Persona wrote for the model (`prompts.ParseInjected`), not one it delivered for someone else (`prompts.ItemSource`, `prompts.DeliveredSource`; #22046, #22100); then `source.NotOwnerWords` (`ownerwords/source`), which the weekly review's `OwnerWords` and `owner_messages` use too: no command, nothing injected; and nothing from a conversation an extension opened (`source.ExtensionOpened`: origin `extension` or `lark_agent`, or any `opened_by`, read from the origins book, `db.ConversationOrigins`, once a page has a line to keep, #24949), whose user lines are the extension's prompt and relays, not the owner's | `persona`, `owner_app` |
| A message the owner's app sent an Agent | when the hub reports it (`session.user_spoke`), before it is delivered | `noteOwnerAgentInput` with `source.OwnerInput` (#22076): the app's own message route from one of the owner's paired devices (`OwnerInputApp`), no command, nothing carrying someone else's provenance | `persona`, `owner_app` |
| A line typed into an Agent's session at a computer | when the computer's node reports it (`agents.owner_lines`, #22405: the node reads each user line its Agents' transcripts gain, with the marks it carries and the session whose tool call carried its words before it), once the manager asked that node for them on its connection (`ownerwords.Words.NodeConfigureCall`: a partial `node.configure` naming `owner_lines_v1`, only to a node that announced `nodeproto.OwnerLines`) | `source.ReportedLine`, owner_messages' rule for an Agent's line: no mark of another sender, a typed turn, none of the manager's own templates, not the send route (an app send is kept by the row above), no session's earlier tool call on that computer, nor on the assistant's own (where its conversations type into Agents with `agent_send`; asked with `sessions.senders`, a batch it cannot search fails and the node sends it again), and every transcript searched; only that is `owner_typed`, kept with the evidence rule `node_report` (`ownerwords.Words.NodeLines`, #25219) | `terminal`, `owner_typed` |

Lines left out:

- everything the rules above leave out: relays, notices, A2A deliveries, extension events, meeting batches, the weekly
  review's opening, Persona's own messages to the model, and sends through the Agent-message route (`personad agent
  send`), which cannot prove who wrote them (#22055);
- the health space: the search index never reads it, and an app send to a health-space session is skipped;
- Agent sessions' lines that are not the owner's typing: an Agent's, a relay, the system's, the send route's, and one
  whose sender the node could not look for everywhere (`unverified`);
- a conversation line without a time, and one older than the retention (the index reads a new conversation's whole
  history).

Each row records its evidence as a JSON object: the `rule` that kept it (`chat_search_index` or `owner_input`), for an app
send the hub's `route` (`app`) and `principal` (`full_device`), the `client_msg_id` when the line carries one, and
`backfill` when the backfill command wrote it.

## The table

`owner_utterances` in the manager's database (`server/internal/db/migrations/manager/20261204071619_owner_utterances.sql`,
`server/internal/db/owner_utterances.go`), with the fields of the design's section 6.1:

| Field | Meaning |
| --- | --- |
| `id`, `at` | the line, and when it arrived (the transcript's time, or the hub's for an app send) |
| `channel` | `persona` or `terminal` |
| `machine_id`, `session_id`, `item_id` | where it is; unique together, so each line is kept once however often it is read |
| `tab_title`, `directory`, `conversation_title` | context the triage reads (an Agent's tab, working directory and title; a conversation's name) |
| `text` | the words, likely secrets masked, at most 8,000 characters |
| `source`, `evidence` | `owner_app` or `owner_typed`, and what the rule saw |
| `triage_state` | `pending`, `sorted` or `not_owner` |
| `triage`, `triage_reason`, `triage_model`, `triage_prompt_version`, `triaged_at` | the latest triage: `task:<id>`, `new:<id>`, `suggest:<title>` (a new task suggested, #25296), `joins:<line>` (a line about a suggested task), `not_task` or `unsure` |
| `corrected`, `corrected_at` | the owner's own correction, in the triage's form; a later triage never overwrites it |

The item of a conversation line is its transcript item id. An app send has no transcript line yet when the hub reports
it, so its item is the send's client message id, or `at:<the hub's time>` without one; the node's report of terminal
lines (step 3) can then tell the line the send became by the same client message id. The work event that records an
app send (`owner_input`) now keeps the client message id too, so the backfill names a send as the writer at arrival
does.

The core package `server/internal/assistant/ownerwords/utterance` holds the queue's own rules: a line needs a place, a known time,
a channel, a source and words; a triage needs a verdict (a task id for `task` and `new_task`), a reason, a model and a
prompt version, and `not_owner` moves the line to that state; a reader names both ends of its window. Its adapter
`utteranceadapt` converts between the core, the rows and the port.

The package `ownerwords` (application layer) holds the writers, the port and the backfill behind a small `Host`: two of
`platform.Base`'s abilities (`Store`, `Logf`), so the manager's service is its host as it is. Which lines are the
owner's words is `ownerwords/source`'s rule (`NotOwnerWords`, `OwnerInput`), the one `owner_messages` and the weekly
review read too. The manager's root package only wires it, in `owner_agent_words.go` beside the owner-input record,
and calls it from the existing hooks, adding no file and no field to its service.
`ownerwords/ownerwordstest` is its fake host and in-memory database for tests.

## Masking

Before a line is stored, what looks like a secret or a token is masked with the sharing scrubber
(`transcript.SanitizeShareText`: private keys, bearer and basic credentials, `name=value` credentials, known token
formats, credentials in URLs). It is best effort, not a promise that no sensitive text remains. A line with nothing to
mask is kept exactly as written. Logs name only the computer a refused line came from, never its words.

## Retention and privacy

- Lines are kept 30 days, as long as `session_work_events`, and pruned in the same pass (`agents_work_tick.go`,
  `workKeep`), until the owner decides otherwise (the design's section 11).
- A Persona conversation the owner deletes takes its lines out of the queue (`finishDeletedConversation`). Its writes
  share the index's fence, so a page read as the conversation is deleted cannot put them back.
- A write that fails is logged (by computer, never with the words) and left out; it never holds up the index or the
  hub's report. The backfill can fill such a gap.
- The words stay in the manager's database. They are never pushed, never part of an event the apps or nodes receive,
  and no extension reads them: `modapi.OwnerUtterancePort` is handed only to built-in modules (`Host.OwnerUtterances`).
  The triage sends a batch of them to the triage model the owner set up (Settings › Models), as every Sorting use
  sends what it sorts; a task it opens carries the line's words in its notes.

## Reading the queue: `modapi.OwnerUtterancePort`

- `OwnerUtterances(query)`: one page of the lines that arrived in `[Since, Until)`, oldest first by (`at`, `id`). Both
  ends are required, so the same question reads the same lines again; `Sources` and `States` filter; `Limit` is 1 to
  500 (100 by default); a page's `Next` is the cursor of the next one.
- `SortOwnerUtterance(sort)`: records a triage's verdict, reason, model and prompt version over any triage before it.
  A line the owner corrected answers `ErrOwnerUtteranceCorrected`, an unknown id `ErrOwnerUtteranceMissing`, input the
  core refuses `ErrOwnerUtteranceInvalid`.
- `RunOwnerUtteranceTriage(ctx)` and `TriageOwnerUtterances(ctx)`: the triage's loop, and one round now ("Triage").
- `TriageOwnerUtteranceWindow(window)` and `LatestOwnerUtteranceWindow(rows)`: a one-off triage of a past window, and
  the latest one ("Sorting a past window").
- `CorrectOwnerUtterance(correction)`: the owner's own sorting of a line (to task X, a task it opened, or not a task),
  stored in `corrected` and the line's Task Workspace link; a later triage never overwrites it and reads the latest ten
  as examples. Unsure and not-owner are no correction (`ErrOwnerUtteranceInvalid`).
- `TaskOwnerUtterances(task)`: the lines attached to a task, oldest first; `SeeOwnerWordsTask(task)`: the owner has seen
  a task the triage opened, so it is no longer new.

The weekly review reads it next; the review's `OwnerWords` and `OwnerAgentWords` move to it once its counts match
theirs over a fixed window. The correction and the "new" mark have their entry point on the progress conversation's
card ("Progress" below).

## Triage

Step 4 of #22393 (#22829; the design is the proposal's section 7). Audience: the owner who works with many Agents at
once; nothing in the apps changes yet, and the result shows up with the progress conversation (step 5).

The model decides which task a line belongs to; code only collects what it reads, triggers the rounds, checks the
answer and writes the result. A fact such as "this session's recent lines went to task X" is a hint in the model's
input, never a rule.

- **Where it runs**: `server/internal/assistant/ownerwords/triage` (application), reached through
  `modapi.OwnerUtterancePort` (`ownerwords.NewPort`, wired in `modules_ports.go` with the root's `ownerWordsHost`). Its
  only loop is the `task-workspace` module's background job `owner-words-triage`, which calls
  `RunOwnerUtteranceTriage`: with the module off, or left out of the build, nothing runs, and `TriageOwnerUtterances`
  (the call the progress conversation makes when the owner comes back) answers `ErrOwnerUtteranceTriageUnavailable`.
  The core never names the module. A round requires the Task Kernel's own gate (`tasks_kernel`) and the module
  setting `assistant.owner_words_triage_enabled`. Automatic task creation from messages is off by default.
- With Task Workspace and the Task Kernel enabled, set `assistant.owner_words_triage_enabled`
  to `true` via `persona_settings` and approve the change. A full-access client can also send
  `PATCH /api/v1/assistant` (or `PUT`) with `{"owner_words_triage_enabled":true}`. `GET /api/v1/assistant` shows the
  effective value while the module is loaded. Set `false` to turn it off or `null` to restore the default. With
  triage off, scheduled and progress-triggered rounds skip the lease, model and task creation. The queue keeps its
  pending lines under the existing retention rules.
- When enabled, the loop checks the queue every minute. A round starts when 20 lines are pending, or when any line is
  pending and the last round was 5 minutes ago. A round holds the manager's background lease `owner-words-triage`
  (`manager_background_leases`), so no two rounds sort the same lines.
- **What a round takes**: the newest pending lines that arrived in the last 48 hours and that the owner has not sorted
  themselves, in at most 3 batches of 20, one model call each. Older lines stay pending. Turning automatic triage on
  sorts the last two days' backlog, newest first, 60 lines a round.
- **The model**: the purpose `owner_words.triage` under Sorting (`inbox.triage`), whose model it follows. The prompt is
  `server/internal/prompts/assistant/owner_words_triage.md` (English, its reasons and titles in the owner's language);
  the user message is JSON data (`prompts.OwnerWordsTriageInput`): the lines oldest first with their time, channel,
  tab, directory, conversation and words (cut to 1,500 characters), for a Persona conversation's line the turn before
  it and its reply from the chat search index (`db.SearchTurnReply`, #24292: the assistant's last two items before the
  owner's next message, each up to 800 characters, then that message; and how the conversation went on after it, `later` (`db.SearchLaterTurns`, #25154: the reply to that message, then up to two more of the owner's messages each with the assistant's last reply), so a matter the same conversation settled a few messages on is not a task; a board (a to-do that only collects a project's requests) takes a line only when no other task fits and the line is a new request for it (#25155); a line about an open task is attached even when
  its reply finished it, work the reply handed to an Agent or wrote down is attached to that task, and only a line no
  task fits is `not_task` when its reply finished it, a new task when work no task holds is left), for a line sent to
  an Agent its lane, and where
  its session's lines of the last day went; the time it is sorted (`sorted_at`: a task it opens lands on the owner's list
  then, and a line written days before and dealt with then is not a task); the 80 most recently updated tasks open
  while the batch's lines were written (`db.TriageTasks`, #24948: every `todos` row the owner or a client did not mark
  `personal`, since most to-dos have no item type; made by an hour after the batch's latest line, or by the window run
  itself, and not done before its earliest, so a past window is offered the tasks of its time, those done since
  included, and a round the ones done since its lines; each by a short id of the batch's,
  `t1`…, which the model copies back reliably where it miscopied a task's own hex id, #24292) with their notes, project,
  when each was made and, if finished, when (#25154: a line about a to-do's matter belongs to it however long it has been open, and a line about a task's matter is attached even when its conversation settled it), latest three lines and Agents' sessions; their projects; the lanes; and the owner's ten latest corrections.
- **The answer**: one row per line, `{"id", "outcome": "attach" | "new" | "not_task" | "unsure", "task", "title",
  "project", "lane", "reason"}`; an attach names an open task, or `new:<line>` to join the new task another line of the
  batch opens. What a row means is the core `ownerwords/triage/sorting` (its adapter `sortingadapt`): a row holds only
  when its outcome is known, its parts are values (a reason, a one-line title of at most 120 characters, a task id) and
  it names only what the batch offered. A line with no row, two rows, a row that does not hold, a field the row should
  not have, or a whole answer that is not that object, is not sure, with the reason in the owner's language
  (`assistant-owner_words`); never dropped. A call that fails as the same call may not (`ai.Transient`: a stream that
  stopped partway, a reset connection, an upstream's 5xx) is made again, three times at most, 5 and then 10 seconds
  apart (#24292). A failed call (no answer) leaves the batch pending for the next round.
- **New work is a suggestion** (#25296): the triage never creates a task. A line the model calls new work keeps
  `suggest:<title>`, and a line about the same matter `joins:<the suggesting line>`; neither is on any task. A pending
  suggestion (of the last 7 days, or of a window run's window) is offered to later batches as a task with
  `"suggested": true`, so the same matter is not suggested twice. The owner adds it, or says it is not a task, on the
  progress card's confirm page ("Progress"). In two real window runs the triage opened 39 tasks of which 38 were wrong;
  a wrong task is one more thing on the owner's list to clear, a wrong suggestion one row they dismiss.
- **What it writes**, one transaction per line (`db.SortOwnerUtteranceInto`): the verdict on the line (`task:<id>`,
  `suggest:<title>`, `joins:<line>`, `not_task`, `unsure`) with the reason, the model and `PromptVersion`; and in the Task Workspace's tables
  (`server/internal/db/migrations/manager/20261204152717_task_workspace_owner_words.sql`, keyed by the Task Kernel's
  task id, as agreed in #19908):
  - `task_workspace_utterances`: the line's task, who attached it (`triage` or `owner`) and whether it opened the task;
    it goes with the line (`ON DELETE CASCADE`, so the queue's retention and a deleted conversation take it along),
    and a round prunes links to tasks that are gone.
  - `task_workspace_tasks`: a task the triage opened, new until the owner has seen it (`seen_at`), with the lane it was
    opened in. Step 5 adds the rolling progress here.
  A new task is created through the Task Kernel's create path (`task_create`'s: item type `task`), titled by the model,
  its notes the line's words, its project only one the open tasks have; its id comes from the line, so a round that
  stopped after creating it finds it instead of making another. A line whose task could not be created stays pending,
  with the lines that join it. A line the owner corrected is never overwritten.

### Measuring it

```sh
personad assistant owner-utterances triage --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z --dry-run \
  --model-file model.json [--lang zh-Hans] [--rows] [--allow-other-model] [--concurrency N]
```

It reads the window's lines as the backfill's dry run keeps them (so it needs no queue yet), sorts them as rounds
would, oldest first in batches of 20, with the tasks and links earlier batches would make kept in memory for the later
ones, and writes nothing (the database opened read-only). It prints the counts per outcome (attached, opened, not a
task, not sure and how many of those because the answer did not hold, left unsorted), the model calls and their tokens,
and with `--rows` one JSON line per line for a hand check (its words, masked, cut to 300 characters). Without
`--dry-run` the same command asks the running manager to sort the window for real ("Sorting a past window"). The dry
run is offered each batch's tasks as a window run is; what it cannot see is a task's notes and sessions as they were
then.
`--without-opened` leaves out the tasks the triage opened itself (`task_workspace_tasks`), so a window can be measured
again after a real run as if that run had opened none (#24292). `--without-corrections` shows the model none of the owner's
corrections, so lines corrected by hand can be measured against them without their answers among its examples (#25154). `--concurrency N` (1 to 8, default 1) sorts N batches at once, for a run that must finish sooner; each batch then sees
only what the database holds, so a matter spanning two batches opens two tasks and the session hints start empty.

A command cannot resolve the manager's own model (its keys are sealed for the running manager), so `--model-file`
names one: `{"provider", "model", "api", "base_url", "api_key_file", "bearer"}`. It must be the triage's: the provider
and model Sorting's record stores (`model_config.inbox.triage`; the provider's default model when the record names
none). The command prints both and refuses to run when they differ, or when nothing is stored, unless
`--allow-other-model`. The key is read from `api_key_file` and never printed.

## Backfill and measurement

```sh
personad assistant owner-utterances backfill --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z --dry-run --sample 20
```

(`persona-manager assistant owner-utterances …` runs the same code.) It reads the built-in manager's database as the
other `assistant` commands do and fills the queue for the window from what the manager already stores: the chat search
index's user lines (`assistant_search_items`, through `source.NotOwnerWords`, none from a conversation an extension
opened: `db.ConversationOrigins`, #24949) and the owner-input record
(`session_work_events` of kind `owner_input`, `source.OwnerInputEvent`). Every line goes through the same masking and core checks as at arrival,
and its evidence says `backfill`. Lines the stores never had are not found: a conversation the index has not read, an
app send from before #22076. The index keeps no client message id or conversation title, so a backfilled
conversation line has neither.

With `--dry-run` it opens the database read-only (`default_transaction_read_only`), writes nothing, needs no
`owner_utterances` table yet, and prints per channel, source and rule how many lines it read, would keep, left out and
found twice. `--sample N` adds N of the kept lines, spread evenly over the window, each with its time, rule, place and
masked words cut to 160 characters, for a hand check. Without `--dry-run` it also writes, and counts lines stored and
lines already there; it needs a build whose manager created the table.

## Sorting a past window

Audience: the owner, through whoever runs the command for them on the hub's machine (the main chat, an Agent asked to).
A round only takes the last 48 hours, so lines the backfill fills in for an older window would stay pending until the
retention removes them. A window run sorts such a window once, when the owner asks for it (#23551):

```sh
personad assistant owner-utterances backfill --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z --dry-run
personad assistant owner-utterances backfill --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z
personad assistant owner-utterances triage --since 2026-11-20T00:00:00Z --until 2026-12-04T00:00:00Z --max-new 30 --rows
personad assistant owner-utterances correct --line 123 --task todo_0123456789abcdef
personad assistant owner-utterances correct --line 123 --not-task
```

- **Where it runs**: inside the running manager, never in the command: to-dos live in the manager's memory and tasks
  are created by its create path. The command calls the hub on its own machine from loopback with the hub's own
  token, as `hub admin` and `extension` do, naming the manager (`--manager`, the built-in `assistant` by default); the
  hub relays the call to the `task-workspace` module's routes (`docs/assistant/todos.md` "Task Workspace module"),
  which only a full device's credentials reach. The module's routes check the manager a request names first, as its
  other routes do. The run itself is `server/internal/assistant/ownerwords/triage` (`window.go`), reached through
  `modapi.OwnerUtterancePort`, and lives in the background of the triage's loop: with the module off, or the Task
  Kernel off, it does not start (`503`), and it ends when the loop does (the manager stops, the module is switched
  off). It does not need the automatic triage's opt-in (`assistant.owner_words_triage_enabled`): the owner asks for
  this one run.
- **What it sorts**: the window's pending lines the owner has not corrected, `at` in `[since, until)`, oldest first, in
  batches of 20 one after another, so a later batch is offered the tasks earlier ones opened. Each batch is sorted as
  a round sorts it (the same input, prompt, model, checks and writes); a line's session hint counts its session's lines
  of the day before the batch. Lines outside the window, lines already sorted and lines the owner corrected are left
  as they are.
- **The lease**: it holds the rounds' own background lease, `owner-words-triage`, under a holder of its own for its
  whole run, renewed every third of its ten minutes. While it runs no round sorts; while a round holds the lease it
  does not start (`409 triage_busy`; the command waits up to ten minutes for the round to end). One window run at a
  time per manager (`409 window_running`; the command follows the one of the same window).
- **The limit**: `--max-new N` (30 by default, at most 500) is the most new tasks one run suggests. It stops before it
  would suggest one more: that line and every line after it stay pending, for the main chat to look at the
  suggestions first; running the same command again goes on from there. A rerun is idempotent: sorted lines are no
  longer pending. The command prints the suggestions (`(suggested)` and the title) where it printed opened tasks.
- **What the command prints**: how the run ended (`done`, `max_new`, or `failed`, `lease_lost`, `stopped`, which exit
  non-zero), the lines attached, the tasks opened (with their ids and titles), not a task, not sure (and how many of
  those because the answer did not hold), the window's lines left pending, the model calls and their input, cached
  and output tokens; with `--rows`, one JSON line per line written, oldest first: its id, time, channel and rule, its
  words (masked, on one line, cut to 300 characters and an ellipsis), the verdict (`task`, `new_task`, `not_task`, `unsure`), the task,
  its title and project, and the reason. The rows hold the owner's words: keep them privately. The manager keeps the
  latest run in memory only, until the next run or a restart, and logs no words. Interrupting the command does not
  stop the run: the same command follows it again.
- **Corrections**: `correct` records the owner's own sorting of a line through `CorrectOwnerUtterance` (the line's id is
  a row's `line`): to a task that exists (`--task`), or not a task (`--not-task`). A later triage never overwrites
  it, and the triage shows the latest ones as examples. There is no `--unsure`: a correction is the owner's decision,
  and unsure is no decision (`utteranceadapt.Correction` refuses it). The progress card's confirm page applies the
  same corrections for the tasks it opened and the unsure lines ("Progress"); the command reaches any line, a wrong
  attach included.
- **Removing a task opened by mistake**: correct its lines (`--not-task`), then delete the task as any to-do is
  deleted, in the app or with `DELETE /api/v1/todos/{id}` from a full device, which removes it from the manager's
  memory and the database together and tells the apps. Never delete it in the database while the manager runs: the
  manager keeps its to-dos in memory and would go on showing it.

## Progress

Step 5 of #22393 (#22923; the design is the proposal's section 8). Audience: the owner who works with many Agents at
once. Back after a while, or when they ask how things are going, one card at the top of the main chat tells them what
became of what they asked; nothing else in the apps changes, and the card is an ordinary live card (a View) every
client already draws.

**The rule**: code only collects, stores, keeps cursors, triggers, delivers and checks who calls. Whether a line was
answered, how far a task got, whether it is done, stuck or waiting is a model's judgment from the original text: there
is no rule such as "a finished turn means answered" or "quiet for a while means done". A response's `kind` and a task's
state are the model's words: they order the card's lines and say what each row is about, but a task's row goes where
the hub's own to-do view puts the task (#23246), never where the model's word would. Supervision stays as it is: a run
reads supervision's conclusions (`todo_get`) and does not review acceptance again.

- **Where it runs**: `server/internal/assistant/ownerwords/progress` (application), reached through
  `modapi.OwnerUtterancePort.OwnerWordsProgress()` (`modapi.OwnerWordsProgressPort`). Its only loop is the
  `task-workspace` module's background job `owner-words-progress`; its tools and the Progress route are that module's
  too. With the module off or built out nothing runs: `Start` answers `ErrOwnerWordsProgressUnavailable`, and the core's
  presence signal is ignored. The core never names the module; it reaches the progress through the kernel
  (`Kernel.OwnerWordsProgress()`, `modapi.NoOwnerWordsProgress` without one).
- **Triggers**: the owner comes back after longer away than the module setting `assistant.progress_away_hours` (2 by
  default; 0 turns this off; 0.5 to 24, changed through `persona_settings` with the owner's approval). Present means an
  app online or a line spoken (`ownerAppeared`); away runs from the last presence, kept in the state note so a restart
  keeps it. On request: the main chat's tool `workspace_progress` ("how is it going?") and
  `POST /api/v1/modules/task-workspace/progress` (the Task Workspace's Progress button: `202` with `{started, tasks,
  waiting}`, `503` while unavailable). One run at a time: the background lease `owner-words-progress`.
- Both progress triggers take the progress lease and run one triage round if the owner has opted in. They then
  **list** the open tasks
  (`todos` not marked `personal`: most to-dos have no item type, #25158) with new activity by cursors only: a linked session (`todo_agents`) whose `rev` moved
  past the cursor the last run left (one no run read counts when it changed within a day), or a line of the owner's on
  the task from the last 7 days with no response yet. Newest activity first, at most 12 a run; the rest are named "not
  read yet" for the next run. A run nobody asked for with nothing to tell shows nothing. Otherwise it shows the card,
  then starts a **new assistant conversation** for this run only (origin `task`, folded away like a background one,
  model use `owner_words.progress` under the main chat) whose first message is the brief
  (`prompts/assistant/owner_words_progress_start.md`): the rules, the last run's note and the list as JSON data. The
  brief carries the message source `owner_words_progress`, so the chat search index, and with it the queue of the
  owner's words, never takes it for theirs.
- **The run's tools** (`task-workspace` module tools; all but `workspace_progress` answer only the current run's
  conversation):
  - `workspace_progress_read {task}` reads the task's sessions after the cursor (`session.items` `after_seq`; the last 3
    turns of a session no run read), at most 4 sessions, 48 KB a task (the middle cut and marked) and 400 KB a run;
    past the run's budget it says to leave the task for next time. It then asks the reading model (model use
    `owner_words.progress_read`, a mid-tier model under Information processing;
    `prompts/assistant/owner_words_progress_read.md`) for its findings with quotes, and answers them with a read token,
    or the turns themselves when no reading model answers. Four reads run at once.
  - `workspace_progress_write {task, read, responses, progress, decisions}`: per line (by its id) a response and its
    kind (`waiting_on_you`, `working`, `answered`, `no_answer`, `settled`); the task's progress (a summary, a state of
    `working`, `waiting_on_you`, `done_for_review`, `stuck`, and what it is stuck on or waits for); and up to 3
    decisions it put to the owner as `ask_user` cards. The core `ownerwords/progress/report` (with `reportadapt`) checks
    the shape only: a line the run listed, once, a summary of 1 to 600 characters, a known kind and state, a stuck task
    naming what it is stuck on, 2 to 4 options. A write that does not hold is refused whole, naming each part. The read
    token moves the sessions' cursors.
  - `workspace_progress_done {note}`: keeps a note for the next run (at most 2,000 characters), draws the card a last
    time, archives the conversation and releases the lease. A run that stays quiet for 30 minutes ends the same way.
- **What it may do without asking**: read, write, redraw its card, nudge a stalled Agent once with `agent_send`, and put
  the owner's decisions up as `ask_user` cards (their answers come back to its conversation). Everything else goes
  through the guards every unattended assistant conversation has: sending to other people, deleting, spending,
  merging and deploying are asked first.
- **The card** ("While you were away", or "How your matters stand" when asked for; key `view_progress_<run>`) is drawn
  by code from what is stored, in this order: a status line; waiting for your decision; your messages with no answer;
  done, waiting for you to look; in progress; new tasks (each under a New task badge) and unsure sorting. A task's row
  goes where its **to-do view** puts it (#23246; the host's `TaskViews`, the views the To-dos list has now, with the
  to-dos they read), so the card counts the tasks the list and the main chat's chips count: waiting for your decision
  while the view's section is `needs_you` (a quiet task left out, as the list's counts leave it out); in progress while
  it is `working` or `waiting` (the counts' `in_progress`); done while its phase is `ready` (finished, nobody ticked it);
  anywhere else (not started, put off, can wait) the task has no row but on the confirm page. The run's words stay as
  each row's line. Under waiting for your decision come the run's decisions on those tasks (each row the question
  itself with its options under it, opening its conversation), the lines an Agent waits on the owner for, and a row for
  a task neither speaks for; a decision or line on a task that no longer needs the owner is handled and leaves the
  card. In progress has one line a task, a stuck one (the run's word) under a Stuck badge in the caution tone. At most 5
  rows a section, the rest on a page of their own. Each section has its icon and named color (blue your call, orange no
  answer, green done, gray in progress, purple to sort), and the card carries its counts (`View.counts`, #23000): Your
  call (by task), No reply, Done and To sort, each with its section's color and only when not zero, in the owner's
  language. In progress is not counted: it asks nothing of the owner, and the main chat's chips count it with the
  To-dos list's rule (#23240).
- **Whether it still needs the owner's look** (`View.needs_look`, #23246) is the hub's, one answer on every device: true
  while a counted row (Your call, No reply, Done, To sort) is on the card that was not on it when an app of theirs last
  opened it, false once one does or when no counted row is left. A row is known by its section, words and link (a row
  whose words changed is a new one); the state note keeps the counted rows as last drawn and as last opened. An app
  that opens the card sends the card action `opened` (`POST /api/v1/assistant/conversations/{id}/views/{key}/actions`
  with `{"action":"opened","client_msg_id":…}`, served by the component like Apply; `409 view_changed` for a card that is
  no longer the newest); the card is drawn again without it. Clients only read the field.
- **Kept current between runs**: on the loop's minute tick, while no run is under way and an app of the owner's is
  online, the component draws the newest card again from what is stored and the tasks' views, and writes it only when
  it reads differently (a digest of the drawn card in the state note). That is at most one card a minute: the reads of
  a drawing (the open tasks, at most 300, their lines from the last 7 days, the rows to confirm, and the to-do views of
  those tasks with the to-dos they read), and a write only on a change. So a decision answered elsewhere leaves the
  card, and needs_look follows. The last section's "Review and confirm" opens a form: add a task the triage
  suggested (a row with its title under a Suggested badge and "From N of your messages; a task only once you add it";
  left as it is by default), which creates it then with every line about it, or say it is not a task (those lines are
  corrected so) (#25296); keep a task the triage opened before #25296, or say it is not a task (its lines are corrected
  so and the task is closed); put an unsure line on one of the latest open tasks, make it a new task, or call it not a
  task. **Apply** is served by the component, not the
  chat (`postViewAction` hands it the card's key), at once and without any model, through the queue's correction and
  "seen" paths; the card is drawn again with each settled row saying what became of it. A newer run's card replaces
  the previous one, which says so. `view_update` refuses the card. The card is pinned to the top of the main chat
  (`AssistantView.pin`, #23000): the web and iPhone draw it as a count card under the chat's top bar (its title, status
  and counts) that opens in place to the card, and leave it out of the transcript; a client without it draws the card in
  the transcript where it was shown.
- **What it keeps**: per line, `utterance_responses` (core, the manager's database; `ON DELETE CASCADE` from
  `owner_utterances`, so the queue's retention and a deleted conversation take it along): the summary, the kind, the
  basis (the run and how far it read each session), the run and when. Per task, on the Task Workspace's
  `task_workspace_tasks`: `progress_summary`, `progress_state`, `progress_on`, `progress_at`, `progress_run`
  (`server/internal/db/migrations/manager/20261204172000_owner_words_progress.sql`); a task the triage only attached
  lines to gets a row too, so `opened_by_words_at` may now be empty. The state note is the setting
  `assistant.owner_words_progress`: when the owner was last present, the read cursor per session, the last run, the
  card (what its form offers, the rows settled, its counted rows as last drawn and as last opened, and a digest of its
  last drawing) and the last run's note.

## Rolling upgrade

The tables are new and additive (the triage's two Task Workspace tables and two partial indexes on
`owner_utterances` too, and the progress conversation's `utterance_responses` and its columns on
`task_workspace_tasks`); a fresh database gets no rows. An older manager never reads them. `opened_by_words_at` may be
empty since the progress conversation: the triage's own code never reads it and inserts its rows with `ON CONFLICT DO
NOTHING`, so an older manager running beside a newer one keeps working. The extra
`client_msg_id` in an `owner_input` event's detail is ignored by older readers, which read only `text`.
