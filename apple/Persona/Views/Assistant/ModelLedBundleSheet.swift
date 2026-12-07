import SwiftUI

/// Localized copy and value formatting for the `model_led` enablement bundle sheet and compact settings entry (#24867, #25033).
enum ModelLedBundleText {
    static func title(isTuning: Bool) -> String {
        if isTuning {
            return String(localized: "Model-led recommended setup [Model-Led Bundle]")
        }
        return String(localized: "Enable Model-led mode [Model-Led Bundle]")
    }

    static func intro(isTuning: Bool) -> String {
        if isTuning {
            return String(localized: "Select any remaining recommended settings or bound project folders to apply in one step. [Model-Led Bundle]")
        }
        return String(localized: "Apply these recommended permissions and trusted project folders together, uncheck any item you do not want, or switch the mode by itself. [Model-Led Bundle]")
    }

    static func entrySubtitle(unmetCount: Int) -> String {
        if unmetCount > 0 {
            return String(localized: "\(unmetCount) recommended settings are not enabled yet. Review companion settings and project trust folders. [Model-Led Bundle]")
        }
        return String(localized: "Review companion settings and newly bound project folders for auto-start trust. [Model-Led Bundle]")
    }

    static func primaryActionTitle(isTuning: Bool, selectedCount: Int) -> String {
        if isTuning {
            return String(localized: "Apply selected (\(selectedCount)) [Model-Led Bundle]")
        }
        if selectedCount > 0 {
            return String(localized: "Enable & apply (\(selectedCount)) [Model-Led Bundle]")
        }
        return String(localized: "Switch mode only [Model-Led Bundle]")
    }

    static func settingTitle(_ key: ModelLedBundleSettingKey) -> String {
        switch key {
        case .agentCardSupervision:
            return String(localized: "Supervise agent approval cards [Model-Led Bundle]")
        case .taskLessons:
            return String(localized: "Learn task lessons [Model-Led Bundle]")
        case .autoSupervisionMode:
            return String(localized: "Automatic supervision messages [Model-Led Bundle]")
        case .autopullIdleDirections:
            return String(localized: "Idle direction autopull [Model-Led Bundle]")
        case .supervisionBatchMinutes:
            return String(localized: "Supervision batch interval [Model-Led Bundle]")
        case .unknown(let raw):
            return raw
        }
    }

    static func settingHint(_ key: ModelLedBundleSettingKey) -> String {
        switch key {
        case .agentCardSupervision:
            return String(localized: "Route cards from agents on supervised tasks to their supervisor first. [Model-Led Bundle]")
        case .taskLessons:
            return String(localized: "Distill takeaways from completed tasks to guide future work. [Model-Led Bundle]")
        case .autoSupervisionMode:
            return String(localized: "Keep supervisors updated on all task progress and milestones. [Model-Led Bundle]")
        case .autopullIdleDirections:
            return String(localized: "Quietly wake idle direction leads when ready to-dos can run unattended. [Model-Led Bundle]")
        case .supervisionBatchMinutes:
            return String(localized: "Batch routine supervision updates every 15 minutes to reduce wake-ups. [Model-Led Bundle]")
        case .unknown(let raw):
            return raw
        }
    }

    static func formatValue(_ item: ModelLedBundleSettingItem, raw: String) -> String {
        switch item.valueKind {
        case .bool:
            if raw == "true" {
                return String(localized: "On [Model-Led Bundle]")
            }
            return String(localized: "Off [Model-Led Bundle]")
        case .minutes:
            let minutes = Int(raw) ?? 0
            if minutes <= 0 {
                return String(localized: "Immediate (0 min) [Model-Led Bundle]")
            }
            return String(localized: "\(minutes) min [Model-Led Bundle]")
        case .enumValue, .unknown:
            switch item.key {
            case .agentCardSupervision:
                switch raw {
                case "off": return String(localized: "Off (send to you) [Model-Led Bundle]")
                case "main_only": return String(localized: "Main chat tasks only [Model-Led Bundle]")
                case "supervised": return String(localized: "Supervised tasks [Model-Led Bundle]")
                case "all": return String(localized: "All agents [Model-Led Bundle]")
                default: return raw
                }
            case .autoSupervisionMode:
                switch raw {
                case "all": return String(localized: "All updates [Model-Led Bundle]")
                case "outcomes": return String(localized: "Outcomes & decisions only [Model-Led Bundle]")
                case "off": return String(localized: "Off [Model-Led Bundle]")
                default: return raw
                }
            default:
                return raw
            }
        }
    }

    static func alreadyMetSummary(_ count: Int) -> String {
        String(localized: "\(count) settings already match the recommendation. [Model-Led Bundle]")
    }

    static func pinnedSummary(_ count: Int) -> String {
        String(localized: "\(count) settings are pinned by hub configuration and skipped. [Model-Led Bundle]")
    }

    static func alreadyTrustedSummary(_ count: Int) -> String {
        String(localized: "\(count) bound folders are already trusted. [Model-Led Bundle]")
    }

    static func skippedOfflineSummary(_ count: Int) -> String {
        String(localized: "\(count) offline or unknown-computer folders were skipped. [Model-Led Bundle]")
    }
}

/// Compact row shown directly under Task Orchestration when already in `model_led` mode so owners can
/// review remaining companion settings and newly bound project trust folders in one tap.
struct ModelLedBundleEntryRow: View {
    let unmetCount: Int
    let loading: Bool
    let disabled: Bool
    let onOpen: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            onOpen()
        } label: {
            HStack(alignment: .center, spacing: Theme.Space.m) {
                ThemedIcon(Theme.Icon.ai)
                    .font(Theme.Font.body)
                    .foregroundStyle(Theme.ai)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Recommended companion bundle [Model-Led Bundle]")
                        .font(Theme.Font.body)
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(ModelLedBundleText.entrySubtitle(unmetCount: unmetCount))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: Theme.Space.s)
                if loading {
                    RowProgress()
                } else {
                    ThemedIcon(Theme.Icon.disclosure)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.tertiary)
                }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(disabled || loading)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("followup-model-led-bundle-entry")
    }
}

/// Native confirmation sheet for switching to `model_led` orchestration or tuning remaining recommendations.
/// Shows default-checked unmet settings & bound project folders, separates already-satisfied and hub-pinned items,
/// and provides an explicit "Switch mode only" escape hatch.
struct ModelLedBundleSheet: View {
    let page: AgentFollowUpModel

    var body: some View {
        if let presentation = page.modelLedBundle {
            let preview = presentation.preview
            let selection = presentation.selection
            let pendingSettings = preview.pendingSettings
            let alreadyMetSettings = preview.alreadyMetSettings
            let pinnedSettings = preview.pinnedSettings
            let directories = preview.directories
            let isTuning = preview.policyAlreadyMet
            let selectedCount = selection.selectedCount(for: preview)

            NavigationStack {
                SettingsForm {
                    Section {
                        Text(ModelLedBundleText.intro(isTuning: isTuning))
                            .font(Theme.Font.secondary)
                            .lineHeight(.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }

                    Section {
                        if pendingSettings.isEmpty {
                            Text("All recommended companion settings are already enabled. [Model-Led Bundle]")
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        } else {
                            ForEach(pendingSettings) { item in
                                BundleSettingToggleRow(
                                    item: item,
                                    checked: selection.isSettingSelected(item.key),
                                    disabled: presentation.applying
                                ) {
                                    Haptics.selection()
                                    page.toggleBundleSetting(item.key)
                                }
                            }
                        }
                    } header: {
                        Text("Recommended settings [Model-Led Bundle]")
                    }

                    if !alreadyMetSettings.isEmpty || !pinnedSettings.isEmpty {
                        Section {
                            ForEach(alreadyMetSettings) { item in
                                BundlePassiveSettingRow(item: item, pinned: false)
                            }
                            ForEach(pinnedSettings) { item in
                                BundlePassiveSettingRow(item: item, pinned: true)
                            }
                        } header: {
                            Text("Already set or pinned [Model-Led Bundle]")
                        } footer: {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                if preview.alreadyMetSettingsCount > 0 {
                                    Text(ModelLedBundleText.alreadyMetSummary(preview.alreadyMetSettingsCount))
                                }
                                if preview.pinnedSettingsCount > 0 {
                                    Text(ModelLedBundleText.pinnedSummary(preview.pinnedSettingsCount))
                                }
                            }
                        }
                    }

                    Section {
                        if directories.isEmpty {
                            Text("No additional bound project folders need to be trusted. [Model-Led Bundle]")
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        } else {
                            ForEach(directories) { dir in
                                BundleDirectoryToggleRow(
                                    dir: dir,
                                    checked: selection.isDirectorySelected(dir.key),
                                    disabled: presentation.applying
                                ) {
                                    Haptics.selection()
                                    page.toggleBundleDirectory(dir.key)
                                }
                            }
                        }
                    } header: {
                        Text("Bound project folders for auto-start trust [Model-Led Bundle]")
                    } footer: {
                        if preview.alreadyTrustedCount > 0 || preview.skippedOfflineCount > 0 {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                if preview.alreadyTrustedCount > 0 {
                                    Text(ModelLedBundleText.alreadyTrustedSummary(preview.alreadyTrustedCount))
                                }
                                if preview.skippedOfflineCount > 0 {
                                    Text(ModelLedBundleText.skippedOfflineSummary(preview.skippedOfflineCount))
                                }
                            }
                        }
                    }
                }
                .themedGroupedPage()
                .safeAreaInset(edge: .bottom, spacing: Theme.Space.flush) {
                    footer(
                        preview: preview,
                        selection: selection,
                        isTuning: isTuning,
                        selectedCount: selectedCount,
                        applying: presentation.applying,
                        error: presentation.error
                    )
                }
                .navigationTitle(ModelLedBundleText.title(isTuning: isTuning))
                #if os(iOS)
                .navigationBarTitleDisplayMode(.inline)
                #endif
                .toolbar {
                    SheetClose(id: "model-led-bundle-close", disabled: presentation.applying) {
                        page.dismissModelLedBundle()
                    }
                }
            }
            .interactiveDismissDisabled(presentation.applying)
            .accessibilityIdentifier("model-led-bundle-sheet")
        }
    }

    private func footer(
        preview: ModelLedBundlePreview,
        selection: ModelLedBundleSelection,
        isTuning: Bool,
        selectedCount: Int,
        applying: Bool,
        error: String?
    ) -> some View {
        VStack(spacing: Theme.Space.s) {
            if let error, !error.isEmpty {
                NoticeBanner(text: error, tone: .danger)
                    .accessibilityIdentifier("model-led-bundle-error")
            }

            Button {
                Haptics.tap()
                Task { await page.applyModelLedBundle(modeOnly: false) }
            } label: {
                Group {
                    if applying {
                        ProgressView()
                    } else {
                        Text(ModelLedBundleText.primaryActionTitle(isTuning: isTuning, selectedCount: selectedCount))
                            .font(Theme.Font.heading)
                            .lineLimit(1)
                            .minimumScaleFactor(0.85)
                    }
                }
                .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.well)
            }
            .themedButton(prominent: true)
            .disabled(applying || !selection.canSubmitPrimary(for: preview))
            .accessibilityIdentifier("model-led-bundle-apply")

            if selection.showsModeOnlyEscapeHatch(for: preview) {
                Button {
                    Haptics.tap()
                    Task { await page.applyModelLedBundle(modeOnly: true) }
                } label: {
                    Text("Switch mode only [Model-Led Bundle]")
                        .font(Theme.Font.secondaryStrong)
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                        .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.well)
                }
                .themedButton()
                .disabled(applying)
                .accessibilityIdentifier("model-led-bundle-mode-only")
            }
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.m)
        .frame(maxWidth: Theme.Size.readable)
        .frame(maxWidth: .infinity)
        .background(Theme.groupedPage.ignoresSafeArea(edges: .bottom))
        .overlay(alignment: .top) { Divider() }
    }
}

private struct BundleSettingToggleRow: View {
    let item: ModelLedBundleSettingItem
    let checked: Bool
    let disabled: Bool
    let onToggle: () -> Void

    var body: some View {
        Button(action: onToggle) {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ThemedIcon(checked ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                    .font(Theme.Font.heading)
                    .foregroundStyle(checked ? Theme.accent : Color.secondary)
                    .padding(.top, Theme.Space.xxs)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text(ModelLedBundleText.settingTitle(item.key))
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    HStack(spacing: Theme.Space.xs) {
                        Text(ModelLedBundleText.formatValue(item, raw: item.current))
                            .foregroundStyle(.secondary)
                        ThemedIcon(Theme.Icon.becomes)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                        Text(ModelLedBundleText.formatValue(item, raw: item.recommended))
                            .foregroundStyle(Theme.accent)
                    }
                    .font(Theme.Font.captionMedium)
                    .padding(.horizontal, Theme.Space.s)
                    .padding(.vertical, Theme.Space.xxs)
                    .background(Theme.Fill.chip, in: Capsule())
                    Text(ModelLedBundleText.settingHint(item.key))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: Theme.Space.flush)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(checked ? [.isButton, .isSelected] : [.isButton])
        .accessibilityIdentifier("model-led-bundle-setting-\(item.key.rawValue)")
    }
}

private struct BundlePassiveSettingRow: View {
    let item: ModelLedBundleSettingItem
    let pinned: Bool

    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(pinned ? Theme.Icon.pinned : Theme.Icon.successFilled)
                .font(Theme.Font.body)
                .foregroundStyle(pinned ? Color.secondary : Theme.positive)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(ModelLedBundleText.settingTitle(item.key))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Text(ModelLedBundleText.formatValue(item, raw: item.current))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
            }
            Spacer(minLength: Theme.Space.s)
            Chip(
                text: pinned
                    ? String(localized: "Pinned [Model-Led Bundle]")
                    : String(localized: "Already set [Model-Led Bundle]"),
                look: pinned ? .neutral : .tint(Theme.softTint(Theme.positive), text: Theme.positive),
                compact: true
            )
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("model-led-bundle-passive-\(item.key.rawValue)")
    }
}

private struct BundleDirectoryToggleRow: View {
    let dir: ModelLedBundleDirectoryItem
    let checked: Bool
    let disabled: Bool
    let onToggle: () -> Void

    private var machineTitle: String {
        dir.machineName.isEmpty ? dir.machine : dir.machineName
    }

    var body: some View {
        Button(action: onToggle) {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ThemedIcon(checked ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox)
                    .font(Theme.Font.heading)
                    .foregroundStyle(checked ? Theme.accent : Color.secondary)
                    .padding(.top, Theme.Space.xxs)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(machineTitle)
                            .font(Theme.Font.bodyStrong)
                            .foregroundStyle(.primary)
                            .lineLimit(1)
                        if !dir.project.isEmpty {
                            Text(verbatim: "· \(dir.project)")
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                        if !dir.online {
                            Chip(
                                text: String(localized: "Offline [Model-Led Bundle]"),
                                look: .neutral,
                                compact: true
                            )
                        }
                    }
                    Text(dir.directory)
                        .font(Theme.Font.code)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                        .truncationMode(.middle)
                }
                Spacer(minLength: Theme.Space.flush)
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(checked ? [.isButton, .isSelected] : [.isButton])
        .accessibilityIdentifier("model-led-bundle-dir-\(dir.key)")
    }
}
