# Capabilities

| Setting | Where to look |
| --- | --- |
| Models | Providers, model groups, and profiles. Search `model_config` for group bindings or `model_profiles` for profile settings. Set up provider credentials in Settings. |
| Agents | Runtime and launcher settings. Search `agents` for directory rules such as `agents.blocked_claude_dirs`. Use the Agents settings page for launcher controls absent from the catalog. |
| Integrations | Extensions, connectors, and mail accounts. Search `extension` for extension settings or `mail.accounts` for mail. Use the integration's Settings page for sign-in. |

For a model group, list with `{"action":"list","category":"model_config","query":"translate"}`. Get the returned key, such as `model_config.translate`, to see its binding and compatible `purpose.provider_ids`. If requested, `test` with a listed provider ID as `value` checks the connection. `set` with a listed provider ID requests a change and clears the group's previous model, effort, and permission mode.

For a `model_led` request, get `assistant.model_led_bundle` before proposing a change.

Use a catalog entry's supported `add` or `remove` action for individual items. `remove` uses the item's `id` from `get`. Use the owner's phone card for credential fields and report only the outcome.
