import Foundation
import Testing
@testable import PersonaWire

struct SessionInfoTests {
    @Test func sharedContract() throws {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<6 { root.deleteLastPathComponent() }
        let data = try Data(contentsOf: root.appendingPathComponent("spec/fixtures/session-info/cases.json"))
        let cases = try JSONDecoder().decode(JSONValue.self, from: data)
        let details = try #require(cases["detail"]?.array)
        let errors = try #require(cases["errors"]?.array)
        #expect(!details.isEmpty && !errors.isEmpty)
        for test in details {
            let result = SessionInfoResolution.detail(
                try #require(test["body"]), machine: try #require(test["machine_id"]?.string),
                session: try #require(test["session_id"]?.string), lookup: test["lookup"] == .bool(true))
            #expect(result.rawValue == test["expected"]?.string, "\(test["name"]!)")
        }
        for test in errors {
            guard case .number(let status) = test["status"] else { Issue.record("Missing status"); continue }
            let data = Data(try #require(test["body"]?.string).utf8)
            let body = try? JSONDecoder().decode(JSONValue.self, from: data)
            let result = SessionInfoResolution.failure(status: Int(status), body: body)
            #expect(result.rawValue == test["expected"]?.string, "\(test["name"]!)")
        }
    }

    @Test func onlyConfirmedMissesPermitPrefixSearch() {
        for code: JSONValue in [.null, .number(0), .bool(false), .string(""), .string("not_found ")] {
            #expect(SessionInfoResolution.failure(status: 404, body: .object(["code": code])) == .error)
        }
        #expect(SessionInfoResolution.failure(status: 404, body: .array([])) == .error)
        #expect(SessionInfoResolution.failure(status: 404, body: .object([:])) == .notFound)
    }
}
