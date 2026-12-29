Send after phone approval (clear subject, text, optional html). Replies: in_reply_to=Message-ID, append to space-separated references. attachments: same-account mail_read parts; confirm files and all recipients separately; never retry uncertain sends. Use verified names/links and plain words over raw IDs/enums (unnamed: role+ID once; never invent names). Keep exact IDs for logs, search or on request.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {"type": "string"},
    "to": {"$ref": "#/$defs/list"},
    "cc": {"$ref": "#/$defs/list"},
    "bcc": {"$ref": "#/$defs/list"},
    "attachments": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string"},
          "mailbox": {"type": "string"},
          "uid": {"type": "integer", "minimum": 1},
          "uid_validity": {"type": "integer", "minimum": 0},
          "attachment_id": {"type": "string"},
          "filename": {"type": "string"}
        },
        "required": ["account_id", "mailbox", "uid", "attachment_id", "filename"],
        "additionalProperties": false
      }
    },
    "subject": {"type": "string"},
    "text": {"type": "string"},
    "html": {"type": "string"},
    "in_reply_to": {"type": "string"},
    "references": {"type": "string"}
  },
  "required": ["account_id", "to", "subject", "text"],
  "$defs": {
    "list": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "email": {"type": "string"}
        },
        "required": ["email"]
      }
    }
  },
  "additionalProperties": false
}
```
