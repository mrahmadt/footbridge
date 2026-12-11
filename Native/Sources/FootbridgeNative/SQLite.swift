import Foundation
import SQLite3

private let SQLITE_TRANSIENT = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

/// Read-only access to an Apple-app database. The connection is opened with
/// SQLITE_OPEN_READONLY and query_only, so no statement can modify the source.
public final class ReadOnlyDatabase {
    private var handle: OpaquePointer?

    public init(path: String) throws {
        guard FileManager.default.fileExists(atPath: path) else {
            let parent = (path as NSString).deletingLastPathComponent
            // Privacy protection blocks listing, not stat, so a listing failure on an existing folder means no access.
            if FileManager.default.fileExists(atPath: parent), (try? FileManager.default.contentsOfDirectory(atPath: parent)) == nil {
                throw BridgeError("full_disk_access_required", "Full Disk Access is required to read this app's data")
            }
            throw BridgeError("source_unavailable", "the app's data store was not found")
        }
        let uri = "file:" + (path.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? path) + "?mode=ro"
        let rc = sqlite3_open_v2(uri, &handle, SQLITE_OPEN_READONLY | SQLITE_OPEN_URI | SQLITE_OPEN_NOMUTEX, nil)
        if rc != SQLITE_OK {
            let code = sqlite3_extended_errcode(handle)
            sqlite3_close(handle)
            handle = nil
            if code == SQLITE_AUTH || code == SQLITE_PERM || code == SQLITE_CANTOPEN || code == 23 {
                throw BridgeError("full_disk_access_required", "Full Disk Access is required to read this app's data")
            }
            throw BridgeError("source_unavailable", "the app's data store could not be opened")
        }
        sqlite3_busy_timeout(handle, 3000)
        _ = try? execute("PRAGMA query_only = 1")
        // Probe readability: TCC denial surfaces on first read.
        do {
            _ = try query("SELECT count(*) FROM sqlite_master") { _ in 0 }
        } catch {
            sqlite3_close(handle)
            handle = nil
            throw BridgeError("full_disk_access_required", "Full Disk Access is required to read this app's data")
        }
    }

    deinit { sqlite3_close(handle) }

    private func execute(_ sql: String) throws {
        guard sqlite3_exec(handle, sql, nil, nil, nil) == SQLITE_OK else {
            throw BridgeError("source_unavailable", "database statement failed")
        }
    }

    /// Returns the column names of a table (empty if the table is missing).
    public func columns(_ table: String) throws -> Set<String> {
        var names = Set<String>()
        _ = try query("PRAGMA table_info(\(table))") { row in
            if let name = row.text(1) { names.insert(name) }
            return 0
        }
        return names
    }

    /// Verifies required tables and columns before any data is interpreted.
    public func require(_ schema: [String: [String]]) throws -> [String: Set<String>] {
        var found: [String: Set<String>] = [:]
        var missing: [String] = []
        for (table, cols) in schema {
            let present = try columns(table)
            found[table] = present
            for col in cols where !present.contains(col) {
                missing.append("\(table).\(col)")
            }
        }
        if !missing.isEmpty {
            throw BridgeError("unsupported_schema", "this version of the app's data store is not supported",
                              details: ["missing": AnyCodable(missing.sorted())])
        }
        return found
    }

    public func query<T>(_ sql: String, _ bindings: [Any?] = [], row map: (Row) throws -> T) throws -> [T] {
        var results: [T] = []
        try scan(sql, bindings) { row in
            results.append(try map(row))
            return true
        }
        return results
    }

    /// Visits rows in a single SQLite snapshot. Return false to stop before the next row.
    func scan(_ sql: String, _ bindings: [Any?], visit: (Row) throws -> Bool) throws {
        var statement: OpaquePointer?
        guard sqlite3_prepare_v2(handle, sql, -1, &statement, nil) == SQLITE_OK else {
            throw BridgeError("unsupported_schema", "the app's data store could not be queried")
        }
        defer { sqlite3_finalize(statement) }
        for (index, value) in bindings.enumerated() {
            let i = Int32(index + 1)
            switch value {
            case nil: sqlite3_bind_null(statement, i)
            case let v as Int: sqlite3_bind_int64(statement, i, Int64(v))
            case let v as Int64: sqlite3_bind_int64(statement, i, v)
            case let v as Double: sqlite3_bind_double(statement, i, v)
            case let v as String: sqlite3_bind_text(statement, i, v, -1, SQLITE_TRANSIENT)
            case let v as Bool: sqlite3_bind_int64(statement, i, v ? 1 : 0)
            default: throw BridgeError("internal_error", "unsupported binding")
            }
        }
        while true {
            let rc = sqlite3_step(statement)
            if rc == SQLITE_ROW {
                if try !visit(Row(statement: statement)) { return }
            } else if rc == SQLITE_DONE {
                break
            } else if rc == SQLITE_BUSY || rc == SQLITE_LOCKED {
                throw BridgeError("source_unavailable", "the app's data store is busy; try again", details: ["retryable": AnyCodable(true)])
            } else {
                throw BridgeError("source_unavailable", "the app's data store could not be read")
            }
        }
    }

    public struct Row {
        let statement: OpaquePointer?

        public func isNull(_ i: Int32) -> Bool { sqlite3_column_type(statement, i) == SQLITE_NULL }
        public func int(_ i: Int32) -> Int64 { sqlite3_column_int64(statement, i) }
        public func optionalInt(_ i: Int32) -> Int64? { isNull(i) ? nil : int(i) }
        public func double(_ i: Int32) -> Double { sqlite3_column_double(statement, i) }
        public func text(_ i: Int32) -> String? {
            guard let c = sqlite3_column_text(statement, i) else { return nil }
            return String(cString: c)
        }
        public func blob(_ i: Int32) -> Data? {
            guard let p = sqlite3_column_blob(statement, i) else { return nil }
            return Data(bytes: p, count: Int(sqlite3_column_bytes(statement, i)))
        }
    }
}

public func likePattern(_ text: String) -> String {
    let escaped = text.replacingOccurrences(of: "\\", with: "\\\\")
        .replacingOccurrences(of: "%", with: "\\%")
        .replacingOccurrences(of: "_", with: "\\_")
    return "%" + escaped + "%"
}
