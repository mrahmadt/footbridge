import Foundation

/// Strict reader for the subset of NeXT typedstream archives used to store message text:
/// a root NSAttributedString whose first field is an NSString. Anything else returns nil so the
/// caller can report `unsupported_format` instead of guessing.
public enum TypedStream {
    private static let header: [UInt8] = [0x04, 0x0b] + Array("streamtyped".utf8) + [0x81, 0xe8, 0x03]
    private static let rootClasses: Set<String> = ["NSAttributedString", "NSMutableAttributedString"]
    private static let stringClasses: Set<String> = ["NSString", "NSMutableString"]

    public static func attributedString(_ data: Data) -> String? {
        var r = Reader(bytes: [UInt8](data))
        guard r.bytes.starts(with: header) else { return nil }
        r.pos = header.count
        guard r.typeString() == "@", r.newObject(), let root = r.classChain(), rootClasses.contains(root) else { return nil }
        guard r.typeString() == "@", r.newObject(), let inner = r.classChain(), stringClasses.contains(inner) else { return nil }
        guard r.typeString() == "+", let length = r.integer(), length >= 0, r.pos + length <= r.bytes.count else { return nil }
        let slice = r.bytes[r.pos..<(r.pos + length)]
        r.pos += length
        guard r.byte() == 0x86, let text = String(bytes: slice, encoding: .utf8) else { return nil }
        return text
    }

    private struct Reader {
        let bytes: [UInt8]
        var pos = 0
        var strings: [String] = []
        var objects: [String?] = []

        mutating func byte() -> UInt8? {
            guard pos < bytes.count else { return nil }
            defer { pos += 1 }
            return bytes[pos]
        }

        mutating func integer() -> Int? {
            guard let b = byte() else { return nil }
            switch b {
            case 0x81:
                guard pos + 2 <= bytes.count else { return nil }
                defer { pos += 2 }
                return Int(Int16(bitPattern: UInt16(bytes[pos]) | UInt16(bytes[pos + 1]) << 8))
            case 0x82:
                guard pos + 4 <= bytes.count else { return nil }
                defer { pos += 4 }
                let v = (0..<4).reduce(UInt32(0)) { $0 | UInt32(bytes[pos + $1]) << (8 * UInt32($1)) }
                return Int(Int32(bitPattern: v))
            case 0x83, 0x84, 0x85, 0x86: return nil
            default: return Int(Int8(bitPattern: b))
            }
        }

        /// Reads a reference index encoded with the -110 reference base.
        mutating func reference(first: UInt8) -> Int? {
            pos -= 1
            guard let v = integer() else { return nil }
            let index = v + 110
            return index >= 0 ? index : nil
        }

        mutating func sharedString() -> String? {
            guard let tag = byte() else { return nil }
            if tag == 0x84 {
                guard let length = integer(), length >= 0, pos + length <= bytes.count,
                      let s = String(bytes: bytes[pos..<(pos + length)], encoding: .utf8) else { return nil }
                pos += length
                strings.append(s)
                return s
            }
            guard tag != 0x85, tag != 0x86, let index = reference(first: tag), index < strings.count else { return nil }
            return strings[index]
        }

        mutating func typeString() -> String? { sharedString() }

        mutating func newObject() -> Bool {
            guard byte() == 0x84 else { return false }
            objects.append(nil)
            return true
        }

        /// Reads a class and its superclass chain; returns the most-derived class name.
        mutating func classChain() -> String? {
            guard let tag = byte() else { return nil }
            switch tag {
            case 0x84:
                guard let name = sharedString(), integer() != nil else { return nil }
                objects.append(name)
                guard superclass() else { return nil }
                return name
            case 0x85, 0x86: return nil
            default:
                guard let index = reference(first: tag), index < objects.count, let name = objects[index] else { return nil }
                return name
            }
        }

        mutating func superclass() -> Bool {
            guard pos < bytes.count else { return false }
            if bytes[pos] == 0x85 { pos += 1; return true }
            return classChain() != nil
        }
    }
}
