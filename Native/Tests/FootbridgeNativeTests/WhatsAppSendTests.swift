import XCTest
@testable import FootbridgeNative

/// Sending through the WhatsApp send shortcut, with Shortcuts replaced by a test runner.
/// Every name, number and message is made up; nothing is sent.
final class WhatsAppSendTests: XCTestCase {
    var fixture: FixtureDB!
    var container: URL { URL(fileURLWithPath: fixture.path).deletingLastPathComponent() }
    var runs: [(arguments: [String], input: [String: String])] = []

    override func setUpWithError() throws {
        fixture = try FixtureDB("ChatStorage.sqlite")
        fixture.exec(WhatsAppReaderTests.schema)
        fixture.exec("""
        INSERT INTO ZWAGROUPINFO VALUES (1, 0), (2, 5), (3, 0), (4, 0), (5, 0);
        INSERT INTO ZWACHATSESSION VALUES
          (1, '15550100001@s.whatsapp.net', 'Sam Rivera', 0, 0, 0, 272, 0, 0, 800000900, NULL),
          (2, '120363000000000001@g.us', 'Family Group', 1, 0, 0, 272, 0, 0, 800000800, 1),
          (3, '120363000000000002@g.us', 'Old Club', 1, 0, 0, 272, 0, 0, 800000700, 2),
          (4, '120363000000000003@g.us', 'Team', 1, 0, 0, 272, 0, 0, 800000600, 3),
          (5, '120363000000000004@g.us', 'TEAM', 1, 0, 0, 272, 0, 0, 800000500, 4),
          (6, '99000000000001@lid', 'Lina', 0, 0, 0, 272, 0, 0, 800000400, NULL),
          (7, '99000000000009@lid', 'No Number', 0, 0, 0, 272, 0, 0, 800000300, NULL),
          (8, '120363000000000005@g.us', 'Book Club', 1, 0, 0, 272, 0, 0, 800000200, 5);
        """)
        try WhatsAppReaderTests.writeDatabase(container.appendingPathComponent("ContactsV2.sqlite").path, """
        CREATE TABLE ZWAADDRESSBOOKCONTACT (Z_PK INTEGER PRIMARY KEY, ZLID TEXT, ZWHATSAPPID TEXT, ZPHONENUMBER TEXT);
        INSERT INTO ZWAADDRESSBOOKCONTACT VALUES (1, '99000000000001@lid', '966500000001@s.whatsapp.net', '+966500000001');
        """)
        WhatsAppOps.containerOverride = container.path
        WhatsAppOps.installedOverride = true
        WhatsAppSendOps.shortcutCountOverride = 1
        reply("SENT v1")
    }

    override func tearDown() {
        WhatsAppOps.containerOverride = nil
        WhatsAppOps.installedOverride = nil
        WhatsAppSendOps.shortcutCountOverride = nil
        WhatsAppSendOps.runOverride = nil
        ShortcutsOps.listOverride = nil
    }

    /// Answers every shortcut run with `output`, after an optional side effect, and records the request.
    func reply(_ output: String?, status: Int32 = 0, timedOut: Bool = false, error: String = "", then effect: (() -> Void)? = nil) {
        WhatsAppSendOps.runOverride = { [unowned self] arguments, _ in
            let input = arguments[arguments.firstIndex(of: "--input-path")! + 1]
            let request = (try? JSONSerialization.jsonObject(with: Data(contentsOf: URL(fileURLWithPath: input)))) as? [String: String] ?? [:]
            runs.append((arguments, request))
            effect?()
            if let output {
                let path = arguments[arguments.firstIndex(of: "--output-path")! + 1]
                try Data(output.utf8).write(to: URL(fileURLWithPath: path + ".txt"))
            }
            return ShortcutsCLI.Result(status: status, output: Data(), error: Data(error.utf8), timedOut: timedOut)
        }
    }

    func send(_ fields: [String: Any]) throws -> JSONObject {
        var all: [String: Any] = ["text": "See you at 6", "check_seconds": 0]
        all.merge(fields) { $1 }
        return obj(try WhatsAppSendOps.send(params(all)))
    }

    func failure(_ fields: [String: Any]) -> BridgeError? {
        do { _ = try send(fields); return nil } catch let e as BridgeError { return e } catch { return nil }
    }

    func testShortcutSendsOnlyForItsVersionAndSaysWhatHappened() throws {
        let workflow = WhatsAppSendShortcut.workflow()
        let actions = workflow["WFWorkflowActions"] as? [[String: Any]] ?? []
        XCTAssertEqual(actions.map { ($0["WFWorkflowActionIdentifier"] as? String ?? "").replacingOccurrences(of: "is.workflow.actions.", with: "") }, [
            "detect.dictionary", "getvalueforkey", "gettext", "getvalueforkey", "gettext", "getvalueforkey", "gettext",
            "conditional", "sendmessage", "output", "conditional", "output",
        ])
        let parameters = actions.map { $0["WFWorkflowActionParameters"] as? [String: Any] ?? [:] }
        XCTAssertEqual(parameters[1]["WFDictionaryKey"] as? String, "v")
        XCTAssertEqual(parameters[7]["WFConditionalActionString"] as? String, "1")
        let send = parameters[8]
        XCTAssertEqual((send["IntentAppDefinition"] as? [String: Any])?["BundleIdentifier"] as? String, "net.whatsapp.WhatsApp")
        XCTAssertEqual(send["ShowWhenRun"] as? Bool, false)
        func literal(_ action: [String: Any]) -> String? {
            ((action["WFOutput"] as? [String: Any])?["Value"] as? [String: Any])?["string"] as? String
        }
        XCTAssertEqual(literal(parameters[9]), "SENT v1")
        XCTAssertEqual(literal(parameters[11]), "INVALID")
        XCTAssertFalse(try WhatsAppSendShortcut.data().isEmpty)
    }

    func testRecipientsResolveReadOnlyAndRefuseGroupsTheOwnerLeft() throws {
        let store = try WhatsAppOps.open()
        func address(_ fields: [String: Any]) throws -> WhatsAppSendOps.Recipient { try WhatsAppSendOps.recipient(store, params(fields)) }
        func code(_ fields: [String: Any]) -> String? {
            do { _ = try address(fields); return nil } catch let e as BridgeError { return e.code } catch { return nil }
        }

        XCTAssertEqual(try address(["chat_id": "15550100001@s.whatsapp.net"]).address, "+15550100001")
        XCTAssertEqual(try address(["chat_id": "99000000000001@lid"]).address, "+966500000001")
        XCTAssertEqual(try address(["chat_id": "120363000000000001@g.us"]).address, "120363000000000001@g.us")
        XCTAssertEqual(code(["chat_id": "120363000000000002@g.us"]), "invalid_input")
        XCTAssertEqual(code(["chat_id": "99000000000009@lid"]), "invalid_input")

        let known = try address(["phone": "+1 555 010 0001"])
        XCTAssertEqual(known.address, "+15550100001")
        XCTAssertEqual(known.known, true)
        XCTAssertEqual(known.chatID, "15550100001@s.whatsapp.net")
        XCTAssertEqual(try address(["phone": "00966500000001"]).chatID, "99000000000001@lid")
        let unknown = try address(["phone": "+15550109999"])
        XCTAssertEqual(unknown.known, false)
        XCTAssertNil(unknown.chatID)
        XCTAssertEqual(code(["phone": "0501234567"]), "invalid_input")

        XCTAssertEqual(try address(["group_name": " family\u{200F}  GROUP "]).address, "120363000000000001@g.us")
        XCTAssertEqual(code(["group_name": "Old Club"]), "invalid_input")
        XCTAssertEqual(code(["group_name": "team"]), "ambiguous_identifier")
        do {
            _ = try address(["group_name": "Club"])
            XCTFail("a partial name must not match")
        } catch let e as BridgeError {
            XCTAssertEqual(e.code, "not_found")
            XCTAssertEqual(e.details?["suggestions"]?.value as? [String], ["Book Club"])
        }
        XCTAssertEqual(code(["group_name": "Family Group", "phone": "+15550100001"]), "invalid_input")
    }

    func testShortcutOutputDecidesTheStatus() throws {
        let sent = try send(["chat_id": "120363000000000001@g.us"])
        XCTAssertEqual(sent["status"] as? String, "accepted_locally")
        XCTAssertEqual(sent["recorded_locally"] as? Bool, false)
        XCTAssertEqual(obj(sent["recipient"])["kind"] as? String, "group")
        XCTAssertEqual(runs.last?.input, ["v": "1", "to": "120363000000000001@g.us", "body": "See you at 6"])
        XCTAssertEqual(Array(runs.last!.arguments.prefix(2)), ["run", "Footbridge WhatsApp Send"])

        reply("INVALID")
        let refused = try send(["phone": "+15550100001"])
        XCTAssertEqual(refused["status"] as? String, "failed")
        XCTAssertEqual(refused["reason"] as? String, "shortcut_outdated")
        XCTAssertNil(refused["recorded_locally"] ?? nil)

        reply(nil, timedOut: true)
        let waiting = try send(["phone": "+15550100001"])
        XCTAssertEqual(waiting["status"] as? String, "unknown")
        XCTAssertEqual(waiting["reason"] as? String, "timeout")

        reply(nil, status: 1, error: "Error: The operation couldn't be completed.")
        let broken = try send(["phone": "+15550100001"])
        XCTAssertEqual(broken["status"] as? String, "unknown")
        XCTAssertEqual(broken["reason"] as? String, "shortcut_error")
        XCTAssertEqual(broken["detail"] as? String, "The operation couldn't be completed.")

        reply("ACTION FINISHED")
        XCTAssertEqual(try send(["phone": "+15550100001"])["reason"] as? String, "unexpected_output")
        XCTAssertEqual(runs.count, 5)
    }

    func testNothingRunsWithoutExactlyOneShortcutOrAValidRequest() {
        WhatsAppSendOps.shortcutCountOverride = 0
        let missing = failure(["phone": "+15550100001"])
        XCTAssertEqual(missing?.code, "source_unavailable")
        XCTAssertEqual(missing?.details?["reason"]?.value as? String, "shortcut_not_set_up")
        WhatsAppSendOps.shortcutCountOverride = 2
        XCTAssertEqual(failure(["phone": "+15550100001"])?.code, "ambiguous_identifier")
        WhatsAppSendOps.shortcutCountOverride = 1
        XCTAssertEqual(failure(["phone": "+15550100001", "text": "  "])?.code, "invalid_input")
        XCTAssertEqual(failure(["phone": "+15550100001", "text": String(repeating: "x", count: 20_001)])?.code, "invalid_input")
        XCTAssertEqual(failure(["group_name": "Old Club"])?.code, "invalid_input")
        XCTAssertTrue(runs.isEmpty)
    }

    func testTheNewMessageIsFoundInWhateverChatWhatsAppRecordsItIn() throws {
        let now = Date().timeIntervalSince1970 - 978_307_200
        fixture.insert("INSERT INTO ZWAMESSAGE VALUES (1, 6, 1, 0, ?, 'See you at 6', NULL, NULL)", [Int64(now - 3600)])
        let earlier = try send(["phone": "+15550109999", "check_seconds": 1])
        XCTAssertEqual(earlier["recorded_locally"] as? Bool, false)
        XCTAssertNil(earlier["message_id"] ?? nil)

        reply("SENT v1") { [unowned self] in
            fixture.insert("INSERT INTO ZWAMESSAGE VALUES (2, 7, 1, 0, ?, 'See you at 6', NULL, NULL)", [Int64(Date().timeIntervalSince1970 - 978_307_200)])
        }
        let sent = try send(["phone": "+15550109999", "check_seconds": 2])
        XCTAssertEqual(sent["recorded_locally"] as? Bool, true)
        XCTAssertEqual(sent["message_id"] as? String, "2")
        XCTAssertEqual(sent["known_recipient"] as? Bool, false)
        XCTAssertEqual(obj(sent["recipient"])["chat_id"] as? String, "99000000000009@lid")
    }

    func testShortcutsToolsCantListOrRunFootbridgesShortcuts() throws {
        ShortcutsOps.listOverride = [
            ["id": "A1", "name": "Footbridge WhatsApp Send"],
            ["id": "B2", "name": "Footbridge Weather"],
            ["id": "C3", "name": "Morning Routine"],
        ]
        let listed = items(try ShortcutsOps.list(params([:]))).map { $0["name"] as? String }
        XCTAssertEqual(listed, ["Morning Routine"])
        for request: [String: Any] in [["name": "Footbridge WhatsApp Send"], ["shortcut_id": "A1"], ["shortcut_id": "B2"]] {
            XCTAssertThrowsError(try ShortcutsOps.run(params(request.merging(["input_text": #"{"v":"1","to":"+15550100001","body":"x"}"#]) { $1 }))) {
                XCTAssertEqual(($0 as? BridgeError)?.code, "invalid_input")
            }
            XCTAssertThrowsError(try ShortcutsOps.get(params(request)))
        }
        XCTAssertEqual(obj(obj(try ShortcutsOps.get(params(["shortcut_id": "C3"])))["shortcut"])["name"] as? String, "Morning Routine")
    }

    func testOwnPhoneComesFromWhatsAppsPreferences() throws {
        XCTAssertNil(WhatsAppSendOps.ownPhone())
        let folder = container.appendingPathComponent("Library/Preferences")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let prefs = try PropertyListSerialization.data(fromPropertyList: ["OwnJabberID": "15550100077@s.whatsapp.net"], format: .binary, options: 0)
        try prefs.write(to: folder.appendingPathComponent("group.net.whatsapp.WhatsApp.shared.plist"))
        XCTAssertEqual(WhatsAppSendOps.ownPhone(), "+15550100077")
    }
}
