# Model profiles

A model profile is an editable, named configuration. It holds default bindings for the six model categories (including Translation), selected model fields of managed launchers, and named execution tiers: the [Agent presets](#agent-presets-tiers). Launcher-backed purpose bindings and Agent presets may optionally set `permission_mode`. A profile does not hold credentials, endpoints, or the main chat's runtime.

Model profiles are optional. A new hub starts with an empty catalog and uses Model Configuration directly. The hub creates a profile only when you save one. Apply a saved profile when you want to use it. Hubs with saved profiles keep their catalog, active profile, presets, and switch history when they upgrade.

## Switch in conversation

Ask Persona to switch to a profile you have saved. Persona uses:

- `model_profiles_list`: current profile, configurations, drift, rollback previews (latest and bounded history), and recent history.
- `model_profile_get` with `id`: inspect one profile.
- `model_profile_switch` with `id`: apply it atomically.
- `model_profile_rollback`: undo the most recent switch (stepping back through earlier switches across quick round trips such as `performance` → `economy` → `performance`; rolling back the last remaining point redoes on the next rollback).
- `model_profile_capture` with `id`: preview the current purpose bindings, managed-launcher model fields, and tiers, then save them in that profile after owner approval. The card's catalog revision and exact target before-image are checked again at apply; a conflict writes nothing. The saved profile is read back and returned with the new catalog revision. Current configuration is not changed.
- `model_profile_deactivate` with `{}` releases the selected profile after owner approval. With the Collaboration roles trial on, the standalone roles become active again.
- `model_profile_clear` with `{}` deletes all saved profiles and their rollback points after owner approval. Clearing is permanent. Your current models continue to run.

Deactivation and clearing show a phone confirmation with the affected profiles. When exact owner approval is enabled, either tool can use an `owner_action_prepare` item. The server rechecks the catalog revision and the card details before writing. Declining the card leaves the saved settings as they are.

Related `model_profiles.bindings` / `model_profiles.tiers` writes and a following `model_profile_switch` can share one `owner_action_prepare` approval. Preparation builds a private sequential catalog plan, so every card and later switch sees the preceding items' after-images. Each execution checks the exact display and expected catalog revision against real storage: revisions advanced by earlier items in this batch match, while any external write causes a conflict. The first failure stops later items and reports completed and unexecuted positions. Rollback uses the same exact dry-run, rollback-point display and revision check. Ordinary direct profile switch/rollback behavior is unchanged when no exact batch item matches.

With the Collaboration roles experiment enabled, the live `persona-context` snapshot lists role handles, descriptions, and execution settings on each turn. Otherwise it shows the active model profile and its tiers as before. Model calls use the changed configuration on their next invocation. Existing Agent sessions and running turns are not interrupted.

## Choose what goes in a profile

You can save a profile from the current configuration with `capture: true` or choose its settings yourself. Saving leaves Model Configuration in use as it is. Profiles and their presets take effect after an explicit apply.

A capture copies the current collaboration roles into the saved profile when the experiment is on. When off it derives the usual `core` and `dev` tiers for new profiles and keeps existing tier definitions when recapturing a saved profile. New standalone `daily` and `dev` roles answer to older handles `core` and `strong`, and `standard`, respectively. Older saved profiles still resolve the names described under [Candidates and aliases](#candidates-and-aliases). If you want separate performance and economy profiles, you can use the following as a starting point. Model availability, billing, and CLI compatibility depend on your provider.

| Purpose or tier | Performance | Economy |
| --- | --- | --- |
| Conversation defaults and question delegation | Strong available model | Available model for everyday chats and delegation |
| New Agents / dev | Strong available coding model | Standard coding model, using its native runtime where available |
| Knowledge processing and screening | Strong model where useful | Fast economical model |
| core | Design and implementation model | Available supervisor model |
| deploy | Model that follows a runbook reliably | Fast model for mechanical steps |
| research | Long-context model | Economical long-context model |

Profiles keep six slots for `assistant`, `agent.new`, `kb`, `inbox.triage`, `agent.delegate`, and `translate`.
The `assistant` slot sets Conversation defaults. Main chat, the background supervisor, and Lark /agent have separate
overrides that keep their own records. Lark /agent follows Conversation defaults for its model and Agents for permissions
it inherits.

Information screening follows Information processing. Question delegation and Translation follow screening and apply
their provider-specific model policies. A profile can set or clear any of the four slots independently. Omitting a slot
keeps its current record. An empty object clears its saved model choices so it follows its default.
For the three background children, a model-only or effort-only binding keeps following the parent connection.
The three root slots keep the legacy normalization of model-only records to their configured provider.
Use `capture: true` to capture the saved bindings, or pair it with `pin_resolved: true` to capture effective model selections.

Preview and apply resolve the entire profile together, including changes to managed launchers. For example, a profile
can change Information processing while clearing screening and translation, and the preview shows the translation
model that will run with the new connection. Drift compares saved fields, so a child that follows its parent can use a
new model without drifting. Existing profile and rollback entries that need a binding to preserve their previous
screening choice are updated during the one-time manager upgrade. See [Model Settings](model-config.md#editing-and-inheritance).

A scheduled task whose saved override outlives the task can be cleaned up without recreating that task.
`persona_settings` accepts `{"action":"set","key":"model_config.task.<id>","value":null}` when the task is absent
and has a nonempty override. The approval card or `owner_action_prepare` item shows the old choice and the return to
Conversation defaults. Approval rechecks the revision and returns the empty override. The retired legacy
`model_config.task.<id>` records remain inert.

## Collaboration roles

Enable [Collaboration roles in Settings › Labs](../web/web.md#labs) for the selected Assistant. The default is off.
Turning it off hides the roles card and stops use of the standalone roles and their instructions. Saved roles and
the background supervision binding are kept. While off, Agent presets come from the active saved model profile.

Settings › Models › By purpose shows the roles alongside day-to-day model settings and saved model profiles. A new hub offers `@fast`, `@daily`, `@dev`, `@review`, and `@writing` from its configured Main chat and New Agent bindings. When configured, the Main chat provider's small model is used for `@fast`. Untouched roles follow the configured purposes. You can edit, rename, or remove these roles and make your own. Applying a profile makes its saved roles active. Deactivating it returns to the standalone roles. If the selected profile has disappeared, the supervision role remains available while other role starts report the missing profile.

Interactive dispatch uses the active role catalog. `task_plan` and `agent_start` expose `tier` as the worker role handle. When `tier` is omitted, dispatch uses the configured default role, including when an older caller or a space supplies an execution preference. Without a configured choice it tries `@dev`, then `@daily`, then the first ordinary role in handle order. The chosen role uses its usual candidate policy. Explicit execution preferences narrow the choices to compatible candidates in the role. When none match, launch resolution honors the explicit execution choice and carries the role's handle, display name, and instruction into the launch. Removing a configured default clears the selection and restores this order. A profile and the standalone catalog each keep their own selection. Manual New Agent starts keep their own binding. The Labs switch restores that binding as the dispatch default when turned off.

The built-in `@supervise` role shares the background supervisor's `assistant.supervise` purpose binding. Editing either entry updates the same override. Restore inheritance in the role editor to clear the override, speed, and fallback candidates while retaining the entered label, description, and instruction. Persona triggers this system role automatically in the conversation. The worker dispatch tools refuse it. The role cannot be set as the default, deleted, or renamed. Applying and capturing a model profile leave this separate purpose override in place. A purpose that inherits its binding keeps following its parent.

Role handles contain 1–24 lowercase ASCII letters, digits, underscores, or hyphens. Each role can set an optional `display_name` up to 80 runes, a one-line `description` up to 500 runes, a launcher with optional model, effort, speed and ordered fallback candidates, and an optional multiline `prompt` up to 2,000 runes. The description helps the assistant choose a role. Its prompt is passed to a delegated Agent started on the role.

A role may also set `delegation_mode`, `briefing_style`, `readonly` and, for the collaboration pipeline, `pipeline_kind`, `pipeline_worktree` and `pipeline_contract`. `delegation_mode` is `prefer` (the default, stored as absent) or `always`: with `always`, the assistant hands the work the role covers to an Agent on that role instead of doing it in the conversation. `briefing_style` is `outcome` or `guided`; the default is the empty string (stored as absent), which leaves briefing granularity to the global orchestration policy and adds no marker: `outcome` tells the assistant to brief a strong model with the goal, audience, settled decisions, red lines, acceptance and relevant Skills only, leaving layout, file splits and step order to the model; `guided` allows a step-by-step brief. A non-empty style is shown as `brief: outcome` / `brief: guided` on the role line in `<persona-context>`. `readonly` is a hard runtime constraint, not a preference: every dispatch on the role runs read-only, an explicit write capability or permission is refused before anything starts, and a dispatch that asks for nothing is locked to `capability=readonly` (`enforce_readonly=true`, wire `permission_mode=plan` for older-node compatibility; on Claude the node launches in `default` (ask) mode under its fail-closed default-deny `PreToolUse` `readonlyguard` while keeping `PermissionRequest` / hub capability rules as a second gate, and Codex stays in its read-only sandbox). A read-only role may only carry `plan`/read-only candidate permission modes (or none). The built-in `@supervise` role cannot be read-only or `always` delegate. All six fields are optional and omitted by older clients; an omitted field keeps its stored value on the live-role and profile write paths. The three pipeline fields are stage defaults read by [Collaboration roles](collaboration-roles.md): `pipeline_kind` is a stage kind, `pipeline_worktree` an isolated worktree (forced false for a read-only role or a review/verify stage), and `pipeline_contract` the default `artifact`/`commit`/`verdict`/`summary` set. Omitted pipeline fields take the handle's defaults, so a new hub needs no second role catalog.

| Method | Route | Behavior |
| --- | --- | --- |
| GET | `/api/v1/model-roles` | Returns `revision`, `roles` keyed by handle, the optional configured `default_role`, and `effective_default_role` (empty when no ordinary role is available). Each role has `role_kind` (`worker` or `system`), the usual tier execution fields, and `effective_resolved`, the same resolution data as Model Configuration. `built_in` and `inherited` are present when true for `supervise`. |
| PUT | `/api/v1/model-roles/{id}` | Saves a role at the supplied `revision`. The body is a flat tier with optional `candidates`, `delegation_mode`, `briefing_style`, `readonly`, `pipeline_kind`, `pipeline_worktree` and `pipeline_contract`. `previous_id` renames an existing role in one write. `default: true` chooses the ordinary role as the fallback and `default: false` clears the selection if this is the configured role. Omitting `default` keeps the selection. Omitting `delegation_mode`, `briefing_style`, `readonly` or a pipeline field keeps the stored value; an empty `briefing_style` resets it to the default; an empty `pipeline_contract` clears it. `inherit: true` restores inheritance for `supervise`. Returns the updated catalog. |
| DELETE | `/api/v1/model-roles/{id}` | Deletes an ordinary role at the `revision` query parameter and returns the updated catalog. |

These routes need full credentials and the experiment enabled for the selected Assistant. While off they return HTTP 409.

All three routes require full access. A stale revision returns 409. The standalone catalog stores edits and removals in Postgres. Saved profile tiers carry the same metadata, and legacy profile edits that omit `display_name` or `prompt` preserve their saved values.

## Agent presets (tiers)

The execution fields of a collaboration role are also available as an Agent preset. A multi-candidate tier may set `candidate_policy` to `ordered`. Its absence or `pace` in saved profiles retains the existing linear-pace default. The Web and Apple role editors expose both fallback strategies, keep the stored policy when the field is omitted, and save `pace` explicitly when the user chooses it. The collaboration catalog allows 12 custom roles alongside built-in `supervise`, with up to six candidates per role.

**Read-only role contract (#30331).** A tier or role may set `readonly: true`. The shared launch resolver enforces it for `task_plan`/`task_dispatch`, `agent_start`, `task_spawn` and placements: an explicit `capability` of `workspace`/`full`, a write permission mode, or a write `plan_then` is refused with an actionable error before anything starts; a dispatch that names no write is resolved with capability `readonly`, `enforce_readonly=true` (wire `permission_mode=plan` for older nodes; on Claude the node launches in `default` (ask) mode so Plan Mode never triggers while enforcing read-only in its fail-closed default-deny `PreToolUse` hook and keeping `PermissionRequest` / hub capability rules as a second gate, while Codex uses its read-only sandbox), and a read-only caller ceiling. `task_plan` applies the same contract while the card is made, so a read-only role's card is locked rather than becoming writable at Start. `task_spawn` locks its child to `readonly` (wire `plan` + `enforce_readonly=true`) when the named or default role is read-only. The role's `permission_mode` is its default candidate mode; for a read-only role it is also an upper bound, and saving a write mode on one is refused. A role's read-only contract survives candidate selection and is shown in the live role snapshot.

A paced tier with two or more candidates may also set `balanced: true` to become a **balanced pool**: every launcher family competes by quota headroom alone (the replacement order and the Codex-as-fallback rule are off for it), and a candidate with no quota window gets the headroom curve's top penalty, so it takes the overflow once the windowed candidates run low. When the profile in use has a balanced tier, an Agent start that names no preset, launcher, model, runtime or channel, and whose space sets no launcher or model, joins that pool instead of the `agent.new` default (`dev`, `standard`, `coding`, `core` are tried first, then any other in name order; `models.DefaultBalancedTier`). A read-only side start outside task dispatch and a start that skips the model defaults do not. `balanced` is absent, which means off, in every saved profile until someone sets it, so existing starts are unchanged. An edit that turns it on for an `ordered` tier or a tier with fewer than two candidates is refused. Switch all models keeps a balanced tier like any paced pool unless `tiers_mode` is `all`.

A tier can set an optional `host` for `task_plan` (including leaders and their workers) and `agent_start`. For example,
set `"host": "herdr"` on a tier that launches `agy` to open those tasks in Herdr tabs. The host applies to all
candidates in the tier. An explicit start host wins, and a different launcher that bypasses the tier also bypasses
its host. With neither a preset host nor an explicit host, Antigravity uses its companion when available.
Read-only Antigravity tasks require the companion.
Set or clear the host through `persona_settings` (`model_profiles.tiers`) or the model-profile API. An omitted
field keeps the saved host during an edit. Send `"host": ""` to clear it.

- **The assistant** reads the live role summaries from its snapshot and sends a handle in `tier` to `agent_start`, a `task_plan` task, or `task_spawn`. Explicit overrides take precedence. An explicit launcher, runtime, or channel that differs from the role's selection bypasses that role's execution binding. A queued task resolves against the roles active when it starts. The plan and dispatch can show the requested role alongside the selected execution settings.
- **Another Agent for the same task keeps the candidate its previous Agent ran on** (#14701, reversing #12618 for tiers): `task_retry`, the card's Retry, a continuation (`task_plan` with `continues`) and a queued or restarted start read back resolve the launch again when they start. Field by field, what that call names wins (`task_plan`: `launcher`, `tier`, `model`, `effort`; `task_retry`: `launcher`, `model`). When the call names no launcher, model or other tier and the previous Agent of that task (or of the to-do a continuation takes over) ran on a tier, the start keeps that tier's candidate it ran on, as long as the tier still lists it, the computer has it and its health check has not failed; an effort the call names is laid over it. See "Continuations keep the candidate" below for when it re-picks. Otherwise a retry keeps what the task's own plan named; then the task's tier resolves against the profile in use now, and an unnamed launch uses the current default role with collaboration roles enabled, or the Agents binding with the experiment off. A previous Agent that ran on no tier leaves nothing to keep. A start never writes the launcher, model, effort or speed it resolved from a tier, the Agents binding or a start-defaults policy back into the plan as the task's own (`PlanTask.storedLaunch` in `server/internal/assistant/tasks.go`): what ran is in the Agent's session and, for a failed start, in the plan task's `error_args.launcher`. Only a launcher put in place of the resolved one is kept, as the card shows it: the one the computer has for a default it lacks (#2661) or the one an engine ran instead (#8140).
- **Agents that start other Agents** (#14672): the new-Agent form of `a2a_send` and `dispatch_start` take `tier`, resolved as `agent_start` resolves it: an unknown tier, or one whose launcher the target computer lacks, is refused (`err_tier_not_found`, `launcher_not_on_machine`) before anything is recorded or started, and a launcher named with it that is not the tier's own wins while the tier gives nothing. The tier's launcher, model, effort and faster speed reach the start; its permission mode deliberately does not, so an owner's presets never raise what an Agent-started Agent may do (an `a2a_send` launch stays in `plan` unless the caller requests a higher mode it is attested for; `dispatch_start` keeps its own rule). Agents have no snapshot, so they read the presets on request instead: `a2a_sessions` with `presets: true` lists them for every computer a launch can go to (the caller's own included), and `dispatch_read`'s overview for every computer a task can go to, each with what it runs and its description, filtered as New Agent's list is (only the presets whose launcher that computer has where its new Agents start, one whose launcher failed its latest check marked unavailable). The tool texts only describe `tier`: they are static and sent with every request. A retry with the same `message_id` matches only with the same tier ([A2A](../integrations/a2a.md)).
- **New assistant conversation**: `conversation_new` accepts an optional `tier` from the active collaboration roles. Its launcher must be available for assistant conversations on the assistant’s computer (the `?purpose=assistant` picker). An unknown tier or incompatible launcher is refused before the first message. The reply names the running configuration, and the conversation keeps the preset’s launcher, model and effort as its own `model_pick`. A preset’s faster speed (`fast`, `ultrafast`) starts a Codex conversation on that native `service_tier`, as Fast on a new conversation does, and its thread keeps it; another launcher starts at its own speed, and the reply says the speed was not applied. The preset’s permission settings do not carry over.
- **Scheduled tasks** (#20809): a task's `tier` (task creation, PUT or PATCH edits, `schedule_routine`, and `schedule_followup`) is resolved again at each run of its own conversation, through the same pick a plan task's start makes, on the computer the task runs on, so a profile switch moves the task without editing it. The tier and the task's own launcher, model and effort exclude each other: saving a tier clears them, a body or call giving both is refused, and setting any of them clears the tier. An unknown tier is refused on save with the profile's tiers (`err_tier_not_found`); a switch that takes it away fails the run with the same error and never starts another model. Saving a tier and starting a run both consider only candidates that can run an assistant conversation on the target computer. If none qualifies, the error identifies the tier and the rejected candidates. Binding a tier requires a readable launcher catalog. A later discovery failure preserves the existing run-time behavior for unconfirmed launchers. TRAE CLI qualifies when the node advertises its assistant backend. Its ordinary conversations support read-only Plan mode. Inbox retains its four permission modes and Persona MCP tool restrictions. The task's own permission mode wins over the tier's. Set a TRAE conversation mode on the task or assistant purpose; the shared TRAE Agent preset has no terminal permission-mode flag. A task that continues its source conversation takes no tier. GET lists `tier` and the resolved `execution`.
- **Caller intent and generated launch state stay separate** (#12618): an explicit model survives when #2661 replaces an unavailable default launcher; only a model supplied by that old default gives way to the replacement's own default. A `task_retry` override that names a launcher but no model selects that launcher's native default even when its provider matches the Agents binding or it is already the plan's launcher. The hub persists that choice as the optional `launcher_default_model` field, and `task_spawn` honors it for the assignment even when an older node reports only a resolved model. The optional `start_permission` separately records the assignment's effective last-start mode, so an older node with no live parent permission does not need to infer Allow all from the launcher. Likewise, the optional `caller_permission` pointer records the actual caller permission before the card or a start settles one: empty means the caller named none, so a generated Allow-all mode is settled again when a later start changes runtime; a non-empty value, including an explicit `bypassPermissions`, remains the caller's. New `task_plan` input cannot set these hub-owned fields, and a real card permission edit updates `caller_permission`. Each retry refreshes optional `retry_from_agent` and `retry_from_allow_all` with the failed start's actual runtime kind; an admission-queue read-back or cross-machine reroute uses that durable evidence instead of reinterpreting a machine-local launcher name on the destination.
- **Compatibility boundaries are explicit**: a launcher substituted while the plan card is prepared is plan-owned and stays on later retries rather than reverting to the current default. A legacy row with no `caller_permission`, `start_permission`, `launcher_default_model`, `retry_from_agent` or `retry_from_allow_all` is opaque: its non-empty launcher/model/effort/permission tuple is retained, with no migration or guessed re-resolution. An older writer that drops the new optional fields restores that conservative behavior. Generated tier/default speed is not written back as the caller's speed; a genuinely explicit speed is retained.
- **New Agent** (web, iOS/Mac and Android): `GET /api/v1/machines/{mid}/launchers` adds `tiers` (the live roles with a candidate that computer has, each shown on the first such candidate, `candidate` its position when it is not the first; a direct API provider is in no computer's list) and `tiers_profile {id, name}`. Picking one fills launcher, model, effort, and (when set) permission mode as picking them by hand would; they can still be changed, a change by hand unmarks the preset, and picking it again goes back to the defaults. On iOS/Mac a **Preset** row appears only when tiers are offered and opens a native picker with the active profile's name, each tier's description and launcher/model/effort. A preset's model that is the launcher's own default is still sent when Model Settings would otherwise run another model there. The start request is unchanged and contains no `tier`, so an older hub simply shows no preset row and keeps the existing defaults. The current forms do not show, edit or apply a preset's speed; speed is for `agent_start`, planned tasks and API consumers. A preset whose launcher failed its health check is disabled in the native picker and names that health problem (the web marks it and the launcher list explains Try anyway). When the launcher can't take the preset's model (it fixes its own `--model`, or takes no typed ID) or the model can't take its effort, the form says what is not used instead of quietly running something else; those explanations remain available when the model list is absent or fails. On iOS/Mac and Android, Start is disabled and guarded while a picked preset with a model or effort is waiting for that launcher's model list, with a loading note, so it cannot validate against or send fields from the previous launcher's list. Android draws the tiers in a native section before Agent type with the profile name, each tier's description and launcher/model/effort and its health reason. A blocked tier opens the existing blocked-launcher help; **Try anyway** applies the whole preset, with duplicate background health reasons hidden only while preset help is open. Compatibility text names any model or effort left out.
- **Native plan cards**: iOS/Mac and Android preserve a plan task's optional `tier` when decoding and encoding it. The model chip gives an explicit model first precedence; otherwise it shows `launcher · Preset <tier>` when a launcher is present, `Preset <tier>` without one, and otherwise retains the launcher/Default Model display. Android shares this rule across Glass, Brief and Board, and its plan editor leaves the tier data unchanged. Starting the plan still resolves the tier on the hub at dispatch time, using the profile active then.
- **Editing in a conversation**: `persona_settings` key `model_profiles.tiers`. `get` lists live roles and saved profile tiers with their candidates, aliases, policies, delegation modes, briefing styles and read-only constraints. `set` takes `{"tier", "launcher"?, "model"?, "effort"?, "speed"?, "permission_mode"?, "candidate_policy"?, "delegation_mode"?, "briefing_style"?, "readonly"?, "balanced"?, "host"?, "display_name"?, "description"?, "prompt"?, "candidates"?, "aliases"?, "profiles"?, "remove"?}`; `tier` may be an alias of the tier to edit:
  - The flat fields edit the first candidate and keep the others; `candidates`, when given, replaces the whole ordered list (at most 6), and `aliases` the older names the tier answers to. `candidate_policy` is `pace` (the default, stored as absent) or `ordered`; `""` and `pace` both reset it, and any other value is refused before an approval card is made. `delegation_mode` is `prefer` (the default, stored as absent) or `always`; `""` and `prefer` reset it. `briefing_style` is `outcome` or `guided`; `""` resets it to the default and any other value is refused before the card. `readonly` is a bool. Any other delegation value, a read-only role with a write candidate permission, or a read-only/always `@supervise` is refused before the card. The card text and its field diff name both settings.
  - With a profile active, an ordinary edit changes the tier in each saved profile unless `profiles` selects specific profiles. An edit with no profile active targets the standalone catalog unless it names saved profiles.
  - A field left out keeps the tier's own; a different launcher drops the old model, effort, speed and permission mode (they were the old launcher's). A tier new to a profile needs its launcher.
  - Checked before the approval card: the tier name, that the launcher is plain `claude`, a provider added in Persona that runs as a launcher, or one a computer lists (the lists are asked again before refusing, so a launcher just added to an rc file is not refused), the model ID, the effort, the speed (`standard`, `fast` or `ultrafast`), the permission mode (when supported by that launcher), and the description.
  - The card shows each profile's tier before → after, every candidate in order. Approval saves at the revision the card was made from, and only what the card showed: profiles edited in the meantime (or templates not yet saved, made again from a configuration changed since) fail with a conflict and nothing is overwritten. Only the tiers are checked, and only the edited tier's model, so a deleted provider or another tier's old model does not block a tier edit.
- **Permission mode precedence & safety**: when a tier or launcher-backed purpose sets `permission_mode`, effective precedence is `explicit caller/session override > tier preset > purpose binding > CLI native default`. Read-only task constraints (`readonly: true`), a read-only collaboration role's contract, Inbox AI twin allowlists, and guest tool sandboxes are never weakened by a tier or purpose `permission_mode`. For a read-only role the role-level `permission_mode` is a ceiling as well as a default: only `plan`/read-only candidate modes are accepted, and resolution forces the read-only capability. Unsupported modes for backends without permission modes (such as `omp` or `traex`) are rejected when saving and omitted when inherited.
- **Dispatch record**: every start a tier gives its launcher records the candidate it took. A plan task carries the hub-owned `dispatch` field (`{tier, candidate, of, launcher, model, reason, args}`, the latest start's; a `task_plan` call cannot set it), and each Agent that starts writes one row to the manager table `model_routing` (time, to-do, plan task, session, profile, `active`, tier, candidate and how many, launcher, model, effort, reason, and every candidate as judged in `detail`). A non-default `candidate_policy` is recorded as `args.policy` on the dispatch and `detail.policy` on the routing row; the default `pace` is omitted. A read-only role adds `args.readonly_role: true`, and an `always` role adds `args.delegation_mode: "always"`. `reason` is `only` (one candidate), `first` (the first candidate, or the first because none was usable), `unavailable` (an earlier candidate cannot start on that computer, named in `args.passed_over`), `score` (a later candidate scored better under `pace`), `quota` (an earlier candidate has no headroom, named in `args.passed_over`), `over_pace` (every usable candidate is over pace: the first usable one), `kept` (the previous Agent's candidate, `args.from` its position then) or `switched` (the previous Agent's candidate was re-picked, `args.rule` `quota`, `rework` or `failed_starts` with its numbers). With several candidates `args.candidates` lists each one's score, headroom and 14-day results when the choice is not the first, and the `model_routing` detail always does; `dispatch.failed` counts the candidate's failed starts in a row. Rows of the profile in use are `active`; trials of profiles not in use (#14702) are not. A decision on a tier with one candidate, or one that keeps the previous Agent's candidate (`kept`), also records that candidate's headroom as `detail.headroom` (`{known, percent, stale, recovers_at?}`, as in "Candidate status" below; `ModelRoutingDetail` in `server/internal/assistant/models/tier_pick.go`): for a task's only candidate it is what that candidate's quota check read; otherwise, or when that check left it neither known nor stale, it is read from the cached usage of the decision's target computer, with the launcher list already read and no new probe. A lookup without a target computer has no local usage to read and records `known: false`. Other decisions carry no `detail.headroom`; their candidates' headroom is in `detail.scores`.
- **No silent fallback**: an unknown tier, or one whose launcher a computer lacks, fails with the reason; it never starts on another model. On a computer whose start goes to Paseo, which runs only its own providers, a tier whose launcher Paseo does not have runs on Paseo's provider of the same kind of agent, said on the task, its card and the session (its effort lowered to one the model offers, also said), or fails when Paseo has none of that kind (#8140, `docs/integrations/paseo.md` "A launcher Paseo does not have"). This is the rule for resolving an Agent preset. It does not define or disable the headless assistant's bounded transient recovery (#3204), which uses the current launcher's ordered `/model` list, not this unordered set of named presets.

## Candidates and aliases

A tier may list several **ordered candidates** (#14700), each a launcher with its own optional model, effort, start speed and permission mode, at most 6. The order is the user's preference. The flat fields (`launcher`, `model`, `effort`, `speed`, `permission_mode`) are always the first candidate, so an older client that reads or writes only them keeps working; `candidates` is present only when there are two or more. A tier with one candidate keeps its launcher, model, effort, speed and permission mode. A plan task checks its quota before starting.

Every start on a tier picks its candidate the same way (`PickTierCandidate` in `server/internal/assistant/models/tier_pick.go`), so the plan card's preview, a task's start, `agent_start`, `conversation_new` and the start-defaults preview agree:

1. The tier is found by its name, else by one of its `aliases`.
2. One candidate: it keeps its preset. The task dispatch quota check below still applies.
3. Several: a candidate whose launcher the target computer does not have, or whose latest health check failed, is passed over (the same judgement start-defaults presets use), and the first usable one in order is taken. With none usable, the first is taken, so the start's own refusal or health detour says why, as it always did.

Nothing outside the tier's list is ever chosen; choosing a later candidate is said on the plan card (`dispatch`). Under the default `pace` policy the hub chooses among usable candidates by default replacement priority (`agy` first, Claude family second, other non-Codex launchers third, Codex last as fallback — keeping Codex out of non-runbook tiers while any non-Codex candidate is usable and has headroom) and then by score within the winning priority tier; the New Agent form and start-defaults candidate source align with this default priority for multi-candidate `pace` tiers. Under `ordered` it chooses the first usable candidate in declared order whose applicable quota windows remain above reserve, without re-ranking by score or replacement priority.

**Model catalogs (#17289).** With several candidates, a candidate whose configured model is absent from that launcher's non-empty, authoritative `launchers.models` catalog is passed over too, and the next configured candidate in order is tried. The same check applies when a continuation considers keeping its previous candidate. An explicit launcher that differs from the tier's bypasses the tier; an explicit model replaces the saved candidate model for the check, and an accepted alias runs under the launcher's resolved spelling. A failed, empty or unsupported catalog stays **unknown**, not proof that the model was removed. If catalogs refuse every configured model, the start fails with `assistant-model_profiles.err_tier_models`, naming the tier and each candidate's refusal; exhaustion by launcher presence or health alone keeps the existing first-candidate refusal or health detour. A one-candidate tier skips model catalog ranking.

### Choosing a candidate (#14701)

Only a tier with several candidates is scored. Each usable candidate gets a score, lower is better:

`Score = T × (1 + β(1 − FP)) + κ·T / √(n + 1) + μ / (1 + 10·H)`, with β = 1, κ = 0.5, μ = 30.

- **T** is the median wall-clock minutes from dispatch to acceptance (`task_estimate_rounds.actual_minutes`) and **FP** the first-pass rate (accepted with no `rework` review in `todo_supervision.reviews`), over the last 14 days of the same tier on the same launcher and model, joined to the candidate through the to-do's latest `model_routing` row of the profile in use. **n** is that sample count. Both are shrunk toward the tier's pooled values with five samples' weight, `(n·observed + 5·prior) / (n + 5)`; a tier with no samples at all uses 30 minutes and 0.5. Once a candidate has been tried, few samples cost more (the κ term); an untried candidate (`n = 0`) carries no κ term, so a candidate the owner listed is tried once before the samples decide (#17011: charging it the full `κ·T` while a tried one paid `κ·T/√(n+1)` locked it out as soon as another candidate had one sample).
- **H** is the candidate's quota headroom, in account-windows (0.17 = 17 percentage points of one account's window). Per account and window: `max(elapsed share, start share) × (1 − reserve) × 100 − used`, where the elapsed share is the web's pace (`web/src/lib/usage-pace.ts`), the start share is 0.2 for the 5-hour window and 1/7 for the weekly one, and the reserve 15 % and 10 %. What was not used earlier stays available later. An account counts its tightest window that applies (a per-model window only for the models of its group), floored at zero; H sums the accounts of the launcher's usage provider: an admission group's gateway `quota_pool` or channel quota source (or an unambiguous gateway match by custom `ANTHROPIC_BASE_URL` / `BaseURL`), counting only that gateway's accounts of the launcher's or model's own provider (splitting Claude, Codex and Antigravity readings on shared `auto` gateways and never cross-reading mismatched providers or a computer's own subscription), else the agent the launcher runs (`agy` reads `antigravity`), read from its health record, its managed entry (defaulting non-API launchers to `claude`) or the machine's last-seen rc-file and companion launchers (including custom `ANTHROPIC_BASE_URL` entries and launchers named after their agent). For a local subscription, the hub matches the node's usage source on the target computer to the launcher's profile directory digest, runtime instance or Antigravity wrapper. It uses that source's own windows and freshness, even when the usage screen groups readings from several sources into one row. A missing or ambiguous match has unknown headroom. For older unscoped launchers, a single local reading can still inform the pace estimate. A window with nothing used and no reset time (or an epoch-zero sentinel) has not started its clock and counts its start share. The accounts are the merged usage accounts the manager already holds (`Devices.UsageAccounts`, the same 30-second cache as `GET /api/v1/usage/windows`; nothing extra is read). When no fresh window says anything about a gateway provider (a gateway lists accounts whose numbers carry no time window), the account-pool view answers: the gateway's account list for a `quota_pool` launcher, or the provider's capacity (`Devices.CapacitySnapshot`) for an unmatched custom-gateway launcher; each schedulable account counts one start share (0.17), and none schedulable is known H = 0 until the nearest cooldown end or reset. For the account list, an account with optional `model_availability` answers counts only when its entry selects the requested model (matching `public_models` aliases too); an unsupported, unknown or missing answer in a reported roster counts nothing and contributes no unrelated model's reset, while an account with no model answers keeps the account-level count. The requested model, not the channel's `quota_pool` window-group name, is what that roster is matched against. The same H and recovery time appear in the candidate's `quota_warnings`. A local subscription launcher with no fresh reading for its machine does not fall back to provider-wide capacity across other machines. A stale reading, or none, is **unknown**: it adds nothing to the score and excludes nothing.
- **Ordered H** (`candidate_policy: "ordered"`) is reserve-based rather than linearly paced: per applicable window, `(1 − reserve) × 100 − used`. A negative weekly linear pace therefore does not exclude a candidate while `used` remains below the allowed `90` points of the weekly window (or `85` points of the short window). An account reaches its reserve at `H ≤ 0` and regains headroom at the binding window's reset; an unused window with no reset time counts its full allowance above reserve (90 weekly, 85 short). Unknown or stale readings remain non-excluding, and the same account provider/capacity fallbacks apply.
- A candidate with known H ≤ 0 is passed over (`quota`); when all are over pace or at reserve, a candidate with quota remaining can still run (`over_pace`). Under `pace`, live tier dispatches narrow the eligible pool first: non-runbook tiers (development, debugging, design, research) reserve Codex as a last-resort fallback whenever a non-Codex candidate is eligible, and eligible candidates are then grouped by replacement priority (`agy` > Claude family > other non-Codex > Codex) before scoring within the winning group. Scores within one point go to the earlier candidate in declared order. Single-candidate tiers and explicit launchers skip scoring. Ordered tiers retain their declared priority.

**Plan task dispatch.** Before a task starts, the hub checks the launcher and model resolved for its target computer, including defaults, runtime/channel selections and tier overrides. If placement moves the task, the hub repeats the check on the new computer. A fresh applicable window reporting 100% use or more takes that account and model out of consideration. If the launcher selects its own model, account-wide windows still apply. A model-specific window requires a known model. An Antigravity Third-party window applies to Claude and GPT. Gemini has its own allowance. When every available candidate is exhausted, the task stays unstarted and reports the earliest recovery in UTC. For one account, all exhausted windows that cover the model must reset. Across accounts that the launcher can use, the first such recovery wins. A missing, stale or unattributable reading leaves the candidate available. An estimated reset in Antigravity error text does not establish window exhaustion.

### Quota routing

Quota routing chooses among a tier's candidates by how much quota each has left for the rest of its window, so that work flows to subscriptions that would otherwise expire unused and away from ones running ahead of an even spread. It covers Agent dispatch on tiers only. **The main chat is not routed**: quota routing never reads or writes a profile's `purposes`.

The owner's setting `assistant.quota_routing` (the `persona_settings` tool and the settings API; a change applies to the next dispatch, with no restart) holds:

| Field | Default | Meaning |
| --- | --- | --- |
| `mode` | `shadow` | `off`: "Choosing a candidate" above decides, and nothing else is computed. `shadow`: it still decides, and quota routing's answer is recorded next to it. `on`: quota routing decides. |
| `lambda` | `2` | How strongly quota weighs against measured efficiency (0 to 10). |
| `unlimited_execution_score`, `unlimited_judgment_score` | `60`, `10` | The quota score of a flat-rate pool for the two quota classes. |
| `quality_min_samples`, `quality_first_pass`, `quality_hold_hours` | `8`, `0.35`, `24` | The quality hold below. |
| `auto_include_unlimited` | `true` | Whether execution tiers add flat-rate pools on their own. |

A sparse edit keeps the other fields. Setting `mode` to `off` is the rollback: it restores the earlier chooser at once and needs no release.

**Where the numbers come from.** A usage source may describe its pools in a `quota/1` document (`docs/extensions/extensions.md`, "The quota/1 document"). A candidate whose source sends none is read from the same usage windows as the headroom above (source `windows`); a candidate with neither is scored from its headroom alone (source `none`).

**Score of one window.** With `used` the percentage used, `P` the protection line (the source's `protect_percent`, else 85 for a window shorter than a day and 90 otherwise) and `t` the share of the window still to run (at least 0.1 for a short window and 1/28 for a long one):

- `pull = clamp(((P − used) / P) / t, 0, 4)`: above 1 the quota is being used more slowly than an even spread, below 1 faster;
- `cool = 1` up to 70 % used, falling quadratically to 0.2 at 85 % and staying there.

**Score of an account bucket.** `R = 25 × pull_long × min(1, pull_short) × cool`, from 0 to 100: `pull_long` is the longest applicable window's pull, `pull_short` the shortest's (left out when the bucket has one window length) and `cool` the lowest of its windows. A source's `routing_score` can only lower `R`. The bucket's state is:

- `blocked`: a window reached its protection line (`protect_line`), the account is cooling down (`cooldown`) or the source does not schedule it (`unschedulable`). It is passed over, and `recovers_at` says when it returns where that is known;
- `hot`: a window is more than 85 % used or the shortest applicable window's pull is under 0.5. It is used only when no candidate is `ok`;
- `ok` otherwise, with a reason `underburn` (pull of 1.2 or more), `on_pace` or `overburn` (0.8 or less);
- a bucket with no readable window, and every bucket of a stale document, is unknown: `R = 0`. Zero is the bottom score, not the on-pace `25`; an unknown `ok` candidate competes in its own layer after every known `ok` candidate and before `hot` ones.

A model bucket applies to the models its globs match. Unless the source declares it `exclusive`, its windows apply together with the account's, so either line can block the model; a declared `exclusive` bucket replaces the account's windows of the same length for those models, and other models still answer to the account's.

**Score of a pool** follows how the source routes: `best_bucket` takes the best schedulable bucket, `round_robin` the mean of the schedulable ones, `sticky` the conversation's own bucket when it is known and otherwise, like `unknown`, the worst schedulable bucket. A pool is blocked when it is unhealthy or every bucket is blocked. An `unlimited` pool scores `R = 60` for an execution tier and `R = 10` for a judgment tier.

**Choosing.** Each usable candidate gets `Score = E × (1 + λ(1 − R/100))`, lower is better, where `E` is the efficiency part of the score above (`T × (1 + β(1 − FP)) + κ·T/√(n + 1)`, without the headroom term). Candidates are compared in layers: known `ok`, then unknown/stale `ok`, then `hot`; `blocked` is not chosen. A layer competes only when the earlier ones are empty, so any fresh readable `ok` pool, even one scoring below 25, stays ahead of an unread or stale candidate, and an unknown `ok` candidate stays ahead of a `hot` one. Within the layer the lowest `Score` wins; within 3 % the higher `R` wins, then the declared order. Among unknown candidates `R` is 0 for all, so efficiency and then the declared order decide. When every usable candidate is blocked:

- an **execution** tier does not start over a protection line. The task waits in the same quota queue as an exhausted account (reason `quota`, with the earliest `recovers_at`), never `over_pace`;
- a **judgment** tier may fall back to a candidate that only a protection line holds back (reason `over_pace`), since holding a review costs more than its quota.

**Quota class.** A tier's `quota_class` is `execution` or `judgment`. Left empty it is derived: a review stage, a read-only role, the supervision role and a tier whose name or alias is `core`, `strong`, `deep`, `heavy` or `max` are `judgment`; every other tier is `execution`.

**Ordered tiers** (`candidate_policy: "ordered"`) keep their declared order and the earlier chooser in every mode; under `on` they only record what quota routing would have chosen. Under `on`, tiers that are not ordered drop the earlier family ordering (Codex as a last resort, replacement priority): only state, `Score` and the declared order decide.

**Flat-rate pools join execution tiers.** Under `on`, an execution tier that is not ordered also considers the launchers of healthy, fresh `unlimited` pools on the target computer (at most four) as temporary candidates after its own. They are marked `auto: true` in the dispatch record and are never written into the profile. Judgment tiers, ordered tiers, starts that name their launcher or model, and `auto_include_unlimited: false` add none. Under `shadow` they appear only in the recorded routing.

**Quality hold.** A candidate with at least 8 samples on the tier in the last 14 days and a first-pass rate under 0.35 is treated as `hot` for 24 hours (reason `quality_hold`), then tried again until a new sample arrives.

**Excluded families.** A start can name model families it must not run on (a review must not run on the family that wrote the change). Candidates of those families are passed over in every mode; when no other candidate is left the start is refused or waits, and never falls back to an excluded family.

**What is recorded.** Unless the mode is `off`, a dispatch's `model_routing` detail carries `routing`: the mode, the quota class, whether quota routing decided, its choice and the earlier chooser's (`index`, `earlier_index`), and per candidate the source (`quota/1`, `windows`, `none`), pool, state, `routing_score`, `total`, reasons and buckets. Buckets are named by the ids their source gave them (derived ones by position); no account id is recorded.

### Continuations keep the candidate

The next Agent of a task keeps the candidate its previous Agent ran on (see "Another Agent for the same task" above), read from the plan task's `dispatch` or, for a continuation, the to-do's latest `model_routing` row. It re-picks among the other candidates, with reason `switched` and the rule in `args`, only on a clear problem:

- **quota**: under the tier's policy the candidate has no headroom (known H ≤ 0) and does not recover within two hours; an `ordered` candidate therefore remains kept across a negative linear weekly pace while it still has reserve;
- **rework**: the to-do has been sent back for rework twice (`supervision.round` ≥ 2);
- **failed starts**: three starts in a row on it failed (`dispatch.failed`).

A tier with one candidate keeps its selection. A fresh exhausted window still prevents the task from starting, including on a continuation. With several candidates, the task can switch as soon as a window is confirmed empty. A candidate the tier (or, after a switch, the profile in use) no longer lists, or one this computer cannot run now, is chosen again as for a first start.

A candidate whose model is no longer in a non-empty catalog is also chosen again. If no configured alternative is usable, the continuation keeps its original usable candidate with the launcher's resolved spelling and its metadata rather than selecting an unlisted model.

### Trial of inactive profiles (#14702)

To try a profile before switching to it, copy the active profile, add ordered candidates to its tiers, and leave it inactive. On every dispatch that records an active `model_routing` row, the manager also evaluates each inactive profile (up to 20, in stable ID order) after the active row is written, on its own goroutine and its own 5-second budget, so the dispatch never waits for it: it looks up the same tier by the active tier's name or one of its aliases, matched against each profile's tier names and aliases (`LookupTier`), runs the same candidate pick against that profile without starting anything, and writes a `model_routing` row with `active = false` carrying the same to-do, plan task, session, tier, chosen candidate, reason, and per-candidate scores/headroom detail. A profile without that tier writes nothing. Trial errors are logged only and never fail, delay or alter the real start. The trial picks as for a first start: it does not apply the continuation rule that keeps the previous Agent's candidate.

`GET /api/v1/model-profiles` adds `trial: {days: 7, dispatches, would_switch}` to every profile not in use and omits `trial` on the active profile (and on every profile when the counts cannot be read, rather than showing 0):

- **`dispatches`**: distinct dispatch decisions in the last 7 days that have a trial (`active = false`) row for that profile.
- **`would_switch`**: the subset of those dispatch decisions where the trial row's `launcher` or `model` (either one) differs from the active (`active = true`) row of the same dispatch decision. A decision is matched by its session when it has one, otherwise by the same to-do, plan task and recording time.

### Candidate status (#14702)

`GET /api/v1/model-profiles/{id}/candidates` is a read-only endpoint returning each tier's candidates in 0-based order with their current quota headroom under that tier's `candidate_policy`, 14-day measured efficiency, and how a dispatch's scorer would judge them now:

```json
{
  "days": 14,
  "tiers": {
    "dev": [
      {
        "score": 26.4,
        "would_pick": true,
        "index": 0,
        "launcher": "coding",
        "model": "standard-coding",
        "headroom": { "known": true, "percent": 17.0, "stale": false },
        "stats": { "n": 5, "minutes_p50": 18.4, "first_pass": 0.6 }
      },
      {
        "skip": "unavailable",
        "index": 1,
        "launcher": "backup",
        "headroom": { "known": false, "percent": 0, "stale": false },
        "stats": { "n": 0 }
      }
    ]
  }
}
```

When a candidate's quota cannot be read or all matching accounts are stale, `headroom.known` is `false` (and `headroom.stale` is `true` when accounts were present but out of date); unknown headroom is never reported as full. `recovers_at` is included only when `known` is `true` and headroom is at or below zero. `stats.minutes_p50` and `stats.first_pass` are present exactly when `stats.n > 0`, so a measured 0 is still sent. An unknown profile ID returns 404.

The optional `machine` query parameter (`?machine=<computer id>`, trimmed) names the computer whose launchers are judged: its cached launcher list, launcher health, model quota and capacity cool-downs, and usage headroom. When it is missing or empty, the assistant's configured computer (its settings' `machine_id`) is used (the route in `server/internal/assistant/models/model_profiles_routes.go` passes it to `ModelProfileCandidates` in `server/internal/assistant/models/profile_trial.go`). The preview reads cached inventory and health only: it never probes a node or records a quota event. Each tier's candidates are then judged by the scorer a dispatch uses (`scoreTier`):

- **`score`**: the score of a usable candidate, unless its known headroom is at or below zero, rounded to two decimals; lower is better, and the choice follows "Choosing a candidate" above.
- **`skip`**: why a candidate is passed over: `unavailable` (on that computer its launcher health marks it unusable, its model's quota is marked unavailable, it is in a capacity cool-down, or the launcher is refused there), or `quota` (known headroom at or below zero, or unusable while every matching usage account has a window used up until its reset).
- **`would_pick`**: `true` on the candidate the scorer would choose. When no candidate is usable, no candidate carries it; when every usable one is out of headroom, the scorer still marks one (reason `over_pace`).

Each of the three is omitted when empty.

Unless quota routing is `off`, each row also carries `routing`, its reading under "Quota routing" above:

```json
"routing": {
  "mode": "shadow",
  "class": "execution",
  "would_pick": true,
  "index": 0,
  "launcher": "coding",
  "model": "standard-coding",
  "source": "quota/1",
  "pool": "team-pool",
  "state": "ok",
  "routing_score": 38.4,
  "total": 58.1,
  "reasons": ["underburn"],
  "buckets": [
    { "bucket": "seat-1", "state": "ok", "routing_score": 38.4, "remaining_pct": 59, "remaining_days": 3.5, "daily_target_pct": 12.25, "reasons": ["underburn"] }
  ]
}
```

`remaining_pct` is `100 − used` of the bucket's longest applicable window, `remaining_days` the days until that window resets and `daily_target_pct` the percentage points a day that would bring it to its protection line exactly at the reset. `routing.would_pick` marks quota routing's choice, which under `shadow` can differ from the row's own `would_pick` (the candidate a dispatch would really start). Under `on`, an execution tier's rows are followed by the flat-rate launchers a dispatch would add (`routing.auto: true`). At most 20 buckets are listed per candidate.

Before planning a task, a supervisor can see `quota_warnings` on a profile returned by `model_profiles_list` or
`model_profile_get`. The tools use the same cached usage windows for the calling computer, defaulting to the
assistant's configured computer. Warnings are grouped by tier. Each names the launcher, the model if configured,
and the candidate's remaining headroom as `percent` under the tier's policy. The tools warn when a candidate has
known zero headroom under that policy and include a future `recovers_at` in UTC when available. `percent` is
dispatch headroom, not the quota left on the account: `basis` says what it measures (`pace_headroom` under the pace
policy, `reserve_headroom` under `ordered`, both from a usage window; `capacity` from a gateway's pool inventory or
provider capacity). With a usage window, `used_percent` and `remaining_percent` (`100 - used_percent`, at least 0)
describe the tightest window of the account that recovers first, and under pace `pace_deficit_pp` is how many percentage
points its use runs ahead of the pace line, so a week 25% used on its first day warns with `percent: 0` and
`remaining_percent: 75`. A `capacity` warning carries no usage numbers. An empty or
expired usage cache does not poll the nodes or produce local subscription warnings. For gateway launchers,
the tools can still report exhaustion from the in-memory pool inventory or provider capacity. They omit
`quota_warnings` when no candidate has a warning. The warnings are advisory and do not block dispatch.

**Aliases** are older names a tier still answers to. When a profile is read, the two tiers Persona seeded under strength names are renamed by the kind of work: `strong` becomes `core` and `standard` becomes `dev`, with the old name kept as an alias and nothing else changed; the next save stores it. A tier you made yourself keeps its name, as does a seeded one whose new name is already taken. So a stored plan task, a start-defaults preset or an older client naming `strong` or `standard` resolves to the same launcher and model as before. Within a profile an alias is a valid tier name that is neither another tier's name nor another tier's alias. Renaming a tier yourself does not add an alias; list the old name in `aliases` if anything still names it. History entries keep the names they were written with.

A PUT from an older client sends a tier without `candidates`: its flat fields replace the first candidate, and the other candidates, aliases and an existing `candidate_policy` stay as they were. Omission preserves the stored policy, including through the older flat-shape rename below; a body that explicitly sends `candidate_policy: ""` or `"pace"` resets it to the canonical default, and `"ordered"` opts in. A body with `candidates` (or `aliases`) states them itself, and an empty list clears them; when it sends both, the flat fields follow the first candidate. A client that knows `candidates` sends a one-item `candidates` list when it cuts a tier down to one candidate, so the hub does not mistake it for an older client's flat shape and keep the removed ones. Twelve tiers of six candidates fit well within the 64 KB body limit.

An older client renames a tier by sending it under its new name in the flat shape, with no earlier name. The hub pairs such a tier (a new name, no `candidates`, no `aliases`) with the stored tier the body no longer sends when it repeats that tier's first candidate and description unchanged, or, when exactly one tier went and one came, when both have the same non-empty description; a paired tier keeps its other candidates and its aliases, as an edit under the same name does. Anything else is a new tier: deleting a tier and adding an unrelated one in the same save hands it nothing. An alias the body did not send, kept for a client that cannot see it, gives way to a tier name or an alias the body sends (and to one another tier kept first, in name order), so an older client can add a tier named `strong` while `core` answers to `strong`: the save drops `strong` from `core`, and `strong` then names the new tier in that profile only; stored references to `strong` follow it. An alias a client sends itself that is another tier's name or alias is still refused. In a conversation, `tier` resolves aliases, so to add a tier under a name another tier answers to, first clear it from that tier's `aliases`. Known quirk of the read-time rename: an older client renaming `core` to `strong` (or `dev` to `standard`) is accepted, but the tier reads back as `core` (`dev`) answering to the old name.

## Edit and add profiles

### Managed purpose and launcher edits in a conversation

`persona_settings` key `model_profiles.bindings` reads every profile's purpose and managed-launcher model fields with the catalog revision, and atomically patches one existing profile with:

```json
{
  "profile": "performance",
  "purposes": {
    "agent.new": {"provider": "launcher.coding", "model": "standard-coding", "effort": "medium"},
    "translate": null
  },
  "launchers": {
    "coding": {"small_model": null, "effort": "medium"},
    "retired": null
  }
}
```

Each purpose object replaces that purpose's whole binding; omitted purpose fields are empty. `null` or `{}` stores an explicit empty binding, so the next switch restores the purpose's inherited default (this differs from omitting the purpose, which leaves its current override untouched on a switch). Launcher entries patch only the fields sent: an omitted field keeps the profile's saved value, while `null` or `""` clears that field to the launcher's own default on the next switch. The main launcher `model` cannot be cleared. An empty launcher object `{}` leaves existing fields unchanged.

Set a **launcher entry** to `null` to remove the entire override from this profile, even if the managed launcher has already been deleted. The example removes `retired` but keeps `coding` and resets only its small model to the launcher default on the next switch. Removing an absent entry is a no-op. A switch leaves that launcher's live fields alone once the override is gone. Include all stale launcher overrides in one patch, since every retained entry still has to validate. This does not remove purpose or tier references, change the launcher catalog or rewrite rollback points. Switch and rollback still reject missing launchers they need.

The card shows each removed field changing to “none”. If the tool cannot restore the exact old overrides, the owner must confirm the edit even in autonomous mode. For example, a launcher may be missing, a legacy model ID may be invalid, or the patch may add a previously omitted field to another existing override. Undoing a new launcher entry uses a whole-entry `null`. Restoring a removed entry submits its old fields through the usual validation and approval checks, including metered API checks.

Tiers are not accepted by this key and remain unchanged; use `model_profiles.tiers` for their existing candidates/aliases behavior.

The setter validates known purposes, model identifiers, permission modes, launcher names and fields, and rejects every credential/endpoint key in `forbiddenProfileFields` before creating a card. Provider availability and whether a model can actually run retain the existing profile boundary: they are checked when the profile is explicitly switched to, not by a save-only edit. The approval card lists each actual `purposes.<id>` or `launchers.<name>.<field>` before → after value and says that current configuration stays unchanged. Denial or timeout writes no model state. Approval saves at the catalog revision read while preparing the card and also compares the exact target before-image; any intervening profile edit is a conflict, never a silent overwrite. A successful apply reads the profile back and returns it with the new revision. The card retains the approved before-values for reversing a profile-only edit with another managed patch; a later explicit switch still creates the ordinary switch rollback point.

The `model_profiles.bindings` setting needs a saved profile. The `model_profiles.tiers` setting edits standalone roles when no profile is active and no profiles are named. An unqualified edit to `supervise` updates its live purpose.

The web app's active-profile save view separately shows when current settings still differ and offers Apply. Those `profiles[].changes` are live drift, not the save event's `changed` audit list.

The web app adds **Settings › Models › Model profiles**: start from an optional empty state (using direct Model Configuration as-is) and create profiles from the current configuration, inspect a profile (its Agent presets, purpose bindings, launcher model overrides, and live drift), update any profile from the current configuration (`capture: true`, preserving its Agent presets), edit it interactively using the same provider/launcher/model/effort/permission-mode pickers as Model Configuration, review drifted purposes/launcher fields before applying (with an option to capture current settings into the active profile first), apply it, turn off the active profile without changing live settings, delete any profile (including the active one), clear all profiles and rollback history, or roll back; with no profile in use it says presets are off. The collaboration-role editor exposes the fallback strategy, delegation mode, read-only switch and role permission, and the role list marks read-only, always-delegating and ordered roles; when every fallback shares a source or a model it shows a non-blocking resilience hint. You can also ask Persona to manage profiles and Agent presets (above) or use the hub API (authenticated as usual) to automate edits. Native settings controls require an app release and are deferred in v1.

A managed launcher's folded model and effort pick sets the variant ID and clears its saved standalone effort on
switch. When the model is left unchanged, the effort can still be left unchanged or cleared separately. Additional
launcher model fields expose concrete variant IDs because they each have their own model choice.

| Method | Path | Operation |
| --- | --- | --- |
| GET | `/api/v1/model-profiles` | Catalog, revision, active profile, per-inactive-profile 7-day `trial` summary, rollback preview (`rollback`) and bounded history (`rollbacks`), audit history |
| GET | `/api/v1/model-profiles/{id}/candidates` | Read-only per-tier candidate list (0-based index) with current headroom under the tier's candidate policy and 14-day `n` / `minutes_p50` / `first_pass` stats (404 for unknown profile) |
| PUT | `/api/v1/model-profiles/{id}` | Create or replace a profile; include catalog `revision` (ignores unknown optional fields from newer clients; rejects credentials/endpoints and invalid known fields) |
| DELETE | `/api/v1/model-profiles/{id}?revision=N` | Delete a saved profile. If it is active, also turn off its active designation. |
| DELETE | `/api/v1/model-profiles?revision=N` | Clear the saved profiles and switch rollback history. |
| POST | `/api/v1/model-profiles/{id}/apply` | Apply the profile |
| POST | `/api/v1/model-profiles/deactivate` | Turn off the active profile and its presets. Repeating this with no active profile succeeds without a write. |
| POST | `/api/v1/model-profiles/rollback` | Restore the latest saved before-image, or a specific point with optional `{"id"}` |

An unconfigured catalog returns `profiles: []`, `active: ""`, and `revision: 0`. Use revision `0` to save the first profile. Deactivation, deletion, and clearing leave the model category bindings and managed launchers as they are. Deactivation and single-profile deletion keep switch rollback history. Clearing removes the rollback points, keeps the audit history, and advances the catalog revision. The cleared catalog stays empty until you save a profile. Both DELETE routes accept an optional revision and return HTTP 409 when it is stale. These writes require full access and return the updated catalog.

A PUT body looks like this (use your actual provider and launcher names):

```json
{
  "revision": 1,
  "name": "Economy",
  "description": "Available models for everyday work",
  "purposes": {
    "assistant": {"provider": "launcher.supervisor", "model": "available-supervisor"},
    "agent.new": {"provider": "launcher.coding", "model": "standard-coding"}
  },
  "launchers": {
    "supervisor": {"model": "available-supervisor", "small_model": "fast-model", "subagent_model": "standard-coding"}
  },
  "tiers": {
    "core": {"launcher": "supervisor", "model": "available-supervisor", "description": "Core design and implementation", "aliases": ["strong"]},
    "dev": {"launcher": "coding", "model": "standard-coding", "speed": "fast", "candidate_policy": "ordered", "description": "Development, debugging and research",
      "candidates": [
        {"launcher": "coding", "model": "standard-coding", "speed": "fast"},
        {"launcher": "supervisor", "model": "available-supervisor"}
      ],
      "aliases": ["standard"]},
    "deploy": {"launcher": "supervisor", "model": "fast-model", "description": "Follow a runbook"}
  }
}
```

PUT replaces the profile; omitted purposes and launcher fields are not touched on application. For cross-version compatibility, `PUT /api/v1/model-profiles/{id}` ignores unknown optional fields sent by newer clients while strictly validating all known fields and rejecting malformed JSON, trailing tokens, non-object bodies, and credential/endpoint keys (`api_key`, `key`, `key_sealed`, `headers`, `headers_sealed`, `env`, `env_sealed`, `base_url`, `token`, `secret`, `password`, `auth`, `proxy`, `no_proxy`) with 400. A tier's description is one line of at most 500 runes, and a candidate added or changed must have a model ID as its model; one saved before that was checked is left as it is, so it never blocks a switch or another edit (a start on it says why it fails). Capturing falls back to the launcher's default for the corresponding preset when the current model is not a valid model ID. A launcher field containing `""` clears that field (except the main model); omitted or null fields leave it unchanged. Saving a profile does **not** apply purpose or launcher settings. Tier names resolve against the live roles at dispatch. Use `capture: true` with `name` and `revision` to capture the current bindings, launcher settings, and roles. Sending an explicit `tiers` object with a capture uses those definitions.

`agent_start` and individual `task_plan` tasks accept `tier`, `model`, `effort` and `speed`. The Labs experiment also exposes those choices to `task_spawn`. Off, `task_spawn` only takes `title` and `prompt` and inherits the parent's launch defaults. Explicit choices win over the tier. A different explicit launcher does not inherit the tier's model, effort or speed; a different explicit model does not inherit the tier's effort or speed. `speed` is `standard`, `fast` or `ultrafast`; omitted or `standard` requests no override. Faster choices require a supported new terminal start. An unsupported launcher, runtime, or resume refuses before dispatch. A delayed plan resolves its tier against the catalog in use when it starts. See [Launchers](../integrations/launchers.md) "Speed" for the supported runtime mappings, catalog checks, and compatibility.

## Verify and finish a switch

1. Read `GET /api/v1/model-config` and `GET /api/v1/model-profiles`; keep the purpose revisions and the rollback preview.
2. Create or edit the chosen profile with the current catalog revision, then apply it. Read the catalog again and check the active profile for drift.
3. Inspect each affected managed launcher with `GET /api/v1/launchers/{name}`. Check `model`, `small_model`, `subagent_model`, and every strong/fast alias (`opus_model`, `sonnet_model`, `fable_model`, `haiku_model`). Alias names are runtime roles, not a requirement to use the model family they name.
4. Run `POST /api/v1/launchers/{name}/check?machine=<machine id>` on a chosen reachable computer. This is a real headless request **without a purpose model override**, so it tests the launcher's actual default. Check the returned model, success, and latency. Test the selected small/subagent models separately; a successful supervisor call does not prove those routes work.
5. Use `model_profile_rollback`, read back the restored fields, then reapply the profile you want to leave active. Confirm credentials and unrelated settings remained unchanged, and keep the before-image until acceptance is complete.

A launcher's custom environment or arguments can override its model fields. Review them privately rather than clearing credentials or unrelated settings. Connected nodes receive managed-launcher updates; offline nodes get them on reconnection. Do not claim fleet-wide verification from one computer's health result. Existing running sessions retain their own execution choices.

## Atomicity, rollback, and audit

Switches commit the purpose records, managed launcher model fields, active profile, bounded rollback history (up to 10 before-images, keeping `previous` synced to the latest entry for backward compatibility), and audit event in one Postgres transaction. A validation or storage failure leaves the switch unapplied. Keeping up to 10 rollback points means a quick round trip such as `performance` → `economy` → `performance` preserves the original pre-switch configuration: repeated `POST /api/v1/model-profiles/rollback` calls step back through each switch, or `{"id"}` jumps directly to a specific point from `rollbacks` in one atomic transaction by folding intermediate before-images. Rolling back the last remaining rollback point stores a single redo entry (`redo: true`), which a subsequent forward switch clears. Rollback restores only the purposes and launcher model fields changed by the unwound switches, preserving the current runtime, credentials, endpoints, and unrelated launcher settings. If a required launcher has been deleted, restore it before rollback. Manual edits to those touched model fields after a switch are replaced by rollback; inspect the preview first.

Applying or rolling back a profile checks whether Inbox screening can run with the final bindings and launcher settings.
If it becomes uncallable with dependent plugins enabled, the write returns HTTP 422 `triage_model_in_use` with `plugins[]`.
If the manager needs the plugin inventory and it is unavailable, the write returns HTTP 503.

The history retains the last 50 seed/switch/edit/delete/rollback events and exposes the most recent 20, including actor kind (`device`, `hub`, `assistant`, `system`), device name where available, time, source/target profile, and changed fields. Every save event records its actual stored diff as `name`, `description`, `purposes.<id>`, `launchers.<name>.<field>` and `tiers.<name>` paths (an empty entry whose presence alone changed uses `launchers.<name>`); older readers can ignore this optional field. A tier edit through `persona_settings` remains one event with `<profile>.tiers.<name>` for each profile it changed. These audit paths are distinct from a profile view's `changes`, which compares the saved profile with current configuration. Saves and deletes send the `model_profile` event too, so open settings pages read the profiles again. Reapplying the already-active unchanged profile retains the previous rollback. In-memory serialization protects model-profile operations within the manager; this is not a distributed multi-manager configuration coordinator.
