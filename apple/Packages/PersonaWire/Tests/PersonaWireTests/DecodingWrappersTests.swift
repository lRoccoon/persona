import Foundation
import Testing
@testable import PersonaWire

@Suite("PersonaWire DecodingWrappers")
struct DecodingWrappersTests {
    private struct Payload: Codable, Equatable, Hashable, Sendable {
        @LossyOptional var count: Int? = nil
        @LossyOptional var label: String? = nil
        @DefaultFalse var enabled: Bool = false
        @DefaultEmpty var title: String = ""
        @DefaultEmpty var tags: [String] = []
        @DefaultEmpty var metadata: [String: String] = [:]
        @DefaultEmpty var uniqueFlags: Set<String> = []
        @NonEmptyString var note: String? = nil
    }

    private enum ClosedRawEnum: String, Codable, UnknownFallbackEnum {
        case active
        case paused
        case unknown

        static func unknownFallback(_ rawValue: String) -> Self { .unknown }
    }

    private enum ClosedPayloadEnum: UnknownFallbackCodableEnum {
        case alpha
        case beta
        case unknown(String)

        init?(knownWireValue: String) {
            switch knownWireValue {
            case "alpha": self = .alpha
            case "beta": self = .beta
            default: return nil
            }
        }

        static func unknownFallback(_ rawValue: String) -> Self { .unknown(rawValue) }

        var rawValue: String {
            switch self {
            case .alpha: "alpha"
            case .beta: "beta"
            case .unknown(let raw): raw
            }
        }
    }

    private struct EnumHolder: Codable, Equatable, Hashable, Sendable {
        var raw: ClosedRawEnum
        var payload: ClosedPayloadEnum
        @LossyOptional var optionalPayload: ClosedPayloadEnum?
    }

    private struct ExplicitIfPresentProbe: Decodable, Equatable {
        let lossy: LossyOptional<Int>?
        let flag: DefaultFalse?
        let items: DefaultEmpty<[String]>?
        let note: NonEmptyString?

        enum CodingKeys: String, CodingKey { case lossy, flag, items, note }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            lossy = try c.decodeIfPresent(LossyOptional<Int>.self, forKey: .lossy)
            flag = try c.decodeIfPresent(DefaultFalse.self, forKey: .flag)
            items = try c.decodeIfPresent(DefaultEmpty<[String]>.self, forKey: .items)
            note = try c.decodeIfPresent(NonEmptyString.self, forKey: .note)
        }
    }

    @Test("Missing keys never throw keyNotFound and fall back to defaults")
    func missingKeysUseDefaults() throws {
        let decoded = try JSON.decoder.decode(Payload.self, from: Data("{}".utf8))
        #expect(decoded.count == nil)
        #expect(decoded.label == nil)
        #expect(decoded.enabled == false)
        #expect(decoded.title == "")
        #expect(decoded.tags == [])
        #expect(decoded.metadata == [:])
        #expect(decoded.uniqueFlags == [])
        #expect(decoded.note == nil)
    }

    @Test("Explicit nulls fall back to nil or empty defaults")
    func explicitNullsUseDefaults() throws {
        let json = """
        {
          "count": null,
          "label": null,
          "enabled": null,
          "title": null,
          "tags": null,
          "metadata": null,
          "uniqueFlags": null,
          "note": null
        }
        """
        let decoded = try JSON.decoder.decode(Payload.self, from: Data(json.utf8))
        #expect(decoded == Payload())
    }

    @Test("Type mismatches are swallowed gracefully instead of throwing")
    func typeMismatchesFallbackGracefully() throws {
        let json = """
        {
          "count": "not-an-int",
          "label": 42,
          "enabled": "true",
          "title": 999,
          "tags": {"not": "array"},
          "metadata": ["not", "dict"],
          "uniqueFlags": 123,
          "note": ["not", "string"]
        }
        """
        let decoded = try JSON.decoder.decode(Payload.self, from: Data(json.utf8))
        #expect(decoded == Payload())
    }

    @Test("NonEmptyString trims surrounding whitespace and collapses blank strings to nil")
    func nonEmptyStringNormalization() throws {
        let blank = try JSON.decoder.decode(Payload.self, from: Data(#"{"note":"   \n\t  "}"#.utf8))
        #expect(blank.note == nil)

        let empty = try JSON.decoder.decode(Payload.self, from: Data(#"{"note":""}"#.utf8))
        #expect(empty.note == nil)

        let trimmed = try JSON.decoder.decode(Payload.self, from: Data(#"{"note":"  hello world \n"}"#.utf8))
        #expect(trimmed.note == "hello world")

        var wrapper = NonEmptyString(wrappedValue: "  init value  ")
        #expect(wrapper.wrappedValue == "init value")
        wrapper.wrappedValue = "   "
        #expect(wrapper.wrappedValue == nil)
        #expect(NonEmptyString(wrappedValue: "") == NonEmptyString(wrappedValue: nil))
    }

    @Test("Valid values round-trip through JSON encode and decode, omitting nil optional keys")
    func roundTripEncodingAndEquatableHashable() throws {
        let populated = Payload(
            count: 7,
            label: "ready",
            enabled: true,
            title: "Sprint",
            tags: ["ios", "wire"],
            metadata: ["env": "prod"],
            uniqueFlags: ["a", "b"],
            note: "  keep me  "
        )
        let data = try JSON.encoder.encode(populated)
        let roundTripped = try JSON.decoder.decode(Payload.self, from: data)
        #expect(roundTripped == populated)
        #expect(roundTripped.note == "keep me")

        var set = Set<Payload>()
        set.insert(populated)
        set.insert(roundTripped)
        #expect(set.count == 1)

        // Default payload omits nil @LossyOptional and @NonEmptyString keys while encoding non-optional defaults.
        let emptyData = try JSON.encoder.encode(Payload())
        let rawObj = try JSON.decoder.decode([String: JSONValue].self, from: emptyData)
        #expect(rawObj["count"] == nil)
        #expect(rawObj["label"] == nil)
        #expect(rawObj["note"] == nil)
        #expect(rawObj["enabled"] == .bool(false))
        #expect(rawObj["title"] == .string(""))
        #expect(rawObj["tags"] == .array([]))
        #expect(rawObj["metadata"] == .object([:]))
    }

    @Test("Explicit decodeIfPresent on KeyedDecodingContainer respects key presence and tolerates bad values")
    func explicitDecodeIfPresentWorks() throws {
        let absent = try JSON.decoder.decode(ExplicitIfPresentProbe.self, from: Data("{}".utf8))
        #expect(absent.lossy == nil)
        #expect(absent.flag == nil)
        #expect(absent.items == nil)
        #expect(absent.note == nil)

        let bad = try JSON.decoder.decode(
            ExplicitIfPresentProbe.self,
            from: Data(#"{"lossy":"x","flag":1,"items":"oops","note":"   "}"#.utf8)
        )
        #expect(bad.lossy?.wrappedValue == nil)
        #expect(bad.flag?.wrappedValue == false)
        #expect(bad.items?.wrappedValue == [])
        #expect(bad.note?.wrappedValue == nil)
    }

    @Test("UnknownFallbackEnum decodes known and unknown values for both RawRepresentable and payload-preserving enums")
    func unknownFallbackEnumRoundTrip() throws {
        let json = #"{"raw":"future_status","payload":"future_mode","optionalPayload":"alpha"}"#
        let decoded = try JSON.decoder.decode(EnumHolder.self, from: Data(json.utf8))
        #expect(decoded.raw == .unknown)
        #expect(decoded.payload == .unknown("future_mode"))
        #expect(decoded.payload.isKnown == false)
        #expect(decoded.payload.rawValue == "future_mode")
        #expect(decoded.optionalPayload == .alpha)
        #expect(decoded.optionalPayload?.isKnown == true)

        let reencoded = try JSON.encoder.encode(decoded)
        let rawObj = try JSON.decoder.decode([String: String].self, from: reencoded)
        #expect(rawObj["raw"] == "unknown")
        #expect(rawObj["payload"] == "future_mode")
        #expect(rawObj["optionalPayload"] == "alpha")

        // Type mismatch on optionalPayload degrades to nil via @LossyOptional
        let badOptional = try JSON.decoder.decode(
            EnumHolder.self,
            from: Data(#"{"raw":"active","payload":"beta","optionalPayload":123}"#.utf8)
        )
        #expect(badOptional.raw == .active)
        #expect(badOptional.payload == .beta)
        #expect(badOptional.optionalPayload == nil)
    }

    @Test("Direct KeyedDecodingContainer lossy helpers handle missing, null, and invalid values")
    func keyedDecodingContainerLossyHelpers() throws {
        struct Custom: Decodable, Equatable {
            let opt: Int?
            let fallback: String

            init(opt: Int?, fallback: String) {
                self.opt = opt
                self.fallback = fallback
            }

            enum CodingKeys: String, CodingKey { case opt, fallback }

            init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                opt = c.decodeLossyIfPresent(Int.self, forKey: .opt)
                fallback = c.decodeLossy(String.self, forKey: .fallback, default: "none")
            }
        }

        #expect(try JSON.decoder.decode(Custom.self, from: Data("{}".utf8)) == Custom(opt: nil, fallback: "none"))
        #expect(try JSON.decoder.decode(Custom.self, from: Data(#"{"opt":"bad","fallback":123}"#.utf8)) == Custom(opt: nil, fallback: "none"))
        #expect(try JSON.decoder.decode(Custom.self, from: Data(#"{"opt":9,"fallback":"ok"}"#.utf8)) == Custom(opt: 9, fallback: "ok"))
    }

    @Test("LossyOptional and DefaultEmpty tolerate corrupt nested objects and work with Decodable-only types")
    func nestedCorruptionAndDecodableOnlyTypes() throws {
        struct StrictChild: Decodable, Equatable, Sendable {
            let requiredID: String
        }
        struct Outer: Decodable, Equatable, Sendable {
            @LossyOptional var child: StrictChild? = nil
            @DefaultEmpty var children: [StrictChild] = []
        }

        let valid = try JSON.decoder.decode(
            Outer.self,
            from: Data(#"{"child":{"requiredID":"c1"},"children":[{"requiredID":"c2"}]}"#.utf8)
        )
        #expect(valid.child == StrictChild(requiredID: "c1"))
        #expect(valid.children == [StrictChild(requiredID: "c2")])

        let corrupt = try JSON.decoder.decode(
            Outer.self,
            from: Data(#"{"child":{},"children":[{"requiredID":"ok"},{}]}"#.utf8)
        )
        #expect(corrupt.child == nil)
        #expect(corrupt.children == [])
    }

    @Test("Direct single-value encode/decode and Sendable conformance")
    func singleValueCodecAndSendable() throws {
        func requireSendable<T: Sendable>(_ value: T) -> T { value }

        let optNil: LossyOptional<Int> = requireSendable(LossyOptional(wrappedValue: nil))
        let optVal: LossyOptional<Int> = requireSendable(LossyOptional(wrappedValue: 42))
        #expect(try JSON.decoder.decode(LossyOptional<Int>.self, from: JSON.encoder.encode(optNil)) == optNil)
        #expect(try JSON.decoder.decode(LossyOptional<Int>.self, from: JSON.encoder.encode(optVal)) == optVal)
        #expect(try JSON.decoder.decode(LossyOptional<Int>.self, from: Data(#""bad""#.utf8)) == optNil)

        let flag: DefaultFalse = requireSendable(DefaultFalse(wrappedValue: true))
        #expect(try JSON.decoder.decode(DefaultFalse.self, from: JSON.encoder.encode(flag)) == flag)
        #expect(try JSON.decoder.decode(DefaultFalse.self, from: Data("null".utf8)).wrappedValue == false)

        let emptyArr: DefaultEmpty<[String]> = requireSendable(DefaultEmpty(wrappedValue: ["x"]))
        #expect(try JSON.decoder.decode(DefaultEmpty<[String]>.self, from: JSON.encoder.encode(emptyArr)) == emptyArr)
        #expect(try JSON.decoder.decode(DefaultEmpty<[String]>.self, from: Data("123".utf8)).wrappedValue == [])

        let note: NonEmptyString = requireSendable(NonEmptyString(wrappedValue: "  hi "))
        #expect(try JSON.decoder.decode(NonEmptyString.self, from: JSON.encoder.encode(note)).wrappedValue == "hi")
        let blankNote = NonEmptyString(wrappedValue: "   ")
        #expect(try JSON.decoder.decode(NonEmptyString.self, from: JSON.encoder.encode(blankNote)).wrappedValue == nil)
    }
}
