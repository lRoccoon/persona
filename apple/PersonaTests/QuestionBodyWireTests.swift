import Foundation
import Testing
@testable import Persona

@MainActor
struct QuestionBodyWireTests {
    @Test func questionBodyRoundTripsWithWireKeys() throws {
        let json = #"{"question":"Send the draft?","body":"**Draft**\n\nHello!","body_format":" markdown\n"}"#
        let question = try JSONDecoder().decode(Question.self, from: Data(json.utf8))
        let encoded = try JSONEncoder().encode(question)
        let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])

        #expect(question.question == "Send the draft?")
        #expect(question.body == "**Draft**\n\nHello!")
        #expect(question.bodyFormat == " markdown\n")
        #expect(question.id == "Send the draft?")
        #expect(object["body"] as? String == question.body)
        #expect(object["body_format"] as? String == question.bodyFormat)
        #expect(object["bodyFormat"] == nil)
        #expect(try JSONDecoder().decode(Question.self, from: encoded) == question)
    }

    @Test(arguments: [#"{"question":"Continue?"}"#, #"{"question":"Continue?","body":null,"body_format":null}"#])
    func legacyQuestionKeepsOptionalFieldsAndDefaults(_ json: String) throws {
        let question = try JSONDecoder().decode(Question.self, from: Data(json.utf8))
        let encoded = try JSONEncoder().encode(question)
        let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])

        #expect(question.body == nil)
        #expect(question.bodyFormat == nil)
        #expect(!question.multiSelect)
        #expect(question.options.isEmpty)
        #expect(object["body"] == nil)
        #expect(object["body_format"] == nil)
    }

    @Test func questionBodyLeavesFormAndHistoryAnswersKeyedByHeadline() throws {
        let json = #"""
        {"id":"question","machine_id":"computer","session_id":"chat","kind":"question","questions":[
            {"question":"Send the draft?","body":"**Release notes**","body_format":"markdown","options":[{"label":"Send"}]},
            {"question":"When should it go out?","body":"**Release notes**","body_format":"plain"}
        ]}
        """#
        let interaction = try JSONDecoder().decode(Interaction.self, from: Data(json.utf8))
        let questions = try #require(interaction.questions)
        let answers = BUIQuestionForm.answers(.init(picks: [0: [0]], custom: [1: "Tomorrow"]), questions)
        let encoded = try JSONEncoder().encode(Resolution(answers: answers))
        let resolution = try JSONDecoder().decode(Resolution.self, from: encoded)

        #expect(interaction.hasQuestionBody)
        #expect(resolution.answers == ["Send the draft?": "Send", "When should it go out?": "Tomorrow"])
        #expect(Answered.answerLines(interaction, resolution) == [
            AnswerLine(label: "Send the draft?", answer: "Send"),
            AnswerLine(label: "When should it go out?", answer: "Tomorrow"),
        ])
    }

    @Test(arguments: [nil, "", " \n\t"] as [String?])
    func missingOrBlankBodyNeedsNoPreview(_ body: String?) {
        let question = Question(question: "Continue?", header: nil, multiSelect: false, options: [], body: body, bodyFormat: "markdown")
        let interaction = Interaction(id: "question", machineID: "computer", sessionID: "chat", kind: .question, questions: [question])

        #expect(!interaction.hasQuestionBody)
    }

    @Test func toolHistoryPreservesTheBodyAndLooksUpAnswersByHeadline() {
        let questions = AskUserAnswers.questions(.object(["questions": .array([
            .object([
                "question": .string("Send the draft?"),
                "body": .string("**Weekend itinerary**"),
                "body_format": .string("markdown"),
                "options": .array([.object(["label": .string("Send")])]),
            ]),
        ])]))
        #expect(questions.first?.body == "**Weekend itinerary**")
        #expect(questions.first?.bodyFormat == "markdown")
        let answers = AskUserAnswers.parse("The user answered:\n- Send the draft? → Send", questions: questions)
        #expect(answers == ["Send the draft?": "Send"])
    }

    @Test func watchSummaryRetainsTheBodyThatRequiresReview() throws {
        let headlineOnly = Question(question: "Continue?", header: nil, multiSelect: false, options: [])
        let withBody = Question(question: "Send the draft?", header: nil, multiSelect: false, options: [], body: "Read the draft first.")
        let interaction = Interaction(id: "question", machineID: "computer", sessionID: "chat", kind: .question,
                                      questions: [headlineOnly, withBody])
        let phoneSummary = WatchSummary(sessions: [], interactions: [interaction], machines: [])
        let bytes = try JSONEncoder().encode(phoneSummary)
        let watchSummary = try JSONDecoder().decode(WatchSummary.self, from: bytes)
        let watchInteraction = try #require(watchSummary.interactions.first)

        #expect(watchInteraction.questions == [headlineOnly, withBody])
        #expect(watchInteraction.hasQuestionBody)
    }
}
