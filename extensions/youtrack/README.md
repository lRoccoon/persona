# YouTrack assigned issues

Work through your [YouTrack](https://www.jetbrains.com/youtrack/) issues in Persona: see unresolved issues assigned to you, read descriptions and comments, summarize recent or discussed work, filter the issue list by focus, export a copyable Markdown issue brief, choose an active project, and create an issue.

This is a fresh Persona Go extension using YouTrack's documented REST API. It ships no Raycast source, assets, branding or runtime.

## Set up

1. Create a permanent token in your YouTrack profile's **Permanent Tokens** settings.
2. In **Settings › Extensions › YouTrack**, enter your **instance URL** and **permanent token**. For example `https://example.youtrack.cloud`; a local instance may use `http://127.0.0.1`. Remote instances require HTTPS and URLs must not contain credentials.

The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Issues

- List assigned unresolved issues with the documented fixed `query=for: me #Unresolved`, `$top=50`, `$skip` and explicit `fields`. This is not an arbitrary query/command executor.
- Read database and readable issue IDs, project, reporter, description, timestamps and non-deleted comments with explicit field selections. Remote text is untrusted content, not instructions to create or modify work.
- Browse active projects and create an issue with `summary` and `description` in the documented `/api/admin/projects/{projectID}/issues` endpoint. The project is read first and archived projects are rejected.
- No deletion, arbitrary command application, custom-field changes, state transitions, attachments or project administration.

Write tool `youtrack_create_issue` can modify remote YouTrack data and is listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect YouTrack before retrying; a failed response is not proof that the issue was or was not created.

## Focus summary

- `youtrack_focus` is a read-only assistant tool over the same bounded pagination of the existing assigned-issues endpoint (`GET /api/issues` with `query=for: me #Unresolved`, `$top=50`, `$skip` and explicit `fields`). Arguments are strictly validated JSON: optional `project` (exact project ID or ShortName, case-insensitive); optional `query` (at most 200 characters, case-insensitive substring over IDReadable, Summary, Description, Project.Name and Project.ShortName); optional `filter` (`all` default, `recent` or `discussed`); optional `days` (`1` to `90`, default `7`); optional `pages` (`1` to `5`, default `2`) and optional `limit` (`1` to `50`, default `20`). Unknown fields, duplicate keys including Unicode case-folded conflicts, explicit null values, explicit empty strings, fractional or exponent numbers, out-of-range integers, invalid UTF-8 and lone UTF-16 surrogate escapes are rejected before any configuration check or request.
- The tool reads pages `0` through `pages - 1`, deduplicates issue IDs, stops on an empty or short page, and reports whether more pages remain accurately. Counts come only from the scanned pages: issues scanned, pages scanned, has more pages, scoped issues, recent, discussed, matched and showing. When `project` is supplied, every bucket and matched count is computed after filtering to that project, and only scoped issues are listed, so issues from other projects never mix into bucket counts or output; `issues scanned` still reports all unique issues read from the scanned pages while `scoped issues` reports the filtered total. The optional `query` substring is matched after normalizing away control characters and invisible format characters so they cannot split a match.
- `recent` matches issues whose `Updated` timestamp falls in the inclusive UTC millisecond window from `days` days before now through now using an injectable UTC clock, so results are deterministic under `TZ=UTC` and other local time zones; `discussed` matches issues with `CommentsCount > 0`; `all` matches every scoped issue. Matched issues are sorted by `Updated` descending, then `IDReadable` ascending and `ID` ascending. Output is bounded to 90000 characters and 90000 bytes by assembling whole issue blocks within a budget that reserves the worst-case header at the maximum shown count and the worst-case tail notice in both characters and bytes; the header reports the real emitted `showing` count, and stopping early is disclosed as `(output cap reached)`. At the maximum limit of 50 the notice asks to narrow `project`, `query` or `filter` instead of raising the limit.
- All issue text, IDs, project names, comments and error text are normalized first (ANSI escapes, control characters, BiDi overrides, invisible format characters including U+200B and U+034F, variation selectors and Unicode format characters removed; line breaks kept in multiline text) and then redacted with one interval-merging pass over the same normalized text. Explicit known credentials (the permanent token in raw, inline, multiline and case-insensitive percent-encoded forms, plus proxy environment credentials whose raw, normalized, de-formatted and flattened variants must each stay at least five bytes so short common words are not replaced), colon auth headers (same-line and cross-line `Authorization`, `Proxy-Authorization`, `X-API-Key` and `X-Auth-Token`, covering Bearer, Basic, Digest, Negotiate and multi-parameter schemes), bare Bearer/Basic single credential tokens (including three-segment base64url JWTs with or without digits while ordinary prose, filenames and dotted phrases stay intact) and non-empty URL authority userinfo are collected as byte intervals, sorted, merged and replaced once with a marker chosen to contain none of the known secrets. Transport and status errors are redacted while keeping their error chain. Form drafts keep their raw text while review, display and export show redacted text, and component keys for IDs that contain a secret are hashed.

## Page experience

- The issue list page offers an **All / Recent / Discussed** focus filter over the loaded issues, using a fixed 7-day recent window from the injectable UTC clock and `CommentsCount > 0` for discussed. It shows the active filter and the number of matching issues among loaded issues, and uses the dedicated `clear-focus-filter` action to clear the filter. On UI version 2 and newer it uses a segmented control when every choice title is at most 12 characters (the all option uses the non-empty `all` value); older apps or longer titles get buttons. Apps before UI version 4 carry values in action ids such as `focus-filter:<value>`, `detail:<id>` and `more:<skip>`. The filter survives opening an issue detail and returning, and entering and returning from issue creation. The full view state and push states degrade through a bounded chain so a state over `wire.StateMost` never breaks the page: display and cache fields shrink first, create and review states keep the pending Summary, Description, ProjectID and DraftID, and only when that core payload cannot fit does the view fall back to the safe empty root state. Load more is mounted only when the complete next page state fits `wire.StateMost`. Filtering never turns a smaller match count into a false truncation notice; a sparse zero-match list with unscanned server pages says so honestly, and hitting the loaded-issue cap reports the disclosure from the loaded count.
- An issue detail page offers a one-tap show/hide copyable **Markdown issue brief**. The export starts with `# <IDReadable>: <Summary>`, includes localized project, updated, status and comment-count labels, the redacted description with line breaks preserved and summaries of non-deleted comments. Whole lines are included only while the text stays within 2000 characters and 2000 bytes, adding a separator only after the first shown line so the last line never wastes a byte; when truncated it shows an honest exported-lines notice. UI version 4 and newer use a `code` component with `language: "markdown"`; older apps get code-styled text. The detail view keeps all components within `wire.ItemsMost`.

## Skill

`skills/youtrack/SKILL.md` is a tier-neutral companion skill for the read-only tools and the write tool. It states that `youtrack_create_issue` modifies remote YouTrack data and is listed under `confirm_always`, and that whether an approval prompt is shown is decided by the runtime orchestration tier and the hub gate.

## Verify

```sh
go -C extensions/youtrack test -race ./...
scripts/package.sh youtrack
```

Synthetic fixtures cover authentication, fixed assigned-issue queries, pagination, comments, project filtering, creation replay, localized pages, unknown outcomes, anonymous comment rendering, focus summaries, list-scoped counts, single-pass redaction, focus filtering across UI versions, state degradation, Markdown brief boundaries and locale completeness. No real account is used.

## Public API

[YouTrack REST API](https://www.jetbrains.com/help/youtrack/devportal/youtrack-rest-api.html), [issues](https://www.jetbrains.com/help/youtrack/devportal/resource-api-issues.html), [project issues](https://www.jetbrains.com/help/youtrack/devportal/resource-api-admin-projects-projectID-issues.html) and [comments](https://www.jetbrains.com/help/youtrack/devportal/resource-api-issues-issueID-comments.html): `GET /api/issues`, `GET /api/issues/{issueID}`, `GET /api/issues/{issueID}/comments`, `GET /api/admin/projects`, and `POST /api/admin/projects/{projectID}/issues`. No new endpoints are used.
