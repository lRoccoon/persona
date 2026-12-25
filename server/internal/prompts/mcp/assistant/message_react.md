React using history, item_id, key, source_fingerprint, expected_item_revision (0 if absent); reuse op_id on retry. Silent wake close: silent + reaction_id.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["op_id"],
  "properties": {
    "op_id": {"type": "string"},
    "history": {"type": "string"},
    "item_id": {"type": "string"},
    "key": {"type": "string"},
    "source_fingerprint": {"type": "string"},
    "expected_item_revision": {"type": "integer"},
    "remove": {"type": "boolean"},
    "silent": {"type": "boolean"},
    "reaction_id": {"type": "string"}
  }
}
```
