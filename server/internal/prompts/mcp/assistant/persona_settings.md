{{if .SettingsV2}}{{if eq .Lang "ja"}}Persona の設定を読み取り、変更します。`list` を `category` や `query` で絞り、`get` で値を読みます。依頼された変更を所有者の確認後に行い、秘密情報は電話で入力します。端末の設定は `list` と `scope: "device"` で探し、選んだ `target` を `get`、`set`、`reset` に渡します。`unconfirmed` の場合は再試行前に値を読みます。まとめて変更する方法やモデル、継続的な許可の詳細は `persona-settings` スキルを参照してください。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}读取或更改 Persona 设置。用 `list` 按 `category` 或 `query` 查找，再用 `get` 读取。只更改用户要求的设置，变更须经所有者确认，密钥在手机上填写。设备设置用 `list` 和 `scope: "device"` 查找，将选定的 `target` 用于 `get`、`set` 或 `reset`。遇到 `unconfirmed` 先读取当前值再重试。批量修改、模型和长期授权参见 `persona-settings` 技能。{{else}}Read or change Persona settings. Use `list` with `category` or `query`, then `get` a key. Change only what the owner asks for and approves. Enter secrets on the phone. For device settings, use `list` with `scope: "device"` and pass a listed `target` to `get`, `set`, or `reset`. Read the current value before retrying an `unconfirmed` change. See the `persona-settings` skill for batches, models, and standing authorizations.{{end}}{{else}}Read/change Persona settings (inbox, 关于我, launcher, mail, exclusions, extensions). `list` shows keys; `get` reads one; `set`/`add`/`remove` ask phone approval (secrets there, never in chat). Batch changes (incl. `tasks.trust`) via `changes`/`batch` in one card (omit single-item fields); for `model_led`, `get` `assistant.model_led_bundle` first. Change only what was asked.

Model groups (`model_config.{kb,inbox.triage,agent.delegate,translate}`): `get` returns binding, revision, `purpose.provider_ids`; `set`/`test` take a listed provider ID (provider change clears model/effort/permission mode; `test` checks connectivity only).

`assistant.standing_authorizations`: main chat only, current revision, phone approval. Fields: `machine_id`, absolute `directory`, `actions` (merge, push, deploy-test, deploy-production, send, delete, spend), `conditions`, exact `quote`, `source`, `reversible`. Keep unchanged grants by ID; replace via remove+add without ID. Never invent quotes/expand scope; auto-answers need verifiable conditions. Revoke in Settings; never auto-approve tool permissions.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove", "batch"{{if .SettingsV2}}, "reset"{{end}}],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "key from list"
    },{{if .SettingsV2}}
    "scope": {
      "type": "string",
      "enum": ["device"],
      "description": "{{if eq .Lang "ja"}}ブラウザーやデスクトップアプリの設定。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}浏览器或桌面应用的本地设置。{{else}}Preferences kept by a browser or desktop app.{{end}}"
    },
    "target": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}端末設定の一覧にある対象 ID。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}从设备设置列表中选定的目标 ID。{{else}}The selected target ID from the device settings list.{{end}}"
    },
    "category": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list のみ: 一覧に表示されたカテゴリ名。省略すると全カテゴリを検索します。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅用于 list：使用列表中显示的分类名。省略时搜索所有分类。{{else}}list only: a category name shown in the list. Omit to search all categories.{{end}}"
    },
    "query": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list のみ: 設定キーや名前、説明を検索するキーワード。結果が多いときはキーワードを追加してください。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅用于 list：按设置的键、名称或说明搜索。结果过多时可增加关键词。{{else}}list only: search by setting key, title, or description. Use more specific words to narrow a long list.{{end}}"
    },{{end}}
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "new value, provider ID, or item"
    },
    "id": {
      "type": "string",
      "description": "remove item ID"
    },
    "changes": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["action", "key"],
        "properties": {
          "action": {"type": "string", "enum": ["set", "add", "remove"]},
          "key": {"type": "string"},
          "value": {"type": ["string", "number", "integer", "boolean", "object", "array", "null"]},
          "id": {"type": "string"}
        },
        "additionalProperties": false
      },
      "description": "atomic batch changes in one card"
    },
    "reason": {
      "type": "string"
    },
    "user_quote": {
      "type": "string",
      "description": "exact owner words; never invent"
    }
  },
  "additionalProperties": false
}
```
