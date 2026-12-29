import Foundation

// MARK: - LossyOptional

/// Decodes an optional value tolerantly: missing keys, explicit `null`, and type-mismatched or
/// corrupted payloads decode to `nil` instead of failing the enclosing container.
///
/// When encoded into a keyed container, `nil` values omit the key (matching Swift's synthesized
/// `Optional` encoding).
@propertyWrapper
public nonisolated struct LossyOptional<Value> {
    public var wrappedValue: Value?

    public init(wrappedValue: Value? = nil) {
        self.wrappedValue = wrappedValue
    }
}

extension LossyOptional: Equatable where Value: Equatable {}
extension LossyOptional: Hashable where Value: Hashable {}
extension LossyOptional: Sendable where Value: Sendable {}

extension LossyOptional: Decodable where Value: Decodable {
    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            wrappedValue = nil
        } else {
            wrappedValue = try? container.decode(Value.self)
        }
    }
}

extension LossyOptional: Encodable where Value: Encodable {
    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        if let wrappedValue {
            try container.encode(wrappedValue)
        } else {
            try container.encodeNil()
        }
    }
}

// MARK: - DefaultFalse

/// Decodes a `Bool` tolerantly, defaulting to `false` when the key is missing, `null`, or malformed.
@propertyWrapper
public nonisolated struct DefaultFalse: Codable, Equatable, Hashable, Sendable {
    public var wrappedValue: Bool

    public init(wrappedValue: Bool = false) {
        self.wrappedValue = wrappedValue
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            wrappedValue = false
        } else {
            wrappedValue = (try? container.decode(Bool.self)) ?? false
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(wrappedValue)
    }
}

// MARK: - DefaultEmpty

/// A type that supplies an empty default value for `@DefaultEmpty`.
public nonisolated protocol DefaultEmptyValue {
    static var emptyValue: Self { get }
}

extension String: DefaultEmptyValue {
    public nonisolated static var emptyValue: String { "" }
}

extension Array: DefaultEmptyValue {
    public nonisolated static var emptyValue: [Element] { [] }
}

extension Dictionary: DefaultEmptyValue {
    public nonisolated static var emptyValue: [Key: Value] { [:] }
}

extension Set: DefaultEmptyValue {
    public nonisolated static var emptyValue: Set<Element> { [] }
}

/// Decodes an empty-initializable value (`String`, `Array`, `Dictionary`, `Set`) tolerantly,
/// falling back to its empty value when the key is missing, `null`, or malformed.
@propertyWrapper
public nonisolated struct DefaultEmpty<Value: DefaultEmptyValue> {
    public var wrappedValue: Value

    public init(wrappedValue: Value = Value.emptyValue) {
        self.wrappedValue = wrappedValue
    }
}

extension DefaultEmpty: Equatable where Value: Equatable {}
extension DefaultEmpty: Hashable where Value: Hashable {}
extension DefaultEmpty: Sendable where Value: Sendable {}

extension DefaultEmpty: Decodable where Value: Decodable {
    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            wrappedValue = .emptyValue
        } else {
            wrappedValue = (try? container.decode(Value.self)) ?? .emptyValue
        }
    }
}

extension DefaultEmpty: Encodable where Value: Encodable {
    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(wrappedValue)
    }
}

// MARK: - NonEmptyString

/// Decodes an optional `String` tolerantly, trimming surrounding whitespace/newlines and normalizing
/// empty, whitespace-only, missing, `null`, or non-string payloads to `nil`.
///
/// When encoded into a keyed container, `nil` omits the key (matching Swift's synthesized
/// `Optional` encoding).
@propertyWrapper
public nonisolated struct NonEmptyString: Codable, Equatable, Hashable, Sendable {
    public var wrappedValue: String? {
        didSet {
            let normalized = Self.normalize(wrappedValue)
            if wrappedValue != normalized {
                wrappedValue = normalized
            }
        }
    }

    public init(wrappedValue: String? = nil) {
        self.wrappedValue = Self.normalize(wrappedValue)
    }

    public static func normalize(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            wrappedValue = nil
        } else {
            wrappedValue = Self.normalize(try? container.decode(String.self))
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        if let wrappedValue {
            try container.encode(wrappedValue)
        } else {
            try container.encodeNil()
        }
    }
}

// MARK: - KeyedDecodingContainer / KeyedEncodingContainer support

public extension KeyedDecodingContainer {
    // MARK: LossyOptional

    nonisolated func decode<T: Decodable>(
        _ type: LossyOptional<T>.Type,
        forKey key: Key
    ) throws -> LossyOptional<T> {
        guard contains(key) else { return LossyOptional(wrappedValue: nil) }
        if (try? decodeNil(forKey: key)) == true {
            return LossyOptional(wrappedValue: nil)
        }
        return LossyOptional(wrappedValue: try? decode(T.self, forKey: key))
    }

    nonisolated func decodeIfPresent<T: Decodable>(
        _ type: LossyOptional<T>.Type,
        forKey key: Key
    ) throws -> LossyOptional<T>? {
        guard contains(key) else { return nil }
        return try decode(type, forKey: key)
    }

    // MARK: DefaultFalse

    nonisolated func decode(
        _ type: DefaultFalse.Type,
        forKey key: Key
    ) throws -> DefaultFalse {
        guard contains(key) else { return DefaultFalse(wrappedValue: false) }
        if (try? decodeNil(forKey: key)) == true {
            return DefaultFalse(wrappedValue: false)
        }
        return DefaultFalse(wrappedValue: (try? decode(Bool.self, forKey: key)) ?? false)
    }

    nonisolated func decodeIfPresent(
        _ type: DefaultFalse.Type,
        forKey key: Key
    ) throws -> DefaultFalse? {
        guard contains(key) else { return nil }
        return try decode(type, forKey: key)
    }

    // MARK: DefaultEmpty

    nonisolated func decode<Value: DefaultEmptyValue & Decodable>(
        _ type: DefaultEmpty<Value>.Type,
        forKey key: Key
    ) throws -> DefaultEmpty<Value> {
        guard contains(key) else { return DefaultEmpty(wrappedValue: .emptyValue) }
        if (try? decodeNil(forKey: key)) == true {
            return DefaultEmpty(wrappedValue: .emptyValue)
        }
        return DefaultEmpty(wrappedValue: (try? decode(Value.self, forKey: key)) ?? .emptyValue)
    }

    nonisolated func decodeIfPresent<Value: DefaultEmptyValue & Decodable>(
        _ type: DefaultEmpty<Value>.Type,
        forKey key: Key
    ) throws -> DefaultEmpty<Value>? {
        guard contains(key) else { return nil }
        return try decode(type, forKey: key)
    }

    // MARK: NonEmptyString

    nonisolated func decode(
        _ type: NonEmptyString.Type,
        forKey key: Key
    ) throws -> NonEmptyString {
        guard contains(key) else { return NonEmptyString(wrappedValue: nil) }
        if (try? decodeNil(forKey: key)) == true {
            return NonEmptyString(wrappedValue: nil)
        }
        return NonEmptyString(wrappedValue: try? decode(String.self, forKey: key))
    }

    nonisolated func decodeIfPresent(
        _ type: NonEmptyString.Type,
        forKey key: Key
    ) throws -> NonEmptyString? {
        guard contains(key) else { return nil }
        return try decode(type, forKey: key)
    }

    // MARK: Direct helpers for custom init(from:)

    /// Decodes an optional value tolerantly, returning `nil` if the key is missing, `null`, or malformed.
    nonisolated func decodeLossyIfPresent<T: Decodable>(_ type: T.Type, forKey key: Key) -> T? {
        guard contains(key), (try? decodeNil(forKey: key)) != true else { return nil }
        return try? decode(type, forKey: key)
    }

    /// Decodes a value tolerantly, returning `defaultValue` if the key is missing, `null`, or malformed.
    nonisolated func decodeLossy<T: Decodable>(
        _ type: T.Type,
        forKey key: Key,
        default defaultValue: @autoclosure () -> T
    ) -> T {
        decodeLossyIfPresent(type, forKey: key) ?? defaultValue()
    }
}

public extension KeyedEncodingContainer {
    nonisolated mutating func encode<T: Encodable>(
        _ value: LossyOptional<T>,
        forKey key: Key
    ) throws {
        if let wrapped = value.wrappedValue {
            try encode(wrapped, forKey: key)
        }
    }

    nonisolated mutating func encodeIfPresent<T: Encodable>(
        _ value: LossyOptional<T>?,
        forKey key: Key
    ) throws {
        if let wrapped = value?.wrappedValue {
            try encode(wrapped, forKey: key)
        }
    }

    nonisolated mutating func encode(
        _ value: NonEmptyString,
        forKey key: Key
    ) throws {
        if let wrapped = value.wrappedValue {
            try encode(wrapped, forKey: key)
        }
    }

    nonisolated mutating func encodeIfPresent(
        _ value: NonEmptyString?,
        forKey key: Key
    ) throws {
        if let wrapped = value?.wrappedValue {
            try encode(wrapped, forKey: key)
        }
    }
}

// MARK: - UnknownFallbackEnum

/// A string-backed closed wire enum that decodes unrecognized newer-peer values to an explicit
/// fallback case instead of failing decoding.
public nonisolated protocol UnknownFallbackEnum: Decodable, Equatable, Hashable, Sendable {
    /// Maps a known wire string to its case, or returns `nil` when unrecognized.
    init?(knownWireValue: String)
    /// Produces the fallback case when a wire string is not recognized by this client build.
    static func unknownFallback(_ rawValue: String) -> Self
}

public extension UnknownFallbackEnum {
    nonisolated init(wireValue: String) {
        self = Self(knownWireValue: wireValue) ?? Self.unknownFallback(wireValue)
    }

    nonisolated init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(wireValue: raw)
    }
}

public extension UnknownFallbackEnum where Self: RawRepresentable, RawValue == String {
    nonisolated init?(knownWireValue: String) {
        self.init(rawValue: knownWireValue)
    }

    nonisolated init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(wireValue: raw)
    }
}

/// Extension of `UnknownFallbackEnum` for payload-preserving enums (such as `case unknown(String)`)
/// that round-trip their raw wire string on encoding.
public nonisolated protocol UnknownFallbackCodableEnum: UnknownFallbackEnum, Encodable {
    var rawValue: String { get }
}

public extension UnknownFallbackCodableEnum {
    nonisolated var isKnown: Bool {
        Self(knownWireValue: rawValue) != nil
    }

    nonisolated func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}
