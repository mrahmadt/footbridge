import XCTest
@testable import FootbridgeApp

final class ReleaseUpdatesTests: XCTestCase {
    private let suite = "FootbridgeReleaseTests.\(UUID().uuidString)"
    private var defaults: UserDefaults { UserDefaults(suiteName: suite)! }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        super.tearDown()
    }

    private func response(_ code: Int, _ body: String = "") -> (Data, URLResponse) {
        (Data(body.utf8), HTTPURLResponse(url: URL(string: "https://example.test/latest")!,
                                         statusCode: code, httpVersion: nil, headerFields: nil)!)
    }

    @MainActor
    func testComparesNumericVersionsAndKeepsNoticeUntilUpdated() async {
        let newer = ReleaseUpdates(version: "0.9.9", defaults: defaults) {
            self.response(200, #"{"tag_name":"v0.10.0"}"#)
        }
        newer.setAutomatic(false)
        await newer.check()
        XCTAssertEqual(newer.availableReleaseURL?.absoluteString,
                       "https://github.com/mrahmadt/footbridge/releases/tag/v0.10.0")
        let relaunched = ReleaseUpdates(version: "0.9.9", defaults: defaults) { throw URLError(.notConnectedToInternet) }
        XCTAssertEqual(relaunched.availableTag, "v0.10.0")
        await relaunched.check()
        XCTAssertNotNil(relaunched.message)
        XCTAssertEqual(relaunched.availableTag, "v0.10.0")

        for installed in ["0.10.0", "1.0.0"] {
            let upgraded = ReleaseUpdates(version: installed, defaults: defaults) {
                self.response(200, #"{"tag_name":"0.10.0"}"#)
            }
            XCTAssertNil(upgraded.availableTag)
            await upgraded.check()
            XCTAssertNil(upgraded.availableReleaseURL)
            XCTAssertEqual(upgraded.message, "Footbridge is up to date.")
        }
    }

    @MainActor
    func testUnavailableOrInvalidReleaseIsNotReportedAsCurrent() async {
        for (code, body) in [(404, ""), (403, ""), (200, "{}"), (200, #"{"tag_name":"v1.0.0-beta.1"}"#)] {
            let updates = ReleaseUpdates(version: "0.1.0", defaults: defaults) { self.response(code, body) }
            updates.setAutomatic(false)
            await updates.check()
            XCTAssertNil(updates.availableTag)
            XCTAssertNotNil(updates.message)
            XCTAssertNotEqual(updates.message, "Footbridge is up to date.")
            if code == 404 { XCTAssertEqual(updates.message, "No public release is available to check.") }
        }
    }

    @MainActor
    func testAutomaticCheckRunsWhenDueAndManualCheckBypassesDailyLimit() async {
        let checked = expectation(description: "First automatic check")
        let updates = ReleaseUpdates(version: "1.0.0", defaults: defaults) {
            self.response(200, #"{"tag_name":"2.0.0"}"#)
        }
        let notice = updates.$availableTag.compactMap { $0 }.sink { _ in checked.fulfill() }
        defer { notice.cancel(); updates.setAutomatic(false) }
        let start = Date()
        updates.schedule()
        await fulfillment(of: [checked], timeout: 3)
        XCTAssertEqual(updates.availableTag, "2.0.0")

        var requests = 0
        let relaunched = ReleaseUpdates(version: "1.0.0", defaults: defaults) {
            requests += 1
            return self.response(404)
        }
        let now = Date()
        let due = relaunched.nextAutomaticCheck(at: now)
        XCTAssertGreaterThanOrEqual(due ?? .distantPast, start.addingTimeInterval(86_400))
        XCTAssertLessThanOrEqual(due ?? .distantFuture, now.addingTimeInterval(86_400))
        let tomorrow = now.addingTimeInterval(86_400)
        XCTAssertEqual(relaunched.nextAutomaticCheck(at: tomorrow), tomorrow)
        relaunched.setAutomatic(false)
        XCTAssertNil(relaunched.nextAutomaticCheck(at: tomorrow))
        await relaunched.check()
        XCTAssertEqual(requests, 1)
        XCTAssertNil(relaunched.availableTag)
        XCTAssertFalse(ReleaseUpdates(version: "1.0.0", defaults: defaults).automatic)
    }
}
