dirs machine:path. Merge/unmerge alone. Tags win. remove_* unlinks. User-only: parent (""=root), milestones, sources, mode, summary_policy off, refresh (rewrite now), republish_summary owner. retire_memory: kb_get IDs (main/bound lead).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind", "id"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics"]
    },
    "id": {
      "type": "string"
    },
    "create": {
      "type": "boolean"
    },
    "stable_identity": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["kind", "value"],
        "properties": {
          "kind": { "type": "string", "enum": ["email", "phone", "github", "telegram", "lark"] },
          "value": { "type": "string" }
        }
      }
    },
    "op_id": {
      "type": "string"
    },
    "ack_timeline_through": {
      "type": "integer",
      "description": "reviewed timeline_end; with ack_timeline_hash"
    },
    "ack_timeline_hash": {
      "type": "string"
    },
    "merge_into": {
      "type": "string"
    },
    "unmerge": {
      "type": "boolean"
    },
    "refresh": {
      "type": "boolean"
    },
    "republish_summary": {
      "type": "boolean"
    },
    "parent": {
      "type": "string"
    },
    "milestone": {
      "type": "object",
      "properties": {
        "id": { "type": "string" },
        "title": { "type": "string" },
        "target": { "type": "string", "description": "YYYY-MM-DD" },
        "state": { "type": "string", "enum": ["open", "accepted", "not_accepted"] },
        "remove": { "type": "boolean" }
      }
    },
    "name": { "type": "string" },
    "project_kind": {
      "type": "string",
      "enum": ["short", "long"]
    },
    "project_mode": {
      "type": "string",
      "enum": ["full", "reference-only"]
    },
    "summary_policy": {
      "type": "string",
      "enum": ["auto", "off"]
    },
    "source_urls": {
      "type": "array",
      "items": { "type": "string" },
      "description": "replace; [] clears"
    },
    "status": {
      "type": "string",
      "enum": ["active", "paused", "done"]
    },
    "goal": { "type": "string" },
    "my_role": { "type": "string" },
    "note": { "type": "string" },
    "communication_style": {
      "type": "string",
      "description": "chats/people; \"\" clears"
    },
    "importance": {
      "type": "string",
      "enum": ["P0", "P1", "P2", "P3"]
    },
    "relevance": { "type": "integer" },
    "tags": {
      "type": "array",
      "items": { "type": "string" }
    },
    "summary": {
      "type": "string"
    },
    "log": {
      "type": "string"
    },
    "aliases": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_aliases": {
      "type": "array",
      "items": { "type": "string" }
    },
    "chats": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_chats": {
      "type": "array",
      "items": { "type": "string" }
    },
    "people": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_people": {
      "type": "array",
      "items": { "type": "string" }
    },
    "dirs": {
      "type": "array",
      "items": { "type": "string" }
    },
    "projects": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_projects": {
      "type": "array",
      "items": { "type": "string" }
    },
    "retire_memory": {
      "type": "array",
      "maxItems": 10,
      "items": {
        "type": "object",
        "required": ["id"],
        "properties": {
          "id": { "type": "string" },
          "reason": { "type": "string" }
        }
      }
    }
  }
}
```
