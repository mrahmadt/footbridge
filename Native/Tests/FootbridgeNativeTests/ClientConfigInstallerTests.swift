import Foundation
import XCTest
@testable import FootbridgeNative

final class ClientConfigInstallerTests: XCTestCase {
    private let key = String(repeating: "a", count: 64)
    private let engine = "/Applications/Footbridge.app/Contents/Helpers/footbridge-engine"

    func testClaudeInstallPreservesSettingsAndBacksUpExistingFile() throws {
        let home = try temporaryHome()
        let target = home.appendingPathComponent("Library/Application Support/Claude/claude_desktop_config.json")
        try FileManager.default.createDirectory(at: target.deletingLastPathComponent(), withIntermediateDirectories: true)
        let original = #"{"preferences":{"theme":"dark"},"mcpServers":{"other":{"command":"other"}}}"#
        try Data(original.utf8).write(to: target)

        let result = try MCPClientConfigInstaller.install(
            target: .claudeDesktop,
            apiKey: key,
            enginePath: engine,
            home: home
        )

        XCTAssertEqual(result.configurationURL, target)
        XCTAssertNotNil(result.backupURL)
        XCTAssertEqual(try String(contentsOf: try XCTUnwrap(result.backupURL), encoding: .utf8), original)
        let config = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: target)) as? [String: Any])
        XCTAssertEqual((config["preferences"] as? [String: Any])?["theme"] as? String, "dark")
        let servers = try XCTUnwrap(config["mcpServers"] as? [String: [String: Any]])
        XCTAssertNotNil(servers["other"])
        XCTAssertEqual(servers["footbridge"]?["command"] as? String, engine)
        XCTAssertNil(servers["footbridge"]?["type"])
        XCTAssertEqual((servers["footbridge"]?["env"] as? [String: String])?["FOOTBRIDGE_API_KEY"], key)
        XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: target.path)[.posixPermissions] as? NSNumber, 0o600)
    }

    func testCursorAndCopilotUseTheirGlobalConfigurationLocations() throws {
        let home = try temporaryHome()
        let copilotHome = home.appendingPathComponent("custom-copilot-home", isDirectory: true)

        let cursor = try MCPClientConfigInstaller.install(
            target: .cursor, apiKey: key, enginePath: engine, home: home
        )
        let vscode = try MCPClientConfigInstaller.install(
            target: .visualStudioCode,
            apiKey: key,
            enginePath: engine,
            home: home,
            copilotHome: copilotHome
        )

        XCTAssertEqual(cursor.configurationURL, home.appendingPathComponent(".cursor/mcp.json"))
        XCTAssertEqual(vscode.configurationURL, copilotHome.appendingPathComponent("mcp-config.json"))
        for result in [cursor, vscode] {
            let config = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: result.configurationURL)) as? [String: Any])
            let server = try XCTUnwrap((config["mcpServers"] as? [String: [String: Any]])?["footbridge"])
            XCTAssertEqual(server["type"] as? String, "stdio")
            XCTAssertEqual((server["env"] as? [String: String])?["FOOTBRIDGE_API_KEY"], key)
            XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: result.configurationURL.path)[.posixPermissions] as? NSNumber, 0o600)
        }
    }

    func testDoesNotOverwriteConflictingServer() throws {
        let home = try temporaryHome()
        let target = home.appendingPathComponent("Library/Application Support/Claude/claude_desktop_config.json")
        try FileManager.default.createDirectory(at: target.deletingLastPathComponent(), withIntermediateDirectories: true)
        let original = #"{"mcpServers":{"footbridge":{"command":"/different/server","args":["stdio"]}}}"#
        try Data(original.utf8).write(to: target)

        XCTAssertThrowsError(try MCPClientConfigInstaller.install(
            target: .claudeDesktop, apiKey: key, enginePath: engine, home: home
        )) { error in
            XCTAssertEqual(error as? MCPClientConfigInstallError, .serverNameConflict)
        }

        XCTAssertEqual(try String(contentsOf: target, encoding: .utf8), original)
    }

    func testReinstallProtectsAnUnchangedConfiguration() throws {
        let home = try temporaryHome()
        func install() throws -> MCPClientConfigInstallResult {
            try MCPClientConfigInstaller.install(target: .cursor, apiKey: key, enginePath: engine, home: home)
        }
        let path = try install().configurationURL
        let original = try Data(contentsOf: path)
        try FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: path.path)
        _ = try install()
        XCTAssertEqual(try Data(contentsOf: path), original)
        XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: path.path)[.posixPermissions] as? NSNumber, 0o600)
        XCTAssertNil(try install().backupURL)
    }

    func testInvalidConfigurationAndKeyLeaveExistingFileUnchanged() throws {
        let home = try temporaryHome()
        let target = home.appendingPathComponent("Library/Application Support/Claude/claude_desktop_config.json")
        try FileManager.default.createDirectory(at: target.deletingLastPathComponent(), withIntermediateDirectories: true)
        let original = "{ invalid"
        try Data(original.utf8).write(to: target)

        XCTAssertThrowsError(try MCPClientConfigInstaller.install(
            target: .claudeDesktop, apiKey: key, enginePath: engine, home: home
        )) { error in
            XCTAssertEqual(error as? MCPClientConfigInstallError, .invalidConfiguration)
        }
        XCTAssertEqual(try String(contentsOf: target, encoding: .utf8), original)

        XCTAssertThrowsError(try MCPClientConfigInstaller.install(
            target: .claudeDesktop, apiKey: "not-a-key", enginePath: engine, home: home
        )) { error in
            XCTAssertEqual(error as? MCPClientConfigInstallError, .invalidKey)
        }
        XCTAssertEqual(try String(contentsOf: target, encoding: .utf8), original)
    }

    private func temporaryHome() throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: url) }
        return url
    }
}
