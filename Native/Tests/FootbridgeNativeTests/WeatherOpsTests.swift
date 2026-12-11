import XCTest
@testable import FootbridgeNative

final class WeatherOpsTests: XCTestCase {
    private func record(_ fields: [String: String]) throws -> String {
        let data = try JSONSerialization.data(withJSONObject: fields.merging(["v": "1"]) { a, _ in a }, options: [.sortedKeys])
        return String(decoding: data, as: UTF8.self)
    }

    func testRecordsAreSplitAndVersionChecked() throws {
        let text = try record(["condition": "Sunny"]) + WeatherOps.recordSeparator + record(["condition": "Cloudy"]) + "\n"
        XCTAssertEqual(try WeatherOps.records(from: text).compactMap { $0["condition"] as? String }, ["Sunny", "Cloudy"])

        for bad in ["", "not json", #"{"v":"2","condition":"Sunny"}"#, #"{"condition":"Sunny"}"#] {
            XCTAssertThrowsError(try WeatherOps.records(from: bad), bad) { error in
                XCTAssertEqual((error as? BridgeError)?.code, "unsupported_format")
            }
        }
    }

    func testCurrentConditionsKeepPercentScaleAndDropEmptyFields() {
        let out = WeatherOps.normalize([
            "v": "1", "date": "2026-12-10T09:00:00+03:00", "condition": "Partly Cloudy", "temperature": "9°C",
            "humidity": "84", "precipitation_chance": "51", "wind_direction": "202.5", "uv_index": "3",
            "pressure": "30.33 inHg", "feels_like": "", "air_quality_index": "",
        ], kind: "current")
        XCTAssertEqual(out["humidity_percent"] as? Int, 84)
        XCTAssertEqual(out["precipitation_chance_percent"] as? Int, 51)
        XCTAssertEqual(out["wind_direction_degrees"] as? Int, 203)
        XCTAssertEqual(out["uv_index"] as? Double, 3)
        XCTAssertEqual(out["temperature"] as? String, "9°C")
        XCTAssertEqual(out["time"] as? String, "2026-12-10T09:00:00+03:00")
        XCTAssertNil(out["feels_like"] ?? nil)
        XCTAssertNil(out["air_quality_index"] ?? nil)
    }

    func testForecastsConvertFractionsToPercent() {
        let hourly = WeatherOps.normalize(["humidity": "0.85", "precipitation_chance": "0.3", "date": "2026-12-10T10:00:00+03:00"], kind: "hourly")
        XCTAssertEqual(hourly["humidity_percent"] as? Int, 85)
        XCTAssertEqual(hourly["precipitation_chance_percent"] as? Int, 30)
        XCTAssertEqual(hourly["time"] as? String, "2026-12-10T10:00:00+03:00")
        XCTAssertNil(hourly["date"] ?? nil)
    }

    func testDailyDateIsTheCalendarDayAtThePlace() {
        // Each daily period starts at local midnight at the place, shown here in UTC+3.
        let cases = [
            "2026-12-10T00:00:00+03:00": "2026-12-10", // UTC+3
            "2026-12-10T18:00:00+03:00": "2026-12-11", // UTC+9
            "2026-12-10T08:00:00+03:00": "2026-12-10", // UTC−5
            "2026-12-10T02:00:00+03:00": "2026-12-10", // UTC+1
            "2026-12-10T21:30:00+03:00": "2026-12-11", // UTC+5:30
            "2026-12-10T13:00:00+03:00": "2026-12-10", // UTC−10
        ]
        for (start, day) in cases {
            let out = WeatherOps.normalize(["date": start], kind: "daily")
            XCTAssertEqual(out["date"] as? String, day, start)
            XCTAssertEqual(out["starts_at"] as? String, start)
        }
    }

    func testPlaceValidationAndMatchedAddress() throws {
        for params in [["city": "Example City"], ["city": " ", "country": "Example Country"], ["city": "A\nB", "country": "Example Country"]] {
            XCTAssertThrowsError(try WeatherOps.place(Params(params))) { error in
                XCTAssertEqual((error as? BridgeError)?.code, "invalid_input")
            }
        }
        let place = try WeatherOps.place(Params(["city": " Example City ", "state": "", "country": "Example Country"]))
        XCTAssertNil(place.state)
        let location = WeatherOps.location(place, matched: "1 Example Street\nExample City\nExample Country\n")
        XCTAssertEqual(location["matched_address"] as? String, "1 Example Street, Example City, Example Country")
        XCTAssertEqual(location["city"] as? String, "Example City")
    }

    func testShortcutErrorsAreMapped() {
        XCTAssertEqual(WeatherOps.failure(Data("Error: The operation couldn’t be completed. (kCLErrorDomain error 2.)".utf8)).code, "rate_limited")
        XCTAssertEqual(WeatherOps.failure(Data("Error: The location specified in the Get Weather Forecast action could not be found.".utf8)).code, "not_found")
        let other = WeatherOps.failure(Data("Error: Something else".utf8))
        XCTAssertEqual(other.code, "shortcut_failed")
        XCTAssertEqual(other.details?["detail"]?.value as? String, "Something else")
    }

    func testShortcutComparesKindAsText() throws {
        let plist = try PropertyListSerialization.propertyList(from: try WeatherShortcut.data(), format: nil)
        let actions = try XCTUnwrap((plist as? [String: Any])?["WFWorkflowActions"] as? [[String: Any]])
        let conditions = actions.compactMap { $0["WFWorkflowActionParameters"] as? [String: Any] }
            .filter { $0["WFConditionalActionString"] != nil }
        XCTAssertEqual(conditions.compactMap { $0["WFConditionalActionString"] as? String }, ["current", "hourly"])
        for condition in conditions {
            // Without the text coercion, Shortcuts drops the comparison when the shortcut is added.
            let input = try XCTUnwrap(condition["WFInput"] as? [String: Any])
            let variable = try XCTUnwrap((input["Variable"] as? [String: Any])?["Value"] as? [String: Any])
            let coercion = (variable["Aggrandizements"] as? [[String: Any]])?.first
            XCTAssertEqual(coercion?["CoercionItemClass"] as? String, "WFStringContentItem")
        }
    }

    func testAuthorizationSetupRunsEachWeatherActionAndContinuesAfterFailure() {
        var calls: [(String, [String: Any])] = []
        let failed = WeatherOps.prepareShortcutAuthorization { kind, params in
            calls.append((kind, params.raw))
            if kind == "daily" { throw BridgeError("timeout", "timed out") }
        }

        XCTAssertEqual(calls.map(\.0), ["current", "daily", "hourly"])
        XCTAssertEqual(failed, ["daily"])
        for (_, params) in calls {
            XCTAssertEqual(params["city"] as? String, "Cupertino")
            XCTAssertEqual(params["state"] as? String, "California")
            XCTAssertEqual(params["country"] as? String, "United States")
            XCTAssertEqual(params["timeout_seconds"] as? Int, 60)
        }
    }
}
