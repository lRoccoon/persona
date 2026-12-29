import Foundation
import PersonaWire
import Testing
@testable import Persona

@Suite("Models and Tasks decoding compatibility")
struct ModelsTasksDecodingRegressionTests {
    @Test("MachineDesktop, MachineComputer, and MachineBrowser tolerate missing and malformed fields and round-trip")
    func machineCapabilityStructsRoundTrip() throws {
        let desktop = try JSON.decoder.decode(
            MachineDesktop.self,
            from: Data(#"{"vnc":"bad","port":"bad","security_types":"bad","screen_video":123}"#.utf8)
        )
        #expect(desktop == MachineDesktop())
        #expect(desktop.vnc == false)
        #expect(desktop.securityTypes == [])
        #expect(desktop.vncPort == 5900)

        let fullDesktop = MachineDesktop(vnc: true, port: 5901, version: "RFB 003.008", securityTypes: [1, 2])
        let decodedDesktop = try JSON.decoder.decode(MachineDesktop.self, from: JSON.encoder.encode(fullDesktop))
        #expect(decodedDesktop == fullDesktop)

        let computer = try JSON.decoder.decode(
            MachineComputer.self,
            from: Data(#"{"enabled":true,"displays":"bad","screen_video":"bad","screen_input":99,"phone_screen":false,"screen_x264":"yes"}"#.utf8)
        )
        #expect(computer.enabled == true)
        #expect(computer.installed == false)
        #expect(computer.screenX264 == false)
        #expect(computer.displays.isEmpty)
        #expect(computer.screenVideo == nil)
        #expect(computer.screenInput == nil)
        #expect(computer.phoneScreen == nil)

        let browser = try JSON.decoder.decode(
            MachineBrowser.self,
            from: Data(#"{"enabled":true,"set_up":true,"displays":"bad","job":123}"#.utf8)
        )
        #expect(browser.enabled == true)
        #expect(browser.setUp == true)
        #expect(browser.imported == false)
        #expect(browser.displays.isEmpty)
        #expect(browser.job == nil)
    }

    @Test("Launcher, SessionCapabilities, WorkState, CompactionRun, and Question preserve tolerant decoding and encoding")
    func coreModelsSynthesizedCodableCompatibility() throws {
        let launcher = try JSON.decoder.decode(
            Launcher.self,
            from: Data(#"{"name":"claude","display_name":123,"agent_type":["bad"],"health":"bad","permission_modes":42,"driver":"bad"}"#.utf8)
        )
        #expect(launcher.name == "claude")
        #expect(launcher.displayName == nil)
        #expect(launcher.agentType == nil)
        #expect(launcher.health == nil)
        #expect(launcher.permissionModes == nil)
        #expect(launcher.driver == nil)

        let caps = try JSON.decoder.decode(
            SessionCapabilities.self,
            from: Data(#"{"read":true,"answer_questions":"yes","claude_takeover":"bad","permission_modes":99,"queue_edit":"bad"}"#.utf8)
        )
        #expect(caps.read == true)
        #expect(caps.send == false)
        #expect(caps.answerQuestions == false)
        #expect(caps.claudeTakeover == nil)
        #expect(caps.permissionModes == nil)
        #expect(caps.queueEdit == nil)
        #expect(SessionCapabilities.history.read == true)
        #expect(SessionCapabilities.history.modes == false)

        let work = try JSON.decoder.decode(
            WorkState.self,
            from: Data(#"{"phase":"working","deferred":"bad","artifacts":"bad","closeout":123}"#.utf8)
        )
        #expect(work.phase == "working")
        #expect(work.deferred == nil)
        #expect(work.artifacts == nil)
        #expect(work.closeout == nil)

        let compaction = try JSON.strictDecoder.decode(
            CompactionRun.self,
            from: Data(#"{"state":"running","started_at":123,"finished_at":"not-a-date"}"#.utf8)
        )
        #expect(compaction.state == .running)
        #expect(compaction.startedAt == nil)
        #expect(compaction.finishedAt == nil)

        let question = try JSON.decoder.decode(
            Question.self,
            from: Data(#"{"question":"Proceed?","multi_select":"bad","options":"bad"}"#.utf8)
        )
        #expect(question.question == "Proceed?")
        #expect(question.multiSelect == false)
        #expect(question.options.isEmpty)
        let roundTrippedQuestion = try JSON.decoder.decode(Question.self, from: JSON.encoder.encode(question))
        #expect(roundTrippedQuestion == question)
    }

    @Test("Closed enums in Models and Tasks degrade unrecognized values to unknown")
    func closedEnumsFallbackToUnknown() throws {
        #expect(try JSON.decoder.decode(SessionStatus.self, from: Data(#""future_status""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(AgentArchiveSource.Kind.self, from: Data(#""future_kind""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(AgentArchiveSource.Action.self, from: Data(#""future_action""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(AgentState.self, from: Data(#""future_state""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(ItemKind.self, from: Data(#""future_item""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(DesktopDevice.Kind.self, from: Data(#""future_desktop""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(TaskPlan.State.self, from: Data(#""future_plan_state""#.utf8)) == .unknown)
        #expect(try JSON.decoder.decode(FeedItem.Kind.self, from: Data(#""future_feed_kind""#.utf8)) == .unknown)
    }

    @Test("Tasks wire structs tolerate missing/malformed fields and round-trip cleanly")
    func tasksStructsTolerantDecodingAndRoundTrip() throws {
        let prereq = try JSON.decoder.decode(
            TodoPrerequisite.self,
            from: Data(#"{"todo_id":"t-1","done":"bad"}"#.utf8)
        )
        #expect(prereq == TodoPrerequisite(todoID: "t-1", title: nil, done: false))
        #expect(try JSON.decoder.decode(TodoPrerequisite.self, from: JSON.encoder.encode(prereq)) == prereq)

        let goal = try JSON.decoder.decode(
            TodoGoalReview.self,
            from: Data(#"{"text":123,"checked":"bad","met":1,"evidence":[],"artifacts":"bad"}"#.utf8)
        )
        #expect(goal == TodoGoalReview(text: ""))

        let check = try JSON.strictDecoder.decode(
            TodoCheck.self,
            from: Data(#"{"verdict":99,"reason":false,"at":123}"#.utf8)
        )
        #expect(check == TodoCheck(verdict: ""))

        let orphaned = try JSON.strictDecoder.decode(
            TodoOrphaned.self,
            from: Data(#"{"reason":42,"since":[]}"#.utf8)
        )
        #expect(orphaned == TodoOrphaned())

        let delivery = try JSON.strictDecoder.decode(
            TodoDelivery.self,
            from: Data(#"{"state":true,"gate":1,"unblock":2,"at":{}}"#.utf8)
        )
        #expect(delivery == TodoDelivery(state: ""))

        let omittedTasks = (
            try JSON.decoder.decode(TodoCheck.self, from: Data("{}".utf8)),
            try JSON.decoder.decode(TodoOrphaned.self, from: Data("{}".utf8)),
            try JSON.decoder.decode(TodoDelivery.self, from: Data("{}".utf8))
        )
        #expect(omittedTasks.0 == TodoCheck(verdict: ""))
        #expect(omittedTasks.1 == TodoOrphaned())
        #expect(omittedTasks.2 == TodoDelivery(state: ""))

        let todo = try JSON.decoder.decode(
            TodoItem.self,
            from: Data(#"{"id":"todo-1","title":"Ship","project":"","part_of":"","direction_id":"","effective_direction_id":"","stage_done":"bad","supervision":"bad","check":"bad","delivery":"bad","orphaned":123}"#.utf8)
        )
        #expect(todo.id == "todo-1")
        #expect(todo.project == nil)
        #expect(todo.partOf == nil)
        #expect(todo.directionID == nil)
        #expect(todo.effectiveDirectionID == nil)
        #expect(todo.stageDone == false)
        #expect(todo.supervision == nil)
        #expect(todo.check == nil)
        #expect(todo.delivery == nil)
        #expect(todo.orphaned == nil)

        let planTask = try JSON.decoder.decode(
            PlanTask.self,
            from: Data(#"{"title":"T","prompt":"P","machine":"m","cwd":"/w","schedule":"","queue":"bad","brief":123,"role_pipeline":true}"#.utf8)
        )
        #expect(planTask.schedule == nil)
        #expect(planTask.queue == nil)
        #expect(planTask.brief == nil)
        #expect(planTask.rolePipeline == nil)
    }

    @Test("Session, Fold, TriageSwitches, Delegate, and ToolOutcome preserve tolerant decoding")
    func complexModelsTolerantDecoding() throws {
        let session = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"session_id":"s1","pending_permission_mode":"   ","bypass_available":"bad","ultracode_pending":1,"awaits_reply":"no","children":"bad","model_pick":42,"checklist":"bad"}"#.utf8)
        )
        #expect(session.sessionID == "s1")
        #expect(session.pendingPermissionMode == nil)
        #expect(session.bypassAvailable == false)
        #expect(session.ultracodePending == false)
        #expect(session.awaitsReply == false)
        #expect(session.children == nil)
        #expect(session.modelPick == nil)
        #expect(session.checklist == nil)

        let triage = try JSON.decoder.decode(
            TriageSwitches.self,
            from: Data(#"{"reply_reminder":"bad","reply_reminder_minutes":"bad","closeout":1,"closeout_ask":"no"}"#.utf8)
        )
        #expect(triage.replyReminder == true)
        #expect(triage.replyReminderMinutes == nil)
        #expect(triage.closeout == nil)
        #expect(triage.closeoutAsk == nil)

        let delegate = try JSON.decoder.decode(Delegate.self, from: Data(#""not-an-object""#.utf8))
        #expect(delegate == Delegate())

        let outcome = try JSON.decoder.decode(ToolOutcome.self, from: Data(#"{"status":123,"exit_code":"bad","tail":[]}"#.utf8))
        #expect(outcome == ToolOutcome())
    }
}
