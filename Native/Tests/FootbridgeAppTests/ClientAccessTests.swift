import XCTest
@testable import FootbridgeApp

final class ClientAccessTests: XCTestCase {
    private func decode(_ fields: String) throws -> ClientInfo {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .iso8601
        return try decoder.decode(ClientInfo.self, from: Data("""
        {
            "id": "test", "name": "Test", "created_at": "2026-01-01T00:00:00Z",
            "active": true, "interactive_ui": "inherit", "low_context": false,
            "recently_active": false, \(fields)
        }
        """.utf8))
    }

    func testEngineGrantsDisplayTheirAccessWithoutGrantingDisabledIntegrations() throws {
        let client = try decode("""
        "integration_grants": {"mail": true, "calendar": true, "contacts": false, "notes": true},
        "integration_access": {"mail": "read_only", "calendar": "full", "contacts": "full"}
        """)
        XCTAssertEqual(client.access(to: .mail), .readOnly)
        XCTAssertEqual(client.access(to: .calendar), .full)
        XCTAssertEqual(client.access(to: .contacts), .off)
        XCTAssertEqual(client.access(to: .notes), .readOnly)
        XCTAssertEqual(client.access(to: .messages), .off)
    }

    func testICloudSharingDoesNotImplyWriteAccess() throws {
        var client = try decode("""
        "integration_grants": {"icloud_drive": true},
        "icloud_drive_share": true
        """)
        XCTAssertEqual(client.access(to: .icloud_drive), .readOnly)
        client.icloudDriveWrite = true
        XCTAssertEqual(client.access(to: .icloud_drive), .full)
        client.integrationGrants?["icloud_drive"] = false
        XCTAssertEqual(client.access(to: .icloud_drive), .off)
        XCTAssertEqual(client.icloudDriveShare, true)
    }
}
