import XCTest
@testable import FootbridgeNative

final class ParamsTests: XCTestCase {
    func decode(_ json: String) throws -> Params {
        Params(try JSONSerialization.jsonObject(with: Data(json.utf8)) as! [String: Any])
    }

    func testIntegersZeroAndOneAreNotBooleans() throws {
        let p = try decode(#"{"offset":0,"limit":1,"flag":true}"#)
        XCTAssertEqual(try p.int("offset"), 0)
        XCTAssertEqual(try p.int("limit"), 1)
        XCTAssertThrowsError(try p.int("flag"))
        XCTAssertEqual(try p.bool("flag"), true)
        XCTAssertThrowsError(try p.bool("limit"))
    }

    func testPageBounds() throws {
        XCTAssertThrowsError(try decode(#"{"limit":0}"#).page())
        XCTAssertThrowsError(try decode(#"{"limit":501}"#).page())
        XCTAssertThrowsError(try decode(#"{"offset":-1}"#).page())
        let page = try decode("{}").page()
        XCTAssertEqual(page.offset, 0)
        XCTAssertEqual(page.limit, 50)
    }

    func testFractionalIntegerRejected() throws {
        XCTAssertThrowsError(try decode(#"{"limit":1.5}"#).int("limit"))
    }
}

final class TypedStreamTests: XCTestCase {
    func archive(_ s: NSAttributedString) -> Data { NSArchiver.archivedData(withRootObject: s) }

    func testDecodesArchivedAttributedStrings() {
        let samples = ["Hello", "", "Hi 👋🏽 there", String(repeating: "a", count: 200), String(repeating: "é", count: 40_000), "line1\nline2"]
        for sample in samples {
            XCTAssertEqual(TypedStream.attributedString(archive(NSAttributedString(string: sample))), sample)
            let mutable = NSMutableAttributedString(string: sample, attributes: [NSAttributedString.Key("__kIMMessagePartAttributeName"): 0])
            XCTAssertEqual(TypedStream.attributedString(archive(mutable)), sample)
        }
    }

    func testRejectsOtherArchivesAndCorruption() {
        XCTAssertNil(TypedStream.attributedString(NSArchiver.archivedData(withRootObject: "plain string" as NSString)))
        XCTAssertNil(TypedStream.attributedString(NSArchiver.archivedData(withRootObject: NSArray(array: [1]))))
        XCTAssertNil(TypedStream.attributedString(Data("garbage".utf8)))
        let good = archive(NSAttributedString(string: "Hello world"))
        let textEnd = good.range(of: Data("Hello world".utf8))!.upperBound
        XCTAssertNil(TypedStream.attributedString(good.prefix(textEnd - 3)))
        XCTAssertNil(TypedStream.attributedString(good.prefix(textEnd - 11)))
        var bad = [UInt8](good)
        bad[0] = 0x05
        XCTAssertNil(TypedStream.attributedString(Data(bad)))
    }

    func testMessageTextPrefersPlainColumnAndReportsUnsupported() {
        XCTAssertEqual(MessagesOps.text(plain: "hi \u{FFFC}", archived: nil).0, "hi")
        XCTAssertEqual(MessagesOps.text(plain: nil, archived: Data("x".utf8)).1, "unsupported_format")
        XCTAssertEqual(MessagesOps.text(plain: nil, archived: nil).1, "empty")
        XCTAssertEqual(MessagesOps.text(plain: nil, archived: archive(NSAttributedString(string: "body"))).0, "body")
    }
}

final class MessagesHandleTests: XCTestCase {
    func testHandleNormalization() throws {
        XCTAssertEqual(MessagesOps.normalize(" Person@Example.COM ").email, "person@example.com")
        XCTAssertEqual(MessagesOps.normalize("+1 (555) 010-1234").digits, "5550101234")
        XCTAssertNil(MessagesOps.normalize("12").digits)
        XCTAssertThrowsError(try MessagesOps.handleClause("abc"))
    }
}

final class JSONValueTests: XCTestCase {
    func testNestedOptionalsAreUnwrappedAndNullsDropped() throws {
        let inner: JSONObject = ["a": Optional<String>.none, "b": Int64(5)]
        let value: JSONObject = ["x": inner, "y": [Optional<Int>.some(1), nil], "z": Optional<String>.some("s")]
        let json = jsonValue(value)
        let data = try JSONSerialization.data(withJSONObject: json, options: [.sortedKeys])
        XCTAssertEqual(String(decoding: data, as: UTF8.self), #"{"x":{"b":5},"y":[1,null],"z":"s"}"#)
    }

    func testBooleansFromScriptResultsStayBooleans() throws {
        let parsed = try JSONSerialization.jsonObject(with: Data(#"{"shared":true,"locked":false,"count":1}"#.utf8))
        let native: JSONObject = ["opened": true, "zero": 0]
        let data = try JSONSerialization.data(withJSONObject: [jsonValue(parsed), jsonValue(native)], options: [.sortedKeys])
        XCTAssertEqual(String(decoding: data, as: UTF8.self), #"[{"count":1,"locked":false,"shared":true},{"opened":true,"zero":0}]"#)
    }
}

final class ScriptingInputTests: XCTestCase {
    func testLargeParametersArePassedOnStandardInput() throws {
        let text = String(repeating: "é", count: 1_500_000)
        let result = try Scripting.run("function main(input) { return {length: input.text.length, tail: input.text.slice(-1)}; }",
                                       params: ["text": text], timeout: 60, app: "Test") as? [String: Any]
        XCTAssertEqual(result?["length"] as? Int, 1_500_000)
        XCTAssertEqual(result?["tail"] as? String, "é")
    }
}

final class RemindersOpenScriptTests: XCTestCase {
    func testOpenScopesReminderLookupToItsList() {
        XCTAssertTrue(RemindersOps.openScript.contains("app.lists.byId(input.list_id)"))
        XCTAssertTrue(RemindersOps.openScript.contains("list.reminders.byId"))
        XCTAssertFalse(RemindersOps.openScript.contains("app.reminders.byId"))
    }
}

final class BridgeErrorTests: XCTestCase {
    func testFolderAccessErrorNamesTheProtectedFolder() {
        let library = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library")
        let mail = BridgeError.folderAccessRequired(library.appendingPathComponent("Mail/V10/MailData/Envelope Index").path)
        XCTAssertEqual(mail.code, "full_disk_access_required")
        XCTAssertTrue(mail.message.contains("~/Library/Mail."))
        XCTAssertTrue(mail.message.contains("only the Mail folder"))
        let messages = BridgeError.folderAccessRequired(library.appendingPathComponent("Messages/chat.db").path)
        XCTAssertTrue(messages.message.contains("only the Messages folder"))
        let other = BridgeError.folderAccessRequired(library.appendingPathComponent("PrivateFixture/fixture.db").path)
        XCTAssertEqual(other.code, "full_disk_access_required")
        XCTAssertFalse(other.message.contains("PrivateFixture"))
    }
}
