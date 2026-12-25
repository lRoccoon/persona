Run password-gated commands on a user computer (sudo or one-off LAN/CLI auth); never ask in chat/ask_user. Card shows computer, purpose, commands verbatim; needs fresh password + Run each time (no remember/quick/Watch). Runs via /bin/sh -c in $HOME, PATH=/usr/bin:/bin:/usr/sbin:/sbin (else absolute paths); printable ASCII; stops on first failure.
delivery=stdin (default): only one `sudo -S` gets password+\n on stdin (others empty); use `sudo -S -k -p '' …`, never piped or without -S; under NOPASSWD avoid stdin readers.
delivery=env: one-off non-sudo auth; sets PERSONA_SECRET env + empty stdin, never argv; encoded output can evade redaction so commands must be safe; needs node secret_run_env (preflight refuses older nodes); not on Windows.
Never print/store/send password. Result: status (ran/failed/declined/expired/refused), computer, message; ran/failed adds exit_code, timed_out, clipped output (output_withheld on leak). Check root processes after timeout. Declined/expired/refused ran nothing; retry only if asked.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "purpose", "commands"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "computer id or name"
    },
    "purpose": {
      "type": "string",
      "description": "one-sentence card reason"
    },
    "commands": {
      "type": "array",
      "items": { "type": "string" },
      "minItems": 1,
      "maxItems": 5,
      "description": "1-5 printable ASCII lines, <=1000 chars each"
    },
    "delivery": {
      "type": "string",
      "enum": ["stdin", "env"]
    },
    "timeout_seconds": {
      "type": "integer",
      "minimum": 1,
      "maximum": 1800,
      "description": "default 300"
    }
  },
  "additionalProperties": false
}
```
