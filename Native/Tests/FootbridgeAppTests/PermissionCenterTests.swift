import XCTest
@testable import FootbridgeApp

final class PermissionCenterTests: XCTestCase {
    private let suite = "FootbridgePermissionTests.\(UUID().uuidString)"
    private var defaults: UserDefaults { UserDefaults(suiteName: suite)! }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        super.tearDown()
    }

    private final class FakeCheck {
        var completions: [(PermissionStatus) -> Void] = []

        func start(_ completion: @escaping (PermissionStatus) -> Void) -> AnyObject {
            completions.append(completion)
            return self
        }
    }

    @MainActor
    private func finish(_ check: FakeCheck, with status: PermissionStatus) async {
        check.completions.removeLast()(status)
        let delivered = expectation(description: "Check result delivered")
        DispatchQueue.main.async { delivered.fulfill() }
        await fulfillment(of: [delivered], timeout: 1)
    }

    @MainActor
    func testMailAndMessagesAccessAreIndependent() async throws {
        let files = FileManager.default
        let home = files.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        let mail = home.appendingPathComponent("Library/Mail")
        let messages = home.appendingPathComponent("Library/Messages/chat.db")
        XCTAssertEqual(PermissionCenter.currentStatus(for: .mailFolder, home: home), .unavailable("Mail isn't set up on this Mac"))
        try files.createDirectory(at: mail, withIntermediateDirectories: true)
        addTeardownBlock {
            try files.setAttributes([.posixPermissions: 0o700], ofItemAtPath: mail.path)
            try files.removeItem(at: home)
        }
        try files.createDirectory(at: messages.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data().write(to: messages)

        try files.setAttributes([.posixPermissions: 0], ofItemAtPath: messages.path)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .mailFolder, home: home), .granted)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .messagesFolder, home: home), .notGrantedInSettings)

        try files.setAttributes([.posixPermissions: 0o600], ofItemAtPath: messages.path)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .mailFolder, home: home), .granted)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .messagesFolder, home: home), .granted)

        try files.setAttributes([.posixPermissions: 0], ofItemAtPath: mail.path)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .mailFolder, home: home), .notGrantedInSettings)
        XCTAssertEqual(PermissionCenter.currentStatus(for: .messagesFolder, home: home), .granted)
    }

    func testWhatsAppDataStatus() throws {
        let files = FileManager.default
        let home = files.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        let database = home.appendingPathComponent("Library/Group Containers/group.net.whatsapp.WhatsApp.shared/ChatStorage.sqlite")
        addTeardownBlock { try? files.removeItem(at: home) }

        XCTAssertEqual(PermissionCenter.whatsAppDataStatus(home: home, installed: false), .unavailable("WhatsApp for Mac isn't installed"))
        XCTAssertEqual(PermissionCenter.whatsAppDataStatus(home: home, installed: true), .unavailable("Open WhatsApp for Mac and sign in"))

        try files.createDirectory(at: database.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data().write(to: database)
        try files.setAttributes([.posixPermissions: 0], ofItemAtPath: database.path)
        XCTAssertEqual(PermissionCenter.whatsAppDataStatus(home: home, installed: true), .notGrantedInSettings)

        try files.setAttributes([.posixPermissions: 0o600], ofItemAtPath: database.path)
        XCTAssertEqual(PermissionCenter.whatsAppDataStatus(home: home, installed: true), .granted)
    }

    func testOnlyActiveWebhookSourcesNeedAccess() {
        let idle = WebhookSourceStatus(active: false, baselined: false, captured: 0, skipped: [:], gaps: [])
        var status = WebhookServiceStatus(locked: false, subscriptions: 1, pending: 0, inFlight: 0, failed: 0,
                                          backpressure: false, sources: ["mail": idle, "messages": idle, "whatsapp": idle])
        status.sources["mail"]?.active = true
        let permissions: [PermissionKind: PermissionStatus] = [.mailFolder: .granted, .messagesFolder: .notGrantedInSettings,
                                                               .whatsappData: .notGrantedInSettings]
        XCTAssertTrue(status.missingAccess(permissions).isEmpty)
        status.sources["messages"]?.active = true
        status.sources["whatsapp"]?.active = true
        XCTAssertEqual(status.missingAccess(permissions), [.messages, .whatsapp])
    }

    @MainActor
    func testAnsweredRequestIsCheckedQuietlyAfterRelaunch() async {
        let first = FakeCheck()
        let center = PermissionCenter(defaults: defaults, localNetworkCheck: first.start)
        XCTAssertEqual(center.status(for: .localNetwork), .notRequested)
        XCTAssertTrue(first.completions.isEmpty)

        center.request(.localNetwork)
        XCTAssertEqual(center.status(for: .localNetwork), .requesting)
        await finish(first, with: .granted)
        XCTAssertEqual(center.status(for: .localNetwork), .granted)

        let relaunch = FakeCheck()
        let relaunched = PermissionCenter(defaults: defaults, localNetworkCheck: relaunch.start)
        XCTAssertEqual(relaunched.status(for: .localNetwork), .checking)
        XCTAssertEqual(relaunch.completions.count, 1)
        await finish(relaunch, with: .denied)
        XCTAssertEqual(relaunched.status(for: .localNetwork), .denied)

        relaunched.refreshAll()
        XCTAssertEqual(relaunched.status(for: .localNetwork), .denied)
        XCTAssertEqual(relaunch.completions.count, 1)
    }

    @MainActor
    func testUnansweredRequestIsNotCheckedAfterRelaunch() async {
        let first = FakeCheck()
        let center = PermissionCenter(defaults: defaults, localNetworkCheck: first.start)
        center.request(.localNetwork)
        await finish(first, with: .limited("No answer yet; try again"))

        let relaunch = FakeCheck()
        let relaunched = PermissionCenter(defaults: defaults, localNetworkCheck: relaunch.start)
        XCTAssertEqual(relaunched.status(for: .localNetwork), .notRequested)
        XCTAssertTrue(relaunch.completions.isEmpty)
    }
}
