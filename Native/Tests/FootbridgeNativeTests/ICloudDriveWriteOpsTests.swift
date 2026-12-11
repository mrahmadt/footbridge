import Foundation
import XCTest
@testable import FootbridgeNative

final class ICloudDriveWriteOpsTests: XCTestCase {
    private var mobileDocuments: URL!
    private var cloudDocs: URL!
    private var trashed: [URL] = []

    override func setUpWithError() throws {
        mobileDocuments = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        cloudDocs = mobileDocuments.appendingPathComponent("com~apple~CloudDocs", isDirectory: true)
        try FileManager.default.createDirectory(at: cloudDocs, withIntermediateDirectories: true)
        ICloudDriveOps.mobileDocumentsOverride = mobileDocuments
        ICloudDriveOps.trashObserver = { [unowned self] url in trashed.append(url) }
    }

    override func tearDownWithError() throws {
        ICloudDriveOps.mobileDocumentsOverride = nil
        ICloudDriveOps.trashObserver = nil
        for url in trashed { try? FileManager.default.removeItem(at: url) }
        try? FileManager.default.removeItem(at: mobileDocuments)
    }

    private func run(_ op: (Params) throws -> Any?, _ values: [String: Any]) throws -> [String: Any] {
        var parameters = values
        parameters["allowed_roots"] = [cloudDocs.path]
        return try XCTUnwrap(op(Params(parameters)) as? [String: Any])
    }

    private func rootID() throws -> String {
        let listing = try run(ICloudDriveOps.list, ["limit": 50, "offset": 0])
        return try XCTUnwrap((listing["items"] as? [[String: Any]])?.first?["item_id"] as? String)
    }

    private func children(of folderID: String) throws -> [[String: Any]] {
        let listing = try run(ICloudDriveOps.list, ["folder_id": folderID, "limit": 200, "offset": 0])
        return try XCTUnwrap(listing["items"] as? [[String: Any]])
    }

    private func id(of name: String, in folderID: String) throws -> String {
        let match = try children(of: folderID).first { $0["name"] as? String == name }
        return try XCTUnwrap(match?["item_id"] as? String, "\(name) not found")
    }

    private func assertFails(_ code: String, _ op: (Params) throws -> Any?, _ values: [String: Any], file: StaticString = #filePath, line: UInt = #line) {
        var parameters = values
        parameters["allowed_roots"] = [cloudDocs.path]
        XCTAssertThrowsError(try op(Params(parameters)), file: file, line: line) { error in
            XCTAssertEqual((error as? BridgeError)?.code, code, file: file, line: line)
        }
    }

    func testCreateFoldersAndFilesAndNeverOverwrite() throws {
        let root = try rootID()
        let folder = try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Reports"])
        XCTAssertEqual(folder["name"] as? String, "Reports")
        XCTAssertEqual(folder["is_directory"] as? Bool, true)
        let folderID = try XCTUnwrap(folder["item_id"] as? String)

        let text = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "notes.txt", "text": "hello"])
        XCTAssertEqual(text["name"] as? String, "notes.txt")
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Reports/notes.txt")), "hello")
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "empty.txt", "text": ""])
        let bytes = Data([0, 1, 2, 255])
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "data.bin", "base64": bytes.base64EncodedString()])
        XCTAssertEqual(try Data(contentsOf: cloudDocs.appendingPathComponent("Reports/data.bin")), bytes)

        assertFails("conflict", ICloudDriveOps.createFile, ["parent_id": folderID, "name": "notes.txt", "text": "other"])
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Reports/notes.txt")), "hello")
        assertFails("conflict", ICloudDriveOps.createFolder, ["parent_id": root, "name": "reports"])
        let second = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "notes.txt", "text": "second", "on_conflict": "keep_both"])
        XCTAssertEqual(second["name"] as? String, "notes 2.txt")
        let third = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "notes.txt", "text": "third", "on_conflict": "keep_both"])
        XCTAssertEqual(third["name"] as? String, "notes 3.txt")
    }

    func testNamesAndInlineSizeAreValidated() throws {
        let root = try rootID()
        for bad in ["", " lead", "trail ", ".hidden", "a/b", "a:b", "bad\u{0}name", "doc.icloud", String(repeating: "x", count: 256)] {
            assertFails("invalid_input", ICloudDriveOps.createFolder, ["parent_id": root, "name": bad])
        }
        assertFails("invalid_input", ICloudDriveOps.createFile, ["parent_id": root, "name": "a.txt"])
        assertFails("invalid_input", ICloudDriveOps.createFile, ["parent_id": root, "name": "a.txt", "text": "x", "base64": "eA=="])
        assertFails("invalid_input", ICloudDriveOps.createFile, ["parent_id": root, "name": "a.txt", "base64": "not base64!"])
        assertFails("invalid_input", ICloudDriveOps.createFile, ["parent_id": root, "name": "big.txt", "text": String(repeating: "x", count: ICloudDriveOps.maxInlineWriteBytes + 1)])
        XCTAssertTrue(try children(of: root).isEmpty)
    }

    func testUploadedFileIsMovedIntoPlaceAndSizeIsChecked() throws {
        let root = try rootID()
        let source = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data(count: 2_000_000).write(to: source)
        let created = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "movie.mov", "source_path": source.path])
        XCTAssertEqual(created["size_bytes"] as? Int, 2_000_000)
        XCTAssertFalse(FileManager.default.fileExists(atPath: source.path))
        assertFails("not_found", ICloudDriveOps.createFile, ["parent_id": root, "name": "again.mov", "source_path": source.path])
        assertFails("not_found", ICloudDriveOps.createFile, ["parent_id": root, "name": "rel.mov", "source_path": "/etc/hosts/../nope"])
    }

    func testRenameFilesAndFoldersIncludingCaseOnlyChange() throws {
        let root = try rootID()
        let folderID = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Old"])["item_id"] as? String)
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "a.txt", "text": "a"])
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folderID, "name": "b.txt", "text": "b"])

        let renamedFolder = try run(ICloudDriveOps.renameItem, ["item_id": folderID, "new_name": "New"])
        XCTAssertEqual(renamedFolder["name"] as? String, "New")
        let newFolderID = try XCTUnwrap(renamedFolder["item_id"] as? String)
        XCTAssertTrue(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("New/a.txt").path))

        let fileID = try id(of: "a.txt", in: newFolderID)
        XCTAssertEqual(try run(ICloudDriveOps.renameItem, ["item_id": fileID, "new_name": "renamed.txt"])["name"] as? String, "renamed.txt")
        assertFails("conflict", ICloudDriveOps.renameItem, ["item_id": try id(of: "renamed.txt", in: newFolderID), "new_name": "b.txt"])
        assertFails("conflict", ICloudDriveOps.renameItem, ["item_id": try id(of: "renamed.txt", in: newFolderID), "new_name": "B.TXT"])

        let upper = try run(ICloudDriveOps.renameItem, ["item_id": try id(of: "b.txt", in: newFolderID), "new_name": "B.txt"])
        XCTAssertEqual(upper["name"] as? String, "B.txt")
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: cloudDocs.appendingPathComponent("New").path).sorted(), ["B.txt", "renamed.txt"])
    }

    func testMoveAndCopyStayInsideSelectedFolders() throws {
        let root = try rootID()
        let source = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Source"])["item_id"] as? String)
        let target = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Target"])["item_id"] as? String)
        _ = try run(ICloudDriveOps.createFile, ["parent_id": source, "name": "doc.txt", "text": "doc"])
        _ = try run(ICloudDriveOps.createFile, ["parent_id": target, "name": "doc.txt", "text": "existing"])
        let docID = try id(of: "doc.txt", in: source)

        assertFails("conflict", ICloudDriveOps.moveItem, ["item_id": docID, "destination_id": target])
        let moved = try run(ICloudDriveOps.moveItem, ["item_id": docID, "destination_id": target, "new_name": "doc moved.txt"])
        XCTAssertEqual(moved["name"] as? String, "doc moved.txt")
        XCTAssertFalse(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("Source/doc.txt").path))
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Target/doc moved.txt")), "doc")
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Target/doc.txt")), "existing")

        let copied = try run(ICloudDriveOps.copyItem, ["item_id": try id(of: "doc.txt", in: target), "destination_id": target])
        XCTAssertEqual(copied["name"] as? String, "doc 2.txt")
        let folderCopy = try run(ICloudDriveOps.copyItem, ["item_id": target, "destination_id": source, "new_name": "Target copy"])
        XCTAssertEqual(folderCopy["name"] as? String, "Target copy")
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: cloudDocs.appendingPathComponent("Source/Target copy").path).sorted(), ["doc 2.txt", "doc moved.txt", "doc.txt"])
        XCTAssertTrue(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("Target/doc.txt").path))

        let nested = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": target, "name": "Nested"])["item_id"] as? String)
        assertFails("invalid_input", ICloudDriveOps.moveItem, ["item_id": target, "destination_id": nested])
        assertFails("invalid_input", ICloudDriveOps.copyItem, ["item_id": target, "destination_id": target])
        let movedFolder = try run(ICloudDriveOps.moveItem, ["item_id": nested, "destination_id": source])
        XCTAssertEqual(movedFolder["name"] as? String, "Nested")
        XCTAssertTrue(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("Source/Nested").path))
    }

    func testChangesCannotReachOutsideSelectedFolders() throws {
        let work = cloudDocs.appendingPathComponent("Work", isDirectory: true)
        let other = cloudDocs.appendingPathComponent("Other", isDirectory: true)
        try FileManager.default.createDirectory(at: work, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: other, withIntermediateDirectories: true)
        try "keep".write(to: other.appendingPathComponent("secret.txt"), atomically: true, encoding: .utf8)
        let workID = try XCTUnwrap(ICloudDriveOps.list(Params(["allowed_roots": [work.path], "limit": 5, "offset": 0])) as? [String: Any])
        let workRoot = try XCTUnwrap((workID["items"] as? [[String: Any]])?.first?["item_id"] as? String)
        let otherListing = try XCTUnwrap(ICloudDriveOps.list(Params(["allowed_roots": [other.path], "limit": 5, "offset": 0])) as? [String: Any])
        let otherRoot = try XCTUnwrap((otherListing["items"] as? [[String: Any]])?.first?["item_id"] as? String)
        let otherFile = try XCTUnwrap(try XCTUnwrap(ICloudDriveOps.list(Params(["allowed_roots": [other.path], "folder_id": otherRoot, "limit": 5, "offset": 0])) as? [String: Any])["items"] as? [[String: Any]]).first?["item_id"] as! String

        let scoped: [String: Any] = ["allowed_roots": [work.path]]
        func fails(_ op: (Params) throws -> Any?, _ values: [String: Any]) {
            XCTAssertThrowsError(try op(Params(scoped.merging(values) { _, new in new }))) { error in
                XCTAssertEqual((error as? BridgeError)?.code, "not_found")
            }
        }
        fails(ICloudDriveOps.createFolder, ["parent_id": otherRoot, "name": "x"])
        fails(ICloudDriveOps.renameItem, ["item_id": otherFile, "new_name": "y.txt"])
        fails(ICloudDriveOps.trashItem, ["item_id": otherFile])
        fails(ICloudDriveOps.copyItem, ["item_id": otherFile, "destination_id": workRoot])
        let created = try XCTUnwrap(ICloudDriveOps.createFile(Params(scoped.merging(["parent_id": workRoot, "name": "mine.txt", "text": "m"]) { _, new in new })) as? [String: Any])
        fails(ICloudDriveOps.moveItem, ["item_id": created["item_id"] as Any, "destination_id": otherRoot])
        XCTAssertTrue(FileManager.default.fileExists(atPath: other.appendingPathComponent("secret.txt").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: work.appendingPathComponent("mine.txt").path))
    }

    func testSelectedFoldersAndPackageContentsCannotBeChanged() throws {
        let root = try rootID()
        for op in [ICloudDriveOps.renameItem, ICloudDriveOps.trashItem] {
            assertFails("unsupported_operation", op, ["item_id": root, "new_name": "Renamed"])
        }
        assertFails("unsupported_operation", ICloudDriveOps.copyItem, ["item_id": root, "destination_id": root])

        let package = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Tool.app"])["item_id"] as? String)
        try "x".write(to: cloudDocs.appendingPathComponent("Tool.app/inner.txt"), atomically: true, encoding: .utf8)
        let inner = try id(of: "inner.txt", in: package)
        assertFails("unsupported_operation", ICloudDriveOps.createFile, ["parent_id": package, "name": "new.txt", "text": "n"])
        assertFails("unsupported_operation", ICloudDriveOps.renameItem, ["item_id": inner, "new_name": "other.txt"])
        assertFails("unsupported_operation", ICloudDriveOps.trashItem, ["item_id": inner])
        XCTAssertEqual(try run(ICloudDriveOps.renameItem, ["item_id": package, "new_name": "Tool2.app"])["name"] as? String, "Tool2.app")
    }

    func testTrashMovesItemsOutOfTheFolderWithoutDeletingThem() throws {
        let root = try rootID()
        let folder = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Old stuff"])["item_id"] as? String)
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folder, "name": "keep.txt", "text": "keep"])
        let file = try XCTUnwrap(try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "gone.txt", "text": "gone"])["item_id"] as? String)

        let result = try run(ICloudDriveOps.trashItem, ["item_id": file])
        XCTAssertEqual(result["trashed"] as? Bool, true)
        XCTAssertEqual(result["name"] as? String, "gone.txt")
        XCTAssertFalse(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("gone.txt").path))
        let trashedFile = try XCTUnwrap(trashed.last)
        XCTAssertEqual(try String(contentsOf: trashedFile), "gone")

        _ = try run(ICloudDriveOps.trashItem, ["item_id": folder])
        XCTAssertFalse(FileManager.default.fileExists(atPath: cloudDocs.appendingPathComponent("Old stuff").path))
        let trashedFolder = try XCTUnwrap(trashed.last)
        XCTAssertEqual(try String(contentsOf: trashedFolder.appendingPathComponent("keep.txt")), "keep")
        assertFails("not_found", ICloudDriveOps.trashItem, ["item_id": file])
    }

    func testCheckDestinationChangesNothing() throws {
        let root = try rootID()
        _ = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "a.txt", "text": "a"])
        XCTAssertEqual(try run(ICloudDriveOps.checkDestination, ["parent_id": root, "name": "b.txt"])["name"] as? String, "b.txt")
        XCTAssertEqual(try run(ICloudDriveOps.checkDestination, ["parent_id": root, "name": "a.txt", "on_conflict": "keep_both"])["name"] as? String, "a 2.txt")
        assertFails("conflict", ICloudDriveOps.checkDestination, ["parent_id": root, "name": "a.txt"])
        XCTAssertEqual(try children(of: root).count, 1)
    }

    func testReplaceMovesTheOldFileToTheTrash() throws {
        let root = try rootID()
        _ = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "Report.txt", "text": "old"])
        let checked = try run(ICloudDriveOps.checkDestination, ["parent_id": root, "name": "Report.txt", "on_conflict": "replace"])
        XCTAssertEqual(checked["replaces"] as? Bool, true)
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Report.txt")), "old")

        let replaced = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "report.txt", "text": "new", "on_conflict": "replace"])
        XCTAssertEqual(replaced["name"] as? String, "report.txt")
        XCTAssertEqual(replaced["replaced"] as? Bool, true)
        XCTAssertEqual(try children(of: root).compactMap { $0["name"] as? String }, ["report.txt"])
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("report.txt")), "new")
        XCTAssertEqual(try String(contentsOf: try XCTUnwrap(trashed.last)), "old")

        let source = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("uploaded".utf8).write(to: source)
        let uploaded = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "report.txt", "source_path": source.path, "on_conflict": "replace"])
        XCTAssertEqual(uploaded["replaced"] as? Bool, true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: source.path))
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("report.txt")), "uploaded")
        XCTAssertEqual(try String(contentsOf: try XCTUnwrap(trashed.last)), "new")
        XCTAssertEqual(trashed.count, 2)

        let fresh = try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "fresh.txt", "base64": Data("f".utf8).base64EncodedString(), "on_conflict": "replace"])
        XCTAssertNil(fresh["replaced"])
        XCTAssertEqual(trashed.count, 2)
    }

    func testReplaceNeverTouchesFoldersOrOtherOperations() throws {
        let root = try rootID()
        let folder = try XCTUnwrap(try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Docs"])["item_id"] as? String)
        _ = try run(ICloudDriveOps.createFolder, ["parent_id": root, "name": "Tool.app"])
        let file = try XCTUnwrap(try run(ICloudDriveOps.createFile, ["parent_id": root, "name": "a.txt", "text": "a"])["item_id"] as? String)
        _ = try run(ICloudDriveOps.createFile, ["parent_id": folder, "name": "a.txt", "text": "inner"])

        for name in ["Docs", "Tool.app"] {
            assertFails("conflict", ICloudDriveOps.createFile, ["parent_id": root, "name": name, "text": "x", "on_conflict": "replace"])
            assertFails("conflict", ICloudDriveOps.checkDestination, ["parent_id": root, "name": name, "on_conflict": "replace"])
        }
        assertFails("invalid_input", ICloudDriveOps.createFolder, ["parent_id": root, "name": "Docs", "on_conflict": "replace"])
        assertFails("invalid_input", ICloudDriveOps.renameItem, ["item_id": file, "new_name": "Docs", "on_conflict": "replace"])
        assertFails("invalid_input", ICloudDriveOps.moveItem, ["item_id": file, "destination_id": folder, "on_conflict": "replace"])
        assertFails("invalid_input", ICloudDriveOps.copyItem, ["item_id": file, "destination_id": folder, "on_conflict": "replace"])
        XCTAssertTrue(trashed.isEmpty)
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("Docs/a.txt")), "inner")
        XCTAssertEqual(try String(contentsOf: cloudDocs.appendingPathComponent("a.txt")), "a")
    }
}
