import CryptoKit
import SQLite3
import XCTest
@testable import FootbridgeNative

/// Synthetic WhatsApp for Mac data. Every name, number and message is made up.
final class WhatsAppReaderTests: XCTestCase {
    var fixture: FixtureDB!
    var container: URL { URL(fileURLWithPath: fixture.path).deletingLastPathComponent() }
    let base = 800_000_000.0

    override func setUpWithError() throws {
        fixture = try FixtureDB("ChatStorage.sqlite")
        fixture.exec(Self.schema)
        fixture.exec("""
        INSERT INTO ZWAGROUPINFO VALUES (1, 0), (2, 5), (3, 0), (4, 0);
        INSERT INTO ZWACHATSESSION VALUES
          (1, '15550100001@s.whatsapp.net', 'Sam Rivera', 0, 0, 0, 272, 0, 2, \(base + 1000), NULL),
          (2, '120363000000000001@g.us', 'Family \u{200E}Group', 1, 0, 0, 272, 0, 3, \(base + 900), 1),
          (3, '15550100003@s.whatsapp.net', 'Hidden Person', 0, 1, 0, 272, 0, 1, \(base + 990), NULL),
          (4, '15550100004@s.whatsapp.net', 'Locked Person', 0, 0, 0, \(0x20000 | 272), 0, 1, \(base + 995), NULL),
          (5, 'status@broadcast', 'Broadcast', 2, 0, 0, 0, 0, 0, \(base + 980), NULL),
          (6, 'status@status', 'Status', 3, 0, 0, 0, 0, 4, \(base + 970), NULL),
          (7, '120363000000000099@newsletter', 'Channel', 5, 0, 0, 0, 0, 9, \(base + 960), NULL),
          (8, '15550100008@s.whatsapp.net', 'Removed Person', 0, 0, 1, 272, 0, 1, \(base + 950), NULL),
          (9, '99000000000001@lid', 'Lina', 0, 0, 0, 272, 0, -1, \(base + 800), NULL),
          (10, '120363000000000002@g.us', 'Old Club', 1, 0, 0, 272, 0, 0, \(base + 50), 2),
          (11, '120363000000000003@g.us', 'FAMILY  GROUP', 1, 0, 0, 272, 1, 0, \(base + 650), 3),
          (12, '120363000000000004@g.us', '\u{FF37}ork Team', 1, 0, 0, 272, 0, 5, \(base + 700), 4),
          (13, '15550100013@s.whatsapp.net', 'إسراء', 0, 0, 0, 272, 0, 0, \(base + 600), NULL);
        INSERT INTO ZWAGROUPMEMBER VALUES (1, '15550100010@s.whatsapp.net', 'Omar', NULL), (2, '88000000000002@lid', NULL, NULL);
        INSERT INTO ZWAPROFILEPUSHNAME VALUES (1, '88000000000002@lid', 'Nora');
        INSERT INTO ZWAMEDIAITEM VALUES
          (1, 'audio/ogg; codecs=opus', NULL, 'Media/voice1.opus', 1200, 7, NULL, NULL),
          (2, 'image/jpeg', 'Picnic photo', 'Media/missing.jpg', 5000, NULL, NULL, NULL),
          (3, 'audio/ogg; codecs=opus', NULL, 'Media/missing.opus', 900, 65, NULL, NULL),
          (4, 'BEGIN:VCARD\nVERSION:3.0\nN:Person;Test;;;\nFN:Test Person\nTEL;type=CELL;waid=15550100099:+1 555 0100 099\nEND:VCARD', NULL, NULL, NULL, NULL, NULL, NULL),
          (5, NULL, NULL, NULL, NULL, NULL, 24.7136, 46.6753),
          (6, 'image/jpeg', NULL, NULL, 3000, NULL, NULL, NULL);
        INSERT INTO ZWAMESSAGE VALUES
          (1, 1, 0, 0, \(base + 100), 'Hello there', NULL, NULL),
          (2, 1, 1, 0, \(base + 200), 'Hi Sam', NULL, NULL),
          (3, 1, 0, 3, \(base + 300), NULL, NULL, 1),
          (4, 1, 0, 6, \(base + 350), NULL, NULL, NULL),
          (5, 1, 0, 0, \(base + 400), 'سأكون في الموعد إن شاء الله', NULL, NULL),
          (10, 2, 0, 1, \(base + 500), NULL, 1, 2),
          (11, 2, 0, 3, \(base + 510), NULL, 2, 3),
          (12, 2, 0, 99, \(base + 520), NULL, 1, NULL),
          (13, 2, 0, 4, \(base + 530), NULL, 1, 4),
          (14, 2, 0, 5, \(base + 540), NULL, 2, 5),
          (15, 2, 0, 77, \(base + 545), 'Lunch on Friday?', 1, NULL),
          (16, 2, 0, 20, \(base + 546), NULL, 2, 6),
          (17, 2, 0, 10, \(base + 550), NULL, NULL, NULL),
          (20, 9, 0, 0, \(base + 600), 'Call me', NULL, NULL),
          (30, 3, 0, 0, \(base + 610), 'secret hidden', NULL, NULL),
          (31, 4, 0, 0, \(base + 620), 'secret locked', NULL, NULL),
          (32, 5, 0, 0, \(base + 630), 'secret broadcast', NULL, NULL),
          (33, 6, 0, 0, \(base + 640), 'secret status', NULL, NULL),
          (34, 7, 0, 0, \(base + 650), 'secret channel', NULL, NULL),
          (35, 8, 0, 0, \(base + 660), 'secret removed', NULL, NULL),
          (40, 10, 0, 0, \(base + 50), 'old news', 1, NULL),
          (50, 12, 0, 0, \(base + 700), 'Standup moved', 1, NULL);
        """)
        try Self.writeDatabase(container.appendingPathComponent("ContactsV2.sqlite").path, """
        CREATE TABLE ZWAADDRESSBOOKCONTACT (Z_PK INTEGER PRIMARY KEY, ZLID TEXT, ZWHATSAPPID TEXT, ZPHONENUMBER TEXT);
        INSERT INTO ZWAADDRESSBOOKCONTACT VALUES (1, '99000000000001@lid', '966500000001@s.whatsapp.net', '+966500000001'),
                                                 (2, '88000000000002@lid', '15550100020@s.whatsapp.net', '+15550100020');
        """)
        let media = container.appendingPathComponent("Message/Media")
        try FileManager.default.createDirectory(at: media, withIntermediateDirectories: true)
        try Data([0x4F, 0x67, 0x67, 0x53]).write(to: media.appendingPathComponent("voice1.opus"))
        WhatsAppOps.containerOverride = container.path
        WhatsAppOps.installedOverride = true
    }

    override func tearDown() {
        WhatsAppOps.containerOverride = nil
        WhatsAppOps.installedOverride = nil
    }

    static let schema = """
    CREATE TABLE ZWACHATSESSION (Z_PK INTEGER PRIMARY KEY, ZCONTACTJID TEXT, ZPARTNERNAME TEXT, ZSESSIONTYPE INTEGER, ZHIDDEN INTEGER,
        ZREMOVED INTEGER, ZFLAGS INTEGER, ZARCHIVED INTEGER, ZUNREADCOUNT INTEGER, ZLASTMESSAGEDATE REAL, ZGROUPINFO INTEGER);
    CREATE TABLE ZWAMESSAGE (Z_PK INTEGER PRIMARY KEY, ZCHATSESSION INTEGER, ZISFROMME INTEGER, ZMESSAGETYPE INTEGER, ZMESSAGEDATE REAL,
        ZTEXT TEXT, ZGROUPMEMBER INTEGER, ZMEDIAITEM INTEGER);
    CREATE TABLE ZWAMEDIAITEM (Z_PK INTEGER PRIMARY KEY, ZVCARDSTRING TEXT, ZTITLE TEXT, ZMEDIALOCALPATH TEXT, ZFILESIZE INTEGER,
        ZMOVIEDURATION INTEGER, ZLATITUDE REAL, ZLONGITUDE REAL);
    CREATE TABLE ZWAGROUPMEMBER (Z_PK INTEGER PRIMARY KEY, ZMEMBERJID TEXT, ZCONTACTNAME TEXT, ZFIRSTNAME TEXT);
    CREATE TABLE ZWAGROUPINFO (Z_PK INTEGER PRIMARY KEY, ZSTATE INTEGER);
    CREATE TABLE ZWAPROFILEPUSHNAME (Z_PK INTEGER PRIMARY KEY, ZJID TEXT, ZPUSHNAME TEXT);
    """

    static func writeDatabase(_ path: String, _ sql: String) throws {
        var handle: OpaquePointer?
        guard sqlite3_open(path, &handle) == SQLITE_OK else { throw NSError(domain: "fixture", code: 2) }
        defer { sqlite3_close(handle) }
        guard sqlite3_exec(handle, sql, nil, nil, nil) == SQLITE_OK else { throw NSError(domain: "fixture", code: 3) }
    }

    func chatIDs(_ result: Any?) -> [String] { items(result).compactMap { $0["chat_id"] as? String } }
    func messageIDs(_ list: Any?) -> [String] { (list as? [JSONObject] ?? []).compactMap { $0["message_id"] as? String } }

    func code(_ body: () throws -> Any?) -> BridgeError? {
        do { _ = try body(); return nil } catch let e as BridgeError { return e } catch { return nil }
    }

    func testChatsLeaveOutHiddenLockedRemovedAndUnsupportedChats() throws {
        let chats = items(try WhatsAppOps.searchChats(params([:])))
        XCTAssertEqual(chats.compactMap { $0["chat_id"] as? String }, [
            "15550100001@s.whatsapp.net", "120363000000000001@g.us", "99000000000001@lid", "120363000000000004@g.us",
            "120363000000000003@g.us", "15550100013@s.whatsapp.net", "120363000000000002@g.us",
        ])
        let lina = chats[2]
        XCTAssertEqual(lina["phone"] as? String, "+966500000001")
        XCTAssertEqual(lina["marked_unread"] as? Bool, true)
        XCTAssertEqual(lina["unread_count"] as? Int64, 0)
        XCTAssertEqual(chats[1]["is_member"] as? Bool, true)
        XCTAssertEqual(chats[6]["is_member"] as? Bool, false)
        XCTAssertNil(chats[1]["phone"] ?? nil)

        XCTAssertEqual(chatIDs(try WhatsAppOps.searchChats(params(["query": "اسراء"]))), ["15550100013@s.whatsapp.net"])
        XCTAssertEqual(chatIDs(try WhatsAppOps.searchChats(params(["query": "0100013"]))), ["15550100013@s.whatsapp.net"])
        XCTAssertEqual(chatIDs(try WhatsAppOps.searchChats(params(["unread_only": true, "is_group": false]))),
                       ["15550100001@s.whatsapp.net", "99000000000001@lid"])
        XCTAssertTrue(chatIDs(try WhatsAppOps.searchChats(params(["query": "Person"]))).isEmpty)
    }

    func testMessagesCarryTheirKindSenderAndVoiceMarker() throws {
        let group = obj(try WhatsAppOps.getChat(params(["chat_id": "120363000000000001@g.us"])))
        let msgs = group["items"] as? [JSONObject] ?? []
        XCTAssertEqual(messageIDs(msgs), ["16", "15", "14", "13", "12", "11", "10"])
        XCTAssertEqual(msgs.map { $0["kind"] as? String }, ["image", "other", "location", "contact", "other", "voice", "image"])

        let voice = msgs[5]
        XCTAssertEqual(voice["text"] as? String, "🎤 [Voice message, 1:05, not downloaded on this Mac]")
        XCTAssertEqual(voice["transcript_status"] as? String, "not_downloaded")
        XCTAssertEqual(voice["duration_seconds"] as? Int64, 65)
        XCTAssertEqual(obj(voice["sender"])["name"] as? String, "Nora")
        XCTAssertEqual(obj(voice["sender"])["phone"] as? String, "+15550100020")

        let photo = msgs[6]
        XCTAssertEqual(photo["text"] as? String, "Picnic photo")
        XCTAssertEqual(obj(photo["sender"])["name"] as? String, "Omar")
        XCTAssertEqual(obj(photo["media"])["downloaded"] as? Bool, false)
        XCTAssertEqual(obj(photo["media"])["mime_type"] as? String, "image/jpeg")
        XCTAssertNil(obj(photo["media"])["path"] ?? nil)

        XCTAssertEqual(obj(msgs[3]["contact"])["name"] as? String, "Test Person")
        XCTAssertEqual(obj(msgs[3]["contact"])["phones"] as? [String], ["+1 555 0100 099"])
        XCTAssertEqual(obj(msgs[2]["location"])["latitude"] as? Double, 24.7136)
        XCTAssertEqual(msgs[1]["raw_type"] as? Int64, 77)
        XCTAssertEqual(msgs[1]["text"] as? String, "Lunch on Friday?")
        XCTAssertEqual(msgs[0]["raw_type"] as? Int64, 20)
        XCTAssertNil(msgs[4]["text"] ?? nil)
        let warning = (group["warnings"] as? [JSONObject])?.first
        XCTAssertEqual(warning?["code"] as? String, "unmapped_message_types")
        XCTAssertEqual(warning?["raw_types"] as? [Int64], [20, 77, 99])

        let direct = obj(try WhatsAppOps.getChat(params(["chat_id": "15550100001@s.whatsapp.net"])))
        let dm = direct["items"] as? [JSONObject] ?? []
        XCTAssertEqual(messageIDs(dm), ["5", "3", "2", "1"])
        XCTAssertEqual(dm[1]["text"] as? String, "🎤 [Voice message, 0:07, not transcribed]")
        XCTAssertEqual(dm[1]["transcript_status"] as? String, "skipped")
        XCTAssertEqual(obj(dm[1]["media"])["downloaded"] as? Bool, true)
        XCTAssertEqual(obj(dm[0]["sender"])["name"] as? String, "Sam Rivera")
        XCTAssertNil(dm[2]["sender"] ?? nil)
        XCTAssertNil(direct["warnings"] ?? nil)
    }

    func testSinceReturnsIncomingMessagesFromVisibleChatsInRowOrder() throws {
        fixture.exec("ALTER TABLE ZWAMESSAGE ADD COLUMN ZSTANZAID TEXT; UPDATE ZWAMESSAGE SET ZSTANZAID = 'ST' || Z_PK;")
        let page = obj(try WhatsAppOps.since(params(["after_rowid": 0, "limit": 500])))
        XCTAssertEqual(page["max_rowid"] as? Int64, 50)
        let all = page["items"] as? [JSONObject] ?? []
        // Sent (2), system (4, 17), unmapped without text or a file (12), and hidden, locked, removed and unsupported chats (30-35) are left out.
        XCTAssertEqual(all.compactMap { $0["rowid"] as? Int64 }, [1, 3, 5, 10, 11, 13, 14, 15, 16, 20, 40, 50])

        let first = all[0]
        XCTAssertEqual(first["message_id"] as? String, "1")
        XCTAssertEqual(first["stanza_id"] as? String, "ST1")
        XCTAssertEqual(first["chat_id"] as? String, "15550100001@s.whatsapp.net")
        XCTAssertEqual(first["chat_name"] as? String, "Sam Rivera")
        XCTAssertEqual(first["is_group"] as? Bool, false)
        XCTAssertEqual(obj(first["sender"])["phone"] as? String, "+15550100001")
        XCTAssertEqual(all[1]["text"] as? String, "🎤 [Voice message, 0:07, not transcribed]")
        XCTAssertEqual(all[3]["is_group"] as? Bool, true)
        XCTAssertEqual(obj(all[3]["sender"])["name"] as? String, "Omar")

        let next = items(try WhatsAppOps.since(params(["after_rowid": 5, "limit": 2])))
        XCTAssertEqual(next.compactMap { $0["rowid"] as? Int64 }, [10, 11])
        let short = items(try WhatsAppOps.since(params(["after_rowid": 0, "limit": 1, "max_text": 3])))
        XCTAssertEqual(short.first?["text"] as? String, "Hel")
        XCTAssertEqual(short.first?["text_truncated"] as? Bool, true)

        let checkpoint = obj(try WhatsAppOps.since(params(["after_rowid": 0, "checkpoint_only": true])))
        XCTAssertEqual(checkpoint["max_rowid"] as? Int64, 50)
        XCTAssertEqual((checkpoint["items"] as? [JSONObject])?.count, 0)
    }

    func testSinceFallsBackToTheRowWithoutAStanzaColumn() throws {
        let first = items(try WhatsAppOps.since(params(["after_rowid": 0, "limit": 1]))).first
        XCTAssertEqual(first?["rowid"] as? Int64, 1)
        XCTAssertNil(first?["stanza_id"] ?? nil)
    }

    func testUnreadFollowsWhatsAppsCount() throws {
        let unread = obj(try WhatsAppOps.getUnread(params([:])))
        let chats = unread["items"] as? [JSONObject] ?? []
        XCTAssertEqual(chats.compactMap { $0["chat_id"] as? String },
                       ["15550100001@s.whatsapp.net", "120363000000000001@g.us", "99000000000001@lid", "120363000000000004@g.us"])
        XCTAssertEqual(unread["unread_chats"] as? Int, 4)
        XCTAssertEqual(messageIDs(chats[0]["messages"]), ["5", "3"])
        // The unmapped message with neither text nor a file (12) isn't counted.
        XCTAssertEqual(messageIDs(chats[1]["messages"]), ["16", "15", "14"])
        XCTAssertEqual(chats[2]["marked_unread"] as? Bool, true)
        XCTAssertEqual(messageIDs(chats[2]["messages"]), [])
        XCTAssertEqual(obj(chats[2]["latest_message"])["message_id"] as? String, "20")
        XCTAssertEqual(chats[3]["unread_count"] as? Int64, 5)
        XCTAssertEqual(chats[3]["unread_returned"] as? Int, 1)
        XCTAssertEqual(chats[3]["incomplete"] as? Bool, true)
        XCTAssertNil(chats[0]["incomplete"] ?? nil)

        XCTAssertEqual(chatIDs(try WhatsAppOps.getUnread(params(["include_groups": false]))),
                       ["15550100001@s.whatsapp.net", "99000000000001@lid"])
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.getUnread(params(["per_chat_limit": 1])))[1]["messages"]), ["16"])

        let first = obj(try WhatsAppOps.getChat(params(["chat_id": "15550100001@s.whatsapp.net", "unread_only": true, "limit": 1])))
        XCTAssertEqual(messageIDs(first["items"]), ["5"])
        XCTAssertEqual(first["has_more"] as? Bool, true)
        let second = obj(try WhatsAppOps.getChat(params(["chat_id": "15550100001@s.whatsapp.net", "unread_only": true, "limit": 1, "offset": 1])))
        XCTAssertEqual(messageIDs(second["items"]), ["3"])
        XCTAssertEqual(second["has_more"] as? Bool, false)
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["chat_id": "15550100001@s.whatsapp.net", "unread_only": true, "after": "2026-01-01T00:00:00Z"])) }?.code, "invalid_input")
    }

    func testGroupAndContactLookups() throws {
        XCTAssertEqual(obj(obj(try WhatsAppOps.getChat(params(["group_name": "  work   team "])))["chat"])["chat_id"] as? String, "120363000000000004@g.us")
        let ambiguous = code { try WhatsAppOps.getChat(params(["group_name": "Family Group"])) }
        XCTAssertEqual(ambiguous?.code, "ambiguous_identifier")
        XCTAssertEqual((ambiguous?.details?["candidates"]?.value as? [JSONObject])?.count, 2)
        let missing = code { try WhatsAppOps.getChat(params(["group_name": "Work Teams"])) }
        XCTAssertEqual(missing?.code, "not_found")
        XCTAssertEqual(missing?.details?["suggestions"]?.value as? [String], ["\u{FF37}ork Team"])
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["group_name": "Wörk Team"])) }?.code, "not_found")

        XCTAssertEqual(obj(obj(try WhatsAppOps.getChat(params(["phone": "+966 50 000 0001"])))["chat"])["chat_id"] as? String, "99000000000001@lid")
        XCTAssertEqual(obj(obj(try WhatsAppOps.getChat(params(["phone": "(555) 010-0001"])))["chat"])["chat_id"] as? String, "15550100001@s.whatsapp.net")
        XCTAssertEqual(obj(obj(try WhatsAppOps.getChat(params(["contact": "sam rivera"])))["chat"])["chat_id"] as? String, "15550100001@s.whatsapp.net")
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["phone": "+15550100003"])) }?.code, "not_found")
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["contact": "Locked Person"])) }?.code, "not_found")
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["chat_id": "15550100004@s.whatsapp.net"])) }?.code, "not_found")
        XCTAssertEqual(code { try WhatsAppOps.getChat(params(["chat_id": "x", "contact": "Sam"])) }?.code, "invalid_input")
    }

    func testSearchFoldsArabicAndNeverReadsLeftOutChats() throws {
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.searchMessages(params(["query": "ان شاء الله"])))), ["5"])
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.searchMessages(params(["query": "PICNIC"])))), ["10"])
        let hidden = obj(try WhatsAppOps.searchMessages(params(["query": "secret"])))
        XCTAssertEqual(messageIDs(hidden["items"]), [])
        XCTAssertEqual(hidden["scanned"] as? Int, 14, "only content messages in visible chats are examined")
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.searchMessages(params(["sender": "me"])))), ["2"])
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.searchMessages(params(["sender": "+1 555 010 0020"])))), ["16", "14", "11"])
        XCTAssertEqual(messageIDs(items(try WhatsAppOps.searchMessages(params(["group_name": "work team"])))), ["50"])
        XCTAssertEqual(items(try WhatsAppOps.searchMessages(params(["query": "Standup"])))[0]["chat_name"] as? String, "\u{FF37}ork Team")
    }

    func testSearchKeyFoldsArabicSpellingVariants() {
        XCTAssertEqual(WhatsAppOps.searchKey("إِنْ شَاءَ اللّٰهُ"), WhatsAppOps.searchKey("ان شاء الله"))
        XCTAssertEqual(WhatsAppOps.searchKey("مدرسة"), WhatsAppOps.searchKey("مدرسه"))
        XCTAssertEqual(WhatsAppOps.searchKey("مستشفى"), WhatsAppOps.searchKey("مستشفي"))
        XCTAssertEqual(WhatsAppOps.searchKey("مـــرحبا"), WhatsAppOps.searchKey("مرحبا"))
        XCTAssertEqual(WhatsAppOps.searchKey("أسئلة مؤجلة"), WhatsAppOps.searchKey("اسيله موجله"))
        XCTAssertEqual(WhatsAppOps.searchKey("الرقم ١٢٣"), "الرقم 123")
        XCTAssertNotEqual(WhatsAppOps.nameKey("Wörk"), WhatsAppOps.nameKey("Work"))
        XCTAssertEqual(WhatsAppOps.nameKey("\u{202B}Family\u{202C}  Group\u{FE0F}"), WhatsAppOps.nameKey("family group"))
    }

    func testReadingNeverModifiesWhatsAppsFiles() throws {
        let files = ["ChatStorage.sqlite", "ContactsV2.sqlite"].map { container.appendingPathComponent($0) }
        let before = try files.map { SHA256.hash(data: try Data(contentsOf: $0)) }
        _ = try WhatsAppOps.searchChats(params([:]))
        _ = try WhatsAppOps.getChat(params(["group_name": "work team", "unread_only": true]))
        _ = try WhatsAppOps.searchMessages(params(["query": "secret", "sender": "+966500000001"]))
        _ = try WhatsAppOps.getUnread(params(["include_archived": true]))
        _ = try WhatsAppOps.status(params(["deep": true]))
        XCTAssertEqual(try files.map { SHA256.hash(data: try Data(contentsOf: $0)) }, before)
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: container.path).sorted(), ["ChatStorage.sqlite", "ContactsV2.sqlite", "Message"])
    }

    func testHealthCheckReportsEachProblem() throws {
        XCTAssertEqual(obj(try WhatsAppOps.status(params(["deep": true])))["state"] as? String, "ok")

        fixture.exec("INSERT INTO ZWACHATSESSION VALUES (20, 'x@unknown', 'New kind', 9, 0, 0, 0, 0, 0, NULL, NULL);")
        fixture.exec("""
        WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 150)
        INSERT INTO ZWAMESSAGE (Z_PK, ZCHATSESSION, ZISFROMME, ZMESSAGETYPE, ZMESSAGEDATE, ZTEXT) SELECT 1000 + i, 1, 0, 88, \(base), NULL FROM n;
        """)
        let warned = obj(try WhatsAppOps.status(params(["deep": true])))
        XCTAssertEqual(warned["state"] as? String, "ok")
        XCTAssertEqual((warned["warnings"] as? [JSONObject])?.compactMap { $0["code"] as? String }, ["unknown_chat_types", "unmapped_message_types"])
        XCTAssertFalse(chatIDs(try WhatsAppOps.searchChats(params([:]))).contains("x@unknown"))

        WhatsAppOps.installedOverride = false
        XCTAssertEqual(obj(try WhatsAppOps.status(params([:])))["state"] as? String, "not_installed")
        let notInstalled = code { try WhatsAppOps.getUnread(params([:])) }
        XCTAssertEqual(notInstalled?.code, "source_unavailable")
        XCTAssertEqual(notInstalled?.details?["reason"]?.value as? String, "not_installed")

        WhatsAppOps.installedOverride = true
        let empty = FileManager.default.temporaryDirectory.appendingPathComponent("footbridge-wa-empty-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: empty, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: empty) }
        WhatsAppOps.containerOverride = empty.path
        XCTAssertEqual(code { try WhatsAppOps.searchChats(params([:])) }?.details?["reason"]?.value as? String, "not_signed_in")
        XCTAssertEqual(obj(try WhatsAppOps.status(params(["deep": true])))["state"] as? String, "not_signed_in")
    }

    func testMissingColumnIsReportedAsUnsupportedSchema() throws {
        let other = try FixtureDB("ChatStorage.sqlite")
        other.exec(Self.schema.replacingOccurrences(of: "ZFLAGS INTEGER, ", with: ""))
        WhatsAppOps.containerOverride = URL(fileURLWithPath: other.path).deletingLastPathComponent().path
        let error = code { try WhatsAppOps.searchChats(params([:])) }
        XCTAssertEqual(error?.code, "unsupported_schema")
        XCTAssertEqual(error?.details?["missing"]?.value as? [String], ["ZWACHATSESSION.ZFLAGS"])
        XCTAssertEqual(error?.details?["whatsapp_version"]?.value as? String, "0.0-test")
        XCTAssertEqual(obj(try WhatsAppOps.status(params(["deep": true])))["state"] as? String, "unsupported_version")
    }
}
