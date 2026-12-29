import Foundation

/// Extracts useful bits from Claude Code's terminal screen.
nonisolated enum ScreenParser {
    private static let spinnerGlyphs: Set<Character> = ["✻", "✶", "✳", "✢", "✽", "·", "*", "⏺", "◐", "◓", "◑", "◒"]

    /// "Cogitating… (12s · ↓ 3.2k tokens)" from the status line above the input box.
    static func spinner(_ screen: String) -> String? {
        for line in screen.split(separator: "\n", omittingEmptySubsequences: true).reversed() {
            let t = line.trimmingCharacters(in: .whitespaces)
            guard let first = t.first, spinnerGlyphs.contains(first), t.contains("…") else { continue }
            var s = String(t.dropFirst()).trimmingCharacters(in: .whitespaces)
            s = s.replacingOccurrences(of: " · esc to interrupt", with: "").replacingOccurrences(of: "esc to interrupt", with: "")
            return s.replacingOccurrences(of: "()", with: "").trimmingCharacters(in: .whitespaces)
        }
        return nil
    }

    /// The last few content lines above the prompt box (what is streaming right now).
    static func activity(_ screen: String, max: Int = 8) -> [String] {
        var lines = screen.components(separatedBy: "\n")
        // Cut at the first horizontal rule from the bottom that starts the input box.
        if let idx = lines.lastIndex(where: { isRule($0) }), let top = lines[..<idx].lastIndex(where: { isRule($0) }) {
            lines = Array(lines[..<top])
        } else if let idx = lines.lastIndex(where: { isRule($0) }) {
            lines = Array(lines[..<idx])
        }
        let content = lines
            .map { $0.replacingOccurrences(of: "\u{00a0}", with: " ") }
            .filter { line in
                let t = line.trimmingCharacters(in: .whitespaces)
                return !t.isEmpty && spinner(t) == nil
            }
        return Array(content.suffix(max))
    }

    /// Terminal lines as text to read: the tree / box glyphs Claude Code draws in front of tool output (⎿ └ │ ├) and
    /// the indent go, blank lines too; at most `max` lines.
    static func plainLines(_ text: String, max: Int) -> String {
        let glyphs = CharacterSet(charactersIn: "⎿└├│┃╰╭╮╯┌┐┘ \t\u{00a0}")
        let lines = text.components(separatedBy: "\n")
            .map { String($0.unicodeScalars.drop { glyphs.contains($0) }) }
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
        return lines.prefix(max).joined(separator: "\n")
    }

    /// What a terminal with no dialog to read waits on: the last tool call on the screen ("⏺ Bash(git rebase …)")
    /// and the last line of its output, as plain text; nil when there is neither.
    static func waitingOn(_ screen: String) -> String? {
        let lines = activity(screen, max: 40)
        guard let call = lines.lastIndex(where: { $0.trimmingCharacters(in: .whitespaces).hasPrefix("⏺") }) else {
            let tail = plainLines(lines.suffix(2).joined(separator: "\n"), max: 2)
            return tail.isEmpty ? nil : tail
        }
        let head = lines[call].trimmingCharacters(in: .whitespaces).dropFirst().trimmingCharacters(in: .whitespaces)
        let last = plainLines(lines[(call + 1)...].suffix(1).joined(separator: "\n"), max: 1)
        return last.isEmpty ? head : head + "\n" + last
    }

    static func isRule(_ line: String) -> Bool {
        let t = line.trimmingCharacters(in: .whitespaces)
        return t.count > 20 && t.allSatisfy { $0 == "─" || $0 == "━" || $0 == "-" }
    }

    /// A choice the terminal is waiting on (AskUserQuestion without the hook, a permission prompt…), read off the
    /// screen: its header chip, the question, numbered options with their descriptions.
    struct Dialog: Equatable, Sendable {
        enum Kind: Equatable, Sendable { case plain, typeSomething, chat }
        struct Option: Equatable, Sendable {
            var key: String
            var label: String
            var detail: String?
            var kind: Kind = .plain
            /// Ticked at the computer (a multi-select box), or an answered question's pick.
            var checked = false
            /// What is typed into the free-text field.
            var text: String?
        }
        /// A step of a multi-question AskUserQuestion: the TUI's tab bar 「←  ☐ 审核策略  ✔ 推送代码  ✔ Submit  →」.
        struct Step: Equatable, Sendable {
            var label: String
            var done: Bool
        }
        var header: String?
        var question: String
        /// Lines above the question that belong to it (the command a permission prompt is about).
        var detail: String?
        var options: [Option]
        /// The questions of a multi-question dialog, from its tab bar (taken out of `detail`, where it read as text).
        var steps: [Step] = []
        /// A multi-select question (the hub's reading): boxes sent together by the `submit` row ("Submit" / "Next").
        var multi = false
        var submit: String?
        /// The tab that submits every answer ("Review your answers"); incomplete: a question has none yet.
        var review = false
        var incomplete = false
        /// A permission prompt for a shell command, as the hub reads it (#5266): nil for any other dialog, and from a hub
        /// before it.
        var commandAsk: CommandAsk?
        /// Warning and live countdown carried on any screen dialog, including generic cards without `command` (#23311).
        var notice: ScreenNotice?

        init(header: String?, question: String, detail: String?, options: [Option]) {
            self.header = header
            self.question = question
            self.options = options
            let (steps, rest) = ScreenParser.steps(in: detail)
            self.steps = steps
            self.detail = rest
        }
    }

    /// The tab bar of a multi-question dialog out of the lines above the question: its steps (Submit dropped), and the
    /// lines left (nil when none).
    static func steps(in detail: String?) -> ([Dialog.Step], String?) {
        guard let detail, !detail.isEmpty else { return ([], nil) }
        let marks: Set<Character> = ["☐", "□", "☒", "✔", "◻", "■", "✓"]
        var steps: [Dialog.Step] = []
        var rest: [String] = []
        for line in detail.components(separatedBy: "\n") {
            let count = line.filter { marks.contains($0) }.count
            guard count >= 2 || (count >= 1 && (line.contains("←") || line.contains("→"))) else { rest.append(line); continue }
            var label = "", mark: Character?
            func flush() {
                let t = label.trimmingCharacters(in: .whitespaces)
                if let m = mark, !t.isEmpty, t.lowercased() != "submit" { steps.append(.init(label: t, done: m == "☒" || m == "✔" || m == "■" || m == "✓")) }
                label = ""
            }
            for c in line where c != "←" && c != "→" {
                if marks.contains(c) { flush(); mark = c } else { label.append(c) }
            }
            flush()
        }
        return (steps, rest.isEmpty ? nil : rest.joined(separator: "\n"))
    }

    /// The dialog at the bottom of the screen, or nil when there is none (plain options or none at all).
    static func dialog(_ screen: String) -> Dialog? {
        let lines = screen.components(separatedBy: "\n")
        // Numbered rows: (line index, number, label, indent of the label).
        var rows: [(i: Int, n: Int, label: String, indent: Int)] = []
        for (i, raw) in lines.enumerated() {
            var t = Substring(raw)
            let lead = t.prefix { $0 == " " }.count
            t = t.dropFirst(lead)
            var indent = lead
            if t.hasPrefix("❯") || t.hasPrefix(">") {
                t = t.dropFirst()
                let sp = t.prefix { $0 == " " }.count
                t = t.dropFirst(sp)
                indent += 1 + sp
            }
            guard let dot = t.firstIndex(of: "."), let n = Int(t[..<dot]), (1...9).contains(n) else { continue }
            let after = t[t.index(after: dot)...]
            guard after.hasPrefix(" ") else { continue }
            let label = after.trimmingCharacters(in: .whitespaces)
            guard !label.isEmpty else { continue }
            rows.append((i, n, label, indent + t.distance(from: t.startIndex, to: dot) + 2))
        }
        // The last run 1, 2, 3… is the live dialog.
        guard let start = rows.lastIndex(where: { $0.n == 1 }) else { return nil }
        var block = [rows[start]]
        for r in rows[(start + 1)...] where r.n == block.last!.n + 1 { block.append(r) }
        guard block.count >= 2 else { return nil }

        // Claude Code draws "Chat about this" last and the free-text field right above it ("Type something." until
        // something is typed): a choice of the agent's only named like either stays a choice (#38023).
        let last = block.count - 1
        let chat = block[last].label.lowercased() == "chat about this"
        let fieldAt = chat ? last - 1 : last
        var options: [Dialog.Option] = []
        for (k, r) in block.enumerated() {
            let end = k + 1 < block.count ? block[k + 1].i : min(lines.count, r.i + 6)
            var detail: [String] = []
            for line in lines[(r.i + 1)..<end] {
                let lead = line.prefix { $0 == " " }.count
                let t = line.trimmingCharacters(in: .whitespaces)
                if t.isEmpty || isRule(t) || lead < r.indent - 1 { if !detail.isEmpty { break } else { continue } }
                detail.append(t)
            }
            let lower = r.label.lowercased()
            let kind: Dialog.Kind = k == last && chat ? .chat
                : k == fieldAt && (lower == "type something" || lower == "type something.") ? .typeSomething : .plain
            options.append(Dialog.Option(key: String(r.n), label: r.label, detail: detail.isEmpty ? nil : joinWrapped(detail), kind: kind))
        }

        // Above the options, up to the rule that opens the dialog.
        let first = block[0].i
        var top = 0
        for i in stride(from: first - 1, through: 0, by: -1) where isRule(lines[i]) { top = i + 1; break }
        var header: String?
        var quoted: [String] = []
        var plain: [String] = []
        for line in lines[top..<first] {
            let t = line.trimmingCharacters(in: .whitespaces)
            if t.isEmpty { continue }
            if let c = t.first, "☐□☒✔◻■".contains(c) {
                header = t.dropFirst().trimmingCharacters(in: .whitespaces)
            } else if t.hasPrefix("│") || t.hasPrefix("|") {
                quoted.append(t.dropFirst().trimmingCharacters(in: .whitespaces))
            } else {
                plain.append(t)
            }
        }
        let question: String
        var detail: String?
        if !quoted.isEmpty {
            question = joinWrapped(quoted)
            if !plain.isEmpty { detail = plain.joined(separator: "\n") }
        } else if let last = plain.last {
            question = last
            if plain.count > 1 { detail = plain.dropLast().joined(separator: "\n") }
        } else {
            question = header ?? ""
            if header != nil { header = nil }
        }
        return Dialog(header: header, question: question, detail: detail, options: options)
    }

    /// Rows the terminal wrapped, back into one text: no space where a row ended inside CJK text.
    static func joinWrapped(_ rows: [String]) -> String {
        var out = ""
        for r in rows {
            if let last = out.last, let next = r.first, !(last.isCJK || next.isCJK) { out += " " }
            out += r
        }
        return out
    }

    /// Numbered options on a TUI dialog ("❯ 1. Yes", "2. No") → (number, label).
    static func options(_ screen: String) -> [(key: String, label: String, selected: Bool)] {
        var out: [(String, String, Bool)] = []
        for raw in screen.components(separatedBy: "\n") {
            var t = raw.trimmingCharacters(in: .whitespaces)
            var selected = false
            if t.hasPrefix("❯") { selected = true; t = String(t.dropFirst()).trimmingCharacters(in: .whitespaces) }
            guard let dot = t.firstIndex(of: "."), let n = Int(t[..<dot]), n >= 1, n <= 9 else { continue }
            let label = t[t.index(after: dot)...].trimmingCharacters(in: .whitespaces)
            guard !label.isEmpty else { continue }
            out.append((String(n), label, selected))
        }
        // Keep only the trailing contiguous 1…N block (the active dialog).
        if let lastOne = out.lastIndex(where: { $0.0 == "1" }) { out = Array(out[lastOne...]) }
        return out
    }
}
