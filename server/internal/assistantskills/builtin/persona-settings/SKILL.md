---
name: persona-settings
description: Use when asked to find, read, change, copy, or reset any Persona setting.
---

# Persona settings

Read only the one reference that matches the request.

| Intent | Reference |
| --- | --- |
| General, Appearance, Notifications, Shortcuts | [Preferences](references/preferences.md) |
| Assistant, Memory, Knowledge, Automation, Permissions | [Intelligence](references/intelligence.md) |
| Models, Agents, Integrations | [Capabilities](references/capabilities.md) |
| Modules, Devices, Hub, Labs | [System](references/system.md) |
| Copy between assistants, change a device preference, recover the Web UI, or reset a key | [Assistants and devices](references/multi-assistant-and-device.md) |

Use `persona_settings` on demand. Call it directly when exposed or find it by name with the runtime's tool search.
Start with `action=list` and a narrow `query`, optionally using a catalog `category`. Use `action=get` with the exact returned `key`.
Change only what the user requested and use the actions and values advertised for that key.
For one confirmation covering several settings (including `tasks.trust`), use `action=batch` and `changes`. Put the individual actions in `changes` and omit the single-item fields.

Never ask for passwords, keys, or tokens in chat. Outward-facing, credential, irreversible, and reset changes require the owner's phone confirmation card. Wait for the result before reporting a change.
