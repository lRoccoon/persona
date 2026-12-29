import SwiftUI
import PersonaWire

nonisolated extension ChatPlan {
    /// Use result order for the exchange's card: several plan calls can start together and answer in a different order.
    /// A folded result can supersede a loaded call. Its actual row is available after opening the fold.
    static func card(in work: [WorkItem]) -> ChatPlan? {
        var newest: (position: (Int, Int), source: (callID: String, snapshot: PlanSnapshot)?)?
        var legacy: (position: (Int, Int), pending: Bool, plan: ChatPlan)?
        for item in work.reversed() {
            switch item {
            case .step(.call(let call)):
                if let result = call.result, let snapshot = result.planSnapshot {
                    let position = (result.seq, result.part)
                    if newest.map({ $0.position < position }) ?? true {
                        newest = (position, (call.id, snapshot))
                    }
                } else if ToolPresentation.baseName(call.name) == "TodoWrite", !call.isError,
                          let plan = legacyWrite(call.use, result: call.result) {
                    let event = call.result ?? call.use
                    let position = (event.seq, event.part)
                    if legacy.map({ $0.position < position }) ?? true { legacy = (position, call.result == nil, plan) }
                }
            case .step(.planResult(let item)):
                let position = (item.seq, item.part)
                if newest.map({ $0.position < position }) ?? true { newest = (position, nil) }
            case .step(.folded(let item)):
                if let fold = item.fold, fold.planSnapshot != nil {
                    let position = (fold.throughSeq, Item.part(of: fold.throughID))
                    if newest.map({ $0.position < position }) ?? true { newest = (position, nil) }
                }
            default: break
            }
        }
        guard let newest else { return legacy?.plan }
        if let legacy, legacy.pending, newest.position < legacy.position {
            return legacy.plan
        }
        guard let source = newest.source else { return nil }
        let plan = ChatPlan(callID: source.callID, snapshot: source.snapshot)
        return plan.isDisplayable ? plan : nil
    }
}

extension EnvironmentValues {
    /// Opens the chat's plan sheet (`PlanSheet`); nil where there is none (a plan's line then lists it in place).
    @Entry var openPlan: ((ChatPlan) -> Void)? = nil
}

private extension ChatPlan {
    // Keep ticks distinct on long plans. A partial snapshot may omit completed steps.
    var segmentCount: Int { min(total, 10) }

    func segmentColor(at index: Int) -> Color {
        if total == segmentCount, todos.count == total {
            switch todos[index].status {
            case "completed": return Theme.positive
            case "in_progress": return Theme.busy
            default: return Theme.Fill.well
            }
        }
        let fraction = Double(done) / Double(total)
        return Double(index + 1) / Double(segmentCount) <= fraction ? Theme.positive : Theme.Fill.well
    }
}

/// The chat's newest plan, whole: each step with its state, following the plan as the agent updates it.
struct PlanSheet: View {
    @Environment(\.dismiss) private var dismiss
    var plan: ChatPlan?

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    if let plan {
                        HStack(spacing: Theme.Space.m) {
                            Text("\(plan.done) of \(plan.total) steps done")
                                .font(Theme.Font.secondary.monospacedDigit())
                                .foregroundStyle(.secondary)
                            Spacer(minLength: Theme.Space.flush)
                            HStack(spacing: Theme.Space.xxs) {
                                ForEach(0..<plan.segmentCount, id: \.self) { index in
                                    Capsule().fill(plan.segmentColor(at: index))
                                }
                            }
                            .frame(width: Theme.Size.box80, height: Theme.Size.bar)
                            .accessibilityHidden(true)
                        }
                        TodoList(todos: plan.todos.map { t in
                            .object(["content": .string(t.content), "status": .string(t.status),
                                     "activeForm": t.activeForm.map(JSONValue.string) ?? .null])
                        })
                    } else {
                        Text("No plan yet [Plan Sheet]").font(Theme.Font.secondary).foregroundStyle(.secondary)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Theme.Space.l)
            }
            .background(Theme.pageBackground)
            .navigationTitle(String(localized: "Plan [Plan Sheet]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose { dismiss() } }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        .accessibilityIdentifier("chat.plan-sheet")
    }
}

/// Above the composer while the newest plan's line is out of view: a ring of how far along it is (a check once every
/// step is done) and which step of how many. Tap: the plan sheet.
struct PlanPill: View {
    var plan: ChatPlan
    var open: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            open()
        } label: {
            HStack(spacing: Theme.Space.s) {
                if plan.allDone {
                    ThemedIcon(Theme.Icon.done).font(Theme.Font.labelStrong).foregroundStyle(Theme.positive)
                } else {
                    ZStack {
                        Circle().stroke(Theme.Fill.well, lineWidth: Theme.Size.rule)
                        Circle().trim(from: 0, to: CGFloat(plan.done) / CGFloat(max(plan.total, 1)))
                            .stroke(Theme.positive, style: StrokeStyle(lineWidth: Theme.Size.rule, lineCap: .round))
                            .rotationEffect(.degrees(-90))
                    }
                    .scaledFrame(width: Theme.Size.dot * 2, height: Theme.Size.dot * 2)
                }
                Text(PlanProgress.text(plan)).font(Theme.Font.labelStrong.monospacedDigit()).lineLimit(1).fixedSize()
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .surface(interactive: true, in: .capsule)
        .accessibilityIdentifier("chat.plan-pill")
        .accessibilityHint(String(localized: "Shows the plan [Plan Sheet]"))
    }
}
