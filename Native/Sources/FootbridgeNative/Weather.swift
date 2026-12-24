import Foundation

/// Weather comes from the owner's "Footbridge Weather" shortcut, run with `/usr/bin/shortcuts`.
/// The shortcut uses the Shortcuts weather actions, so each Mac fetches its own weather.
/// WeatherKit isn't used: Apple doesn't offer it to Developer ID apps, and its calls
/// count against the developer's quota.
public enum WeatherOps {
    public static let shortcutName = "Footbridge Weather"
    static let shortcutVersion = "1"
    static let recordSeparator = "\n--footbridge-weather-record--\n"
    static let attributionURL = "https://weather-data.apple.com/legal-attribution.html"

    /// A setup check that takes longer than this waited for a Shortcuts prompt.
    /// Normal runs measured 2 to 6 seconds.
    static let checkSeconds: TimeInterval = 8
    /// How long setup pauses before its checks. Each run looks the place up, and Apple's
    /// location service refuses after about five quick lookups until about a minute passes.
    public static let checkDelay: TimeInterval = 60

    /// The result of permission setup.
    public enum SetupOutcome: Equatable {
        /// Every weather action ran without waiting for approval.
        case ready
        /// These actions failed to run.
        case failed([String])
        /// Shortcuts asked again for these actions, so their approval wasn't saved.
        case needsApproval([String])
    }

    /// Runs every weather action once after installation so Shortcuts can ask for
    /// its per-action approval while the owner is present, then checks the approvals were saved.
    /// `checking` is called when the runs are done and the checks are about to start.
    public static func prepareShortcutAuthorization(checking: () -> Void = {}) -> SetupOutcome {
        return prepareShortcutAuthorization(checking: checking, wait: { Thread.sleep(forTimeInterval: $0) }) { kind, input in
            _ = try fetch(kind: kind, input)
        }
    }

    /// Runs each weather action, pauses for `checkDelay`, then runs each again with a short timeout.
    /// If the owner chose Allow Once, the check waits for another prompt, so a slow or timed-out
    /// check means the approval wasn't saved. Every action is checked: a prompt answered quickly
    /// can't be told apart from a normal run by its time.
    static func prepareShortcutAuthorization(now: () -> Date = Date.init, checking: () -> Void = {}, wait: (TimeInterval) -> Void,
                                             _ run: (String, Params) throws -> Void) -> SetupOutcome {
        func timed(_ kind: String, timeout: Int) -> (error: BridgeError?, seconds: TimeInterval) {
            let start = now()
            do {
                try run(kind, Params([
                    "city": "Cupertino",
                    "state": "California",
                    "country": "United States",
                    "timeout_seconds": timeout,
                ]))
                return (nil, now().timeIntervalSince(start))
            } catch {
                return (error as? BridgeError ?? BridgeError("shortcut_failed", "the weather action failed"), now().timeIntervalSince(start))
            }
        }
        let kinds = ["current", "daily", "hourly"]
        var failed = kinds.filter { timed($0, timeout: 60).error != nil }
        guard failed.isEmpty else { return .failed(failed) }
        checking()
        wait(checkDelay)
        var unsaved: [String] = []
        for kind in kinds {
            let (error, seconds) = timed(kind, timeout: 20)
            if error?.code == "timeout" || (error == nil && seconds > checkSeconds) {
                unsaved.append(kind)
            } else if error != nil {
                failed.append(kind)
            }
        }
        if !unsaved.isEmpty { return .needsApproval(unsaved) }
        return failed.isEmpty ? .ready : .failed(failed)
    }

    /// weather.current {city, state?, country, timeout_seconds?}
    public static func current(_ p: Params) throws -> Any? {
        let (place, records) = try fetch(kind: "current", p)
        guard let record = records.first else { throw unexpectedOutput() }
        return [
            "location": location(place, matched: record["location"]),
            "conditions": normalize(record, kind: "current"),
            "attribution": attribution,
        ] as JSONObject
    }

    /// weather.forecast {city, state?, country, type: daily|hourly, limit?, timeout_seconds?}
    public static func forecast(_ p: Params) throws -> Any? {
        let type = try p.string("type") ?? "daily"
        guard type == "daily" || type == "hourly" else { throw BridgeError.invalid("type must be daily or hourly") }
        let limit = try p.int("limit")
        if let limit, !(1...500).contains(limit) { throw BridgeError.invalid("limit must be 1-500") }
        let (place, records) = try fetch(kind: type, p)
        let items = records.map { normalize($0, kind: type) }
        let shown = limit.map { Array(items.prefix($0)) } ?? items
        return [
            "location": location(place, matched: records.first?["location"]),
            "type": type,
            "items": shown,
            "total": items.count,
            "has_more": shown.count < items.count,
            "attribution": attribution,
        ] as JSONObject
    }

    static let attribution: JSONObject = ["source": "Apple Weather, through Shortcuts", "url": attributionURL]

    // MARK: Setup

    /// The number of shortcuts named "Footbridge Weather" in the owner's library.
    public static func installedShortcutCount() throws -> Int {
        let result = try runShortcutsCommand(["list"], timeout: 30)
        guard result.status == 0 else {
            throw BridgeError("app_unavailable", "Shortcuts could not list your shortcuts")
        }
        return String(decoding: result.output, as: UTF8.self)
            .split(whereSeparator: \.isNewline)
            .filter { $0 == shortcutName }
            .count
    }

    /// Writes the weather shortcut, signs it on this Mac, and returns the signed file.
    /// Opening the file asks the owner to add it in Shortcuts. The caller removes
    /// the returned file's folder when it is no longer needed.
    public static func makeSignedShortcut() throws -> URL {
        let fm = FileManager.default
        let folder = fm.temporaryDirectory.appendingPathComponent("footbridge-weather-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: folder, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        do {
            let unsigned = folder.appendingPathComponent("unsigned.shortcut")
            try WeatherShortcut.data().write(to: unsigned)
            let signed = folder.appendingPathComponent("\(shortcutName).shortcut")
            let result = try runShortcutsCommand(
                ["sign", "--mode", "people-who-know-me", "--input", unsigned.path, "--output", signed.path], timeout: 60)
            try? fm.removeItem(at: unsigned)
            guard result.status == 0, fm.fileExists(atPath: signed.path) else {
                throw BridgeError("shortcut_failed", "Shortcuts could not sign the weather shortcut",
                                  details: ["detail": AnyCodable(errorDetail(result.error))])
            }
            return signed
        } catch {
            try? fm.removeItem(at: folder)
            throw error
        }
    }

    // MARK: Running the shortcut

    struct Place {
        let city: String
        let state: String?
        let country: String
    }

    static func place(_ p: Params) throws -> Place {
        func field(_ key: String, max: Int, required: Bool) throws -> String? {
            let value = try p.string(key)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if value.isEmpty {
                if required { throw BridgeError.invalid("\(key) is required") }
                return nil
            }
            guard value.count <= max, !value.contains(where: \.isNewline) else {
                throw BridgeError.invalid("\(key) must be a single line of at most \(max) characters")
            }
            return value
        }
        return Place(city: try field("city", max: 200, required: true)!,
                     state: try field("state", max: 100, required: false),
                     country: try field("country", max: 100, required: true)!)
    }

    static func fetch(kind: String, _ p: Params) throws -> (Place, [[String: Any]]) {
        let place = try place(p)
        let timeout = TimeInterval(try p.int("timeout_seconds") ?? 60)
        guard (5...120).contains(timeout) else { throw BridgeError.invalid("timeout_seconds must be 5-120") }

        switch try installedShortcutCount() {
        case 0:
            throw BridgeError("source_unavailable",
                              "the \(shortcutName) shortcut is not installed; the owner can add it in Footbridge Settings › Integrations")
        case 1:
            break
        default:
            throw BridgeError("ambiguous_identifier",
                              "more than one shortcut is named \(shortcutName); the owner should keep only the one Footbridge added")
        }

        let fm = FileManager.default
        let work = fm.temporaryDirectory.appendingPathComponent("footbridge-weather-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: work, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? fm.removeItem(at: work) }

        let input = work.appendingPathComponent("input.json")
        let request: [String: String] = [
            "v": shortcutVersion, "kind": kind, "city": place.city, "state": place.state ?? "", "country": place.country,
        ]
        try JSONSerialization.data(withJSONObject: request).write(to: input)
        let output = work.appendingPathComponent("output")
        let result: CommandResult
        do {
            result = try runShortcutsCommand(
                ["run", shortcutName, "--input-path", input.path, "--output-path", output.path], timeout: timeout)
        } catch let error as BridgeError where error.code == "timeout" {
            throw BridgeError("timeout", "Shortcuts did not finish within \(Int(timeout)) seconds. It may be waiting for approval on this Mac: the owner can choose Run Permission Setup in Footbridge Settings › Integrations › Weather, then Always Allow.")
        }
        guard result.status == 0 else { throw failure(result.error) }

        let file = (try? fm.contentsOfDirectory(at: work, includingPropertiesForKeys: [.fileSizeKey]))?
            .first { $0.lastPathComponent.hasPrefix("output") }
        guard let file, let size = try? file.resourceValues(forKeys: [.fileSizeKey]).fileSize, size <= 4_000_000 else {
            throw unexpectedOutput()
        }
        return (place, try records(from: String(decoding: try Data(contentsOf: file), as: UTF8.self)))
    }

    /// Splits the shortcut's output into its JSON records and checks their format version.
    static func records(from text: String) throws -> [[String: Any]] {
        var records: [[String: Any]] = []
        for part in text.components(separatedBy: recordSeparator) {
            let trimmed = part.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty { continue }
            guard let object = try? JSONSerialization.jsonObject(with: Data(trimmed.utf8)) as? [String: Any],
                  object["v"] as? String == shortcutVersion else {
                throw unexpectedOutput()
            }
            records.append(object)
        }
        guard !records.isEmpty else { throw unexpectedOutput() }
        return records
    }

    static func unexpectedOutput() -> BridgeError {
        BridgeError("unsupported_format",
                    "the \(shortcutName) shortcut returned a result this version doesn't recognize; the owner can delete it in Shortcuts and add it again in Footbridge Settings › Integrations")
    }

    /// Maps the shortcut's error text to a structured error. The text is localized,
    /// so anything unrecognized is reported as a shortcut failure with the detail.
    static func failure(_ stderr: Data) -> BridgeError {
        let detail = errorDetail(stderr)
        if detail.contains("kCLErrorDomain error 2") {
            return BridgeError("rate_limited", "Apple's location service is limiting requests from this Mac; try again in a minute")
        }
        if detail.contains("could not be found") {
            return BridgeError("not_found", "no place matched this city and country")
        }
        return BridgeError("shortcut_failed", "the \(shortcutName) shortcut reported an error",
                           details: ["detail": AnyCodable(detail)])
    }

    static func errorDetail(_ stderr: Data) -> String {
        var text = String(decoding: stderr, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        if text.hasPrefix("Error: ") { text.removeFirst("Error: ".count) }
        return bounded(text, 500).0 ?? ""
    }

    // MARK: Normalizing records

    static let textFields = [
        "condition", "temperature", "feels_like", "high", "low", "dewpoint", "pressure", "visibility",
        "wind_speed", "precipitation_amount", "air_quality_category", "sunrise", "sunset",
    ]

    /// Converts one shortcut record to the tool result. Measurements keep the units and
    /// number format of the Mac's settings. Current conditions report humidity and
    /// chance of precipitation as percentages; forecasts report them as fractions.
    static func normalize(_ record: [String: Any], kind: String) -> JSONObject {
        var out: JSONObject = [:]
        for field in textFields {
            if let value = text(record[field]) { out[field] = value }
        }
        if let date = text(record["date"]) {
            if kind == "daily" {
                out["starts_at"] = date
                out["date"] = ISO.parse(date).map(localDate)
            } else {
                out["time"] = date
            }
        }
        let scale = kind == "current" ? 1.0 : 100.0
        if let humidity = number(record["humidity"]) { out["humidity_percent"] = Int((humidity * scale).rounded()) }
        if let chance = number(record["precipitation_chance"]) {
            out["precipitation_chance_percent"] = Int((chance * scale).rounded())
        }
        if let direction = number(record["wind_direction"]) { out["wind_direction_degrees"] = Int(direction.rounded()) }
        if let uv = number(record["uv_index"]) { out["uv_index"] = uv }
        if let aqi = number(record["air_quality_index"]) { out["air_quality_index"] = aqi }
        return out
    }

    /// The calendar date at the forecast location. A daily period starts at local midnight
    /// there, so its offset from UTC gives the location's offset. Offsets of 14 hours and
    /// more are read as negative, which is wrong only for places at UTC−11 and UTC+14.
    static func localDate(_ start: Date) -> String {
        let seconds = Int(start.timeIntervalSince1970.rounded())
        var offset = ((-seconds % 86_400) + 86_400) % 86_400
        if offset >= 14 * 3600 { offset -= 86_400 }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: offset) ?? TimeZone(identifier: "UTC")!
        return ISO.day(calendar.dateComponents([.year, .month, .day], from: start)) ?? ""
    }

    static func location(_ place: Place, matched: Any?) -> JSONObject {
        var out: JSONObject = ["city": place.city, "country": place.country]
        if let state = place.state { out["state"] = state }
        if let matched = text(matched) {
            out["matched_address"] = matched.split(whereSeparator: \.isNewline)
                .map { $0.trimmingCharacters(in: .whitespaces) }
                .filter { !$0.isEmpty }
                .joined(separator: ", ")
        }
        return out
    }

    static func text(_ value: Any?) -> String? {
        guard let s = value as? String else { return nil }
        let trimmed = s.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }

    static func number(_ value: Any?) -> Double? {
        guard let s = text(value) else { return nil }
        if let n = Double(s) { return n }
        let formatter = NumberFormatter()
        formatter.numberStyle = .decimal
        return formatter.number(from: s)?.doubleValue
    }

    // MARK: Command

    struct CommandResult {
        let status: Int32
        let output: Data
        let error: Data
    }

    /// Runs `/usr/bin/shortcuts` with a deadline. Weather operations only read data,
    /// so a run that misses the deadline is stopped and reported as a timeout.
    static func runShortcutsCommand(_ arguments: [String], timeout: TimeInterval) throws -> CommandResult {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/shortcuts")
        process.arguments = arguments
        process.standardInput = FileHandle.nullDevice
        let outPipe = Pipe(), errPipe = Pipe()
        process.standardOutput = outPipe
        process.standardError = errPipe
        do { try process.run() } catch { throw BridgeError("app_unavailable", "Shortcuts could not be started") }

        var output = Data(), error = Data()
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async { output = outPipe.fileHandleForReading.readDataToEndOfFile(); group.leave() }
        group.enter()
        DispatchQueue.global().async { error = errPipe.fileHandleForReading.readDataToEndOfFile(); group.leave() }

        let deadline = Date().addingTimeInterval(timeout)
        while process.isRunning && Date() < deadline { Thread.sleep(forTimeInterval: 0.05) }
        if process.isRunning {
            process.terminate()
            Thread.sleep(forTimeInterval: 0.3)
            if process.isRunning { kill(process.processIdentifier, SIGKILL) }
            throw BridgeError("timeout", "Shortcuts did not finish within \(Int(timeout)) seconds")
        }
        _ = group.wait(timeout: .now() + 2)
        return CommandResult(status: process.terminationStatus, output: output, error: error)
    }
}

/// Builds the unsigned "Footbridge Weather" shortcut. Its input is a JSON object with
/// `kind` (current, hourly, or daily), `city`, `state`, and `country`. It looks the place
/// up with the Street Address action, gets the weather, and outputs one JSON record per
/// period, separated by `WeatherOps.recordSeparator`. Each record has `"v": "1"`.
enum WeatherShortcut {
    static let variable = "Footbridge Weather"

    /// Record keys and the weather property each one reads. Dates are formatted as ISO 8601.
    static let fields: [(key: String, property: String, isDate: Bool)] = [
        ("date", "Date", true), ("location", "Location", false), ("condition", "Condition", false),
        ("temperature", "Temperature", false), ("feels_like", "Feels Like", false), ("high", "High", false),
        ("low", "Low", false), ("humidity", "Humidity", false), ("dewpoint", "Dewpoint", false),
        ("pressure", "Pressure", false), ("visibility", "Visibility", false), ("wind_speed", "Wind Speed", false),
        ("wind_direction", "Wind Direction", false), ("uv_index", "UV Index", false),
        ("precipitation_chance", "Precipitation Chance", false), ("precipitation_amount", "Precipitation Amount", false),
        ("sunrise", "Sunrise Time", true), ("sunset", "Sunset Time", true),
        ("air_quality_index", "Air Quality Index", false), ("air_quality_category", "Air Quality Category", false),
    ]

    static func data() throws -> Data {
        try PropertyListSerialization.data(fromPropertyList: workflow(), format: .binary, options: 0)
    }

    static func workflow() -> [String: Any] {
        var ids = 0
        func uid() -> String {
            ids += 1
            return String(format: "F00DB41D-0000-4000-8000-%012d", ids)
        }
        var actions: [[String: Any]] = []
        func add(_ identifier: String, _ params: [String: Any]) {
            actions.append(["WFWorkflowActionIdentifier": "is.workflow.actions." + identifier, "WFWorkflowActionParameters": params])
        }

        let dictionary = uid()
        add("detect.dictionary", ["UUID": dictionary, "WFInput": attachment(["Type": "ExtensionInput"])])
        var values: [String: String] = [:]
        for key in ["kind", "city", "state", "country"] {
            values[key] = uid()
            add("getvalueforkey", [
                "UUID": values[key]!, "WFGetDictionaryValueType": "Value", "WFDictionaryKey": key,
                "WFInput": attachment(output(dictionary, "Dictionary")),
            ])
        }
        let address = uid()
        add("address", [
            "UUID": address,
            "WFCity": tokens([output(values["city"]!, "Dictionary Value")]),
            "WFState": tokens([output(values["state"]!, "Dictionary Value")]),
            "WFCountry": tokens([output(values["country"]!, "Dictionary Value")]),
        ])
        let place = attachment(output(address, "Street Address"))
        let kind: [String: Any] = [
            "Type": "Variable",
            "Variable": attachment(output(values["kind"]!, "Dictionary Value", [
                ["Type": "WFCoercionVariableAggrandizement", "CoercionItemClass": "WFStringContentItem"],
            ])),
        ]

        let outer = uid(), inner = uid()
        func ifKind(_ group: String, is value: String) {
            add("conditional", [
                "GroupingIdentifier": group, "WFControlFlowMode": 0, "WFCondition": 4,
                "WFConditionalActionString": value, "WFInput": kind,
            ])
        }
        func keep(_ weather: String) {
            add("setvariable", ["WFVariableName": variable, "WFInput": attachment(output(weather, "Weather Conditions"))])
        }
        ifKind(outer, is: "current")
        let current = uid()
        add("weather.currentconditions", ["UUID": current, "WFWeatherCustomLocation": place])
        keep(current)
        add("conditional", ["GroupingIdentifier": outer, "WFControlFlowMode": 1])
        ifKind(inner, is: "hourly")
        let hourly = uid()
        add("weather.forecast", ["UUID": hourly, "WFWeatherForecastType": "Hourly", "WFWeatherCustomLocation": place])
        keep(hourly)
        add("conditional", ["GroupingIdentifier": inner, "WFControlFlowMode": 1])
        let daily = uid()
        add("weather.forecast", ["UUID": daily, "WFWeatherForecastType": "Daily", "WFWeatherCustomLocation": place])
        keep(daily)
        add("conditional", ["GroupingIdentifier": inner, "WFControlFlowMode": 2, "UUID": uid()])
        add("conditional", ["GroupingIdentifier": outer, "WFControlFlowMode": 2, "UUID": uid()])

        let repeatGroup = uid(), repeatEnd = uid()
        add("repeat.each", [
            "GroupingIdentifier": repeatGroup, "WFControlFlowMode": 0,
            "WFInput": attachment(["Type": "Variable", "VariableName": variable]),
        ])
        var items: [[String: Any]] = [["WFItemType": 0, "WFKey": tokens(["v"]), "WFValue": tokens([WeatherOps.shortcutVersion])]]
        for field in fields {
            var aggrandizements: [[String: Any]] = [["Type": "WFPropertyVariableAggrandizement", "PropertyName": field.property]]
            if field.isDate {
                aggrandizements.append([
                    "Type": "WFDateFormatVariableAggrandizement", "WFDateFormatStyle": "ISO 8601", "WFISO8601IncludeTime": true,
                ])
            }
            items.append([
                "WFItemType": 0, "WFKey": tokens([field.key]),
                "WFValue": tokens([["Type": "Variable", "VariableName": "Repeat Item", "Aggrandizements": aggrandizements]]),
            ])
        }
        add("dictionary", [
            "UUID": uid(),
            "WFItems": ["Value": ["WFDictionaryFieldValueItems": items], "WFSerializationType": "WFDictionaryFieldValue"],
        ])
        add("repeat.each", ["GroupingIdentifier": repeatGroup, "WFControlFlowMode": 2, "UUID": repeatEnd])
        let combined = uid()
        add("text.combine", [
            "UUID": combined, "WFTextSeparator": "Custom", "WFTextCustomSeparator": WeatherOps.recordSeparator,
            "text": attachment(output(repeatEnd, "Repeat Results")),
        ])
        add("output", ["WFOutput": tokens([output(combined, "Combined Text")])])

        return [
            "WFWorkflowActions": actions,
            "WFWorkflowClientVersion": "2607.0.0",
            "WFWorkflowMinimumClientVersion": 900,
            "WFWorkflowMinimumClientVersionString": "900",
            "WFWorkflowIcon": ["WFWorkflowIconStartColor": 463_140_863, "WFWorkflowIconGlyphNumber": 59511],
            "WFWorkflowImportQuestions": [Any](),
            "WFWorkflowInputContentItemClasses": ["WFStringContentItem", "WFGenericFileContentItem", "WFDictionaryContentItem"],
            "WFWorkflowOutputContentItemClasses": ["WFStringContentItem"],
            "WFWorkflowHasShortcutInputVariables": true,
            "WFWorkflowHasOutputFallback": false,
            "WFWorkflowTypes": [Any](),
            "WFQuickActionSurfaces": [Any](),
        ]
    }

    static func output(_ action: String, _ name: String, _ aggrandizements: [[String: Any]] = []) -> [String: Any] {
        var ref: [String: Any] = ["Type": "ActionOutput", "OutputUUID": action, "OutputName": name]
        if !aggrandizements.isEmpty { ref["Aggrandizements"] = aggrandizements }
        return ref
    }

    static func attachment(_ value: [String: Any]) -> [String: Any] {
        ["Value": value, "WFSerializationType": "WFTextTokenAttachment"]
    }

    /// A text field made of literal strings and variable references. Each variable
    /// takes the place of one U+FFFC character, located by its UTF-16 offset.
    static func tokens(_ parts: [Any]) -> [String: Any] {
        var text = ""
        var attachments: [String: Any] = [:]
        for part in parts {
            if let literal = part as? String {
                text += literal
            } else {
                attachments["{\(text.utf16.count), 1}"] = part
                text += "\u{FFFC}"
            }
        }
        return ["Value": ["string": text, "attachmentsByRange": attachments], "WFSerializationType": "WFTextTokenString"]
    }
}
