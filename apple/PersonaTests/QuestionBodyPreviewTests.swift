import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor
struct QuestionBodyPreviewTests {
    @Test func onlyExplicitMarkdownChangesHowTheBodyRenders() throws {
        let text = "**A short draft**"
        let plain = try snapshot(text, format: nil)
        #expect(try snapshot(text, format: "plain") == plain)
        #expect(try snapshot(text, format: "MARKDOWN") == plain)
        #expect(try snapshot(text, format: "future") == plain)
        let markdown = try snapshot(text, format: "markdown")
        #expect(try snapshot(text, format: " \n markdown \t") == markdown)
        #expect(markdown != plain)
    }

    @Test func specialFencesRenderAsLiteralCode() throws {
        let card = #"{"sections":[{"items":[{"type":"metric","label":"Seats","value":"2"},{"type":"button","title":"Open","action":{"id":"open"}}]}]}"#
        try #require(AssistantCardBlock.parse(language: "persona-view", card) != nil)
        for (language, content) in [("persona-view", card), ("mermaid", "graph TD\nA --> B"), ("math", "x^2")] {
            let code = try snapshot("```text\n\(content)\n```", format: "markdown")
            #expect(try snapshot("```\(language)\n\(content)\n```", format: "markdown") == code)
        }
    }

    @Test func onlyWebLinksWithHostsAndWithoutCredentialsCanOpen() throws {
        for address in ["https://example.com/draft", "http://example.com/draft"] {
            let url = try #require(URL(string: address))
            #expect(InteractionMarkdown.isSafeDisplayLink(url))
        }
        for address in ["javascript:alert(1)", "file:///draft", "persona://open/draft", "/draft",
                        "https:/draft", "https://writer:secret@example.com/draft"] {
            let url = try #require(URL(string: address))
            #expect(!InteractionMarkdown.isSafeDisplayLink(url))
        }
    }

    @Test func emptyBodiesLeaveNoContentAndLongBodiesToggleInPlace() {
        #expect(QuestionBodyPreview(text: nil, format: nil).text == nil)
        #expect(QuestionBodyPreview(text: " \n\t", format: "markdown").text == nil)
        let sample = "A first line.\nA second line."
        #expect(QuestionBodyPreview(text: sample, format: nil).text == sample)

        var disclosure = QuestionBodyPreview.Disclosure()
        disclosure.contentHeight = Theme.Size.quoteFold
        disclosure.toggle()
        #expect(!disclosure.canExpand)
        #expect(!disclosure.isExpanded)
        #expect(disclosure.heightLimit == Theme.Size.quoteFold)

        disclosure.contentHeight = Theme.Size.quoteFold + Theme.Space.s
        #expect(disclosure.canExpand)
        #expect(disclosure.isClipped)
        disclosure.toggle()
        #expect(disclosure.isExpanded)
        #expect(!disclosure.isClipped)
        #expect(disclosure.heightLimit == nil)
        disclosure.toggle()
        #expect(!disclosure.isExpanded)
        #expect(disclosure.heightLimit == Theme.Size.quoteFold)
    }

    @Test(arguments: ["plain", "markdown"])
    func longBodiesRenderInTheCollapsedHeight(format: String) throws {
        let text = Array(repeating: "A line of the weekend draft.", count: 32).joined(separator: "\n\n")
        let image = try rendered(text, format: format)
        #expect(image.size.height >= Theme.Size.quoteFold - 1)
        #expect(image.size.height <= Theme.Size.quoteFold + Theme.Size.tapTarget + Theme.Space.xs + 1)
    }

    private func snapshot(_ text: String, format: String?) throws -> Data {
        let image = try rendered(text, format: format)
        return try #require(image.pngData())
    }

    private func rendered(_ text: String, format: String?) throws -> UIImage {
        let renderer = ImageRenderer(content: QuestionBodyPreview(text: text, format: format)
            .frame(width: 320)
            .environment(\.dynamicTypeSize, .large)
            .environment(\.colorScheme, .light))
        return try #require(renderer.uiImage)
    }
}
