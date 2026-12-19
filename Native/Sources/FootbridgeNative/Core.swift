import Foundation

/// A structured failure returned to the engine. Codes are a closed set that the
/// engine whitelists; messages never include personal content.
public struct BridgeError: Error, Encodable {
    public let code: String
    public let message: String
    public var details: [String: AnyCodable]?

    public init(_ code: String, _ message: String, details: [String: AnyCodable]? = nil) {
        self.code = code
        self.message = message
        self.details = details
    }

    public static func invalid(_ message: String) -> BridgeError { BridgeError("invalid_input", message) }
    public static func notFound(_ what: String) -> BridgeError { BridgeError("not_found", "\(what) was not found") }
    public static func unsupported(_ message: String) -> BridgeError { BridgeError("unsupported_operation", message) }

    public static func folderAccessRequired(_ path: String) -> BridgeError {
        let library = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library").path + "/"
        guard path.hasPrefix(library), let folder = path.dropFirst(library.count).split(separator: "/").first,
              folder == "Mail" || folder == "Messages" else {
            return BridgeError("full_disk_access_required", "Full Disk Access is required to read this app's data")
        }
        return BridgeError("full_disk_access_required",
                           "Footbridge can't read ~/Library/\(folder). In System Settings → Privacy & Security → Full Disk Access, allow only the \(folder) folder on macOS 27.3 or later. On earlier versions, enable Full Disk Access for Footbridge.")
    }
}

/// Minimal type-erased JSON value for results and details.
public struct AnyCodable: Codable {
    public let value: Any?

    public init(_ value: Any?) { self.value = value }

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() { value = nil }
        else if let b = try? container.decode(Bool.self) { value = b }
        else if let i = try? container.decode(Int64.self) { value = i }
        else if let d = try? container.decode(Double.self) { value = d }
        else if let s = try? container.decode(String.self) { value = s }
        else if let a = try? container.decode([AnyCodable].self) { value = a.map(\.value) }
        else if let o = try? container.decode([String: AnyCodable].self) { value = o.mapValues(\.value) }
        else { throw DecodingError.dataCorruptedError(in: container, debugDescription: "unsupported JSON") }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch value {
        case nil, is NSNull: try container.encodeNil()
        case let v as Bool: try container.encode(v)
        case let v as Int: try container.encode(v)
        case let v as Int64: try container.encode(v)
        case let v as Int32: try container.encode(v)
        case let v as Double: try container.encode(v)
        case let v as Float: try container.encode(v)
        case let v as String: try container.encode(v)
        case let v as Date: try container.encode(ISO.string(v))
        case let v as [Any?]: try container.encode(v.map(AnyCodable.init))
        case let v as [String: Any?]: try container.encode(v.mapValues(AnyCodable.init))
        case let v as Encodable: try v.encode(to: encoder)
        case let v as NSNumber: try container.encode(v.doubleValue)
        default: try container.encodeNil()
        }
    }
}

public typealias JSONObject = [String: Any?]

/// JSONSerialization represents booleans as CFBoolean-backed NSNumbers; Swift bridging alone cannot tell 1 from true.
func isJSONBool(_ n: NSNumber) -> Bool { CFGetTypeID(n) == CFBooleanGetTypeID() }

/// Request parameters wrapper with typed accessors and validation.
public struct Params {
    public let raw: [String: Any]

    public init(_ raw: [String: Any]) { self.raw = raw }

    public func string(_ key: String) throws -> String? {
        guard let value = raw[key], !(value is NSNull) else { return nil }
        guard let s = value as? String else { throw BridgeError.invalid("\(key) must be a string") }
        return s
    }

    public func requiredString(_ key: String) throws -> String {
        guard let s = try string(key), !s.isEmpty else { throw BridgeError.invalid("\(key) is required") }
        return s
    }

    public func int(_ key: String) throws -> Int? {
        guard let value = raw[key], !(value is NSNull) else { return nil }
        guard let n = value as? NSNumber, !isJSONBool(n) else { throw BridgeError.invalid("\(key) must be a number") }
        guard n.doubleValue == n.doubleValue.rounded(), abs(n.doubleValue) < 9e15 else { throw BridgeError.invalid("\(key) must be an integer") }
        return n.intValue
    }

    public func double(_ key: String) throws -> Double? {
        guard let value = raw[key], !(value is NSNull) else { return nil }
        guard let n = value as? NSNumber, !isJSONBool(n) else { throw BridgeError.invalid("\(key) must be a number") }
        return n.doubleValue
    }

    public func bool(_ key: String) throws -> Bool? {
        guard let value = raw[key], !(value is NSNull) else { return nil }
        guard let n = value as? NSNumber, isJSONBool(n) else { throw BridgeError.invalid("\(key) must be a boolean") }
        return n.boolValue
    }

    public func strings(_ key: String) throws -> [String] {
        guard let value = raw[key], !(value is NSNull) else { return [] }
        guard let a = value as? [Any], let s = a as? [String] else { throw BridgeError.invalid("\(key) must be an array of strings") }
        return s
    }

    public func ints(_ key: String) throws -> [Int] {
        guard let value = raw[key], !(value is NSNull) else { return [] }
        guard let a = value as? [NSNumber], !a.contains(where: isJSONBool) else { throw BridgeError.invalid("\(key) must be an array of numbers") }
        return a.map(\.intValue)
    }

    public func object(_ key: String) throws -> Params? {
        guard let value = raw[key], !(value is NSNull) else { return nil }
        guard let o = value as? [String: Any] else { throw BridgeError.invalid("\(key) must be an object") }
        return Params(o)
    }

    public func objects(_ key: String) throws -> [Params] {
        guard let value = raw[key], !(value is NSNull) else { return [] }
        guard let a = value as? [[String: Any]] else { throw BridgeError.invalid("\(key) must be an array of objects") }
        return a.map(Params.init)
    }

    public func has(_ key: String) -> Bool { raw[key] != nil && !(raw[key] is NSNull) }

    public func date(_ key: String) throws -> Date? {
        guard let s = try string(key) else { return nil }
        guard let d = ISO.parse(s) else { throw BridgeError.invalid("\(key) must be an RFC 3339 timestamp") }
        return d
    }

    public func requiredDate(_ key: String) throws -> Date {
        guard let d = try date(key) else { throw BridgeError.invalid("\(key) is required") }
        return d
    }

    public func page() throws -> (offset: Int, limit: Int) {
        let offset = try int("offset") ?? 0
        let limit = try int("limit") ?? 50
        guard offset >= 0, (1...500).contains(limit) else { throw BridgeError.invalid("invalid page") }
        return (offset, limit)
    }
}

public enum ISO {
    private static let withFraction: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
    private static let plain: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    public static func parse(_ s: String) -> Date? { plain.date(from: s) ?? withFraction.date(from: s) }

    /// Formats in the local time zone with an explicit offset.
    public static func string(_ d: Date) -> String {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        f.timeZone = TimeZone.current
        return f.string(from: d)
    }

    public static func optional(_ d: Date?) -> String? { d.map(string) }

    public static func day(_ components: DateComponents?) -> String? {
        guard let c = components, let y = c.year, let m = c.month, let d = c.day else { return nil }
        return String(format: "%04d-%02d-%02d", y, m, d)
    }
}

/// Bounds text to a maximum number of characters, reporting truncation.
public func bounded(_ text: String?, _ max: Int) -> (String?, Bool) {
    guard let text else { return (nil, false) }
    if text.count <= max { return (text, false) }
    return (String(text.prefix(max)), true)
}

public func pageSlice<T>(_ items: [T], offset: Int, limit: Int) -> ([T], Bool) {
    guard offset < items.count else { return ([], false) }
    let end = min(items.count, offset + limit)
    return (Array(items[offset..<end]), end < items.count)
}
