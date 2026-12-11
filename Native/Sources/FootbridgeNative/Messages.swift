import Contacts
import Foundation

public enum MessagesOps {
    static let appleEpoch: TimeInterval = 978_307_200

    static var databaseOverride: String?

    static func databasePath() -> String {
        if let databaseOverride { return databaseOverride }
        return FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Messages/chat.db").path
    }

    static let schema: [String: [String]] = [
        "chat": ["ROWID", "guid", "chat_identifier", "service_name", "display_name", "style"],
        "handle": ["ROWID", "id", "service"],
        "chat_handle_join": ["chat_id", "handle_id"],
        "chat_message_join": ["chat_id", "message_id"],
        "message": ["ROWID", "guid", "text", "attributedBody", "handle_id", "service", "date", "is_from_me"],
    ]

    struct Store {
        let db: ReadOnlyDatabase
        let message: Set<String>
        let joinHasDate: Bool
        let nanoseconds: Bool
        let hasAttachments: Bool

        func has(_ column: String) -> Bool { message.contains(column) }
        func col(_ column: String, _ fallback: String = "NULL") -> String { has(column) ? "m.\(column)" : fallback }

        func date(_ raw: Int64?) -> String? {
            guard let raw, raw != 0 else { return nil }
            let seconds = nanoseconds || raw > 100_000_000_000 ? TimeInterval(raw) / 1e9 : TimeInterval(raw)
            return ISO.string(Date(timeIntervalSince1970: seconds + appleEpoch))
        }

        func raw(_ date: Date) -> Int64 {
            let seconds = date.timeIntervalSince1970 - appleEpoch
            return nanoseconds ? Int64(seconds * 1e9) : Int64(seconds)
        }
    }

    static func open() throws -> Store {
        let path = databasePath()
        let db = try ReadOnlyDatabase(path: path)
        let found = try db.require(schema)
        let join = found["chat_message_join"] ?? []
        let maxDate = try db.query("SELECT IFNULL(MAX(date), 0) FROM message") { $0.int(0) }.first ?? 0
        let att = try db.columns("attachment")
        let maj = try db.columns("message_attachment_join")
        return Store(db: db, message: found["message"] ?? [], joinHasDate: join.contains("message_date"),
                     nanoseconds: maxDate > 100_000_000_000,
                     hasAttachments: att.isSuperset(of: ["ROWID", "transfer_name", "mime_type", "total_bytes"]) && maj.isSuperset(of: ["message_id", "attachment_id"]))
    }

    // MARK: Participants

    static func normalize(_ handle: String) -> (email: String?, digits: String?) {
        let trimmed = handle.trimmingCharacters(in: .whitespaces)
        if trimmed.contains("@") { return (trimmed.lowercased(), nil) }
        let digits = trimmed.filter(\.isASCII).filter(\.isNumber)
        return digits.count >= 7 ? (nil, String(digits.suffix(10))) : (nil, nil)
    }

    /// SQL predicate matching handle.id for a participant (email exact, phone by trailing digits).
    static func handleClause(_ handle: String, column: String = "h.id") throws -> (String, [Any?]) {
        let n = normalize(handle)
        if let email = n.email { return ("lower(\(column)) = ?", [email]) }
        if let digits = n.digits { return ("\(column) LIKE ? ESCAPE '\\'", ["%" + digits]) }
        throw BridgeError.invalid("participant must be a phone number or email address")
    }

    /// Handles belonging to contacts whose name matches (only when Contacts access is granted).
    static func contactHandles(named query: String) -> [String] {
        guard CNContactStore.authorizationStatus(for: .contacts) == .authorized, query.count >= 2 else { return [] }
        let keys = [CNContactPhoneNumbersKey, CNContactEmailAddressesKey] as [CNKeyDescriptor]
        let contacts = (try? CNContactStore().unifiedContacts(matching: CNContact.predicateForContacts(matchingName: query), keysToFetch: keys)) ?? []
        var out: [String] = []
        for c in contacts.prefix(25) {
            out += c.phoneNumbers.map(\.value.stringValue)
            out += c.emailAddresses.map { $0.value as String }
        }
        return Array(out.prefix(100))
    }

    static func participants(_ store: Store, chats: [Int64], resolve: ((String) -> String?)?) throws -> [Int64: [JSONObject]] {
        guard !chats.isEmpty else { return [:] }
        let ph = chats.map { _ in "?" }.joined(separator: ",")
        var out: [Int64: [JSONObject]] = [:]
        _ = try store.db.query("""
            SELECT chj.chat_id, h.id, h.service FROM chat_handle_join chj JOIN handle h ON h.ROWID = chj.handle_id
            WHERE chj.chat_id IN (\(ph)) ORDER BY chj.chat_id, h.ROWID
            """, chats) { r -> Int in
            let handle = r.text(1) ?? ""
            out[r.int(0), default: []].append(["handle": handle, "service": r.text(2), "name": resolve?(handle)])
            return 0
        }
        return out
    }

    // MARK: Chats

    static func chatSelect(_ store: Store) -> String {
        let last = store.joinHasDate
            ? "(SELECT MAX(cmj.message_date) FROM chat_message_join cmj WHERE cmj.chat_id = c.ROWID)"
            : "(SELECT MAX(m.date) FROM chat_message_join cmj JOIN message m ON m.ROWID = cmj.message_id WHERE cmj.chat_id = c.ROWID)"
        return "SELECT c.ROWID, c.guid, c.chat_identifier, c.service_name, c.display_name, c.style, \(last) AS last_date FROM chat c"
    }

    static func chatRow(_ store: Store) -> (ReadOnlyDatabase.Row) -> JSONObject {
        { r in
            [
                "rowid": r.int(0),
                "chat_id": r.text(1),
                "identifier": r.text(2),
                "service": r.text(3),
                "display_name": r.text(4)?.nilIfEmpty,
                "is_group": r.int(5) == 43,
                "last_message_at": store.date(r.optionalInt(6)),
            ]
        }
    }

    static func finishChats(_ store: Store, _ items: inout [JSONObject], resolve: Bool) throws {
        let resolver = resolve ? ContactsOps.resolver() : nil
        let ids = items.compactMap { $0["rowid"] as? Int64 }
        let parts = try participants(store, chats: ids, resolve: resolver)
        for i in items.indices {
            let id = items[i]["rowid"] as? Int64 ?? 0
            items[i]["participants"] = parts[id] ?? []
            items[i]["rowid"] = nil
        }
    }

    public static func searchChats(_ p: Params) throws -> Any? {
        let store = try open()
        var clauses: [String] = []
        var binds: [Any?] = []
        if let q = try p.string("query")?.trimmingCharacters(in: .whitespaces), !q.isEmpty {
            var parts = ["c.display_name LIKE ? ESCAPE '\\'", "c.chat_identifier LIKE ? ESCAPE '\\'",
                         "c.ROWID IN (SELECT chj.chat_id FROM chat_handle_join chj JOIN handle h ON h.ROWID = chj.handle_id WHERE h.id LIKE ? ESCAPE '\\')"]
            binds += [likePattern(q), likePattern(q), likePattern(q)]
            for handle in (try p.bool("resolve_contacts") ?? true) ? contactHandles(named: q) : [] {
                guard let (clause, b) = try? handleClause(handle) else { continue }
                parts.append("c.ROWID IN (SELECT chj.chat_id FROM chat_handle_join chj JOIN handle h ON h.ROWID = chj.handle_id WHERE \(clause))")
                binds += b
            }
            clauses.append("(" + parts.joined(separator: " OR ") + ")")
        }
        if let participant = try p.string("participant") {
            let (clause, b) = try handleClause(participant)
            clauses.append("c.ROWID IN (SELECT chj.chat_id FROM chat_handle_join chj JOIN handle h ON h.ROWID = chj.handle_id WHERE \(clause))")
            binds += b
        }
        if let service = try p.string("service") { clauses.append("lower(c.service_name) = lower(?)"); binds.append(service) }
        var having: [String] = []
        if let after = try p.date("active_after") { having.append("last_date >= ?"); binds.append(store.raw(after)) }
        if let before = try p.date("active_before") { having.append("last_date < ?"); binds.append(store.raw(before)) }
        if try p.bool("is_group") == true { clauses.append("c.style = 43") } else if try p.bool("is_group") == false { clauses.append("c.style <> 43") }
        let (offset, limit) = try p.page()
        let inner = chatSelect(store) + (clauses.isEmpty ? "" : " WHERE " + clauses.joined(separator: " AND "))
        let sql = "SELECT * FROM (\(inner))" + (having.isEmpty ? "" : " WHERE " + having.joined(separator: " AND ")) +
            " ORDER BY last_date IS NULL, last_date DESC, ROWID DESC LIMIT ? OFFSET ?"
        var items = try store.db.query(sql, binds + [limit + 1, offset], row: chatRow(store))
        let more = items.count > limit
        if more { items.removeLast() }
        try finishChats(store, &items, resolve: try p.bool("resolve_contacts") ?? true)
        return ["items": items, "has_more": more] as JSONObject
    }

    /// Resolves exactly one chat from chat_id, participant or display_name.
    static func resolveChat(_ store: Store, _ p: Params) throws -> (Int64, JSONObject) {
        var clause: String
        var binds: [Any?]
        if let id = try p.string("chat_id") {
            clause = "c.guid = ?"; binds = [id]
        } else if let participant = try p.string("participant") {
            let (hc, b) = try handleClause(participant)
            clause = "c.style <> 43 AND c.ROWID IN (SELECT chj.chat_id FROM chat_handle_join chj JOIN handle h ON h.ROWID = chj.handle_id WHERE \(hc))"
            binds = b
        } else if let name = try p.string("display_name"), !name.isEmpty {
            clause = "lower(c.display_name) = lower(?)"; binds = [name]
        } else {
            throw BridgeError.invalid("pass chat_id, participant or display_name")
        }
        let rows = try store.db.query(chatSelect(store) + " WHERE " + clause + " ORDER BY last_date DESC LIMIT 11", binds) { r in
            (r.int(0), chatRow(store)(r))
        }
        guard !rows.isEmpty else { throw BridgeError.notFound("chat") }
        if rows.count > 1 {
            var candidates = rows.prefix(10).map(\.1)
            try finishChats(store, &candidates, resolve: false)
            throw BridgeError("ambiguous_identifier", "more than one chat matches; pass chat_id",
                              details: ["candidates": AnyCodable(candidates.map { $0.compactMapValues { $0 } })])
        }
        var chat = [rows[0].1]
        try finishChats(store, &chat, resolve: try p.bool("resolve_contacts") ?? true)
        return (rows[0].0, chat[0])
    }

    // MARK: Messages

    static func messageSelect(_ store: Store) -> String {
        """
        SELECT m.ROWID, m.guid, m.text, m.attributedBody, h.id, m.service, m.date, m.is_from_me,
               \(store.col("is_read", "0")), \(store.col("date_read")), \(store.col("is_sent", "0")), \(store.col("is_delivered", "0")),
               \(store.col("date_delivered")), \(store.col("error", "0")), \(store.col("cache_has_attachments", "0")),
               \(store.col("associated_message_type", "0")), \(store.col("item_type", "0")), \(store.col("date_edited")), \(store.col("date_retracted")),
               c.guid, \(store.col("thread_originator_guid")), \(store.col("destination_caller_id"))
        FROM message m
        LEFT JOIN handle h ON h.ROWID = m.handle_id
        LEFT JOIN chat_message_join cmj ON cmj.message_id = m.ROWID
        LEFT JOIN chat c ON c.ROWID = cmj.chat_id
        """
    }

    /// Message text from the plain column or the archived attributed body.
    static func text(plain: String?, archived: Data?) -> (String?, String) {
        if let plain, !plain.isEmpty { return (clean(plain), "ok") }
        guard let archived, !archived.isEmpty else { return (nil, "empty") }
        guard let decoded = TypedStream.attributedString(archived) else { return (nil, "unsupported_format") }
        return (clean(decoded), "ok")
    }

    static func clean(_ s: String) -> String {
        s.replacingOccurrences(of: "\u{FFFC}", with: "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func messageText(_ r: ReadOnlyDatabase.Row) -> (String?, String) {
        let plain = r.text(2)
        return text(plain: plain, archived: plain?.isEmpty == false ? nil : r.blob(3))
    }

    static func messageRow(_ store: Store, resolve: ((String) -> String?)?, maxText: Int) -> (ReadOnlyDatabase.Row) -> JSONObject {
        { r in
            let (body, status) = messageText(r)
            let (bounded, truncated) = MessagesOps.bounded(body, maxText)
            let fromMe = r.int(7) != 0
            let handle = r.text(4)
            var item: JSONObject = [
                "rowid": r.int(0),
                "message_id": r.text(1),
                "chat_id": r.text(19),
                "date": store.date(r.optionalInt(6)),
                "is_from_me": fromMe,
                "sender": fromMe ? nil : (["handle": handle, "name": handle.flatMap { resolve?($0) }] as JSONObject),
                "service": r.text(5),
                "text": bounded,
                "text_status": status,
                "text_truncated": truncated,
                "has_attachments": r.int(14) != 0,
                "reply_to_message_id": r.text(20),
            ]
            if fromMe {
                item["delivery"] = [
                    "sent": r.int(10) != 0,
                    "delivered": r.int(11) != 0,
                    "delivered_at": store.date(r.optionalInt(12)),
                    "error_code": r.int(13) == 0 ? nil : r.int(13),
                ] as JSONObject
                item["sent_from"] = r.text(21)
            } else {
                item["is_read"] = r.int(8) != 0
                item["read_at"] = store.date(r.optionalInt(9))
            }
            if let edited = store.date(r.optionalInt(17)) { item["edited_at"] = edited }
            if let retracted = store.date(r.optionalInt(18)) { item["unsent_at"] = retracted }
            return item
        }
    }

    static func bounded(_ s: String?, _ max: Int) -> (String?, Bool) { FootbridgeNative.bounded(s, max) }

    static func addAttachments(_ store: Store, _ items: inout [JSONObject]) throws {
        guard store.hasAttachments else { return }
        let ids = items.filter { $0["has_attachments"] as? Bool == true }.compactMap { $0["rowid"] as? Int64 }
        guard !ids.isEmpty else { return }
        let ph = ids.map { _ in "?" }.joined(separator: ",")
        var byMessage: [Int64: [JSONObject]] = [:]
        _ = try store.db.query("""
            SELECT maj.message_id, a.transfer_name, a.mime_type, a.total_bytes FROM message_attachment_join maj
            JOIN attachment a ON a.ROWID = maj.attachment_id WHERE maj.message_id IN (\(ph))
            """, ids) { r -> Int in
            byMessage[r.int(0), default: []].append(["name": r.text(1), "mime_type": r.text(2), "size_bytes": r.int(3)])
            return 0
        }
        for i in items.indices { if let id = items[i]["rowid"] as? Int64, let a = byMessage[id] { items[i]["attachments"] = a } }
    }

    static func baseFilters(_ store: Store, _ p: Params, includeReactions: Bool) -> [String] {
        var out: [String] = []
        if !includeReactions && store.has("associated_message_type") { out.append("m.associated_message_type = 0") }
        if store.has("item_type") { out.append("m.item_type = 0") }
        return out
    }

    public static func getChat(_ p: Params) throws -> Any? {
        let store = try open()
        let (rowid, chat) = try resolveChat(store, p)
        var clauses = ["cmj.chat_id = ?"] + baseFilters(store, p, includeReactions: false)
        var binds: [Any?] = [rowid]
        if let after = try p.date("after") { clauses.append("m.date >= ?"); binds.append(store.raw(after)) }
        if let before = try p.date("before") { clauses.append("m.date < ?"); binds.append(store.raw(before)) }
        let (offset, limit) = try p.page()
        let resolver = (try p.bool("resolve_contacts") ?? true) ? ContactsOps.resolver() : nil
        var items = try store.db.query(messageSelect(store) + " WHERE " + clauses.joined(separator: " AND ") +
                                       " ORDER BY m.date DESC, m.ROWID DESC LIMIT ? OFFSET ?", binds + [limit + 1, offset],
                                       row: messageRow(store, resolve: resolver, maxText: try p.int("max_text_chars") ?? 4000))
        let more = items.count > limit
        if more { items.removeLast() }
        try addAttachments(store, &items)
        for i in items.indices { items[i]["rowid"] = nil }
        return ["chat": chat, "items": items, "has_more": more, "order": "newest_first"] as JSONObject
    }

    public static func searchMessages(_ p: Params) throws -> Any? {
        let store = try open()
        var clauses = baseFilters(store, p, includeReactions: false)
        var binds: [Any?] = []
        if let chat = try p.string("chat_id") {
            clauses.append("c.guid = ?"); binds.append(chat)
        }
        if let participant = try p.string("participant") {
            let (hc, b) = try handleClause(participant)
            clauses.append("(\(hc) OR cmj.chat_id IN (SELECT chj.chat_id FROM chat_handle_join chj JOIN handle h2 ON h2.ROWID = chj.handle_id WHERE \(hc.replacingOccurrences(of: "h.id", with: "h2.id"))))")
            binds += b + b
        }
        if let sender = try p.string("sender") {
            if sender.lowercased() == "me" { clauses.append("m.is_from_me = 1") } else {
                let (hc, b) = try handleClause(sender)
                clauses.append("m.is_from_me = 0 AND \(hc)"); binds += b
            }
        }
        if let fromMe = try p.bool("is_from_me") { clauses.append("m.is_from_me = ?"); binds.append(fromMe) }
        if let service = try p.string("service") { clauses.append("lower(m.service) = lower(?)"); binds.append(service) }
        if let after = try p.date("after") { clauses.append("m.date >= ?"); binds.append(store.raw(after)) }
        if let before = try p.date("before") { clauses.append("m.date < ?"); binds.append(store.raw(before)) }
        let (offset, limit) = try p.page()
        let query = try p.string("query")?.trimmingCharacters(in: .whitespacesAndNewlines).nilIfEmpty
        let scanLimit = min(max(try p.int("scan_limit") ?? 20_000, 100), 200_000)
        let resolver = (try p.bool("resolve_contacts") ?? true) ? ContactsOps.resolver() : nil
        let maxText = try p.int("max_text_chars") ?? 2000
        let base = messageSelect(store) + (clauses.isEmpty ? "" : " WHERE " + clauses.joined(separator: " AND ")) + " ORDER BY m.date DESC, m.ROWID DESC"

        guard let query else {
            var items = try store.db.query(base + " LIMIT ? OFFSET ?", binds + [limit + 1, offset], row: messageRow(store, resolve: resolver, maxText: maxText))
            let more = items.count > limit
            if more { items.removeLast() }
            try addAttachments(store, &items)
            for i in items.indices { items[i]["rowid"] = nil }
            return ["items": items, "has_more": more] as JSONObject
        }

        // Text may live only in the archived body, so text search is a bounded newest-first scan.
        var page: [JSONObject] = []
        var scanned = 0
        var unsupported = 0
        var skipped = 0
        var more = false
        var scanLimitReached = false
        let mapper = messageRow(store, resolve: resolver, maxText: maxText)
        try store.db.scan(base + " LIMIT ?", binds + [scanLimit + 1]) { row in
            if scanned == scanLimit {
                scanLimitReached = true
                return false
            }
            scanned += 1
            let (body, status) = messageText(row)
            if status == "unsupported_format" { unsupported += 1 }
            guard let body, body.range(of: query, options: [.caseInsensitive, .diacriticInsensitive]) != nil else { return true }
            if skipped < offset {
                skipped += 1
            } else if page.count == limit {
                more = true
                return false
            } else {
                page.append(mapper(row))
            }
            return true
        }
        try addAttachments(store, &page)
        for i in page.indices { page[i]["rowid"] = nil }
        return ["items": page, "has_more": more, "scanned": scanned, "scan_limit_reached": scanLimitReached,
                "unsupported_format_count": unsupported] as JSONObject
    }

    /// New incoming messages above a ROWID checkpoint (event detection).
    public static func since(_ p: Params) throws -> Any? {
        let store = try open()
        let after = try p.int("after_rowid") ?? 0
        let limit = min(try p.int("limit") ?? 200, 500)
        let maxRow = try store.db.query("SELECT IFNULL(MAX(ROWID), 0) FROM message") { $0.int(0) }.first ?? 0
        if try p.bool("checkpoint_only") == true { return ["max_rowid": maxRow, "items": []] as JSONObject }
        let clauses = ["m.ROWID > ?"] + baseFilters(store, p, includeReactions: false)
        var items = try store.db.query(messageSelect(store) + " WHERE " + clauses.joined(separator: " AND ") + " ORDER BY m.ROWID ASC LIMIT ?",
                                       [after, limit], row: messageRow(store, resolve: (try p.bool("resolve_contacts") ?? true) ? ContactsOps.resolver() : nil,
                                                       maxText: max(0, min(try p.int("max_text") ?? 100_000, 100_000))))
        try addAttachments(store, &items)
        return ["items": items, "max_rowid": maxRow] as JSONObject
    }

    // MARK: Sending

    static let sendScript = """
    const app = Application("Messages");
    function main(input) {
      let target = null;
      if (input.chat_id) {
        try { target = app.chats.byId(input.chat_id); target.id(); } catch (e) { return {__error: {code: "not_found", message: "chat was not found"}}; }
      } else {
        const wanted = input.service === "SMS" ? "SMS" : (input.service === "RCS" ? "RCS" : "iMessage");
        let account = null;
        const accounts = app.accounts();
        for (const a of accounts) { try { if (String(a.serviceType()) === wanted && a.enabled()) { account = a; break; } } catch (e) {} }
        if (!account) return {__error: {code: "service_unavailable", message: wanted + " is not set up or enabled in Messages"}};
        try { target = account.participants.byName(input.to); target.id(); }
        catch (e) {
          try { const m = account.participants.whose({handle: input.to})(); if (m.length) target = m[0]; } catch (e2) {}
        }
        if (!target) return {__error: {code: "not_found", message: "the recipient could not be addressed through " + wanted}};
      }
      app.send(input.text, {to: target});
      return {status: "accepted_locally"};
    }
    """

    /// messages.send {items: [{chat_id? | to, service?, text}]}: sequential, never retried.
    public static func send(_ p: Params) throws -> Any? {
        let items = try p.objects("items")
        guard (1...10).contains(items.count) else { throw BridgeError.invalid("pass 1-10 messages") }
        for item in items {
            guard let text = try item.string("text"), !text.isEmpty, text.count <= 20_000 else { throw BridgeError.invalid("each message needs text (at most 20000 characters)") }
            let chat = try item.string("chat_id"), to = try item.string("to")
            guard chat != nil || to != nil else { throw BridgeError.invalid("each message needs chat_id or to") }
        }
        var results: [JSONObject] = []
        var halted = false
        for (i, item) in items.enumerated() {
            if halted { results.append(["index": i, "status": "not_attempted"]); continue }
            let started = Date()
            do {
                _ = try Scripting.run(sendScript, params: [
                    "chat_id": try item.string("chat_id"), "to": try item.string("to"),
                    "service": try item.string("service"), "text": try item.string("text"),
                ], timeout: 30, app: "Messages")
                results.append(["index": i, "status": "accepted_locally", "accepted_at": ISO.string(started)])
            } catch let e as BridgeError where e.code == "timeout" || e.code == "outcome_unknown" {
                results.append(["index": i, "status": "unknown", "error": ["code": e.code, "message": "Messages did not confirm whether this message was accepted; check the conversation before resending"] as JSONObject])
                halted = true
            } catch let e as BridgeError {
                results.append(["index": i, "status": "failed", "error": ["code": e.code, "message": e.message] as JSONObject])
                if e.code == "automation_denied" { halted = true }
            }
        }
        return ["items": results] as JSONObject
    }
}
