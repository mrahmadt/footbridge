import SQLite3
import XCTest
@testable import FootbridgeNative

/// Minimal writer for synthetic fixture databases.
final class FixtureDB {
    var handle: OpaquePointer?
    let path: String

    init(_ name: String) throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("footbridge-fixtures-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        path = dir.appendingPathComponent(name).path
        guard sqlite3_open(path, &handle) == SQLITE_OK else { throw NSError(domain: "fixture", code: 1) }
    }

    deinit {
        sqlite3_close(handle)
        let directory = URL(fileURLWithPath: path).deletingLastPathComponent()
        do {
            try FileManager.default.removeItem(at: directory)
        } catch {
            XCTFail("Could not remove temporary fixture directory: \(error)")
        }
    }

    func exec(_ sql: String) {
        var err: UnsafeMutablePointer<CChar>?
        if sqlite3_exec(handle, sql, nil, nil, &err) != SQLITE_OK {
            XCTFail("fixture SQL failed: \(String(cString: err!)) in \(sql)")
        }
    }

    func insert(_ sql: String, _ values: [Any?]) {
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(handle, sql, -1, &stmt, nil) == SQLITE_OK else { return XCTFail("prepare failed: \(sql)") }
        defer { sqlite3_finalize(stmt) }
        let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)
        for (i, v) in values.enumerated() {
            let idx = Int32(i + 1)
            switch v {
            case nil: sqlite3_bind_null(stmt, idx)
            case let x as Int: sqlite3_bind_int64(stmt, idx, Int64(x))
            case let x as Int64: sqlite3_bind_int64(stmt, idx, x)
            case let x as String: sqlite3_bind_text(stmt, idx, x, -1, transient)
            case let x as Data: _ = x.withUnsafeBytes { sqlite3_bind_blob(stmt, idx, $0.baseAddress, Int32(x.count), transient) }
            default: XCTFail("unsupported fixture value")
            }
        }
        XCTAssertEqual(sqlite3_step(stmt), SQLITE_DONE)
    }
}

func obj(_ v: Any?) -> JSONObject { v as? JSONObject ?? [:] }
func items(_ v: Any?) -> [JSONObject] { obj(v)["items"] as? [JSONObject] ?? [] }
func params(_ d: [String: Any]) -> Params { Params(d) }

final class MessagesReaderTests: XCTestCase {
    var fixture: FixtureDB!
    let base: Int64 = 800_000_000 // seconds after 2001-01-01

    func ns(_ seconds: Int64) -> Int64 { (base + seconds) * 1_000_000_000 }

    override func setUpWithError() throws {
        fixture = try FixtureDB("chat.db")
        fixture.exec("""
        PRAGMA journal_mode=WAL;
        CREATE TABLE handle (ROWID INTEGER PRIMARY KEY, id TEXT, service TEXT);
        CREATE TABLE chat (ROWID INTEGER PRIMARY KEY, guid TEXT, chat_identifier TEXT, service_name TEXT, display_name TEXT, style INTEGER);
        CREATE TABLE chat_handle_join (chat_id INTEGER, handle_id INTEGER);
        CREATE TABLE chat_message_join (chat_id INTEGER, message_id INTEGER, message_date INTEGER);
        CREATE TABLE message (ROWID INTEGER PRIMARY KEY, guid TEXT, text TEXT, attributedBody BLOB, handle_id INTEGER, service TEXT,
            date INTEGER, is_from_me INTEGER, is_read INTEGER, date_read INTEGER, is_sent INTEGER, is_delivered INTEGER, date_delivered INTEGER,
            error INTEGER, cache_has_attachments INTEGER, associated_message_type INTEGER DEFAULT 0, item_type INTEGER DEFAULT 0,
            date_edited INTEGER, date_retracted INTEGER, thread_originator_guid TEXT, destination_caller_id TEXT);
        CREATE TABLE attachment (ROWID INTEGER PRIMARY KEY, filename TEXT, transfer_name TEXT, mime_type TEXT, total_bytes INTEGER);
        CREATE TABLE message_attachment_join (message_id INTEGER, attachment_id INTEGER);
        INSERT INTO handle VALUES (1, '+15550101234', 'iMessage'), (2, 'friend@example.com', 'iMessage');
        INSERT INTO chat VALUES (1, 'iMessage;-;+15550101234', '+15550101234', 'iMessage', '', 45),
                                (2, 'iMessage;+;chat-test-group', 'chat-test-group', 'iMessage', 'Test Group', 43);
        INSERT INTO chat_handle_join VALUES (1, 1), (2, 1), (2, 2);
        INSERT INTO attachment VALUES (1, '/private/should/never/leak.jpg', 'photo.jpg', 'image/jpeg', 2048);
        """)
        let archived = NSArchiver.archivedData(withRootObject: NSAttributedString(string: "archived hello café"))
        let rows: [[Any?]] = [
            [1, "G1", "Hi from phone", nil, 1, "iMessage", ns(10), 0, 1, ns(20), 0, 0, nil, 0, 0, 0, 0, nil, nil, nil, nil],
            [2, "G2", "Reply from me", nil, 0, "iMessage", ns(30), 1, 0, nil, 1, 1, ns(31), 0, 0, 0, 0, nil, nil, nil, "+15550009999"],
            [3, "G3", nil, archived, 1, "iMessage", ns(40), 0, 0, nil, 0, 0, nil, 0, 1, 0, 0, nil, nil, nil, nil],
            [4, "G4", "Loved “Hi from phone”", nil, 1, "iMessage", ns(50), 0, 0, nil, 0, 0, nil, 0, 0, 2000, 0, nil, nil, nil, nil],
            [5, "G5", nil, Data([0x04, 0x0b, 0x01, 0x02]), 2, "iMessage", ns(60), 0, 0, nil, 0, 0, nil, 0, 0, 0, 0, nil, nil, nil, nil],
            [6, "G6", "group hello", nil, 2, "iMessage", ns(70), 0, 0, nil, 0, 0, nil, 0, 0, 0, 0, nil, nil, "G1", nil],
        ]
        for r in rows {
            fixture.insert("INSERT INTO message VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", r)
        }
        fixture.exec("""
        INSERT INTO chat_message_join VALUES (1, 1, \(ns(10))), (1, 2, \(ns(30))), (1, 3, \(ns(40))), (1, 4, \(ns(50))), (2, 5, \(ns(60))), (2, 6, \(ns(70)));
        INSERT INTO message_attachment_join VALUES (3, 1);
        """)
        MessagesOps.databaseOverride = fixture.path
    }

    override func tearDown() { MessagesOps.databaseOverride = nil }

    func testSearchChatsOrdersByActivityAndListsParticipants() throws {
        let chats = items(try MessagesOps.searchChats(params(["resolve_contacts": false])))
        XCTAssertEqual(chats.map { $0["chat_id"] as? String }, ["iMessage;+;chat-test-group", "iMessage;-;+15550101234"])
        XCTAssertEqual(chats[0]["is_group"] as? Bool, true)
        XCTAssertEqual((chats[0]["participants"] as? [JSONObject])?.count, 2)
        XCTAssertNil(chats[0]["rowid"] ?? nil)
        let byPhone = items(try MessagesOps.searchChats(params(["participant": "(555) 010-1234", "is_group": false, "resolve_contacts": false])))
        XCTAssertEqual(byPhone.count, 1)
    }

    func testGetChatDecodesArchivedBodiesSkipsReactionsAndHidesPaths() throws {
        let result = obj(try MessagesOps.getChat(params(["chat_id": "iMessage;-;+15550101234", "resolve_contacts": false])))
        let msgs = result["items"] as? [JSONObject] ?? []
        XCTAssertEqual(msgs.map { $0["message_id"] as? String }, ["G3", "G2", "G1"])
        XCTAssertEqual(msgs[0]["text"] as? String, "archived hello café")
        let attachment = (msgs[0]["attachments"] as? [JSONObject])?.first
        XCTAssertEqual(attachment?["name"] as? String, "photo.jpg")
        XCTAssertNil(attachment?["filename"] ?? nil)
        XCTAssertFalse(String(describing: jsonValue(result)).contains("/private/should"))
        let mine = msgs[1]
        XCTAssertEqual(mine["is_from_me"] as? Bool, true)
        XCTAssertEqual(obj(mine["delivery"])["delivered"] as? Bool, true)
        XCTAssertEqual(msgs[2]["date"] as? String, ISO.string(Date(timeIntervalSince1970: TimeInterval(base + 10) + 978_307_200)))
    }

    func testParticipantResolutionIsAmbiguousOnlyWhenNeeded() throws {
        XCTAssertThrowsError(try MessagesOps.getChat(params(["display_name": "No Such Chat"]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "not_found")
        }
        let viaParticipant = obj(try MessagesOps.getChat(params(["participant": "+1 555 010 1234", "resolve_contacts": false])))
        XCTAssertEqual(obj(viaParticipant["chat"])["chat_id"] as? String, "iMessage;-;+15550101234")
    }

    func testTextSearchScansArchivedBodiesAndCountsUnsupported() throws {
        let result = obj(try MessagesOps.searchMessages(params(["query": "CAFE", "resolve_contacts": false])))
        XCTAssertEqual((result["items"] as? [JSONObject])?.map { $0["message_id"] as? String }, ["G3"])
        XCTAssertEqual(result["unsupported_format_count"] as? Int, 1)
        XCTAssertEqual(result["scanned"] as? Int, 5)
        let mine = items(try MessagesOps.searchMessages(params(["sender": "me", "resolve_contacts": false])))
        XCTAssertEqual(mine.map { $0["message_id"] as? String }, ["G2"])
        let unsupported = items(try MessagesOps.searchMessages(params(["participant": "friend@example.com", "resolve_contacts": false])))
        XCTAssertEqual(unsupported.first(where: { $0["message_id"] as? String == "G5" })?["text_status"] as? String, "unsupported_format")
    }

    func testScanBoundaryDistinguishesExhaustedFromPartialResults() throws {
        fixture.exec("""
        WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100)
        INSERT INTO message (guid, text, service, date) SELECT 'S'||i, 'fixture', 'SMS', \(ns(90))+i FROM n;
        """)
        let input = params(["query": "absent", "service": "SMS", "scan_limit": 100, "resolve_contacts": false])
        let complete = obj(try MessagesOps.searchMessages(input))
        XCTAssertEqual(complete["scanned"] as? Int, 100)
        XCTAssertEqual(complete["scan_limit_reached"] as? Bool, false)
        fixture.exec("INSERT INTO message (guid, text, service, date) VALUES ('old', 'absent', 'SMS', \(ns(80)));")
        let partial = obj(try MessagesOps.searchMessages(input))
        XCTAssertEqual(partial["scan_limit_reached"] as? Bool, true)
        XCTAssertTrue(items(partial).isEmpty)
    }

    func testTextSearchPagesALargeIndexedHistory() throws {
        fixture.exec("""
        WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100000)
        INSERT INTO message (guid, text, service, date) SELECT 'S'||i, 'fixture '||i, 'SMS', \(ns(90))+i FROM n;
        CREATE INDEX msg_date ON message(date);
        CREATE INDEX join_msg ON chat_message_join(message_id);
        """)
        let page = obj(try MessagesOps.searchMessages(params([
            "service": "SMS", "query": "fixture", "offset": 19000, "limit": 2,
            "max_text_chars": 7, "resolve_contacts": false,
        ])))
        XCTAssertEqual(items(page).compactMap { $0["message_id"] as? String }, ["S81000", "S80999"])
        XCTAssertEqual(items(page).compactMap { $0["text"] as? String }, ["fixture", "fixture"])
        XCTAssertEqual(page["scanned"] as? Int, 19003)
        XCTAssertEqual(page["has_more"] as? Bool, true)
    }

    func testSinceReturnsRowsAboveCheckpointAndWorksWhileWriterHoldsWAL() throws {
        let checkpoint = obj(try MessagesOps.since(params(["checkpoint_only": true, "resolve_contacts": false])))
        XCTAssertEqual(checkpoint["max_rowid"] as? Int64, 6)
        fixture.exec("BEGIN IMMEDIATE; INSERT INTO message (ROWID, guid, text, handle_id, service, date, is_from_me) VALUES (7, 'G7', 'pending', 1, 'iMessage', \(ns(80)), 0);")
        let during = obj(try MessagesOps.since(params(["after_rowid": 6, "resolve_contacts": false])))
        XCTAssertEqual((during["items"] as? [JSONObject])?.count, 0)
        fixture.exec("COMMIT;")
        let after = items(try MessagesOps.since(params(["after_rowid": 6, "resolve_contacts": false])))
        XCTAssertEqual(after.map { $0["message_id"] as? String }, ["G7"])
    }

    func testMissingRequiredColumnIsUnsupportedSchema() throws {
        let broken = try FixtureDB("chat.db")
        broken.exec("""
        CREATE TABLE handle (ROWID INTEGER PRIMARY KEY, id TEXT, service TEXT);
        CREATE TABLE chat (ROWID INTEGER PRIMARY KEY, guid TEXT, chat_identifier TEXT, service_name TEXT, display_name TEXT, style INTEGER);
        CREATE TABLE chat_handle_join (chat_id INTEGER, handle_id INTEGER);
        CREATE TABLE chat_message_join (chat_id INTEGER, message_id INTEGER);
        CREATE TABLE message (ROWID INTEGER PRIMARY KEY, guid TEXT, body TEXT);
        """)
        MessagesOps.databaseOverride = broken.path
        XCTAssertThrowsError(try MessagesOps.searchChats(params([:]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "unsupported_schema")
        }
        MessagesOps.databaseOverride = "/nonexistent/chat.db"
        XCTAssertThrowsError(try MessagesOps.searchChats(params([:]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "source_unavailable")
        }
    }

    func testDatabaseIsNeverModified() throws {
        let before = try Data(contentsOf: URL(fileURLWithPath: fixture.path))
        _ = try MessagesOps.searchMessages(params(["query": "hello", "resolve_contacts": false]))
        _ = try MessagesOps.getChat(params(["chat_id": "iMessage;+;chat-test-group", "resolve_contacts": false]))
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: fixture.path)), before)
    }
}

final class MailReaderTests: XCTestCase {
    var fixture: FixtureDB!
    let account = "0A1B2C3D-0000-4000-8000-00000000TEST"

    override func setUpWithError() throws {
        fixture = try FixtureDB("Envelope Index")
        fixture.exec("""
        PRAGMA journal_mode=WAL;
        CREATE TABLE messages (ROWID INTEGER PRIMARY KEY, subject INTEGER, subject_prefix TEXT, sender INTEGER, date_received INTEGER, date_sent INTEGER,
            mailbox INTEGER, read INTEGER, flagged INTEGER, deleted INTEGER, conversation_id INTEGER, global_message_id INTEGER, summary INTEGER);
        CREATE TABLE subjects (ROWID INTEGER PRIMARY KEY, subject TEXT);
        CREATE TABLE addresses (ROWID INTEGER PRIMARY KEY, address TEXT, comment TEXT);
        CREATE TABLE recipients (ROWID INTEGER PRIMARY KEY, message INTEGER, type INTEGER, address INTEGER);
        CREATE TABLE mailboxes (ROWID INTEGER PRIMARY KEY, url TEXT);
        CREATE TABLE summaries (ROWID INTEGER PRIMARY KEY, summary TEXT);
        CREATE TABLE message_global_data (ROWID INTEGER PRIMARY KEY, message_id_header TEXT);
        CREATE TABLE attachments (ROWID INTEGER PRIMARY KEY, message INTEGER, name TEXT);
        INSERT INTO subjects VALUES (1, 'Quarterly plan'), (2, 'Lunch?');
        INSERT INTO addresses VALUES (1, 'alice@example.com', 'Alice Example'), (2, 'me@example.com', ''), (3, 'bob@example.com', 'Bob');
        INSERT INTO mailboxes VALUES (1, 'imap://\(account.lowercased())/INBOX'), (2, 'imap://\(account)/Projects/Q%203'), (3, 'imap://\(account)/INBOX.old');
        INSERT INTO summaries VALUES (1, '  Draft numbers attached for review  ');
        INSERT INTO message_global_data VALUES (1, '<plan-1@example.com>'), (2, '<lunch@example.com>');
        INSERT INTO messages VALUES (1, 1, 'Re: ', 1, 1700000000, 1699999990, 1, 0, 1, 0, 77, 1, 1),
                                    (2, 2, NULL, 3, 1700000500, 1700000400, 2, 1, 0, 0, 78, 2, NULL),
                                    (3, 1, NULL, 2, 1700000900, 1700000800, 1, 1, 0, 0, 77, NULL, NULL),
                                    (4, 2, NULL, 1, 1700001000, 1700001000, 3, 0, 0, 1, 79, NULL, NULL);
        INSERT INTO recipients VALUES (1, 1, 0, 2), (2, 1, 1, 3), (3, 1, 2, 3);
        INSERT INTO attachments VALUES (1, 1, 'plan.pdf');
        """)
        MailOps.databaseOverride = fixture.path
    }

    override func tearDown() { MailOps.databaseOverride = nil }

    func testSearchReturnsMetadataRecipientsAndBoundedSnippet() throws {
        let result = items(try MailOps.search(params(["query": "numbers"])))
        XCTAssertEqual(result.count, 1)
        let m = result[0]
        XCTAssertEqual(m["subject"] as? String, "Re: Quarterly plan")
        XCTAssertEqual(obj(m["from"])["name"] as? String, "Alice Example")
        XCTAssertEqual(m["account_id"] as? String, account.uppercased())
        XCTAssertEqual(m["mailbox"] as? String, "INBOX")
        XCTAssertEqual(m["snippet"] as? String, "Draft numbers attached for review")
        XCTAssertEqual((m["to"] as? [JSONObject])?.first?["address"] as? String, "me@example.com")
        XCTAssertEqual((m["cc"] as? [JSONObject])?.count, 1)
        XCTAssertNil(m["bcc"] ?? nil)
        XCTAssertEqual(m["attachment_names"] as? [String], ["plan.pdf"])
        XCTAssertEqual(m["internet_message_id"] as? String, "<plan-1@example.com>")
    }

    func testMailboxFilterIsExactAndDeletedHiddenByDefault() throws {
        let inbox = items(try MailOps.search(params(["account_id": account, "mailbox": "INBOX"])))
        XCTAssertEqual(Set(inbox.compactMap { $0["message_id"] as? Int64 }), [1, 3])
        let nested = items(try MailOps.search(params(["account_id": account, "mailbox": "Projects/Q 3"])))
        XCTAssertEqual(nested.compactMap { $0["message_id"] as? Int64 }, [2])
        let withDeleted = items(try MailOps.search(params(["include_deleted": true, "subject": "lunch"])))
        XCTAssertEqual(Set(withDeleted.compactMap { $0["message_id"] as? Int64 }), [2, 4])
        let unread = items(try MailOps.search(params(["unread_only": true])))
        XCTAssertEqual(unread.compactMap { $0["message_id"] as? Int64 }, [1])
    }

    func testSubjectFiltersMatchTheDisplayedSubjectIncludingPrefix() throws {
        let reply = items(try MailOps.search(params(["subject": "Re: Quarterly plan"])))
        XCTAssertEqual(reply.compactMap { $0["message_id"] as? Int64 }, [1])
        let base = items(try MailOps.search(params(["subject": "Quarterly plan"])))
        XCTAssertEqual(Set(base.compactMap { $0["message_id"] as? Int64 }), [1, 3])
        let query = items(try MailOps.search(params(["query": "re: quarterly"])))
        XCTAssertEqual(query.compactMap { $0["message_id"] as? Int64 }, [1])
    }

    func testThreadAndSince() throws {
        let thread = items(try MailOps.thread(params(["message_id": 3])))
        XCTAssertEqual(thread.compactMap { $0["message_id"] as? Int64 }, [1, 3])
        let since = obj(try MailOps.since(params(["after_message_id": 2])))
        XCTAssertEqual(since["max_message_id"] as? Int64, 4)
        XCTAssertEqual((since["items"] as? [JSONObject])?.compactMap { $0["message_id"] as? Int64 }, [3, 4])
    }

    func testPaginationReportsMore() throws {
        let first = obj(try MailOps.search(params(["limit": 1, "include_deleted": true])))
        XCTAssertEqual((first["items"] as? [JSONObject])?.count, 1)
        XCTAssertEqual(first["has_more"] as? Bool, true)
    }

    func testMailboxPageAndCatchUpWithLargeIndex() throws {
        fixture.exec("""
        WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100000)
        INSERT INTO messages (ROWID, subject, sender, date_received, mailbox, read, deleted)
            SELECT i+4, 1, 1, 1700100000+i, 1, 0, 0 FROM n;
        CREATE INDEX mail_date ON messages(date_received);
        """)
        let page = obj(try MailOps.search(params(["mailbox": "INBOX", "account_id": account, "offset": 50000, "limit": 2])))
        XCTAssertEqual(items(page).compactMap { $0["message_id"] as? Int64 }, [50004, 50003])
        XCTAssertEqual(page["has_more"] as? Bool, true)
        let tail = obj(try MailOps.since(params(["after_message_id": 100000, "limit": 2])))
        XCTAssertEqual(items(tail).compactMap { $0["message_id"] as? Int64 }, [100001, 100002])
        XCTAssertEqual(tail["max_message_id"] as? Int64, 100004)
    }
}
