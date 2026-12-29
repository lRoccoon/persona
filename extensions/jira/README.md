# Jira issues

Work through your existing [Jira](https://www.atlassian.com/software/jira) issues in
Persona: see what is assigned to you, understand project/workflow context, read the
discussion, focus on recent or stale work, create an issue or add an explicitly requested
comment. This is not an arbitrary JQL or server-administration extension.

This is a fresh Persona Go extension using Jira's public REST v3 API. It ships no Raycast
source, assets, branding or runtime.

## Set up

1. Create a personal access token in Jira. The extension uses Bearer authentication, not
   your Jira account password.
2. In **Settings › Extensions › Jira**, set the **Jira instance URL** (for example
   `https://jira.example.com`, with a context path if used) and paste the **Jira personal
   access token**. Local development may use `http://127.0.0.1:8080`; remote instances
   require HTTPS.
3. The extension appends `/rest/api/3` when needed. Do not include credentials in the URL.

The token arrives through the encrypted extension-secret flow and is used only as a Bearer
token to the configured instance. Redirects are not followed.

## Read and plan

- The fixed query is `assignee = currentUser() AND resolution = Unresolved ORDER BY updated
  DESC`, so ordinary search text cannot become an unreviewed JQL operation.
- See project, workflow status, priority, assignee, issue key and pagination with the API's `nextPageToken`.
- Open an issue for its description and comments. Atlassian document paragraphs/text are
  flattened into untrusted text; no embedded instruction is executed.
- `jira_projects` resolves accessible project and issue-type IDs. Creating with a type that
  does not belong to the selected project, or with a subtask type, is refused.
- `jira_focus` summarizes unresolved assigned issues with bounded read-only cursor
  pagination over the existing search endpoint. Optional `project` matches the project key
  or name, `priority` matches the priority name, `query` filters key, summary, project,
  status, type and priority with invisible characters ignored, and `filter` selects `all`,
  `recent` (updated within `days` days) or `stale` (updated more than `days` days ago).
  `Updated` timestamps are parsed as UTC, results are sorted by update time descending then
  key, and counts report issues scanned, pages scanned, whether more pages remain, scoped
  issues, matched and showing. No new endpoints are used.
- The issue list has a quick focus filter with all, recent (updated within 7 days) and
  stale (updated more than 7 days ago) options that filters the loaded issues using the
  UTC clock. It uses a segmented control on UI version 2 and newer when every option title
  fits 12 characters, buttons otherwise, a dedicated `clear-focus-filter` action, and
  preserves the filter when opening an issue, creating one or returning. Zero matches among
  loaded issues disclose when more server pages exist.
- An issue's detail page has a toggle for a copyable, redacted Markdown issue brief with
  the key, summary, localized project, type, status, priority, assignee and updated labels,
  the description and non-empty comments. The brief is bounded to 2000 characters and 2000
  bytes by whole lines and renders as Markdown code on UI version 4 and newer.

## Confirmed changes

- `jira_create`: create with project, issue type, summary and optional description/assignee.
- `jira_comment`: add an explicitly supplied comment body to an existing issue.
- Write tools can modify remote Jira data and are listed under `confirm_always` in the
  extension manifest; the runtime orchestration tier and the hub gate decide whether an
  approval prompt is shown. The companion skill lives at `skills/jira/SKILL.md`.
- A description and a comment are sent as Atlassian Documents, the form Jira Cloud's REST v3
  takes for them: each line of the text is a paragraph with one text node, a blank line is an
  empty paragraph, and nothing is parsed, so Markdown stays literal text.
- A description or comment is at most 32,767 characters, the limit Jira enforces by
  default (`jira.text.field.character.limit`) and the fixed limit on Jira Cloud. A longer
  text is refused before any request is sent.
- The page's create form shows the selected project/type and summary in a review step
  before confirmed creation. No bulk edit, deletion or arbitrary workflow mutation is
  included.

## Redaction

All tool, page, action, status and error outputs pass through one redaction engine: it
strips ANSI CSI and OSC sequences, removes control characters, BiDi overrides, invisible
format characters and variation selectors, then collects byte spans for the configured
token and its Basic base64 and percent-encoded variants, proxy credentials of at least
five bytes, colon auth headers (same line, next line, folded lines and quoted values),
sensitive URL query keys after `?` or `&`, bare Bearer/Basic credentials and
three-segment base64url JWTs, and URL userinfo. Overlapping spans are merged and replaced
once with a marker that contains none of the known secrets. Form drafts stay unchanged in
page state; previews, display and exports are redacted, and component keys containing a
secret are hashed.

Before a write, the extension stores the normalized operation and request ID in
`write-receipts.json` in its own data directory (`0600`, without the token). A replay after
restart returns the original result; different arguments with the same request ID are
refused. Up to 256 receipts are retained; new writes stop when full instead of losing
that protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Jira before retrying;
a failed response is not proof that no issue or comment was written.

## Verify

```sh
go -C extensions/jira test -race ./...
scripts/package.sh jira
```

Synthetic fixtures cover fixed JQL, rich-text comments, project/type validation, localized
views and persistent replay. No real workspace content is used.

## Public API

[Jira REST API v3](https://developer.atlassian.com/cloud/jira/platform/rest/v3/intro):
`/rest/api/3/search/jql`, `/rest/api/3/issue`, `/rest/api/3/issue/{key}/comment` and
`/rest/api/3/project`/`issuetype`.
