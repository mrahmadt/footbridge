import AppKit
import Foundation

public enum MailOps {
    // MARK: Envelope Index (read-only)

    static var databaseOverride: String?

    static func envelopeIndexPath() throws -> String {
        if let databaseOverride { return databaseOverride }
        let base = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Mail")
        guard let entries = try? FileManager.default.contentsOfDirectory(atPath: base.path) else {
            throw BridgeError("full_disk_access_required", "Full Disk Access is required to search Mail. Allow Footbridge in System Settings → Privacy & Security → Full Disk Access.")
        }
        let versions = entries.compactMap { name -> Int? in
            guard name.hasPrefix("V"), let n = Int(name.dropFirst()) else { return nil }
            return n
        }.sorted(by: >)
        for v in versions {
            let path = base.appendingPathComponent("V\(v)/MailData/Envelope Index").path
            if FileManager.default.fileExists(atPath: path) { return path }
        }
        throw BridgeError("source_unavailable", "Mail has not been set up on this Mac")
    }

    static let schema: [String: [String]] = [
        "messages": ["ROWID", "subject", "sender", "date_received", "date_sent", "mailbox", "read", "flagged", "deleted", "conversation_id", "global_message_id"],
        "subjects": ["ROWID", "subject"],
        "addresses": ["ROWID", "address", "comment"],
        "recipients": ["message", "type", "address"],
        "mailboxes": ["ROWID", "url"],
    ]

    struct Index {
        let db: ReadOnlyDatabase
        let hasSummaries: Bool
        let hasGlobal: Bool
        let hasAttachments: Bool
        let hasSubjectPrefix: Bool
    }

    static func open() throws -> Index {
        let db = try ReadOnlyDatabase(path: try envelopeIndexPath())
        let found = try db.require(schema)
        let summaries = try db.columns("summaries")
        let global = try db.columns("message_global_data")
        let attachments = try db.columns("attachments")
        return Index(
            db: db,
            hasSummaries: found["messages"]?.contains("summary") == true && summaries.contains("summary"),
            hasGlobal: global.contains("message_id_header"),
            hasAttachments: attachments.contains("message") && attachments.contains("name"),
            hasSubjectPrefix: found["messages"]?.contains("subject_prefix") == true
        )
    }

    /// Splits a mailbox URL ("imap://ACCOUNT-UUID/Path/To%20Box") into account id and path.
    static func location(_ url: String?) -> (account: String?, path: String?) {
        guard let url, let comps = URLComponents(string: url) else { return (nil, nil) }
        var path = comps.percentEncodedPath
        if path.hasPrefix("/") { path.removeFirst() }
        return (comps.host?.uppercased(), path.removingPercentEncoding ?? path)
    }

    static func select(_ idx: Index) -> String {
        """
        SELECT m.ROWID, \(idx.hasSubjectPrefix ? "m.subject_prefix" : "NULL"), s.subject, a.address, a.comment, m.date_received, m.date_sent,
               mb.url, m.read, m.flagged, m.conversation_id, \(idx.hasGlobal ? "g.message_id_header" : "NULL"),
               \(idx.hasSummaries ? "su.summary" : "NULL"), m.deleted
        FROM messages m
        LEFT JOIN subjects s ON s.ROWID = m.subject
        LEFT JOIN addresses a ON a.ROWID = m.sender
        LEFT JOIN mailboxes mb ON mb.ROWID = m.mailbox
        \(idx.hasGlobal ? "LEFT JOIN message_global_data g ON g.ROWID = m.global_message_id" : "")
        \(idx.hasSummaries ? "LEFT JOIN summaries su ON su.ROWID = m.summary" : "")
        """
    }

    static func row(_ r: ReadOnlyDatabase.Row) -> JSONObject {
        let (account, mailbox) = location(r.text(7))
        let subject = (r.text(1) ?? "") + (r.text(2) ?? "")
        let (snippet, _) = bounded(r.text(12)?.trimmingCharacters(in: .whitespacesAndNewlines), 300)
        return [
            "message_id": r.int(0),
            "subject": subject,
            "from": ["address": r.text(3), "name": r.text(4)?.nilIfEmpty] as JSONObject,
            "date_received": r.optionalInt(5).map { ISO.string(Date(timeIntervalSince1970: TimeInterval($0))) },
            "date_sent": r.optionalInt(6).map { ISO.string(Date(timeIntervalSince1970: TimeInterval($0))) },
            "account_id": account,
            "mailbox": mailbox,
            "read": r.int(8) != 0,
            "flagged": r.int(9) != 0,
            "conversation_id": r.optionalInt(10),
            "internet_message_id": r.text(11),
            "snippet": snippet,
            "deleted": r.int(13) != 0,
        ]
    }

    static func addRecipients(_ idx: Index, _ items: inout [JSONObject]) throws {
        let ids = items.compactMap { $0["message_id"] as? Int64 }
        guard !ids.isEmpty else { return }
        let placeholders = ids.map { _ in "?" }.joined(separator: ",")
        var byMessage: [Int64: [String: [JSONObject]]] = [:]
        _ = try idx.db.query("""
            SELECT r.message, r.type, a.address, a.comment FROM recipients r
            JOIN addresses a ON a.ROWID = r.address WHERE r.message IN (\(placeholders)) ORDER BY r.message, r.type, r.ROWID
            """, ids) { r -> Int in
            let kind = r.int(1) == 1 ? "cc" : (r.int(1) == 2 ? "bcc" : "to")
            byMessage[r.int(0), default: [:]][kind, default: []].append(["address": r.text(2), "name": r.text(3)?.nilIfEmpty])
            return 0
        }
        var attachments: [Int64: [String]] = [:]
        if idx.hasAttachments {
            _ = try idx.db.query("SELECT message, name FROM attachments WHERE message IN (\(placeholders))", ids) { r -> Int in
                attachments[r.int(0), default: []].append(r.text(1) ?? "")
                return 0
            }
        }
        for i in items.indices {
            guard let id = items[i]["message_id"] as? Int64 else { continue }
            items[i]["to"] = byMessage[id]?["to"] ?? []
            items[i]["cc"] = byMessage[id]?["cc"] ?? []
            if idx.hasAttachments { items[i]["attachment_names"] = attachments[id] ?? [] }
        }
    }

    public static func search(_ p: Params) throws -> Any? {
        let idx = try open()
        var clauses: [String] = []
        var binds: [Any?] = []
        // Mail stores "Re: "/"Fwd: " apart from the base subject; match what results display.
        let subjectExpr = idx.hasSubjectPrefix ? "(COALESCE(m.subject_prefix, '') || COALESCE(s.subject, ''))" : "s.subject"
        if !(try p.bool("include_deleted") ?? false) { clauses.append("m.deleted = 0") }
        if let q = try p.string("query")?.trimmingCharacters(in: .whitespaces), !q.isEmpty {
            var parts = ["\(subjectExpr) LIKE ? ESCAPE '\\'", "a.address LIKE ? ESCAPE '\\'", "a.comment LIKE ? ESCAPE '\\'"]
            binds += [likePattern(q), likePattern(q), likePattern(q)]
            if idx.hasSummaries { parts.append("su.summary LIKE ? ESCAPE '\\'"); binds.append(likePattern(q)) }
            clauses.append("(" + parts.joined(separator: " OR ") + ")")
        }
        if let s = try p.string("subject"), !s.isEmpty { clauses.append("\(subjectExpr) LIKE ? ESCAPE '\\'"); binds.append(likePattern(s)) }
        if let f = try p.string("from"), !f.isEmpty {
            clauses.append("(a.address LIKE ? ESCAPE '\\' OR a.comment LIKE ? ESCAPE '\\')")
            binds += [likePattern(f), likePattern(f)]
        }
        if let t = try p.string("to"), !t.isEmpty {
            clauses.append("m.ROWID IN (SELECT r.message FROM recipients r JOIN addresses ra ON ra.ROWID = r.address WHERE ra.address LIKE ? ESCAPE '\\' OR ra.comment LIKE ? ESCAPE '\\')")
            binds += [likePattern(t), likePattern(t)]
        }
        if let account = try p.string("account_id") {
            let tail = "upper(substr(mb.url, instr(mb.url, '://') + 3))"
            if let mailbox = try p.string("mailbox") {
                clauses.append("\(tail) = upper(?)")
                binds.append(account + "/" + (mailbox.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? mailbox))
            } else {
                clauses.append("\(tail) LIKE upper(?) ESCAPE '\\'")
                binds.append(String(likePattern(account + "/").dropFirst()))
            }
        } else if try p.string("mailbox") != nil {
            throw BridgeError.invalid("mailbox requires account_id")
        }
        if let after = try p.date("date_after") { clauses.append("m.date_received >= ?"); binds.append(Int64(after.timeIntervalSince1970)) }
        if let before = try p.date("date_before") { clauses.append("m.date_received < ?"); binds.append(Int64(before.timeIntervalSince1970)) }
        if try p.bool("unread_only") == true { clauses.append("m.read = 0") }
        if try p.bool("flagged_only") == true { clauses.append("m.flagged = 1") }
        let (offset, limit) = try p.page()
        let sql = select(idx) + (clauses.isEmpty ? "" : " WHERE " + clauses.joined(separator: " AND ")) +
            " ORDER BY m.date_received DESC, m.ROWID DESC LIMIT ? OFFSET ?"
        var items = try idx.db.query(sql, binds + [limit + 1, offset], row: row)
        let more = items.count > limit
        if more { items.removeLast() }
        try addRecipients(idx, &items)
        return ["items": items, "has_more": more] as JSONObject
    }

    public static func thread(_ p: Params) throws -> Any? {
        let idx = try open()
        let id = try p.int("message_id") ?? { throw BridgeError.invalid("message_id is required") }()
        let conv = try idx.db.query("SELECT conversation_id FROM messages WHERE ROWID = ?", [id]) { $0.optionalInt(0) }
        guard let first = conv.first else { throw BridgeError.notFound("message") }
        let (offset, limit) = try p.page()
        var items: [JSONObject]
        if let c = first, c != 0 {
            items = try idx.db.query(select(idx) + " WHERE m.conversation_id = ? AND m.deleted = 0 ORDER BY m.date_received ASC, m.ROWID ASC LIMIT ? OFFSET ?", [c, limit + 1, offset], row: row)
        } else {
            items = try idx.db.query(select(idx) + " WHERE m.ROWID = ?", [id], row: row)
        }
        let more = items.count > limit
        if more { items.removeLast() }
        try addRecipients(idx, &items)
        return ["items": items, "has_more": more, "conversation_id": first] as JSONObject
    }

    /// Returns index metadata for specific messages (location needed for scripting).
    static func locate(_ ids: [Int]) throws -> [Int: JSONObject] {
        let idx = try open()
        let placeholders = ids.map { _ in "?" }.joined(separator: ",")
        var items = try idx.db.query(select(idx) + " WHERE m.ROWID IN (\(placeholders))", ids, row: row)
        try addRecipients(idx, &items)
        var out: [Int: JSONObject] = [:]
        for item in items { if let id = item["message_id"] as? Int64 { out[Int(id)] = item } }
        return out
    }

    /// Reads new messages above a row-id checkpoint (for event detection).
    public static func since(_ p: Params) throws -> Any? {
        let idx = try open()
        let after = try p.int("after_message_id") ?? 0
        let limit = min(try p.int("limit") ?? 200, 500)
        let maxRow = try idx.db.query("SELECT IFNULL(MAX(ROWID), 0) FROM messages") { $0.int(0) }.first ?? 0
        if try p.bool("checkpoint_only") == true { return ["max_message_id": maxRow, "items": []] as JSONObject }
        var items = try idx.db.query(select(idx) + " WHERE m.ROWID > ? ORDER BY m.ROWID ASC LIMIT ?", [after, limit], row: row)
        try addRecipients(idx, &items)
        return ["items": items, "max_message_id": maxRow] as JSONObject
    }

    /// mail.index_mailboxes {account_names}: every mailbox in Mail's index as the account id and
    /// path that webhook filters match. Account names come from Mail only when it is already
    /// running, so listing never launches Mail or asks for Automation access.
    public static func indexMailboxes(_ p: Params) throws -> Any? {
        let idx = try open()
        var seen = Set<String>()
        var items: [JSONObject] = []
        _ = try idx.db.query("SELECT url FROM mailboxes ORDER BY ROWID LIMIT 5000") { r -> Int in
            let (account, path) = location(r.text(0))
            if let account, let path, !path.isEmpty, seen.insert(account + "/" + path).inserted {
                items.append(["account_id": account, "mailbox": path])
            }
            return 0
        }
        var accounts: [Any] = []
        if try p.bool("account_names") == true,
           !NSRunningApplication.runningApplications(withBundleIdentifier: "com.apple.mail").isEmpty,
           let r = try? script(accountsScript, [:], timeout: 20) {
            accounts = r["items"] as? [Any] ?? []
        }
        return ["items": items, "accounts": accounts] as JSONObject
    }

    // MARK: Scripting

    static let common = """
    const app = Application("Mail");
    function fail(code, message) { return {__error: {code: code, message: message}}; }
    function findMailbox(accountId, path) {
      let acct = null;
      if (accountId) {
        try { acct = app.accounts.byId(accountId); acct.id(); } catch (e) { acct = null; }
        if (!acct) {
          const ids = app.accounts.id();
          for (const id of ids) { if (String(id).toUpperCase() === String(accountId).toUpperCase()) { acct = app.accounts.byId(id); break; } }
        }
      }
      const tries = [];
      if (acct) { tries.push(() => acct.mailboxes.byName(path)); const leaf = path.split("/").pop(); tries.push(() => acct.mailboxes.byName(leaf)); }
      tries.push(() => app.mailboxes.byName(path));
      for (const t of tries) { try { const mb = t(); mb.name(); return mb; } catch (e) {} }
      return null;
    }
    function findMessage(loc) {
      const mb = findMailbox(loc.account_id, loc.mailbox);
      if (!mb) return null;
      try { const m = mb.messages.byId(loc.message_id); m.id(); return m; } catch (e) { return null; }
    }
    function mailboxPath(mb) {
      const parts = [];
      let cur = mb;
      for (let i = 0; i < 12; i++) {
        try { parts.unshift(cur.name()); } catch (e) { break; }
        let parent;
        try { parent = cur.container(); if (parent.class() !== "container" && parent.class() !== "mailbox") break; } catch (e) { break; }
        cur = parent;
      }
      return parts.join("/");
    }
    function upper(v) { return v === null || v === undefined ? null : String(v).toUpperCase(); }
    function boxKey(mb) {
      let acct = null;
      try { acct = upper(mb.account.id()); } catch (e) {}
      return {name: mb.name(), account: acct};
    }
    // A unified special mailbox (Trash, Drafts) lists each account's mailbox; with one account it may be that mailbox itself.
    function specialBoxes(unified) {
      const out = [];
      try {
        const boxes = unified.mailboxes;
        const n = boxes.length;
        for (let i = 0; i < n; i++) { try { out.push(boxKey(boxes[i])); } catch (e) {} }
        if (n === 0) out.push(boxKey(unified));
      } catch (e) {}
      return out;
    }
    function trashBoxes() { return specialBoxes(app.trashMailbox); }
    function inBoxes(m, boxes) {
      try {
        const k = boxKey(m.mailbox());
        return boxes.some(t => t.name === k.name && (t.account === null || k.account === null || t.account === k.account));
      } catch (e) { return false; }
    }
    function inTrash(m, trash) { return inBoxes(m, trash); }
    """

    static let accountsScript = common + """
    function main(input) {
      const a = app.accounts;
      const ids = a.id(), names = a.name(), users = a.userName(), emails = a.emailAddresses(), enabled = a.enabled(), types = a.accountType(), full = a.fullName();
      return {items: ids.map((id, i) => ({account_id: String(id).toUpperCase(), name: names[i], user_name: users[i], full_name: full[i] || null,
        email_addresses: emails[i] || [], enabled: enabled[i], account_type: String(types[i])}))};
    }
    """

    static let mailboxesScript = common + """
    function main(input) {
      const out = [];
      const a = app.accounts;
      const ids = a.id(), names = a.name();
      for (let i = 0; i < ids.length; i++) {
        if (input.account_id && String(ids[i]).toUpperCase() !== String(input.account_id).toUpperCase()) continue;
        const boxes = a.byId(ids[i]).mailboxes;
        const bn = boxes.name(), unread = boxes.unreadCount();
        for (let j = 0; j < bn.length; j++) {
          let path = bn[j];
          try { path = mailboxPath(boxes[j]); } catch (e) {}
          out.push({account_id: String(ids[i]).toUpperCase(), account: names[i], mailbox: path, name: bn[j], unread_count: unread[j]});
        }
      }
      return {items: out};
    }
    """

    static let sourceScript = common + """
    function main(input) {
      const out = [];
      for (const loc of input.items) {
        const m = findMessage(loc);
        if (!m) { out.push({message_id: loc.message_id, error: {code: "not_found", message: "message was not found in Mail"}}); continue; }
        let src = null;
        try { src = m.source(); } catch (e) { out.push({message_id: loc.message_id, error: {code: "unavailable", message: "the message content is not available"}}); continue; }
        if (src && src.length > input.max_chars) { out.push({message_id: loc.message_id, error: {code: "too_large", message: "the message exceeds the size limit"}}); continue; }
        out.push({message_id: loc.message_id, source: src});
      }
      return {items: out};
    }
    """

    static let composeScript = common + """
    function addRecipients(msg, kind, list) {
      for (const addr of (list || [])) {
        const r = kind === "to" ? app.ToRecipient({address: addr}) : (kind === "cc" ? app.CcRecipient({address: addr}) : app.BccRecipient({address: addr}));
        msg[kind === "to" ? "toRecipients" : (kind === "cc" ? "ccRecipients" : "bccRecipients")].push(r);
      }
    }
    function attach(msg, paths) {
      for (const p of (paths || [])) {
        msg.content.paragraphs.push(app.Attachment({fileName: Path(p)}));
      }
    }
    function finish(msg, send) {
      if (send) { const ok = msg.send(); return {status: ok === false ? "failed" : "accepted_locally"}; }
      msg.save();
      return {status: "draft_saved"};
    }
    function main(input) {
      let msg;
      if (input.mode === "new") {
        const props = {subject: input.subject || "", content: input.body || "", visible: !!input.open_window};
        if (input.sender) props.sender = input.sender;
        msg = app.OutgoingMessage(props);
        app.outgoingMessages.push(msg);
      } else {
        const orig = findMessage(input.original);
        if (!orig) return fail("not_found", "the original message was not found in Mail");
        if (inBoxes(orig, trashBoxes())) return fail("unsupported_operation", "the original message is in Trash; move it out of Trash in Mail before replying or forwarding");
        if (inBoxes(orig, specialBoxes(app.draftsMailbox))) return fail("unsupported_operation", "the original message is an unsent draft; open it in Mail to edit it instead of replying or forwarding");
        if (input.mode === "reply") msg = orig.reply({openingWindow: !!input.open_window, replyToAll: !!input.reply_all});
        else msg = orig.forward({openingWindow: !!input.open_window});
        if (input.body) { let existing = ""; try { existing = msg.content() || ""; } catch (e) {} msg.content = input.body + (existing ? "\\n\\n" + existing : ""); }
        if (input.sender) msg.sender = input.sender;
      }
      addRecipients(msg, "to", input.to);
      addRecipients(msg, "cc", input.cc);
      addRecipients(msg, "bcc", input.bcc);
      attach(msg, input.attachments);
      if (input.attachments && input.attachments.length) delay(0.5);
      const r = finish(msg, input.send);
      try { r.outgoing_id = msg.id(); } catch (e) {}
      return r;
    }
    """

    static let mutateScript = common + """
    function main(input) {
      const out = [];
      const trash = input.action === "delete" ? trashBoxes() : [];
      let target = null;
      if (input.action === "move") {
        target = findMailbox(input.target_account_id, input.target_mailbox);
        if (!target) return fail("not_found", "the destination mailbox was not found");
      }
      for (const loc of input.items) {
        const m = findMessage(loc);
        if (!m) { out.push({message_id: loc.message_id, status: "not_found"}); continue; }
        try {
          if (input.action === "read") m.readStatus = input.value;
          else if (input.action === "flag") m.flaggedStatus = input.value;
          else if (input.action === "move") app.move(m, {to: target});
          else if (input.action === "delete") {
            if (inTrash(m, trash)) { out.push({message_id: loc.message_id, status: "already_in_trash"}); continue; }
            app.delete(m);
          }
          out.push({message_id: loc.message_id, status: "ok"});
        } catch (e) {
          out.push({message_id: loc.message_id, status: "failed"});
        }
      }
      return {items: out};
    }
    """

    static func script(_ source: String, _ params: JSONObject, timeout: TimeInterval = 60) throws -> [String: Any] {
        guard let r = try Scripting.run(source, params: params, timeout: timeout, app: "Mail") as? [String: Any] else {
            throw BridgeError("app_unavailable", "Mail returned an unexpected result")
        }
        return r
    }

    public static func accounts(_ p: Params) throws -> Any? { try script(accountsScript, [:]) }

    public static func mailboxes(_ p: Params) throws -> Any? {
        try script(mailboxesScript, ["account_id": try p.string("account_id")], timeout: 90)
    }

    static func locations(_ p: Params, key: String = "message_ids", max: Int = 50) throws -> ([Int], [Int: JSONObject]) {
        var ids: [Int] = []
        if p.raw[key] is [Any] { ids = try p.ints(key) } else if let single = try p.int(key) { ids = [single] }
        if ids.isEmpty, key != "message_id", !(p.raw["message_id"] is [Any]), let single = try p.int("message_id") { ids = [single] }
        guard !ids.isEmpty, ids.count <= max else { throw BridgeError.invalid("pass 1-\(max) message ids") }
        return (ids, try locate(ids))
    }

    static func scriptLocation(_ meta: JSONObject) -> JSONObject {
        ["message_id": meta["message_id"], "account_id": meta["account_id"], "mailbox": meta["mailbox"]]
    }

    /// mail.get {message_ids, max_bytes}: index metadata plus raw RFC 822 source.
    public static func get(_ p: Params) throws -> Any? {
        let (ids, metas) = try locations(p, max: 20)
        let maxChars = try p.int("max_bytes") ?? 15_000_000
        let found = ids.compactMap { metas[$0] }
        var sources: [Int: [String: Any]] = [:]
        if !found.isEmpty {
            let r = try script(sourceScript, ["items": found.map(scriptLocation), "max_chars": maxChars], timeout: 120)
            for item in r["items"] as? [[String: Any]] ?? [] {
                if let id = (item["message_id"] as? NSNumber)?.intValue { sources[id] = item }
            }
        }
        let items: [JSONObject] = ids.map { id in
            guard var meta = metas[id] else { return ["message_id": id, "error": ["code": "not_found", "message": "message was not found"] as JSONObject] }
            if let s = sources[id] {
                meta["source"] = s["source"] as? String
                if let e = s["error"] { meta["error"] = e }
            }
            return meta
        }
        return ["items": items] as JSONObject
    }

    /// mail.compose {mode: new|reply|forward, ...}. Non-idempotent when send is true.
    public static func compose(_ p: Params) throws -> Any? {
        let mode = try p.string("mode") ?? "new"
        guard ["new", "reply", "forward"].contains(mode) else { throw BridgeError.invalid("invalid mode") }
        var original: JSONObject?
        if mode != "new" {
            let (ids, metas) = try locations(p, key: "message_id", max: 1)
            guard let meta = metas[ids[0]] else { throw BridgeError.notFound("message") }
            original = scriptLocation(meta)
        }
        let send = try p.bool("send") ?? false
        let to = try p.strings("to"), cc = try p.strings("cc"), bcc = try p.strings("bcc")
        if send && mode != "reply" && to.isEmpty { throw BridgeError.invalid("at least one recipient is required to send") }
        let input: JSONObject = [
            "mode": mode, "original": original, "to": to, "cc": cc, "bcc": bcc,
            "subject": try p.string("subject"), "body": try p.string("body"), "sender": try p.string("sender"),
            "attachments": try p.strings("attachment_paths"), "send": send, "reply_all": try p.bool("reply_all") ?? false,
            "open_window": try p.bool("open_window") ?? false,
        ]
        do {
            return try script(composeScript, input, timeout: 60)
        } catch let error as BridgeError where error.code == "timeout" {
            if send { throw BridgeError("outcome_unknown", "Mail did not confirm the send before the time limit; check Sent and Outbox before retrying") }
            throw BridgeError("timeout", "Mail did not finish the draft before the time limit. Mail may be showing a dialog or be busy; check Mail and its Drafts mailbox before retrying")
        }
    }

    /// mail.mutate {action: read|flag|move|delete, message_ids, value?, target_account_id?, target_mailbox?}
    public static func mutate(_ p: Params) throws -> Any? {
        let action = try p.requiredString("action")
        guard ["read", "flag", "move", "delete"].contains(action) else { throw BridgeError.invalid("invalid action") }
        let (ids, metas) = try locations(p, max: 100)
        let found = ids.compactMap { metas[$0] }
        var results: [Int: String] = [:]
        if !found.isEmpty {
            let r = try script(mutateScript, [
                "action": action, "items": found.map(scriptLocation), "value": try p.bool("value") ?? true,
                "target_account_id": try p.string("target_account_id"), "target_mailbox": try p.string("target_mailbox"),
            ], timeout: 120)
            for item in r["items"] as? [[String: Any]] ?? [] {
                if let id = (item["message_id"] as? NSNumber)?.intValue { results[id] = item["status"] as? String }
            }
        }
        return ["items": ids.map { ["message_id": $0, "status": results[$0] ?? "not_found"] as JSONObject }] as JSONObject
    }

    public static func open(_ p: Params) throws -> Any? {
        let (ids, metas) = try locations(p, key: "message_id", max: 1)
        guard let meta = metas[ids[0]], let header = meta["internet_message_id"] as? String, !header.isEmpty else {
            throw BridgeError("unsupported_operation", "this message cannot be opened because it has no Message-ID")
        }
        var bare = header.trimmingCharacters(in: .whitespaces)
        if bare.hasPrefix("<") { bare.removeFirst() }
        if bare.hasSuffix(">") { bare.removeLast() }
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/?#<>%")
        guard let encoded = ("<" + bare + ">").addingPercentEncoding(withAllowedCharacters: allowed),
              let url = URL(string: "message://" + encoded) else { throw BridgeError("unsupported_operation", "this message cannot be opened") }
        guard NSWorkspace.shared.open(url) else { throw BridgeError("app_unavailable", "Mail could not open the message") }
        return ["opened": true] as JSONObject
    }
}
