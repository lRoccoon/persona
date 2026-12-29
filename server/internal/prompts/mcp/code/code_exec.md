Run bounded JavaScript with session tools. Filter, join, deduplicate and aggregate large results in the sandbox. Return only a small answer. `kb_search` returns `hits` and optional `semantic_results` unless you set `format:"text"`.

For concurrent reads, prefer `tools.parallel([{tool, args}, ...])`. Its Go workers run up to 6 reads at once and report failures per item. `tools.batch` is an alias. Use `tools.<name>(args)` for a synchronous read and `tools.async.<name>(args)` for a Promise when you need `.catch()` or `Promise.all`. `tools.list()` returns `{name, description, group}` objects; use `tools.list().map(t => t.name)` for names or test each object directly with `/name/i.test(t)`. The global `args` contains the JSON input. The runtime enforces a 25s default timeout (max 60s), 32 tool calls, an 8 KiB result cap and a 64 KiB code cap. Intermediate results stay in the VM.

Selection rule: prefer `code_exec` for 3 or more same-shape read-only queries, cross-source checks, multi-keyword searches, cross-project or cross-conversation counts, and large payloads that need filter/dedupe/statistics before reading. Use an ordinary tool directly for 1-2 small point lookups. Only tools tagged `access: "read"` are callable with `tools.call` or direct functions.

In `write` or `primary`, use `await requestWrite(name, args, reason)` for one write through the original tool. An immediate success lets the script read back the change. Approval returns `pending` with an approval ID and ends the script. The original operation handles the owner's answer. Use the card or a fresh read to verify its effect.

For a batch, call `plan.add(name, args, reason)` after reads, then `await plan.prepare(summary)` once. Use either a single write or one plan per script. Plans support `task_update` for `title`, `notes`, `quiet` and `waiting_on`. When offered, the older `todo_update` supports title, notes and priority. Plans also support managed settings, model-profile changes and supported connector writes. The card lists exact operations and risks. After approval, Persona runs the items sequentially and stops at the first failure. Earlier changes may already be saved. Read item outcomes in a later script with `await plan.status(planId)` using the returned `data.plan_id`.

Writes are unavailable in `read`. In `write`/`primary`, `tools.writeTargets()` returns `{request_write, plan_add}`, the names `requestWrite` and `plan.add` accept (`null` if unknown); for any other write, use the normal tool outside `code_exec` (or the session's offered dispatch tool). Keep writes out of `parallel` and `batch`. Check the effect of an uncertain result before taking further action. A denial or expiry ends the operation.

Example:
```js
const todos = await tools.parallel([
  { tool: "todo_list", args: { status: "open" } },
  { tool: "inbox_list", args: {} },
]);
const items = [...(todos[0]?.data?.todos ?? []), ...(todos[1]?.data?.messages ?? [])];
const byProject = {};
for (const it of items) { const p = it.project || "unknown"; byProject[p] = (byProject[p] || 0) + 1; }
return { total: items.length, byProject };
```
{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["code"],
  "properties": {
    "code": {
      "type": "string",
      "description": "Bounded JavaScript source (up to 64 KiB). Prefer tools.parallel([{tool,args}]) for concurrent reads. Use tools.<name>(args) synchronously, or tools.async.<name>(args) when Promise .catch() or Promise.all is needed. In write or primary, use requestWrite for one serialized write or plan.add/plan.prepare for one exact batch. Return a JSON-serializable value as the result."
    },
    "args": {
      "type": "object",
      "description": "Optional JSON object exposed to the script as the frozen global `args`.",
      "additionalProperties": true
    }
  }
}
```
