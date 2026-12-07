Wake later with `prompt`; `new_conversation: true` uses its own chat. Wakes reset message hops (<=1/10m). `at`: RFC3339 or 30m/2h/1d. Repeats: `every` (5m-7d, once, never chain) or 5-field `cron` in the user's zone (>=5m; aliases; 0/7=Sun, day OR; check next runs). `until` is never a bare clock time.

Inherits Main launcher/model/effort unless overridden (overrides need their own chat); permission mode stays the user's. `fresh_each_run: true` starts a new chat per run with state note.

Recurring supervised-to-do work takes `todo_id` (don't guess; omit keeps, "" clears; one-shots refuse). From run 2 progress = new Agent answers/tool calls (not waits/repeats), criterion changes or reports; long stalls ask Change approach / Keep waiting even with `push: asked`; `stall_policy: keep_waiting` holds the ask only while `waiting_kind=external` (quota queue, stock, remote build), max 72h. Recurring paths (`every`, `cron`, promoting a one-off, editing a repeating task) run directly only on an explicit owner request this turn (`user_requested: true`, server-verified); other calls (inferred/unattended/cross-turn) show a phone confirmation card (75s, pending); one-offs need no card.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": { "type": "string" },
    "stall_policy": {
      "type": "string",
      "enum": ["ask", "keep_waiting"],
      "description": "ask (default)/keep_waiting; needs todo_id"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "server-verified; owner asked this turn"
    },
    "at": {
      "type": "string",
      "description": "when; every first run after one interval"
    },
    "every": {
      "type": "string",
      "description": "repeat interval, e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "5-field cron, e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string"
    },
    "title": {
      "type": "string"
    },
    "new_conversation": { "type": "boolean" },
    "wake_on": {
      "type": "object",
      "description": "one-off: wake on a chat reply, else at `at`",
      "required": ["source", "chat"],
      "properties": {
        "source": { "type": "string", "enum": ["lark", "larkx", "larkcli"] },
        "chat": { "type": "string" },
        "thread": { "type": "string", "description": "larkcli topic id" },
        "from": {
          "type": "array",
          "items": { "type": "string" },
          "description": "user ids/names (required in groups)"
        }
      }
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked = watches only (recurring default); every = push each run (one-shot default; pass for briefings). Omit keeps"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "off (default)/worthy/every"
    },
    "delivery": {
      "type": "object",
      "description": "Feishu thread anchor for the result (ids from context); omit for DM.",
      "required": ["channel", "chat_id", "thread_id"],
      "properties": {
        "channel": { "type": "string", "enum": ["feishu"] },
        "chat_id": { "type": "string", "description": "oc_ chat id" },
        "thread_id": { "type": "string", "description": "omt_ thread or root om_ message" }
      }
    },
    "until": {
      "type": ["string", "null"],
      "description": "RFC3339 or 30m/2h/1d; null clears"
    },
    "tier": { "type": "string", "description": "profile tier; replaces launcher/model/effort" },
    "launcher": {
      "type": "string",
      "description": "own launcher; empty=Main, omit keeps"
    },
    "model": {
      "type": "string",
      "description": "model id; empty=default, omit keeps"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "thinking effort"
    }
  }
}
```
