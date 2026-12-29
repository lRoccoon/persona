# HarmonyOS client

## Must

- Follow iOS as the mobile reference for interactions, layouts, opt-in experiments (such as Chats first) and
  visual feel (`docs/design/DESIGN_SYSTEM.md` and `apple/`). Keep only platform-mandated differences (ArkUI
  native Navigation/sheets, fold posture, 48 vp targets, HarmonyOS Sans, 3.2x font scale) and document why.
- Use native ArkUI controls, `Tokens` / `Colors` / `PhoneStyle` in `harmony/entry/src/main/ets/design/` and
  the shared Rust core (`libpersona_core_ohos.so`) for sorting and transcript continuity.
- Register new optional Core UI entries in `spec/ui-governance/slots.json` and start every new scope `hidden`.
- Ship `en`, `zh-Hans` and `ja` strings together in `harmony/entry/src/main/resources/` (`en_US`, `zh_CN`, `ja_JP`).
- Keep Assistant copy plain and jargon-free; guard async callbacks with captured Hub, manager, route and epoch.

## Must Not

- Never invent HarmonyOS-only navigation tabs, custom tab/sheet replacements or duplicate ArkTS sorters.
- Never bypass `spec/ui-governance/slots.json`, silently expose hidden controls or raise any UI/ratchet baseline.
- Never commit signing material, paired Hub URLs, secrets or verification screenshots into the repository.

## Verify

Inspect changed screens in light and dark mode across phone and foldable window classes. From `harmony/`:

```sh
../scripts/ci/harmony-host.sh &&
node tests/run-domain.mjs
```

From the repository root, run `python3 scripts/ci/ui_placement_ratchet.py` for UI slot changes. With the
API 26 SDK and locked native SSH core installed, also build the HAP: `devecocli build --build-mode release`.

## Docs

- [Design contract](../docs/design/DESIGN_SYSTEM.md) and [HarmonyOS guide](../docs/harmony/harmony.md)
- [Build guide](README.md) and [device validation](../docs/harmony/device-validation.md)
- [Core UI registration](../docs/architecture/core-ui-governance.md#maintaining-a-change)
