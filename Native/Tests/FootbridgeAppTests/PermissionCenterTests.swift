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
