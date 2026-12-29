# Agent UI checklist

Read this before changing a UI, interaction, setting or default. The product principles are in
[PRINCIPLES.md](PRINCIPLES.md), the complete cross-client specification is in
[DESIGN_SYSTEM.md](DESIGN_SYSTEM.md), and Apple HIG differences are in [HIG_AUDIT.md](HIG_AUDIT.md).

## Product and UI

- **Links open inside the app**: any link in a conversation opens in a card rising from the bottom that fills the screen; dragged down to
  0.6 it stops blocking the chat, further down it closes. Speed first (preloading, caching, reused WebViews). Selected text can go to the
  Agent as **AI edit** or **Use as context**, carried in the message as XML tags.
- **Never change how an existing screen looks directly**: a different visual style is a new **style** (`AppStyle`), a different color set a
  new **theme color** (`ThemeColor`); the default and every other option stay pixel-identical. Bug fixes and changes the user asked for
  don't count. Android works the same way with its three styles (`docs/android/android-design.md`).
- **The UI uses only the design system**: font sizes, spacing, radii, sizes, animation, colors, icons and brand marks come from tokens;
  pages never hard-code numbers, system font sizes, SF Symbol names or hex colors. Missing something? Add a token first.
- **Follow industry conventions and keep identity stable**: design around the user's mental model, not internal implementation;
  a primary icon or title stably identifies what an entity is rather than mutable configuration or transient state; group related
  preferences in one predictable home, preserve reversible choice when visual preferences diverge, and align sibling marks optically
  (`docs/design/PRINCIPLES.md`, principles 4 and 5).
- **Button text never wraps**: one line (`.lineLimit(1)`, then `.minimumScaleFactor`, shorter text or an icon); what doesn't fit in a row
  of buttons goes into a menu.
- **Persona Link stands alone**: Persona Link (`persona-link`, the connector's CLI/service) is installed only on computers whose Agents the
  hub should reach; it owns node connectivity and the Persona Screen and Input helpers. Its Mac menu bar App (`apple/PersonaLink/App`) and
  Windows tray (`server/internal/linktray`) match item for item and only pair the computer and keep its connection, with the Persona helper
  as their icon: no notifications, no Needs you, no session actions. No other desktop program installs, starts, stops or manages Link,
  and Link never depends on one (`docs/operations/link.md`, "Tray and menu bar App").

## Design spec for UI changes

- **[Core UI governance](../architecture/core-ui-governance.md)** (#28869): classify each new independent entry
  and identify its owner, even in `pending` regions. Exclude plugin- and extension-maintained pages. New optional entries
  start `hidden`, never in More. Ordinary settings must not change behavior or advertise themselves by default;
  Labs graduation must not switch existing users on upgrade or rollout. Run `python3 scripts/ci/ui_placement_ratchet.py`.
- **Design principles**: `docs/design/PRINCIPLES.md` holds the seven product principles (defaults first, progressive disclosure,
  user control, consistency first, model and product separate, checkable rules, fast/local-first/stateful), each with how to check it. They apply to UI,
  settings and defaults, and how numbers are counted; acceptance criteria and the PR template's self-check are written against them.
- **Reversible UI interaction rollouts & Labs**: follow `docs/design/PRINCIPLES.md` ("Reversible rollout for existing UI
  interaction changes") for when an existing UI interaction change requires a reversible switch or qualifies for an
  exemption, and [Labs](../web/web.md#labs) for the Labs lifecycle (dev, beta, stable:
  `docs/architecture/feature-channels.md`) and permanent preference placement.
- **Read the spec first**: before adding or changing any UI or interaction (any client, watch and web included), read
  `docs/design/PRINCIPLES.md` and the sections of `docs/design/DESIGN_SYSTEM.md` your change touches. Follow them; they win over
  habits copied from other screens. Known gaps against Apple's guidelines are in `docs/design/HIG_AUDIT.md`; don't add new ones.
- **Mobile clients follow iOS**: iOS, Android and HarmonyOS unify on iOS as the mobile reference for interactions, layouts, opt-in
  experiments (such as Chats first) and visual feel (`docs/design/DESIGN_SYSTEM.md` §1). Android and HarmonyOS keep only
  platform-mandated differences (such as system fonts, native navigation/sheet hosts, icon assets, IME, touch targets and fold
  postures) and record the reason in their design docs and PRs.
- **Structure rules** (`docs/design/DESIGN_SYSTEM.md` sections 3.4, 4.8 and 5.6): in every grouping a session that needs the user is
  visible without opening anything; each pending request has one home, and every place that collects requests shows the same
  number; primary screens use the session's title and plain state words, never raw model IDs, session IDs, paths or engine names;
  a large UI change needs a person to look at its screenshots (section 1.4).
- **Say what you followed**: a PR that changes UI or interactions lists the principles and rules it followed, and for every
  deviation the reason. Run the "UI change self-check" in `docs/design/DESIGN_SYSTEM.md` and put the result in the PR.
- **Spec and code change together**: a new component, token or interaction pattern updates `docs/design/DESIGN_SYSTEM.md` in the same PR.
- **Zero-blackout send and queue continuity**: follow `docs/design/PRINCIPLES.md` ("7. Fast, local-first and stateful") and `docs/design/DESIGN_SYSTEM.md` ("4.3 Feedback and haptics") so every send has one owner surface at a time, survives queue-to-turn handoff before echo without blackout or duplication, and separates explicit withdrawal from server dequeue.

## Performance (Apple clients)

- **Read `docs/apple/performance.md` before changing `apple/` code.** Its rules P1–P12 cover main-thread IO, `@State`
  initial values, work in `body`, narrow reads, list identity, coalescing, images, background work, launch and memory,
  with budgets (no main-thread block over 100 ms, nothing over 16 ms while scrolling or typing).
- **A PR that touches `apple/` names the rules it followed** and the reason for any deviation (its review checklist).
  A performance-sensitive change (chat list, composer, Agents list, push handling, launch, images) attaches before and
  after measurements from an optimized build ("Measuring" there).
- `scripts/test/isolation-lint.sh` reads where each blocking call runs (Photos fetches, keychain and file reads, directory
  listings, image decodes) and counts it only on the main actor or where it cannot tell; no comment clears one.
  `scripts/test/test_apple_perf_patterns.py` keeps per-call localization lookups and unpaused animation timelines from
  growing per file. Neither takes a raised baseline.

<!-- moved-from: CLAUDE.md "Design system (iOS)" -->
## Design system (iOS)

Tokens live in `apple/Shared/Design` (also compiled for the watch and widgets); values and rules in `docs/apple/ios.md` ("Design language").
The complete design-system contract is in `docs/design/DESIGN_SYSTEM.md`.

| Need | Use |
| --- | --- |
| Font, emphasis, line height | `Theme.Font` levels and emphasis tokens, `.lineHeight(_:)` |
| Spacing | `Theme.Space` (4 pt grid; `page` is the side margin) |
| Corner radius | `Theme.Radius` |
| Size | `Theme.Size` + `.scaledFrame(…)` (scales with the font size); plain `frame` only for lines of 4 pt or less |
| Sidebar rows | `Theme.Sidebar` (web `--sidebar-row`): HIG row height + padding, same in every language (`docs/apple/sidebar.md`) |
| Animation | `Theme.Motion`; chat content unfolds with `.unfolding` |
| Color | `Theme` role colors, `Theme.Fill`, `Theme.Diff`, `Theme.Hue`, `Palette`, `AgentState.tone` |
| Icons, logos | `Theme.Icon` (one SF Symbol per meaning) drawn with `ThemedIcon` / `IconTile` in the style's icon language (`docs/apple/icons.md`); `Theme.Brand` drawn through `BrandMark` / `BrandTile` / `BrandBadge` |
| Style × theme color | `StyleSpec.current` (`ComponentSpec` × `ColorSpec`), one file per style in `apple/Shared/Design/Styles/` |

- **Components** live in `apple/Persona/DesignSystem`: `.surface(…)`, `.themedButton(…)`, `.themedPage()` / `.themedGroupedPage()`,
  `.themedRow()`, `Chip`, `CountBadge`, `EmptyStateView`, `Monogram`, `Loadable`, `SecretField`. Never assemble a lookalike component in a page.
- **A new style** is a `ComponentSpec` + an `AppStyle` case, **a new theme color** a `ColorSpec` + a `ThemeColor` case; everything else reads
  `StyleSpec.current`. Direct glass, `SecureField`, branching on `AppStyle` and unpinned UI-test launches: `scripts/test/test_apple_design_rules.py`.
- **Checks** in PersonaTests: `TypeScaleTests`, `IconVocabularyTests`, `TokenRatchetTests` (hard-coded values per file can only go down;
  after reducing them, delete `apple/PersonaTests/TokenBaseline.json` and rerun) and `StyleSpecTests` (contrast). Never add exemptions or raise a baseline.
- **Logic layer**: load → show → edit → save pages use an `@Observable` `XxxModel` with dependencies from `Deps` and tests with `FakeHub`;
  pull pure computation out of busy pages first (`docs/apple/ios.md`, "Logic-layer choice").
- **Android** follows iOS on interactions, layouts, experiments and visual feel through its own Compose design system
  (`android/core/designsystem`, `docs/android/android-design.md`); `scripts/app/android_token_baseline.py` keeps hard-coded values going
  down. Check UI changes with `scripts/app/android.sh shots` in all three styles, dark and light.
- **HarmonyOS** follows iOS on interactions, layouts, experiments and visual feel using native ArkUI controls and tokens
  (`harmony/entry/src/main/ets/design/`, `docs/harmony/harmony.md`, `harmony/CLAUDE.md`), keeping only documented HarmonyOS platform
  differences (ArkUI Navigation/sheets, fold postures, 48 vp targets, HarmonyOS Sans, 3.2x font scale). Check UI changes across phone
  and foldable window classes in light and dark mode.
