# A to-do several plans ran

What each started plan's line draws once later plans carried its to-do on (`continues`, or `reuse_todo`). The hub names
a to-do only on the plan that runs it now and clears the earlier plans' `todo_id`; `continues`, `reuse_todo` and
`reserved_todo_id` stay. All three clients replay `cases.json`:

- Web: `web/src/views/assistant/plan-continuation.test.ts`
- Apple: `apple/PersonaTests/PlanContinuationTests.swift`
- Android: `android/core/domain/src/test/kotlin/persona/core/domain/tasks/PlanContinuationFixtureTest.kt`

A case holds the plans and to-dos as the hub sends them. Every plan of `conversation` has one feed line, at its
`created_at`. `expected` lists that line's cards by plan id, in order:

- `agent` is the session the card opens. `superseded` says a later plan carried the to-do on, so the card reports only
  its own Agent and never the to-do's question, limit or state.
- Without an Agent, `state` is `starting`, `closed` (before an Agent started), `failed` or `missing` (the list lacks the
  to-do, whose absence `../handoff-todo-sync` judges). A card that keeps its link to a missing to-do is still `missing`,
  never `closed`: only the to-do itself can say that.
- An empty list draws nothing: the plan started no Agent, and the later plan's card in the same conversation stands for
  the task.

A plan's own Agents are those linked from its line on and before the next plan that took the to-do over. A plan that
made its to-do has no lower bound. One that failed to start, or still waits for permission, takes nothing over.

The `taken-over-by-a-plan-not-loaded` cases hold what a client really gets when the to-do was continued in another
conversation: a feed names only its own page's plans. The hub writes `todo_write_seq` with `todo_id` and a takeover
clears `todo_id` alone (`TestContinuationAfterMainHandoverRetiresFormerConversationBinding`), so the mark without the
link says some plan took the to-do over. Nothing says when, so the plan's own Agents are those the task let go of. When
the plan started none and the other plan's Agent was let go too, that Agent is taken for its own
(`…-with-no-agent-of-its-own-and-every-agent-let-go`): a known limit, the same on every client. A case without the mark is
a plan still launching, or one from a hub before it.
