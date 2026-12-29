import Foundation

/// Where an exchange opens without a message, for placing the feed's cards (`docs/protocol/protocol.md`, "Exchanges").
/// Only `ChatLines.mergeFeed` reads the marks: a turn stays one block and its rows do not change.
extension ChatLines {
    /// What a notice says about a compaction. `.inside`: nothing that ends the exchange by itself.
    enum CompactionNotice { case inside, ended }

    static func compactionNotice(_ row: ChatRow) -> CompactionNotice? {
        guard case .notice(let item) = row, item.wake != true, item.task == nil else { return nil }
        let words = item.text ?? ""
        if words == "压缩上下文" || words.hasPrefix("Compacted while idle") { return .ended } // i18n-ignore: the hub's text for /compact
        if let compact = item.compact { return ["manual", "idle"].contains(compact.trigger) ? .ended : .inside }
        return words.hasPrefix("Compacted") ? .inside : nil
    }

    /// What a row did, for the exchange it is in. A call's result or picture is no work of its own wherever it lands: a
    /// row that holds nothing else (a plan's result without its call) opens no exchange.
    private static func work(_ row: ChatRow) -> Item? {
        row.items.first { $0.wake == true || !($0.kind == .toolResult || ($0.kind == .image && $0.toolUseID != nil)) }
    }

    /// The turn's rows as they came. A refusal is drawn under the work, also when it was there first.
    private static func rowsAsTheyCame(_ turn: Turn) -> [ChatRow] {
        var rows = turn.ordered
        for row in turn.trailing {
            let seq = row.items.first?.seq ?? 0
            rows.insert(row, at: rows.firstIndex { seq > 0 && ($0.items.first?.seq ?? 0) > seq } ?? rows.endIndex)
        }
        return rows
    }

    /// Marks the rows of every exchange in `turn` that no message opened: the work of a wake, also of one the owner's
    /// unanswered turn took in, and the first work after a recap, a model switch or a compaction that ended the work
    /// above it, be it only an error or a refusal. One row can hold both sides of such a start, as an open turn folds its
    /// steps into one. The exchange then opens at the first row that begins at or after it, and the rows below stay in it.
    static func markExchanges(_ turn: Turn, woke: Item?, in lines: inout [ChatLine], from start: Int) {
        var openings: [(row: Int, opening: ChatLine.ExchangeOpening?)] = []
        func open(_ row: Int, _ item: Item, at time: Date?) {
            openings.append((row, .init(itemID: item.id, seq: item.effectiveCausalSeq, at: time, wake: item.wake == true)))
        }
        if let woke { open(0, woke, at: woke.ts ?? turn.startedAt) }
        // Whatever stands before a turn that neither a message nor a wake opened has ended.
        var working = woke != nil, ended = !working
        let arrivals = rowsAsTheyCame(turn)
        for (index, row) in arrivals.enumerated() {
            let compaction = compactionNotice(row)
            if row.isUserInput {
                // Its own row says when it opened.
                if !openings.isEmpty { openings.append((index, nil)) }
                (ended, working) = (false, true)
            } else if let item = work(row) {
                if item.wake == true || (ended && compaction == nil) {
                    open(index, item, at: item.ts ?? row.firstTS ?? turn.startedAt)
                    ended = false
                }
                if compaction == nil { working = true }
            }
            if compaction == .ended || (compaction != nil && !working) { (ended, working) = (true, false) }
        }
        guard !openings.isEmpty else { return }
        var places: [String: Int] = [:]
        for (index, row) in arrivals.enumerated() {
            for item in row.items where places[item.id] == nil { places[item.id] = index }
        }
        var current = woke == nil ? -1 : 0
        for index in start..<lines.count {
            if let row = lineItems(lines[index]).compactMap({ places[$0.id] }).min() {
                while current + 1 < openings.count, openings[current + 1].row <= row { current += 1 }
            }
            if current >= 0 { lines[index].exchangeOpening = openings[current].opening }
        }
    }

    /// Keeps the marks of `original` on the same rows in another order. A row moved below a later exchange is in it.
    static func keepExchanges(of original: ArraySlice<ChatLine>, in lines: inout [ChatLine]) {
        var openings: [ChatLine.ExchangeOpening?] = []
        for line in original where openings.last != line.exchangeOpening { openings.append(line.exchangeOpening) }
        guard openings != [nil] else { return }
        var reached = 0
        for index in lines.indices {
            if let own = openings.lastIndex(of: lines[index].exchangeOpening) { reached = max(reached, own) }
            if openings.indices.contains(reached) { lines[index].exchangeOpening = openings[reached] }
        }
    }
}
