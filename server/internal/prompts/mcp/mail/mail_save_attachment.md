Save mail_read attachment under attachments/mail (25 MB max); returns unique path, keeps read status.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {
      "type": "string"
    },
    "uid": {
      "type": "integer"
    },
    "mailbox": {
      "type": "string",
      "description": "Default INBOX"
    },
    "attachment_id": {
      "type": "string"
    },
    "dir": {
      "type": "string",
      "description": "Relative subfolder (no .. or hidden dirs)"
    }
  },
  "required": [
    "account_id",
    "uid",
    "attachment_id"
  ],
  "additionalProperties": false
}
```
