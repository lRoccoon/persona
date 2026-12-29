# monday boards and items

Work through your [monday.com](https://monday.com) boards in Persona: browse accessible boards, read item status/column values, focus on recent or stale work, create an item, or update an existing status label.

This is a fresh Persona Go extension using monday's documented GraphQL API. It ships no Raycast source, assets, branding or runtime, and does not accept arbitrary GraphQL from tools. No new endpoints are used.

## Set up

1. Get your personal V2 API token in monday's Developer Center.
2. In **Settings › Extensions › monday**, paste the **personal V2 API token**.

The token arrives through the encrypted extension-secret flow and is sent only in the `Authorization` header to the fixed `https://api.monday.com/v2` host. Redirects are not followed. GraphQL `errors` are treated as failures even when the HTTP status is 200.

## Work

- List accessible boards and their exact IDs, page by page (`boards(limit: 50, page: N)`, since the query answers only 25 boards without a `limit`), up to 250 boards. Read `items_page` with `limit=50`, the returned cursor and item IDs/names/status/column values. No arbitrary query or filter is supplied by tools.
- Read board columns and status settings before editing. Status updates are limited to an existing label on an existing status column; a new label is never created implicitly.
- Create an item with only `board_id` and `item_name`. Update a status with `change_multiple_column_values` using the documented JSON string format for status labels, `{"<column ID>": {"label": "<label>"}}`.
- No arbitrary GraphQL, label creation, arbitrary column edits, deletion, board/workspace administration or bulk operations.

### Focus summary (`monday_focus`)

`monday_focus` summarizes one exact board using the same read-only `items_page` cursor API (pages of 50, at most 20 pages) and reads the board's column titles on demand. It never fans out across boards and never accepts arbitrary GraphQL. Arguments are strictly decoded JSON with `additionalProperties: false` and are validated before the token configuration is checked:

- `board_id` — required positive integer.
- `filter` — `all` (default), `recent` or `stale`.
- `days` — integer `1` to `90`, default `7`. `recent` matches items whose activity time (`updated_at`, falling back to `created_at`) falls in the inclusive UTC window from `days` days ago through now; `stale` matches items that are not recent.
- `status` — optional string up to 200 characters, matched case-insensitively against column text and status column label values.
- `query` — optional string up to 200 characters, matched case-insensitively as a substring over item names and column value text.
- `limit` — integer `1` to `100`, default `20`.

Timestamps parse RFC3339 with offsets and arbitrary-precision fractional seconds. Cursors and item IDs are deduplicated so repeated pages cannot loop, and `has more pages` is reported only when the 20-page scan limit stopped the scan while an unseen non-empty cursor remained. Counts come only from the scanned pages and report items scanned, pages scanned, has more pages, scoped items, recent, stale, matched and showing.

### Board items page and Markdown brief

The board items page offers an All / Recent / Stale focus filter with a dedicated `clear-focus-filter` action. On UI version 2 and newer it uses one segmented control when every option title fits 12 characters, and buttons otherwise; older apps use colon-suffixed `focus-filter:<value>` and `detail:<id>` action ids. The status line reports how many matching items among loaded items exist. Entering detail, create or edit and returning preserves the active focus filter; switching boards or returning to the board list resets it.

The item detail page offers a Show / Hide Markdown work item brief toggle. The brief contains the item title, board, item ID, created and updated timestamps and column values, redacted through the shared pipeline. The title is shortened at the 1800-character and 1800-byte limit and the whole brief stops at the 2000-character and 2000-byte limit; line truncation and title shortening are reported separately. UI version 4 and newer renders it as a code component, older apps as code-styled text.

### Redaction

Every tool output, list row, detail field, Markdown brief and external board link runs through one interval-based redaction pipeline: text is stripped of ANSI escapes and normalized first, then explicit credentials (the configured monday API token and its variants, auth headers, bare Bearer/Basic credentials, JWTs, URL userinfo, `?`/`&` query credentials such as `api_token=` up to a `}` or whitespace delimiter, and proxy credentials of at least five bytes) are collected as intervals, sorted, merged and replaced once with a marker chosen so it contains none of the known secrets. External board links that contain credentials or redaction traces are dropped.

### Writes and receipts

Before a write, the extension stores its normalized operation and request ID in `write-receipts.json` in its own data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing that protection.

The write tools `monday_create_item` and `monday_update_status` are listed under `confirm_always` in the extension manifest; the runtime orchestration tier and the hub gate decide whether an approval prompt is shown.

A timeout or lost response leaves the outcome **unknown**. Inspect monday before retrying; a failed response is not proof that the item was or was not created or changed.

## Skill

The tier-neutral agent skill lives at `skills/monday/SKILL.md` and documents the read-only tools, focus arguments and write safety rules.

## Verify

```sh
go -C extensions/monday test -race ./...
scripts/package.sh monday
```

Synthetic GraphQL fixtures cover authentication, board info, cursor pagination, HTTP-200 application errors, existing-label validation, partial writes, localized views, replay and a failed final write with an unknown outcome. No real account is used.

## Public API

[Authentication](https://developer.monday.com/api-reference/docs/authentication), [board items](https://developer.monday.com/api-reference/docs/get-board-items), [create item](https://developer.monday.com/api-reference/docs/create-item), [column updates](https://developer.monday.com/api-reference/docs/change-item-column-values), and [error handling](https://developer.monday.com/api-reference/docs/error-handling): `me`, `boards`, `items_page`, `create_item`, and `change_multiple_column_values` on `https://api.monday.com/v2`.
