import CryptoKit
import Foundation
import XCTest
@testable import FootbridgeNative

final class ICloudDriveOpsTests: XCTestCase {
    private func listRoot(in root: URL) throws -> [String: Any] {
        let listing = try XCTUnwrap(ICloudDriveOps.list(Params([
            "allowed_roots": [root.path],
            "limit": 50,
            "offset": 0,
        ])) as? [String: Any])
        return try XCTUnwrap((listing["items"] as? [[String: Any]])?.first)
    }

    private func listChildren(in root: URL) throws -> [[String: Any]] {
        let parameters: [String: Any] = ["allowed_roots": [root.path], "limit": 50, "offset": 0]
        let rootID = try XCTUnwrap(try listRoot(in: root)["item_id"] as? String)
        let children = try XCTUnwrap(ICloudDriveOps.list(Params(parameters.merging(["folder_id": rootID]) { _, new in new })) as? [String: Any])
        return try XCTUnwrap(children["items"] as? [[String: Any]])
    }

    func testListAndReadApprovedTextFileWithoutExposingLocalPath() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let file = root.appendingPathComponent("notes.txt")
        try "approved content".write(to: file, atomically: true, encoding: .utf8)

        let children = try listChildren(in: root)
        let item = try XCTUnwrap(children.first { $0["name"] as? String == "notes.txt" })
        let itemID = try XCTUnwrap(item["item_id"] as? String)
        XCTAssertFalse(itemID.contains(root.path))

        let metadata = try XCTUnwrap(ICloudDriveOps.metadata(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
        ])) as? [String: Any])
        XCTAssertEqual(metadata["name"] as? String, "notes.txt")

        let result = try XCTUnwrap(ICloudDriveOps.read(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
            "max_chars": 100,
        ])) as? [String: Any])
        XCTAssertEqual(result["content"] as? String, "approved content")
        XCTAssertFalse(result.keys.contains("path"))

        let downloaded = try XCTUnwrap(ICloudDriveOps.download(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
            "max_bytes": 100,
        ])) as? [String: Any])
        XCTAssertEqual(downloaded["base64"] as? String, Data("approved content".utf8).base64EncodedString())
    }

    func testListSkipsSymlinksThatEscapeApprovedFolder() throws {
        let parent = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        let root = parent.appendingPathComponent("approved", isDirectory: true)
        let outside = parent.appendingPathComponent("private.txt")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: parent) }
        try "private".write(to: outside, atomically: true, encoding: .utf8)
        try FileManager.default.createSymbolicLink(at: root.appendingPathComponent("leak.txt"), withDestinationURL: outside)

        let children = try listChildren(in: root)
        XCTAssertTrue(children.isEmpty)
    }

    func testListSkipsSymlinksWithinApprovedFolder() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let target = root.appendingPathComponent("target.txt")
        try "approved".write(to: target, atomically: true, encoding: .utf8)
        try FileManager.default.createSymbolicLink(at: root.appendingPathComponent("alias.txt"), withDestinationURL: target)

        let names = try listChildren(in: root).compactMap { $0["name"] as? String }
        XCTAssertEqual(names, ["target.txt"])
    }

    func testSearchMatchesNamesRatherThanFileContents() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        try "report inside content".write(to: root.appendingPathComponent("notes.txt"), atomically: true, encoding: .utf8)
        try "other content".write(to: root.appendingPathComponent("report.txt"), atomically: true, encoding: .utf8)
        let rootID = try XCTUnwrap(try listRoot(in: root)["item_id"] as? String)

        let result = try XCTUnwrap(ICloudDriveOps.search(Params([
            "allowed_roots": [root.path],
            "query": "REPORT",
            "folder_id": rootID,
            "limit": 50,
            "offset": 0,
        ])) as? [String: Any])
        let items = try XCTUnwrap(result["items"] as? [[String: Any]])
        XCTAssertEqual(items.compactMap { $0["name"] as? String }, ["report.txt"])
    }

    func testReadRefusesHTML() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        try "<script>unsafe()</script>".write(to: root.appendingPathComponent("page.html"), atomically: true, encoding: .utf8)

        let children = try listChildren(in: root)
        let itemID = try XCTUnwrap(children.first?["item_id"] as? String)
        XCTAssertThrowsError(try ICloudDriveOps.read(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
        ]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "unsupported_format")
        }
    }

    func testItemIdentifiersCannotEscapeApprovedFolder() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let rootPath = root.resolvingSymlinksInPath().standardizedFileURL.path
        let rootID = SHA256.hash(data: Data(rootPath.utf8)).prefix(16).map { String(format: "%02x", $0) }.joined()
        let locator = try JSONSerialization.data(
            withJSONObject: ["rootID": rootID, "relativePath": "../private.txt"],
            options: [.sortedKeys]
        )
        let itemID = locator.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        XCTAssertThrowsError(try ICloudDriveOps.metadata(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
        ]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "not_found")
        }
    }

    func testReadRefusesFilesLargerThanSourceLimit() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let file = root.appendingPathComponent("large.txt")
        XCTAssertTrue(FileManager.default.createFile(atPath: file.path, contents: Data()))
        let handle = try FileHandle(forWritingTo: file)
        try handle.truncate(atOffset: 8 * 1024 * 1024 + 1)
        try handle.close()
        let itemID = try XCTUnwrap(listChildren(in: root).first?["item_id"] as? String)

        XCTAssertThrowsError(try ICloudDriveOps.read(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
        ]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "content_unavailable")
        }
        XCTAssertThrowsError(try ICloudDriveOps.download(Params([
            "allowed_roots": [root.path],
            "item_id": itemID,
            "max_bytes": 100,
        ]))) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "content_unavailable")
        }
    }
}
