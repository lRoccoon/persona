# Assistants and devices

## Copy between assistants

Choose the source, target assistants, and requested keys explicitly. Settings v2 must be on for the source and each target. Portable keys are `idle_auto_compact`, `main_background_folded`, `main_tasks_quiet`, `recent_task_chats`, and `supervised_tasks_quiet_unread`.

When an owner-authorized copy flow is available, preview each target's changes and apply only the reviewed keys with the previewed source and target revisions. Preview again if the source or target changed. Keep credentials, grants, and machine-local paths with their owners. Report each target's outcome separately. An `unknown` result means the write is unconfirmed. If the copy flow is unavailable, guide the owner to the corresponding setting on each target.

## Change a device preference

Use `persona_settings` with `action=list` and `scope="device"` to find the online browser or desktop and the exact preference. Pass the selected `target` to `get`, `set`, or `reset`. Report success only after that device acknowledges and reads back the saved value. On `conflict` or `unconfirmed`, read the current value before offering a retry. If the device is offline, the action is unavailable, or a user gesture is required, explain the next step in Settings on that device.

## Recover the Web UI

Open the existing Persona Web address with `safe_ui=1` in the query string, for example `/?safe_ui=1`. This loads the built-in interface without extension themes or slots. Return to the normal address to use the saved appearance again.

## Reset one setting

1. Use `persona_settings` with `action=list` and a narrow `query` to resolve the key, then `action=get` and that key to read the current value. Identify the exact target and expected default.
2. Use `set` with the setting's documented reset value when the change requests the owner's phone confirmation. For example, `0` restores the automatic threshold for `assistant.main_auto_compact_tokens`. Otherwise guide the owner to the setting's own reset control. Wait for the owner's approval before any assistant-executed reset.
3. Read back the one key after the change and report the result. Leave the other settings alone.
