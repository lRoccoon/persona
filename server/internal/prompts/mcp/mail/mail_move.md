Move after one approval: uid or uids (max 500, not both), to/to_mailbox, mail_search uid_validity. Check both folders on partial/unknown; undo via returned mailbox/dest UIDs.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {"type": "string"},
    "mailbox": {"type": "string"},
    "uid": {"type": "integer", "minimum": 1},
    "uids": {"type": "array", "items": {"type": "integer", "minimum": 1}, "minItems": 1, "maxItems": 500},
    "uid_validity": {"type": "integer", "minimum": 1},
    "to": {"type": "string", "enum": ["archive", "junk", "trash", "inbox"]},
    "to_mailbox": {"type": "string"}
  },
  "required": ["account_id", "mailbox", "uid_validity"],
  "additionalProperties": false
}
```
