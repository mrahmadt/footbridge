import AppKit
import EventKit
import Foundation

enum EK {
    static let store = EKEventStore()

    static func statusString(_ type: EKEntityType) -> String {
        switch EKEventStore.authorizationStatus(for: type) {
        case .fullAccess: return "authorized"
        case .writeOnly: return "write_only"
        case .notDetermined: return "not_determined"
        case .denied: return "denied"
        case .restricted: return "restricted"
        @unknown default: return "unknown"
        }
    }

    static func requireAccess(_ type: EKEntityType) throws {
        let name = type == .event ? "Calendar" : "Reminders"
        switch EKEventStore.authorizationStatus(for: type) {
        case .fullAccess: return
        case .notDetermined:
            throw BridgeError("permission_not_requested", "\(name) access has not been granted yet. Grant it in Footbridge → Permissions.")
        case .writeOnly:
            throw BridgeError("permission_denied", "\(name) access is write-only. Allow full access in System Settings → Privacy & Security → \(name == "Calendar" ? "Calendars" : name).")
        case .restricted:
            throw BridgeError("permission_restricted", "\(name) access is restricted on this Mac.")
        default:
            throw BridgeError("permission_denied", "\(name) access is denied. Allow Footbridge in System Settings → Privacy & Security → \(name == "Calendar" ? "Calendars" : name).")
        }
    }

    static func requestAccess(_ type: EKEntityType) async -> String {
        if type == .event { _ = try? await store.requestFullAccessToEvents() }
        else { _ = try? await store.requestFullAccessToReminders() }
        return statusString(type)
    }

    static func hex(_ color: NSColor?) -> String? {
        guard let c = color?.usingColorSpace(.sRGB) else { return nil }
        return String(format: "#%02X%02X%02X", Int(round(c.redComponent * 255)), Int(round(c.greenComponent * 255)), Int(round(c.blueComponent * 255)))
    }

    static func color(_ hex: String) throws -> NSColor {
        var s = hex.trimmingCharacters(in: .whitespaces)
        if s.hasPrefix("#") { s.removeFirst() }
        guard s.count == 6, let v = UInt32(s, radix: 16) else { throw BridgeError.invalid("color must be #RRGGBB") }
        return NSColor(srgbRed: CGFloat((v >> 16) & 0xFF) / 255, green: CGFloat((v >> 8) & 0xFF) / 255, blue: CGFloat(v & 0xFF) / 255, alpha: 1)
    }

    static func save(_ block: () throws -> Void) throws {
        do { try block() } catch let e as BridgeError { throw e } catch {
            let ns = error as NSError
            if ns.domain == EKErrorDomain {
                switch EKError.Code(rawValue: ns.code) {
                case .calendarReadOnly, .calendarDoesNotAllowEvents, .calendarDoesNotAllowReminders, .sourceDoesNotAllowCalendarAddDelete, .calendarIsImmutable:
                    throw BridgeError("read_only", "the target calendar or list does not allow this change")
                case .datesInverted, .durationGreaterThanRecurrence, .startDateTooFarInFuture, .startDateCollidesWithOtherOccurrence, .noStartDate, .noEndDate, .recurringReminderRequiresDueDate:
                    throw BridgeError.invalid("the dates are not valid for this item")
                case .eventNotMutable, .objectBelongsToDifferentStore:
                    throw BridgeError("read_only", "this item cannot be changed")
                default: break
                }
            }
            throw BridgeError("app_unavailable", "the change could not be saved")
        }
    }

    // MARK: Recurrence

    static let weekdays: [String: EKWeekday] = [
        "sun": .sunday, "mon": .monday, "tue": .tuesday, "wed": .wednesday, "thu": .thursday, "fri": .friday, "sat": .saturday,
    ]
    static let weekdayNames: [EKWeekday: String] = Dictionary(uniqueKeysWithValues: weekdays.map { ($1, $0) })

    static func encode(_ rule: EKRecurrenceRule) -> JSONObject {
        let freq: String
        switch rule.frequency {
        case .daily: freq = "daily"
        case .weekly: freq = "weekly"
        case .monthly: freq = "monthly"
        case .yearly: freq = "yearly"
        @unknown default: freq = "unknown"
        }
        var o: JSONObject = ["frequency": freq, "interval": rule.interval]
        if let days = rule.daysOfTheWeek, !days.isEmpty {
            o["days_of_week"] = days.map { d -> Any? in
                let name = weekdayNames[d.dayOfTheWeek] ?? "?"
                return d.weekNumber == 0 ? name : "\(d.weekNumber)\(name)"
            }
        }
        if let d = rule.daysOfTheMonth, !d.isEmpty { o["days_of_month"] = d.map(\.intValue) }
        if let m = rule.monthsOfTheYear, !m.isEmpty { o["months_of_year"] = m.map(\.intValue) }
        if let s = rule.setPositions, !s.isEmpty { o["set_positions"] = s.map(\.intValue) }
        if let end = rule.recurrenceEnd {
            if let date = end.endDate { o["end_date"] = ISO.string(date) } else { o["count"] = end.occurrenceCount }
        }
        return o
    }

    static func rule(_ p: Params) throws -> EKRecurrenceRule {
        let freq: EKRecurrenceFrequency
        switch try p.requiredString("frequency") {
        case "daily": freq = .daily
        case "weekly": freq = .weekly
        case "monthly": freq = .monthly
        case "yearly": freq = .yearly
        default: throw BridgeError.invalid("recurrence.frequency must be daily, weekly, monthly, or yearly")
        }
        let interval = try p.int("interval") ?? 1
        guard (1...999).contains(interval) else { throw BridgeError.invalid("recurrence.interval must be 1-999") }
        var days: [EKRecurrenceDayOfWeek]?
        let dayStrings = try p.strings("days_of_week")
        if !dayStrings.isEmpty {
            days = try dayStrings.map { raw in
                let s = raw.lowercased()
                let name = String(s.suffix(3))
                guard let wd = weekdays[name] else { throw BridgeError.invalid("invalid day of week \(raw)") }
                let prefix = s.dropLast(3)
                if prefix.isEmpty { return EKRecurrenceDayOfWeek(wd) }
                guard let n = Int(prefix), n != 0, (-53...53).contains(n) else { throw BridgeError.invalid("invalid day of week \(raw)") }
                return EKRecurrenceDayOfWeek(wd, weekNumber: n)
            }
        }
        let dom = try p.ints("days_of_month")
        guard dom.allSatisfy({ (1...31).contains($0) || (-31 ... -1).contains($0) }) else { throw BridgeError.invalid("invalid days_of_month") }
        let months = try p.ints("months_of_year")
        guard months.allSatisfy({ (1...12).contains($0) }) else { throw BridgeError.invalid("invalid months_of_year") }
        let positions = try p.ints("set_positions")
        var end: EKRecurrenceEnd?
        if let date = try p.date("end_date") { end = EKRecurrenceEnd(end: date) }
        if let count = try p.int("count") {
            guard end == nil else { throw BridgeError.invalid("use either recurrence.end_date or recurrence.count") }
            guard (1...10000).contains(count) else { throw BridgeError.invalid("recurrence.count must be 1-10000") }
            end = EKRecurrenceEnd(occurrenceCount: count)
        }
        return EKRecurrenceRule(
            recurrenceWith: freq, interval: interval, daysOfTheWeek: days,
            daysOfTheMonth: dom.isEmpty ? nil : dom.map { NSNumber(value: $0) },
            monthsOfTheYear: months.isEmpty ? nil : months.map { NSNumber(value: $0) },
            weeksOfTheYear: nil, daysOfTheYear: nil,
            setPositions: positions.isEmpty ? nil : positions.map { NSNumber(value: $0) },
            end: end
        )
    }

    static func alarms(_ item: EKCalendarItem) -> [JSONObject] {
        (item.alarms ?? []).map { a in
            var o: JSONObject = [:]
            if let d = a.absoluteDate { o["at"] = ISO.string(d) } else { o["minutes_before"] = Int(-a.relativeOffset / 60) }
            if let loc = a.structuredLocation {
                o["location"] = encode(loc)
                o["proximity"] = a.proximity == .enter ? "arriving" : (a.proximity == .leave ? "leaving" : nil)
            }
            return o
        }
    }

    static func encode(_ loc: EKStructuredLocation) -> JSONObject {
        var o: JSONObject = ["title": loc.title]
        if let g = loc.geoLocation {
            o["latitude"] = g.coordinate.latitude
            o["longitude"] = g.coordinate.longitude
        }
        if loc.radius > 0 { o["radius_meters"] = loc.radius }
        return o
    }

    /// Parses "YYYY-MM-DD" (date-only) or RFC 3339 (date-time) into components.
    static func components(_ raw: String) throws -> DateComponents {
        let cal = Calendar.current
        if raw.count == 10, raw.range(of: #"^\d{4}-\d{2}-\d{2}$"#, options: .regularExpression) != nil {
            let parts = raw.split(separator: "-").compactMap { Int($0) }
            var c = DateComponents(year: parts[0], month: parts[1], day: parts[2])
            c.calendar = cal
            guard c.isValidDate(in: cal) else { throw BridgeError.invalid("invalid date \(raw)") }
            return c
        }
        guard let date = ISO.parse(raw) else { throw BridgeError.invalid("dates must be YYYY-MM-DD or RFC 3339") }
        var c = cal.dateComponents(in: TimeZone.current, from: date)
        c.nanosecond = nil
        c.weekday = nil; c.weekdayOrdinal = nil; c.weekOfYear = nil; c.weekOfMonth = nil; c.yearForWeekOfYear = nil; c.quarter = nil
        return c
    }

    static func encode(_ c: DateComponents?) -> String? {
        guard let c else { return nil }
        if c.hour == nil { return ISO.day(c) }
        var copy = c
        copy.calendar = copy.calendar ?? Calendar.current
        guard let d = copy.date else { return ISO.day(c) }
        return ISO.string(d)
    }

    static func day(_ raw: String) throws -> Date {
        let c = try components(raw)
        guard c.hour == nil, let d = Calendar.current.date(from: c) else { throw BridgeError.invalid("all-day dates must be YYYY-MM-DD") }
        return d
    }
}
