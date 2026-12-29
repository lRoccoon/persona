#if os(iOS)
import Foundation
import PersonaKit
import PersonaWire
import SwiftUI

// Picked messages as text and as a picture (#9468, docs/apple/ios.md "Forwarding a message"): Copy and Export Image in
// the selecting bar, and Include Questions, which brings each picked reply's questions along. What is decided here is
// pure: which questions a pick brings, the copied text, the blocks a message is drawn in, a picture's size in the
// words, and where the pages of a long picture break. `ChatExportRenderer` draws, `ChatExportSheet` shows and shares.

/// One message as it goes into the picture or the copied text: who wrote it, its words as a forward carries them
/// (`ForwardMessage.body`), when, and your own message's pictures (paths on its computer).
nonisolated struct ExportMessage: Identifiable, Equatable, Sendable {
    var id: String
    var role: ForwardMessage.Role
    /// Who wrote it, by name ("Claude", "Persona", "@Patrol"); "Me" in the user's language for your own.
    var author: String
    var text: String
    var time: Date?
    var images: [String] = []
    var prefersLetterMark = false

    var isUser: Bool { role == .user }

    /// The most of one message the picture and the copy take; a longer one is cut with a note, as a forward is.
    static let limit = ForwardMessage.limit
}

/// Client-local preferences for Export Image (#26837), stored in `UserDefaults` without adding Settings rows.
nonisolated struct ExportPreferences: Codable, Equatable, Hashable, Sendable {
    static let storageKey = "chatExport.preferences.v1"
    static let maxCustomTerms = 50
    static let maxCustomTermLength = 64

    var mode: ShareRedact.Mode = .semantic
    var secrets: Bool = true
    var pii: Bool = true
    var networkPaths: Bool = true
    var customTerms: [String] = []
    var anonymizeSenders: Bool = false
    var watermark: Bool = false
    var heading: Bool = true

    static let `default` = ExportPreferences()

    var isDefault: Bool { self == .default }

    var enabledCategories: Set<ShareRedact.Category> {
        var set: Set<ShareRedact.Category> = []
        if secrets { set.insert(.secrets) }
        if pii { set.insert(.pii) }
        if networkPaths { set.insert(.networkPaths) }
        if !customTerms.isEmpty { set.insert(.custom) }
        return set
    }

    func isCategoryEnabled(_ category: ShareRedact.Category) -> Bool {
        switch category {
        case .secrets: secrets
        case .pii: pii
        case .networkPaths: networkPaths
        case .custom: !customTerms.isEmpty
        }
    }

    mutating func toggleCategory(_ category: ShareRedact.Category) {
        switch category {
        case .secrets: secrets.toggle()
        case .pii: pii.toggle()
        case .networkPaths: networkPaths.toggle()
        case .custom: break
        }
    }

    /// Splits a comma/newline-delimited input, trims, deduplicates case-insensitively, and appends up to `maxCustomTerms`.
    @discardableResult
    mutating func addCustomTerms(_ raw: String) -> Int {
        let separators = CharacterSet(charactersIn: ",，;；\n\r") // i18n-ignore: CJK comma/semicolon input delimiters
        let pieces = raw.components(separatedBy: separators)
        var added = 0
        for piece in pieces {
            guard customTerms.count < Self.maxCustomTerms else { break }
            let trimmed = String(piece.trimmingCharacters(in: .whitespacesAndNewlines).prefix(Self.maxCustomTermLength))
            guard !trimmed.isEmpty else { continue }
            let lower = trimmed.lowercased()
            guard !customTerms.contains(where: { $0.lowercased() == lower }) else { continue }
            customTerms.append(trimmed)
            added += 1
        }
        return added
    }

    mutating func removeCustomTerm(_ term: String) {
        let lower = term.lowercased()
        customTerms.removeAll { $0.lowercased() == lower }
    }

    private enum CodingKeys: String, CodingKey {
        case mode, secrets, pii, networkPaths, customTerms, anonymizeSenders, watermark, heading
    }

    init(
        mode: ShareRedact.Mode = .semantic,
        secrets: Bool = true,
        pii: Bool = true,
        networkPaths: Bool = true,
        customTerms: [String] = [],
        anonymizeSenders: Bool = false,
        watermark: Bool = false,
        heading: Bool = true
    ) {
        self.mode = mode
        self.secrets = secrets
        self.pii = pii
        self.networkPaths = networkPaths
        self.customTerms = customTerms
        self.anonymizeSenders = anonymizeSenders
        self.watermark = watermark
        self.heading = heading
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let rawMode = try c.decodeIfPresent(String.self, forKey: .mode)
        self.mode = rawMode.flatMap(ShareRedact.Mode.init(rawValue:)) ?? .semantic
        self.secrets = try c.decodeIfPresent(Bool.self, forKey: .secrets) ?? true
        self.pii = try c.decodeIfPresent(Bool.self, forKey: .pii) ?? true
        self.networkPaths = try c.decodeIfPresent(Bool.self, forKey: .networkPaths) ?? true
        self.anonymizeSenders = try c.decodeIfPresent(Bool.self, forKey: .anonymizeSenders) ?? false
        self.watermark = try c.decodeIfPresent(Bool.self, forKey: .watermark) ?? false
        self.heading = try c.decodeIfPresent(Bool.self, forKey: .heading) ?? true
        let decodedTerms = try c.decodeIfPresent([String].self, forKey: .customTerms) ?? []
        var sanitized: [String] = []
        for term in decodedTerms {
            guard sanitized.count < Self.maxCustomTerms else { break }
            let trimmed = String(term.trimmingCharacters(in: .whitespacesAndNewlines).prefix(Self.maxCustomTermLength))
            guard !trimmed.isEmpty, !sanitized.contains(where: { $0.lowercased() == trimmed.lowercased() }) else { continue }
            sanitized.append(trimmed)
        }
        self.customTerms = sanitized
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(mode.rawValue, forKey: .mode)
        try c.encode(secrets, forKey: .secrets)
        try c.encode(pii, forKey: .pii)
        try c.encode(networkPaths, forKey: .networkPaths)
        try c.encode(customTerms, forKey: .customTerms)
        try c.encode(anonymizeSenders, forKey: .anonymizeSenders)
        try c.encode(watermark, forKey: .watermark)
        try c.encode(heading, forKey: .heading)
    }

    static let cacheName = "chat-export-preferences"

    static func load(from defaults: UserDefaults = .standard, folder: URL? = nil) -> ExportPreferences {
        StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: ExportPreferences.self,
            legacyKeys: [storageKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        ) ?? .default
    }

    static func save(_ preferences: ExportPreferences, to defaults: UserDefaults = .standard, folder: URL? = nil) {
        StateCacheMigration.save(
            preferences,
            cacheName: cacheName,
            legacyKeys: [storageKey],
            defaults: defaults,
            folder: folder
        )
    }

    static func reset(in defaults: UserDefaults = .standard, folder: URL? = nil) {
        StateCacheMigration.remove(
            cacheName: cacheName,
            legacyKeys: [storageKey],
            defaults: defaults,
            folder: folder
        )
    }
}

/// Irreversible visual mask descriptor carried into the renderer. Holds only visual style, clamped character-width
/// estimate, and a deterministic seed from category/offsets — never the original sensitive plaintext.
nonisolated struct ExportMaskToken: Hashable, Sendable {
    enum Style: String, Hashable, Sendable {
        case solid = "s"
        case mosaic = "m"
    }

    var style: Style
    var widthChars: Int
    var seed: UInt64

    static let openDelimiter: Character = "\u{E000}"
    static let closeDelimiter: Character = "\u{E001}"
    static let prefix = "\u{E000}PM:"

    var marker: String {
        "\(Self.openDelimiter)PM:\(style.rawValue):\(widthChars):\(seed)\(Self.closeDelimiter)"
    }

    static func parse(_ body: Substring) -> ExportMaskToken? {
        let parts = body.split(separator: ":", omittingEmptySubsequences: false)
        guard parts.count == 4, parts[0] == "PM",
              let style = Style(rawValue: String(parts[1])),
              let width = Int(parts[2]), width > 0,
              let seed = UInt64(parts[3])
        else { return nil }
        return ExportMaskToken(style: style, widthChars: min(max(width, 4), 18), seed: seed)
    }

    static func from(match: ShareRedactMatch, mode: ShareRedact.Mode) -> ExportMaskToken {
        let style: Style = mode == .mosaicMask ? .mosaic : .solid
        let rawLength = match.utf16Range.count
        let clamped = min(max(rawLength, 4), 18)
        // FNV-1a over match.id (category + UTF-16 offsets), never touching plaintext bytes.
        var hash: UInt64 = 14_695_981_039_346_656_037
        for byte in match.id.utf8 {
            hash ^= UInt64(byte)
            hash &*= 1_099_511_628_211
        }
        return ExportMaskToken(style: style, widthChars: clamped, seed: hash)
    }
}

/// One piece of text after irreversible redaction: either ordinary text or a visual mask token.
nonisolated enum ExportRedactedSegment: Equatable, Sendable {
    case text(String)
    case mask(ExportMaskToken)
}

/// Aggregated redaction counts across the title and all selected messages (`ShareRedactSummary.totalByCategory` /
/// `activeByCategory` summed across inputs; `totalByCategory` preserves detected counts even when a category or mode is off).
nonisolated struct ExportRedactSummary: Equatable, Sendable {
    var totalByCategory: [ShareRedact.Category: Int]
    var activeByCategory: [ShareRedact.Category: Int]
    var total: Int { totalByCategory.values.reduce(0, +) }
    var active: Int { activeByCategory.values.reduce(0, +) }

    static let empty = ExportRedactSummary(
        totalByCategory: Dictionary(uniqueKeysWithValues: ShareRedact.Category.allCases.map { ($0, 0) }),
        activeByCategory: Dictionary(uniqueKeysWithValues: ShareRedact.Category.allCases.map { ($0, 0) })
    )

    static func combining(_ summaries: [ShareRedactSummary]) -> ExportRedactSummary {
        var totals = empty.totalByCategory
        var active = empty.activeByCategory
        for s in summaries {
            for cat in ShareRedact.Category.allCases {
                totals[cat, default: 0] += s.totalByCategory[cat] ?? 0
                active[cat, default: 0] += s.activeByCategory[cat] ?? 0
            }
        }
        return ExportRedactSummary(totalByCategory: totals, activeByCategory: active)
    }
}

/// Identifies which piece of an export failed the local privacy scan.
nonisolated enum ExportRedactionTarget: Equatable, Sendable {
    case title
    case message(id: String, index: Int, total: Int, author: String)
}

/// Thrown when a conversation title or message cannot finish the local privacy scan.
/// Never carries unscanned plaintext, and always blocks export (including Original mode) until resolved.
nonisolated struct ExportRedactionError: Error, Equatable, Sendable, LocalizedError {
    enum Reason: Equatable, Sendable {
        case scanTimedOut
        case scanFailed
    }

    var target: ExportRedactionTarget
    var reason: Reason

    var failedMessageID: String? {
        if case .message(let id, _, _, _) = target { return id }
        return nil
    }

    var errorDescription: String? {
        switch (target, reason) {
        case (.title, .scanTimedOut):
            String(localized: "The conversation title took too long to scan for private details, so it wasn't shared unscanned. Turn off Title and Date or remove blocked terms, then try again. [Share Export]")
        case (.title, .scanFailed):
            String(localized: "Couldn't finish scanning the conversation title for private details, so it wasn't shared unscanned. Turn off Title and Date, then try again. [Share Export]")
        case (.message(_, let index, let total, let author), .scanTimedOut):
            if total > 1 {
                String(localized: "Message \(index) of \(total) (\(author)) took too long to scan for private details, so it wasn't shared unscanned. Close this sheet and deselect that message, or remove blocked terms, then try again. [Share Export]")
            } else {
                String(localized: "Message \(index) (\(author)) took too long to scan for private details, so it wasn't shared unscanned. Close this sheet and deselect this message, or split it into shorter messages, then try again. [Share Export]")
            }
        case (.message(_, let index, let total, let author), .scanFailed):
            if total > 1 {
                String(localized: "Couldn't finish scanning message \(index) of \(total) (\(author)) for private details, so it wasn't shared unscanned. Close this sheet and deselect that message, then try again. [Share Export]")
            } else {
                String(localized: "Couldn't finish scanning message \(index) (\(author)) for private details, so it wasn't shared unscanned. Close this sheet and deselect this message, then try again. [Share Export]")
            }
        }
    }
}

/// Output of `ExportRedactor.redactMessages`: sanitized title, sanitized messages (with anonymized authors when enabled),
/// and the combined detection/active summary across all inputs.
nonisolated struct ExportRedactedBundle: Equatable, Sendable {
    var title: String
    var messages: [ExportMessage]
    var summary: ExportRedactSummary
}

/// Bridges `PersonaKit.ShareRedact` into `ChatExportRenderer`: applies localized semantic placeholders or irreversible
/// zero-plaintext mask tokens before any view or rasterizer sees the text, and aggregates decoupled category counts.
nonisolated enum ExportRedactor {
    /// Localized semantic placeholders passed to `ShareRedact.Options.placeholders`.
    static func localizedPlaceholders() -> [ShareRedact.Placeholder: String] {
        [
            .token: String(localized: "<token> [Share Redact]"),
            .openAIKey: "sk-••••",
            .secretValue: "••••",
            .email: String(localized: "[email] [Share Redact]"),
            .phone: String(localized: "[phone] [Share Redact]"),
            .card: String(localized: "[card] [Share Redact]"),
            .id: String(localized: "[ID] [Share Redact]"),
            .ip: "[IP]",
            .home: "~",
            .homeDirectory: "~/",
            .custom: String(localized: "[redacted] [Share Redact]"),
        ]
    }

    /// Official product name used when anonymizing assistant senders, keeping `nonisolated` redaction free of `@MainActor` views.
    static let officialAssistantLabel = "Persona"

    /// Localized fallback label when anonymizing user messages (`ShareRedact.anonymizeSender`).
    static func anonymousUserLabel() -> String {
        String(localized: "User [Share Redact]")
    }

    /// Localized subtle watermark text for diagonal tiled watermarks.
    static func watermarkLabel() -> String {
        String(localized: "Shared via Persona [Share Export]")
    }

    /// Empty summary with zero counts for every category.
    static let emptySummary = ExportRedactSummary.empty

    static func combine(_ summaries: [ShareRedactSummary]) -> ExportRedactSummary {
        ExportRedactSummary.combining(summaries)
    }

    /// Redacts a single string according to `options`.
    /// - In `.off` mode, still runs the full scan so detection counts remain accurate and unscanned text is never exported silently.
    /// - In `.semantic` mode, replaces active matches with localized placeholders (escaping `<`/`>` outside code spans when `escapeMarkdownSemantic` is true).
    /// - In `.solidMask` / `.mosaicMask` mode, irreversibly replaces active matches with zero-plaintext `ExportMaskToken` markers.
    static func redact(
        _ text: String,
        options: ShareRedact.Options,
        escapeMarkdownSemantic: Bool = false,
        until deadline: ContinuousClock.Instant? = BoundedRegex.deadline()
    ) throws -> (text: String, summary: ShareRedactSummary) {
        let analysis = try ShareRedact.analyze(text, options: options, until: deadline)
        guard options.mode != .off, !analysis.matches.isEmpty else {
            return (text, analysis.summary)
        }
        let slices = analysis.slices(in: text)
        var out = ""
        out.reserveCapacity(text.count)
        var codeState = MarkdownCodeState()
        for slice in slices {
            switch slice {
            case .text(let visible):
                if escapeMarkdownSemantic && options.mode == .semantic {
                    codeState.advance(through: visible)
                }
                out += visible
            case .redacted(let match):
                switch options.mode {
                case .off:
                    break
                case .semantic:
                    if escapeMarkdownSemantic && !codeState.inCode {
                        out += escapeAngleBrackets(match.replacement)
                    } else {
                        out += match.replacement
                    }
                case .solidMask, .mosaicMask:
                    out += ExportMaskToken.from(match: match, mode: options.mode).marker
                }
            }
        }
        return (out, analysis.summary)
    }

    /// Redacts the conversation title and every message, anonymizes senders when requested, and sums category counts.
    /// Any scan timeout or failure throws an `ExportRedactionError` identifying the failing item so unscanned text is never shared silently.
    static func redactMessages(
        _ messages: [ExportMessage],
        title: String,
        options: ShareRedact.Options,
        anonymizeSenders: Bool,
        userFallback: String? = nil,
        assistantFallback: String = officialAssistantLabel,
        deadline: (@Sendable (ExportRedactionTarget) -> ContinuousClock.Instant?)? = nil
    ) throws -> ExportRedactedBundle {
        let resolveDeadline: (ExportRedactionTarget) -> ContinuousClock.Instant? = deadline ?? { _ in BoundedRegex.deadline() }
        var summaries: [ShareRedactSummary] = []
        let redactedTitle: String
        if title.isEmpty {
            redactedTitle = ""
        } else {
            let t = try redactTarget(
                title,
                target: .title,
                options: options,
                escapeMarkdownSemantic: false,
                until: resolveDeadline(.title)
            )
            redactedTitle = t.text
            summaries.append(t.summary)
        }
        let userLabel = userFallback ?? anonymousUserLabel()
        var out: [ExportMessage] = []
        out.reserveCapacity(messages.count)
        for (offset, m) in messages.enumerated() {
            let senderRole: ShareRedact.SenderRole = m.isUser ? .user : .assistant
            let fallback = m.isUser ? userLabel : assistantFallback
            let displayAuthor = ShareRedact.anonymizeSender(
                role: senderRole,
                name: m.author,
                anonymous: anonymizeSenders,
                fallback: fallback
            )
            let target = ExportRedactionTarget.message(
                id: m.id,
                index: offset + 1,
                total: messages.count,
                author: displayAuthor
            )
            let r = try redactTarget(
                m.text,
                target: target,
                options: options,
                escapeMarkdownSemantic: !m.isUser,
                until: resolveDeadline(target)
            )
            summaries.append(r.summary)
            var copy = m
            copy.text = r.text
            copy.author = displayAuthor
            out.append(copy)
        }
        return ExportRedactedBundle(title: redactedTitle, messages: out, summary: combine(summaries))
    }

    private static func redactTarget(
        _ text: String,
        target: ExportRedactionTarget,
        options: ShareRedact.Options,
        escapeMarkdownSemantic: Bool,
        until deadline: ContinuousClock.Instant?
    ) throws -> (text: String, summary: ShareRedactSummary) {
        do {
            return try redact(text, options: options, escapeMarkdownSemantic: escapeMarkdownSemantic, until: deadline)
        } catch let error as CancellationError {
            throw error
        } catch ShareRedact.ScanError.deadlineExceeded {
            throw ExportRedactionError(target: target, reason: .scanTimedOut)
        } catch {
            throw ExportRedactionError(target: target, reason: .scanFailed)
        }
    }

    static func containsMask(_ text: String) -> Bool {
        text.contains(ExportMaskToken.prefix)
    }

    /// Splits a string containing irreversible mask markers into alternating text and mask segments.
    static func segments(in text: String) -> [ExportRedactedSegment] {
        guard containsMask(text) else {
            return text.isEmpty ? [] : [.text(text)]
        }
        var out: [ExportRedactedSegment] = []
        var cursor = text.startIndex
        while cursor < text.endIndex {
            guard let open = text[cursor...].range(of: ExportMaskToken.prefix) else {
                out.append(.text(String(text[cursor...])))
                break
            }
            if cursor < open.lowerBound {
                out.append(.text(String(text[cursor..<open.lowerBound])))
            }
            let bodyStart = text.index(after: open.lowerBound)
            if let close = text[bodyStart...].firstIndex(of: ExportMaskToken.closeDelimiter),
               let token = ExportMaskToken.parse(text[bodyStart..<close]) {
                out.append(.mask(token))
                cursor = text.index(after: close)
            } else {
                out.append(.text(String(text[open.lowerBound..<open.upperBound])))
                cursor = open.upperBound
            }
        }
        return out
    }

    /// Replaces irreversible mask markers with `"••••"` for non-mask-aware contexts (such as structured extension cards).
    static func plainFallback(_ text: String) -> String {
        guard containsMask(text) else { return text }
        return segments(in: text).map { seg in
            switch seg {
            case .text(let s): s
            case .mask: "••••"
            }
        }.joined()
    }

    private static func escapeAngleBrackets(_ s: String) -> String {
        guard s.contains("<") || s.contains(">") else { return s }
        return s.replacingOccurrences(of: "<", with: "\\<").replacingOccurrences(of: ">", with: "\\>")
    }

    /// Lightweight Markdown code-context tracker (fenced code blocks and inline backtick spans).
    private struct MarkdownCodeState {
        var openFence: MarkdownFence?
        var inlineBackticks: Int = 0
        var lineBuffer = ""

        var inCode: Bool { openFence != nil || inlineBackticks > 0 }

        mutating func advance(through chunk: String) {
            var i = chunk.startIndex
            while i < chunk.endIndex {
                if let nl = chunk[i...].firstIndex(of: "\n") {
                    processSegment(chunk[i..<nl], endsLine: true)
                    i = chunk.index(after: nl)
                } else {
                    processSegment(chunk[i...], endsLine: false)
                    break
                }
            }
        }

        private mutating func processSegment(_ segment: Substring, endsLine: Bool) {
            let fullLine = lineBuffer + segment
            if endsLine {
                let trimmed = fullLine.trimmingCharacters(in: .whitespaces)
                if let fence = openFence {
                    if fence.isClosed(by: trimmed) { openFence = nil }
                } else if inlineBackticks == 0, let fence = MarkdownFence.opening(trimmed) {
                    openFence = fence
                } else {
                    scanInlineBackticks(in: segment)
                }
                lineBuffer = ""
            } else {
                lineBuffer = fullLine
                if openFence == nil {
                    scanInlineBackticks(in: segment)
                }
            }
        }

        private mutating func scanInlineBackticks(in segment: Substring) {
            var i = segment.startIndex
            while i < segment.endIndex {
                if segment[i] == "`" {
                    var count = 0
                    var j = i
                    while j < segment.endIndex, segment[j] == "`" {
                        count += 1
                        j = segment.index(after: j)
                    }
                    if inlineBackticks == 0 {
                        inlineBackticks = count
                    } else if inlineBackticks == count {
                        inlineBackticks = 0
                    }
                    i = j
                } else {
                    i = segment.index(after: i)
                }
            }
        }
    }
}

/// Include Questions (#9468): a reply's questions are the messages of its turn from the user's side (your own, and a
/// relayed or another source's that opened it), in the chat's order, with those of the turns before it that got no reply
/// (two messages sent one after the other are two turns, the first without an answer). Injected lines and `/loop` ticks
/// are not messages (`ChatRow.pickBar`), so never questions.
enum PickQuestions {
    /// Every reply of every turn (its answer, and the replies its steps hold) → its questions.
    static func map(_ blocks: [ChatBlock]) -> [String: [String]] {
        var out: [String: [String]] = [:]
        var waiting: [String] = [] // asked, no reply yet: they go with the next reply
        for case .turn(let t) in blocks {
            let replies = (t.process + [t.answer].compactMap { $0 }).compactMap { $0.answerItem?.id }
            let questions = waiting + t.users.compactMap { $0.pickBar?.id }
            guard !replies.isEmpty else {
                waiting = questions
                continue
            }
            waiting = []
            guard !questions.isEmpty else { continue }
            for id in replies { out[id] = questions }
        }
        return out
    }

    /// The questions `picked` brings that are not picked themselves.
    nonisolated static func brought(_ picked: Set<String>, questions: [String: [String]]) -> Set<String> {
        Set(picked.flatMap { questions[$0] ?? [] }).subtracting(picked)
    }

    /// Whether Include Questions means anything for `picked`: a picked reply has a question that is not picked.
    nonisolated static func offered(_ picked: Set<String>, questions: [String: [String]]) -> Bool {
        !brought(picked, questions: questions).isEmpty
    }
}

/// The picked messages as plain text (Copy): who wrote each, then its words, a blank line between them.
nonisolated enum ExportText {
    static func copy(_ messages: [ExportMessage]) -> String {
        messages.map { authorLine($0.author) + "\n" + $0.text }.joined(separator: "\n\n")
    }

    @MainActor static func copyToClipboard(_ messages: [ExportMessage], to board: UIPasteboard = .general) {
        let html = messages.map { message in
            let author = RichClipboard.escapeHTML(authorLine(message.author))
            let body = message.isUser
                ? "<p>" + RichClipboard.escapeHTML(message.text).replacingOccurrences(of: "\n", with: "<br>") + "</p>"
                : RichClipboard.markdownHTML(message.text)
            return "<p><strong>\(author)</strong></p>" + body
        }.joined()
        RichClipboard.copy(copy(messages), html: html, to: board)
    }

    private static func authorLine(_ author: String) -> String {
        String(localized: "\(author): [Copied Messages]")
    }
}

/// A message's words cut into what the picture draws one at a time (`ChatExportRenderer`): runs of Markdown, a paragraph
/// with inline formulas (MarkdownUI loads those images later, which an offscreen picture never waits for), a run of
/// pictures, and the cards a reply draws (`ShareCardParts`). Small runs are drawn together; a long code block is drawn
/// in pieces, so no one picture is too big to hold.
nonisolated enum ExportPart: Equatable, Sendable {
    case markdown(String)
    /// A paragraph with `persona-math:` inline images in it (`MathMarkdown`), drawn as text with the formulas in it.
    case mathText(String)
    /// A run of pictures on lines of their own (`ReplyImages`, the chat's rule): all of them.
    case images([ReplyImage])
    case card(ShareCardPart)
}

enum ExportParts {
    /// Markdown drawn together up to about this many characters.
    static let run = 1_200
    /// A code block longer than this many lines is drawn as several blocks one after another.
    static let codeLines = 60

    /// The parts of a reply: cards as the picture draws them, the words as the chat reads them (its breaks, CJK
    /// emphasis and formulas) cut into blocks.
    static func of(_ text: String) -> [ExportPart] {
        // Structured card blocks (`persona-view`, `persona-card`) cannot draw inline mask images directly; replace any
        // irreversible mask markers inside them with `"••••"` while leaving prose/code blocks with full visual masks.
        let prepared = sanitizeCardsIfMasked(text)
        return ShareCardParts.of(prepared, limit: ExportMessage.limit).flatMap { part -> [ExportPart] in
            guard case .markdown(let words) = part else { return [.card(part)] }
            return blocks(MathMarkdown.rewrite(CJKEmphasis.apply(ReplyImages.apply(ReplyBreaks.apply(words)))))
        }
    }

    private static func sanitizeCardsIfMasked(_ text: String) -> String {
        guard ExportRedactor.containsMask(text) else { return text }
        let cardBlocks = AssistantViewBlocks.parse(text)
        guard !cardBlocks.isEmpty else { return text }
        var out = ""
        var cursor = text.startIndex
        for block in cardBlocks {
            if cursor < block.range.lowerBound {
                out += text[cursor..<block.range.lowerBound]
            }
            out += ExportRedactor.plainFallback(String(text[block.range]))
            cursor = block.range.upperBound
        }
        if cursor < text.endIndex {
            out += text[cursor...]
        }
        return out
    }

    /// Markdown cut at its blank lines (never inside a fence), each block sorted, plain ones joined up to `run`.
    static func blocks(_ md: String) -> [ExportPart] {
        var out: [ExportPart] = []
        var pending: [String] = []
        func flush() {
            guard !pending.isEmpty else { return }
            out.append(.markdown(pending.joined(separator: "\n\n")))
            pending = []
        }
        for block in split(md) {
            let lines = block.components(separatedBy: "\n")
            if let run = pictures(lines) {
                flush()
                out.append(.images(run))
            } else if block.contains("](\(MathMarkdown.scheme):") {
                if isParagraph(lines) {
                    flush()
                    out.append(.mathText(block))
                } else {
                    // In a list, a table or a heading the formula is its TeX in code: still readable.
                    pending.append(inlineTeX(block))
                }
            } else if MarkdownFence.opening(lines[0].trimmingCharacters(in: .whitespaces)) != nil, lines.count - 2 > codeLines {
                flush()
                out += codePieces(lines, fence: lines[0])
            } else if ExportRedactor.containsMask(block) {
                // Keep masked blocks isolated so unmasked neighbors keep full MarkdownUI layout.
                flush()
                out.append(.markdown(block))
            } else {
                if pending.reduce(0, { $0 + $1.count }) + block.count > run { flush() }
                pending.append(block)
            }
        }
        flush()
        return out
    }

    /// Blocks separated by blank lines, a fenced block whole however many blank lines it holds.
    static func split(_ md: String) -> [String] {
        var blocks: [String] = []
        var current: [String] = []
        var fence: MarkdownFence?
        for line in md.components(separatedBy: "\n") {
            let t = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                current.append(line)
                if f.isClosed(by: t) { fence = nil }
                continue
            }
            if let f = MarkdownFence.opening(t) {
                // A fence right under a paragraph is a block of its own.
                if !current.isEmpty {
                    blocks.append(current.joined(separator: "\n"))
                    current = []
                }
                fence = f
                current.append(line)
                continue
            }
            if t.isEmpty {
                if !current.isEmpty { blocks.append(current.joined(separator: "\n")) }
                current = []
            } else {
                current.append(line)
            }
        }
        if !current.isEmpty { blocks.append(current.joined(separator: "\n")) }
        return blocks
    }

    /// A run of pictures as `ReplyImages.apply` fences it: the run's pictures; nil for any other block.
    static func pictures(_ lines: [String]) -> [ReplyImage]? {
        guard lines.count >= 2, let fence = MarkdownFence.opening(lines[0].trimmingCharacters(in: .whitespaces)),
              lines[0].contains(ReplyImages.language),
              fence.isClosed(by: lines[lines.count - 1].trimmingCharacters(in: .whitespaces)),
              let block = ReplyImages.block(lines.dropFirst().dropLast().joined(separator: "\n")), !block.images.isEmpty
        else { return nil }
        return Array(block.images)
    }

    /// A plain paragraph: not a list, a quote, a heading, a table or code.
    static func isParagraph(_ lines: [String]) -> Bool {
        lines.allSatisfy { line in
            let t = line.trimmingCharacters(in: .whitespaces)
            if t.hasPrefix("#") || t.hasPrefix(">") || t.hasPrefix("|") || t.hasPrefix("```") || t.hasPrefix("~~~") { return false }
            if t.hasPrefix("- ") || t.hasPrefix("* ") || t.hasPrefix("+ ") { return false }
            if let dot = t.firstIndex(where: { $0 == "." || $0 == ")" }), t[..<dot].allSatisfy(\.isNumber), !t[..<dot].isEmpty { return false }
            return true
        }
    }

    /// `![tex](persona-math:…)` as the TeX in a code span.
    static func inlineTeX(_ md: String) -> String {
        var out = md
        let marker = "](\(MathMarkdown.scheme):"
        while let hit = out.range(of: marker), let open = out[..<hit.lowerBound].range(of: "![", options: .backwards),
              let close = out[hit.upperBound...].firstIndex(of: ")") {
            let tex = String(out[hit.upperBound..<close]).removingPercentEncoding ?? String(out[open.upperBound..<hit.lowerBound])
            out.replaceSubrange(open.lowerBound...close, with: "`" + tex + "`")
        }
        return out
    }

    /// One of the pieces a long code block is drawn in (`codePieces`): the next one follows it closely.
    static func isCodePiece(_ part: ExportPart) -> Bool {
        guard case .markdown(let md) = part, !md.contains("\n\n"), md.hasSuffix("```") || md.hasSuffix("~~~") else { return false }
        return MarkdownFence.opening(md.prefix { $0 != "\n" }.trimmingCharacters(in: .whitespaces)) != nil
    }

    /// A long fenced block as several, `codeLines` each, in the same language.
    static func codePieces(_ lines: [String], fence opening: String) -> [ExportPart] {
        let marker = String(opening.trimmingCharacters(in: .whitespaces).prefix { $0 == "`" || $0 == "~" })
        let closed = lines.count > 1 && lines.last.map { $0.trimmingCharacters(in: .whitespaces).hasPrefix(marker) } == true
        let body = Array(lines.dropFirst().dropLast(closed ? 1 : 0))
        return stride(from: 0, to: body.count, by: codeLines).map { start in
            .markdown(([opening] + body[start..<min(start + codeLines, body.count)] + [marker]).joined(separator: "\n"))
        }
    }
}

/// Where a long picture's pages break (#9468): blocks (the heading, each message's parts) stacked with `gap` between
/// them, each page holding `room` points of them; a block that does not fit what is left of a page starts the next
/// one, and one taller than a page is cut where `cut` says (a blank row of its pixels), on as many pages as it takes.
nonisolated enum ExportPages {
    struct Slice: Equatable, Sendable {
        var block: Int
        var from: CGFloat
        var to: CGFloat
        var height: CGFloat { to - from }
    }

    /// Less than this left on a page is not worth starting a cut block on.
    static let least: CGFloat = 120

    /// `cut(block, from, limit)`: where to end a slice of `block` that starts at `from` and may run to `limit` (a point
    /// in (from, limit]); `gaps[i]`: the room before block i (none before a page's first).
    static func split(_ heights: [CGFloat], gaps: [CGFloat], room: CGFloat,
                      cut: (Int, CGFloat, CGFloat) -> CGFloat = { _, _, limit in limit }) -> [[Slice]] {
        var pages: [[Slice]] = []
        var page: [Slice] = []
        var used: CGFloat = 0
        func next() {
            if !page.isEmpty { pages.append(page) }
            page = []
            used = 0
        }
        for (i, h) in heights.enumerated() where h > 0 {
            let gap = page.isEmpty ? 0 : (i < gaps.count ? gaps[i] : 0)
            if used + gap + h <= room {
                page.append(Slice(block: i, from: 0, to: h))
                used += gap + h
                continue
            }
            if h <= room {
                next()
                page.append(Slice(block: i, from: 0, to: h))
                used = h
                continue
            }
            // Taller than a page: from what is left of this one (if worth it), then page by page.
            var from: CGFloat = 0
            if room - used - gap < least { next() }
            while from < h {
                let lead = page.isEmpty ? 0 : (i < gaps.count ? gaps[i] : 0)
                let left = room - used - lead
                if h - from <= left {
                    page.append(Slice(block: i, from: from, to: h))
                    used += lead + h - from
                    break
                }
                let to = min(max(cut(i, from, from + left), from + least), from + left)
                page.append(Slice(block: i, from: from, to: to))
                from = to
                next()
            }
        }
        next()
        return pages
    }
}
#endif
