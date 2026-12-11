import CoreLocation
import MapKit
import XCTest
@testable import FootbridgeNative

final class MapsOpsTests: XCTestCase {
    func testCategoryTablesRoundTripAndMatchTheEngine() throws {
        var bridge = MapsOps.baseCategories
        XCTAssertEqual(bridge.count, 40)
        if #available(macOS 15, *) {
            XCTAssertEqual(MapsOps.newerCategories.count, 33)
            bridge.merge(MapsOps.newerCategories) { first, _ in first }
        }
        for (name, category) in bridge {
            XCTAssertEqual(MapsOps.categoryName(category), name)
        }

        let engineFile = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .appendingPathComponent("engine/internal/integrations/maps_location.go")
        let source = try String(contentsOf: engineFile, encoding: .utf8)
        let start = try XCTUnwrap(source.range(of: "var mapsCategories = []string{"))
        let end = try XCTUnwrap(source.range(of: "\n}", range: start.upperBound..<source.endIndex))
        let engine = try NSRegularExpression(pattern: #""([a-z_]+)""#)
            .matches(in: source, range: NSRange(start.upperBound..<end.lowerBound, in: source))
            .map { String(source[Range($0.range(at: 1), in: source)!]) }
        XCTAssertEqual(engine.count, 73)
        if #available(macOS 15, *) {
            XCTAssertEqual(Set(engine), Set(bridge.keys))
        }
    }

    func testUnknownCategoryIsRefused() {
        XCTAssertThrowsError(try MapsOps.categories(["cafe", "volcano"])) { error in
            XCTAssertEqual((error as? BridgeError)?.code, "unsupported_operation")
        }
        XCTAssertEqual(try MapsOps.categories(["cafe", "ev_charger"]), [.cafe, .evCharger])
    }

    func testDownsampleKeepsEndsAndBound() {
        let points = Array(0..<5000)
        let reduced = MapsOps.downsample(points, max: 1000)
        XCTAssertEqual(reduced.count, 1000)
        XCTAssertEqual(reduced.first, 0)
        XCTAssertEqual(reduced.last, 4999)
        XCTAssertEqual(reduced, reduced.sorted())
        XCTAssertEqual(MapsOps.downsample([1, 2, 3], max: 1000), [1, 2, 3])
    }

    func testTransitIsOnlyForTravelTimes() throws {
        XCTAssertThrowsError(try MapsOps.transport("transit", allowTransit: false))
        XCTAssertEqual(try MapsOps.transport("transit", allowTransit: true), .transit)
        XCTAssertThrowsError(try MapsOps.transport("cycling", allowTransit: true))
    }

    func testCoordinatesAreValidated() {
        XCTAssertThrowsError(try MapsOps.coordinate(Params(["latitude": 91.0, "longitude": 0.0])))
        XCTAssertThrowsError(try MapsOps.coordinate(Params(["latitude": 0.0])))
        XCTAssertEqual(try MapsOps.coordinate(Params(["latitude": 51.5, "longitude": -0.12])).longitude, -0.12)
    }

    func testErrorMapping() {
        func code(_ error: Error) -> String { MapsOps.mapsError(error, notFound: "a route").code }
        XCTAssertEqual(code(MKError(.loadingThrottled)), "rate_limited")
        XCTAssertEqual(code(MKError(.directionsNotFound)), "not_found")
        XCTAssertEqual(code(MKError(.serverFailure, userInfo: [NSLocalizedFailureReasonErrorKey: "No route."])), "not_found")
        XCTAssertEqual(code(MKError(.serverFailure)), "service_unavailable")
        XCTAssertEqual(code(CLError(.geocodeFoundNoResult)), "not_found")
        XCTAssertEqual(code(URLError(.notConnectedToInternet)), "service_unavailable")
    }

    func testLocationAuthorizationErrors() {
        XCTAssertNil(LocationOps.authorizationError(.authorizedAlways))
        XCTAssertEqual(LocationOps.authorizationError(.notDetermined)?.code, "permission_not_requested")
        XCTAssertEqual(LocationOps.authorizationError(.denied)?.code, "permission_denied")
        XCTAssertEqual(LocationOps.authorizationError(.restricted)?.code, "permission_restricted")
    }

    func testLocationFixOmitsUnknownAltitude() throws {
        let coordinate = CLLocationCoordinate2D(latitude: 51.5, longitude: -0.12)
        let when = Date(timeIntervalSince1970: 1_800_000_000)
        let flat = CLLocation(coordinate: coordinate, altitude: 0, horizontalAccuracy: 65.4, verticalAccuracy: -1, timestamp: when)
        let json = try JSONSerialization.jsonObject(with: JSONEncoder().encode(LocationFix(flat, approximate: false))) as? [String: Any]
        XCTAssertEqual(Set(json?.keys ?? [:].keys), ["latitude", "longitude", "horizontal_accuracy_meters", "timestamp", "precision"])
        XCTAssertEqual(json?["precision"] as? String, "precise")
        XCTAssertEqual(json?["horizontal_accuracy_meters"] as? Double, 65)
        XCTAssertEqual(ISO.parse(json?["timestamp"] as? String ?? ""), when)

        let high = CLLocation(coordinate: coordinate, altitude: 35.6, horizontalAccuracy: 10, verticalAccuracy: 4.2, timestamp: when)
        XCTAssertEqual(LocationFix(high, approximate: false).altitudeMeters, 36)
        XCTAssertEqual(LocationFix(high, approximate: false).verticalAccuracyMeters, 4)
        let reduced = LocationFix(high, approximate: true)
        XCTAssertEqual(reduced.precision, "approximate")
        XCTAssertNil(reduced.altitudeMeters)
        XCTAssertNil(reduced.verticalAccuracyMeters)
    }
}
