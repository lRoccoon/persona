Submit recap & one suggestion (replaces prior; runs verbatim on confirm). `kind`: `reply` ready draft in user's voice (no 【…】; omit unknowns, put in `note`; Feishu @: `mentions` `{id,name}`+`@name` in `text`; sheet/Base `changes`: ref/field/listed value); `agent` prompt in `text` (opt `machine`,`cwd`); `handoff` to own main/active leader/linked task (`machine`,`session`,`text`; processing chat only; no archived/unknown/other-manager); `todo` verb title in `text`, `due` stated deadline (`2006-01-02`/RFC3339+tz), confirm files it; `conclusion` (`text`,`outcome` `fyi`|`done`). `handback:true` returns here. Include `recap` (≤600c; progress goes here), `title` (no chats/people; not mail/docs/PRs/issues), `summary` (1 sentence, external arrival only), `note` (1-2 lines), `related` (ids). No `kind`: `follow` waits (`target_kind`: `counterparty`|`task`|`external_entity`; `task_id` open confirmed, default `72h`; `external_ref`, `who`, `next`, `check_at` RFC3339+tz/`check_in` `4h`,`2d`, default `24h`, 30m-14d). `reported` `{text,by}`: done external action, not plans (`agent`|`assistant`, ≤120c, open only, deduped). `task_link` (processing chat only, alone/combined): `confirm`/`reject` (`task_id`) or `rebind` (`to_task_id`, opt `task_id`). Handed-off chats pass `item`. Call at turn end.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "processing_turn": {
      "type": "string"
    },
    "item": {
      "type": "string"
    },
    "kind": {
      "type": "string",
      "enum": ["reply", "agent", "handoff", "conclusion", "todo"]
    },
    "text": {
      "type": "string"
    },
    "note": {
      "type": "string"
    },
    "handback": {
      "type": "boolean"
    },
    "outcome": {
      "type": "string",
      "enum": ["fyi", "done"]
    },
    "recap": {
      "type": "string"
    },
    "reported": {
      "type": "object",
      "required": ["text"],
      "properties": {
        "text": {
          "type": "string"
        },
        "by": {
          "type": "string",
          "enum": ["agent", "assistant"],
          "default": "assistant"
        }
      }
    },
    "title": {
      "type": "string"
    },
    "summary": {
      "type": "string"
    },
    "follow": {
      "type": "object",
      "properties": {
        "target_kind": {
          "type": "string",
          "enum": ["counterparty", "task", "external_entity"]
        },
        "task_id": {
          "type": "string"
        },
        "external_ref": {
          "type": "string"
        },
        "who": {
          "type": "string"
        },
        "next": {
          "type": "string"
        },
        "check_at": {
          "type": "string",
          "format": "date-time"
        },
        "check_in": {
          "type": "string"
        }
      }
    },
    "machine": {
      "type": "string"
    },
    "session": {
      "type": "string"
    },
    "cwd": {
      "type": "string"
    },
    "due": {
      "type": "string"
    },
    "related": {
      "type": "array",
      "items": {
        "type": "string"
      }
    },
    "mentions": {
      "type": "array",
      "maxItems": 100,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "name"],
        "properties": {
          "id": {
            "type": "string"
          },
          "name": {
            "type": "string"
          }
        }
      }
    },
    "task_link": {
      "type": "object",
      "required": ["action"],
      "properties": {
        "action": {
          "type": "string",
          "enum": ["confirm", "reject", "rebind"]
        },
        "task_id": {
          "type": "string"
        },
        "to_task_id": {
          "type": "string"
        }
      }
    },
    "changes": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["ref", "field", "value"],
        "properties": {
          "ref": {
            "type": "string"
          },
          "field": {
            "type": "string"
          },
          "value": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
