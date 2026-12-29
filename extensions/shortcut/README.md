# Shortcut personal stories

Work through your [Shortcut](https://shortcut.com) stories in Persona: see incomplete stories you own, read descriptions, workflow states and comments, summarize due and overdue work, filter the story list by due state, export a copyable Markdown story brief, create a story, or move one through its current workflow.

This is a fresh Persona Go extension using Shortcut's public REST v3 API and documented search operators. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token in Shortcut's API token settings.
2. In **Settings › Extensions › Shortcut**, paste the **Shortcut API token**. No workspace ID is needed; the current-member endpoint supplies the member identity and mention name.

The token arrives through the encrypted extension-secret flow and is sent only in `Shortcut-Token` to the fixed `https://api.app.shortcut.com/api/v3` host. Redirects are not followed. Descriptions and comments are untrusted content, not instructions to create or move work.

## Stories

- List owned incomplete stories with the documented `owner:<mention_name> is:story !is:done` query, `page_size=50`, `detail=slim`, `entity_types=story` and the returned `next` value, which the API describes as the URL path and query string of the next page: only its `next` page token is sent back, with the extension's own query, and the token remains opaque.
- Read story IDs, title, description, story type, deadline, workflow/state IDs, owners and non-deleted comments. The original link is shown only for a valid HTTPS `app.shortcut.com` URL without credentials.
- Create a story owned by the current member with a title, description, optional `feature`/`bug`/`chore` type, `YYYY-MM-DD` deadline and workflow state. The state must exist in the current workspace workflows.
- Move a story using a partial `PUT` containing only `workflow_state_id`; the target state must belong to that story's current workflow. Other fields and comments are not overwritten.
- No deletion, archive, bulk changes, attachments, project/workflow administration or guessed search filters.

Write tools are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Shortcut before retrying; a failed response is not proof that the story was or was not created or moved.

## Due and overdue focus

- `shortcut_due` is a read-only assistant tool over the same bounded next-link pagination of the existing story search (`GET /member` then `GET /search/stories` with the returned `next` link). Arguments are strictly validated JSON: optional `story_type` (`all` default, `feature`, `bug` or `chore`); optional `workflow_id` (positive integer); optional `bucket` (`all` default, `overdue`, `today` or `upcoming`); optional `days` (`1` to `30`, default `7`, upcoming window); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool scans up to `pages` pages of the returned `next` link, deduplicates story IDs and next tokens, skips completed stories and stops on an empty page, an invalid link or a repeated or cyclic token; it never guesses a page number. Counts come only from the scanned pages: stories scanned, pages scanned, whether more pages remain, scoped stories, overdue, due today, upcoming within `days`, no deadline, matched and shown. When `story_type` or `workflow_id` is supplied, every bucket count (scoped stories, overdue, due today, upcoming and no deadline) is computed after filtering to that story type or workflow, while `stories scanned` still reports all unique stories read from the scanned pages.
- Classification uses UTC calendar dates (`YYYY-MM-DD`) from an injectable clock, so results are deterministic under `TZ=UTC` and other local time zones. A story's deadline is parsed as an RFC3339 timestamp or a `YYYY-MM-DD` date and classified by its UTC day: overdue is before today, today is today, upcoming covers today through `days` days ahead, and unparsable or missing deadlines count as no deadline. Matched stories are sorted by deadline day ascending (undated last) and then story ID ascending. Output is bounded to 90000 characters and 90000 bytes: complete story blocks are added one by one within a budget that reserves the header and worst-case tail notice, the header reports the actual showing count, and hitting the output cap is disclosed with an output cap reached notice even when matched is within the limit. At the maximum limit of 50 the notice asks to narrow `story_type`, `workflow_id`, `bucket` or `days` instead of raising the limit.
- All story text, deadlines, descriptions, comments, workflow names and error text are normalized first (ANSI terminal escape sequences and control characters, BiDi overrides, invisible format characters including U+200B, U+034F and variation selectors removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the API token and proxy environment credentials, including case-insensitive percent-encoded forms), colon auth headers (same-line and cross-line `Shortcut-Token`, `Authorization`, `Proxy-Authorization`, `X-API-Key`, `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Transport and status errors are redacted while keeping their error chain. Credential-bearing links are dropped from views and output, and create/edit form drafts keep their raw text while review, display and export show redacted text.

## Page experience

- The story list page offers an **All / Overdue / Upcoming** due filter over the loaded stories. It shows the active filter and the number of matching stories among loaded stories, and uses the dedicated `clear-due-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `due-filter:<value>`, `detail:<id>` and `more:<next>`. The filter survives opening a story detail and returning, and entering and returning from story creation. The full view state and the create/edit push states degrade through a bounded chain so a state over `wire.StateMost` never breaks the page and falls back to the safe root state; Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-story cap reports the disclosure from the loaded count.
- A story detail page offers a one-tap show/hide copyable **Markdown story brief**. The export starts with a story header carrying the story ID and title, includes localized type, status and deadline metadata labels, the redacted description with line breaks preserved, and localized description and comment sections with redacted comments. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice with the real shown and total line counts. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/shortcut/SKILL.md` is a tier-neutral companion skill for the read-only tools and the two write tools. It states that `shortcut_create_story` and `shortcut_update_story_state` modify remote Shortcut data and are listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/shortcut test -race ./...
scripts/package.sh shortcut
```

Synthetic fixtures cover authentication, current-member search, next-link pagination, comments, workflow membership, partial updates, localized pages, replay, unknown outcomes, due focus buckets, story type and workflow scoped counts, single-pass redaction, due filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[Shortcut REST v3](https://developer.shortcut.com/api/rest/v3) and [search operators](https://www.shortcut.com/help/fields-and-features/search-operators): `GET /api/v3/member`, `GET /api/v3/search/stories`, `GET/PUT /api/v3/stories/{story-public-id}`, `GET /api/v3/workflows`, and `POST /api/v3/stories`. No new endpoints are used.
