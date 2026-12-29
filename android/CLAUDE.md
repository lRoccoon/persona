# Android client

## Must

- Follow iOS as the mobile reference for interactions, layouts, opt-in experiments (such as Chats first) and
  visual feel (`docs/design/DESIGN_SYSTEM.md` and `apple/`). Keep only platform-mandated differences (system
  fonts, Phosphor icons, IME, touch targets, predictive Back) and document the reason.
- Connect optional modules through `:core:moduleapi`. Only `:app` may depend on `:module:*`, and only
  `Modules.kt` may name module code. Keep the app working with no modules.
- Give each optional Core UI action one stable ID in the Go catalog and Android bindings. Register shared
  slots in `spec/ui-governance/slots.json`. Start every new placement scope `hidden`.
- Ship `en`, `zh-Hans` and `ja` together under `values`, `values-zh` and `values-ja`. Keep Assistant copy jargon-free.

## Must Not

- Never depend on `:feature:*`, `:platform:*` or `:app` from `:core:*`, or bypass the placement registry.
- Never raise lint, module guard or UI baselines. Fix new violations and remove obsolete allowances.

## PICO Space Pro headset (`:spacepro`)

`android/spacepro/` is the standalone PICO Space Pro spatial APK (Kotlin + Jetpack Spatial Compose), not a phone
`feature/*` or `module/*` module. Its [CLAUDE.md](spacepro/CLAUDE.md) maps packages and UI governance: `page_root: android/spacepro/`
relaxes non-core panes while 22 explicit `exclude` files stay governed (11 `android-spacepro` window hosts, conversation/composer,
top-level Settings, host control builders, 5 protected names). Register slots in `spec/ui-governance/slots.json` (`client: "android-spacepro"`).

## Verify

Inspect changed screens in light and dark mode, then check the committed change from the repository root:

```sh
python3 scripts/ci/changed_ratchets.py --ui-only --base origin/main --head HEAD &&
cd android && ./gradlew test lint :app:moduleGuard &&
./gradlew -Ppersona.modules= :app:testDebugUnitTest :app:lintDebug
```

## Docs

- [Design contract](../docs/design/DESIGN_SYSTEM.md) and [Android design](../docs/android/android-design.md)
- [Module boundaries](../docs/android/android.md#modules) and [Core UI registration](../docs/architecture/core-ui-governance.md#maintaining-a-change)
- [PICO Space Pro client](spacepro/CLAUDE.md) and [headset guide](../docs/android/pico-space-pro.md)
