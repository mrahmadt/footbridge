import EventKit
import Foundation

public enum CalendarOps {
    static var store: EKEventStore { EK.store }
    static let maxSpan: TimeInterval = 366 * 86400

    static func encode(_ c: EKCalendar) -> JSONObject {
        [
            "id": c.calendarIdentifier,
            "title": c.title,
            "account": c.source?.title,
            "account_id": c.source?.sourceIdentifier,
            "type": typeName(c.type),
            "color": EK.hex(c.color),
            "allows_modifications": c.allowsContentModifications,
            "is_default": store.defaultCalendarForNewEvents?.calendarIdentifier == c.calendarIdentifier,
            "is_subscribed": c.isSubscribed,
        ]
    }

    static func typeName(_ t: EKCalendarType) -> String {
        switch t {
        case .local: return "local"
        case .calDAV: return "caldav"
        case .exchange: return "exchange"
        case .subscription: return "subscription"
        case .birthday: return "birthday"
        @unknown default: return "other"
        }
    }

    public static func listCalendars(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let cals = store.calendars(for: .event).sorted {
            ($0.source?.title ?? "", $0.title) < ($1.source?.title ?? "", $1.title)
        }
        return ["items": cals.map(encode)] as JSONObject
    }

    static func calendars(_ ids: [String]) throws -> [EKCalendar]? {
        guard !ids.isEmpty else { return nil }
        return try ids.map { id in
            guard let c = store.calendar(withIdentifier: id), c.allowedEntityTypes.contains(.event) else {
                throw BridgeError("not_found", "calendar was not found", details: ["calendar_id": AnyCodable(id)])
            }
            return c
        }
    }

    static func encode(_ e: EKEvent, notesLimit: Int = 2000) -> JSONObject {
        let (notes, truncated) = bounded(e.notes, notesLimit)
        var o: JSONObject = [
            "event_id": e.eventIdentifier,
            "external_id": e.calendarItemExternalIdentifier,
            "calendar_id": e.calendar?.calendarIdentifier,
            "calendar_title": e.calendar?.title,
            "title": e.title,
            "start": ISO.optional(e.startDate),
            "end": ISO.optional(e.endDate),
            "all_day": e.isAllDay,
            "occurrence_start": ISO.optional(e.occurrenceDate),
            "is_recurring": e.hasRecurrenceRules,
            "is_detached": e.isDetached,
            "location": e.location?.nilIfEmpty,
            "notes": notes,
            "notes_truncated": truncated,
            "url": e.url?.absoluteString,
            "time_zone": e.timeZone?.identifier,
            "availability": availabilityName(e.availability),
            "status": statusName(e.status),
            "alarms": EK.alarms(e),
            "last_modified": ISO.optional(e.lastModifiedDate),
            "can_modify": e.calendar?.allowsContentModifications ?? false,
        ]
        if e.isAllDay, let s = e.startDate, let end = e.endDate {
            let cal = Calendar.current
            o["start_date"] = ISO.day(cal.dateComponents([.year, .month, .day], from: s))
            o["end_date"] = ISO.day(cal.dateComponents([.year, .month, .day], from: max(s, end.addingTimeInterval(-1))))
        }
        if let rules = e.recurrenceRules, !rules.isEmpty { o["recurrence"] = rules.map(EK.encode) }
        if let loc = e.structuredLocation, loc.geoLocation != nil { o["structured_location"] = EK.encode(loc) }
        if let org = e.organizer { o["organizer"] = participant(org) }
        if let attendees = e.attendees, !attendees.isEmpty { o["attendees"] = attendees.prefix(100).map(participant) }
        return o
    }

    static func participant(_ p: EKParticipant) -> JSONObject {
        var email: String?
        if p.url.scheme?.lowercased() == "mailto" {
            email = p.url.absoluteString.dropFirst("mailto:".count).removingPercentEncoding
        }
        let status: String
        switch p.participantStatus {
        case .accepted: status = "accepted"
        case .declined: status = "declined"
        case .tentative: status = "tentative"
        case .pending: status = "pending"
        case .delegated: status = "delegated"
        case .completed: status = "completed"
        case .inProcess: status = "in_process"
        default: status = "unknown"
        }
        let role: String
        switch p.participantRole {
        case .required: role = "required"
        case .optional: role = "optional"
        case .chair: role = "chair"
        case .nonParticipant: role = "non_participant"
        default: role = "unknown"
        }
        return ["name": p.name, "email": email, "status": status, "role": role, "is_current_user": p.isCurrentUser]
    }

    static func availabilityName(_ a: EKEventAvailability) -> String {
        switch a {
        case .busy: return "busy"
        case .free: return "free"
        case .tentative: return "tentative"
        case .unavailable: return "unavailable"
        default: return "not_supported"
        }
    }

    static func statusName(_ s: EKEventStatus) -> String {
        switch s {
        case .confirmed: return "confirmed"
        case .tentative: return "tentative"
        case .canceled: return "canceled"
        default: return "none"
        }
    }

    static func range(_ p: Params) throws -> (Date, Date) {
        let start = try p.requiredDate("start")
        let end = try p.requiredDate("end")
        guard end > start else { throw BridgeError.invalid("end must be after start") }
        guard end.timeIntervalSince(start) <= maxSpan else { throw BridgeError.invalid("the search range may not exceed 366 days") }
        return (start, end)
    }

    public static func searchEvents(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let (start, end) = try range(p)
        let cals = try calendars(p.strings("calendar_ids"))
        let query = try p.string("query")?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let (offset, limit) = try p.page()
        let predicate = store.predicateForEvents(withStart: start, end: end, calendars: cals)
        var events = store.events(matching: predicate)
        if let q = query, !q.isEmpty {
            events = events.filter { e in
                [e.title, e.location, e.notes].contains { ($0 ?? "").lowercased().contains(q) }
            }
        }
        events.sort { ($0.startDate ?? .distantPast, $0.eventIdentifier ?? "") < ($1.startDate ?? .distantPast, $1.eventIdentifier ?? "") }
        let (slice, more) = pageSlice(events, offset: offset, limit: limit)
        return ["items": slice.map { encode($0, notesLimit: 500) }, "has_more": more, "total": events.count] as JSONObject
    }

    /// Locates an event or a specific occurrence of a recurring event.
    static func locate(_ p: Params) throws -> EKEvent {
        let id = try p.requiredString("event_id")
        guard let master = store.event(withIdentifier: id) else { throw BridgeError.notFound("event") }
        guard let occ = try p.date("occurrence_start") else { return master }
        let window = store.predicateForEvents(withStart: occ.addingTimeInterval(-1), end: occ.addingTimeInterval(86400 * 2), calendars: master.calendar.map { [$0] })
        let match = store.events(matching: window).first { e in
            e.eventIdentifier == id && abs((e.occurrenceDate ?? e.startDate).timeIntervalSince(occ)) < 1
        }
        guard let match else { throw BridgeError("not_found", "no occurrence of this event starts at occurrence_start") }
        return match
    }

    enum Scope: String { case thisOccurrence = "this_occurrence", thisAndFuture = "this_and_future", allOccurrences = "all_occurrences" }

    static func scope(_ p: Params, _ event: EKEvent) throws -> Scope? {
        guard let raw = try p.string("scope") else {
            if event.hasRecurrenceRules || event.isDetached {
                throw BridgeError("scope_required", "this is a recurring event; choose scope this_occurrence, this_and_future, or all_occurrences")
            }
            return nil
        }
        guard let s = Scope(rawValue: raw) else { throw BridgeError.invalid("invalid scope") }
        if s != .allOccurrences, (event.hasRecurrenceRules || event.isDetached), !p.has("occurrence_start") {
            throw BridgeError.invalid("occurrence_start is required for scope \(raw)")
        }
        return s
    }

    /// Resolves the item to modify and the save span for the requested scope.
    static func target(_ p: Params) throws -> (EKEvent, EKSpan, TimeInterval) {
        let event = try locate(p)
        let s = try scope(p, event)
        switch s {
        case nil, .thisOccurrence?: return (event, .thisEvent, 0)
        case .thisAndFuture?: return (event, .futureEvents, 0)
        case .allOccurrences?:
            let id = try p.requiredString("event_id")
            guard let first = store.event(withIdentifier: id) else { throw BridgeError.notFound("event") }
            // Time changes requested relative to a later occurrence shift the whole series by the same delta.
            let delta = (event.startDate ?? Date()).timeIntervalSince(first.startDate ?? Date())
            return (first, .futureEvents, delta)
        }
    }

    static func apply(_ p: Params, to e: EKEvent, creating: Bool, seriesDelta: TimeInterval = 0) throws {
        let clear = Set(try p.strings("clear"))
        let allowedClear: Set<String> = ["location", "notes", "url", "recurrence", "alarms"]
        guard clear.isSubset(of: allowedClear) else { throw BridgeError.invalid("clear may contain only location, notes, url, recurrence, alarms") }
        if let title = try p.string("title") {
            guard !title.trimmingCharacters(in: .whitespaces).isEmpty, title.count <= 1000 else { throw BridgeError.invalid("title must be 1-1000 characters") }
            e.title = title
        }
        if let calID = try p.string("calendar_id") {
            guard let cal = store.calendar(withIdentifier: calID), cal.allowedEntityTypes.contains(.event) else { throw BridgeError("not_found", "calendar was not found") }
            guard cal.allowsContentModifications else { throw BridgeError("read_only", "the target calendar is read-only") }
            e.calendar = cal
        }
        let allDay = try p.bool("all_day") ?? (creating ? false : e.isAllDay)
        if p.has("start") || p.has("end") || p.has("all_day") {
            if allDay {
                let start = try p.string("start").map(EK.day) ?? Calendar.current.startOfDay(for: e.startDate)
                let endDay = try p.string("end").map(EK.day) ?? start
                guard endDay >= start else { throw BridgeError.invalid("end must not be before start") }
                e.isAllDay = true
                e.startDate = start
                e.endDate = Calendar.current.date(byAdding: DateComponents(day: 1, second: -1), to: endDay)
            } else {
                let oldDuration = (e.endDate ?? e.startDate ?? Date()).timeIntervalSince(e.startDate ?? Date())
                var start = try p.date("start") ?? e.startDate ?? Date()
                if p.has("start") { start = start.addingTimeInterval(-seriesDelta) }
                var end = try p.date("end") ?? start.addingTimeInterval(oldDuration > 0 ? oldDuration : 3600)
                if p.has("end") { end = end.addingTimeInterval(-seriesDelta) }
                guard end > start else { throw BridgeError.invalid("end must be after start") }
                e.isAllDay = false
                e.startDate = start
                e.endDate = end
            }
        }
        if let tz = try p.string("time_zone") {
            guard let zone = TimeZone(identifier: tz) else { throw BridgeError.invalid("unknown time_zone") }
            e.timeZone = zone
        }
        if clear.contains("location") { e.location = nil; e.structuredLocation = nil }
        if let loc = try p.string("location") { e.location = loc }
        if clear.contains("notes") { e.notes = nil }
        if let notes = try p.string("notes") {
            guard notes.count <= 100_000 else { throw BridgeError.invalid("notes are too long") }
            e.notes = notes
        }
        if clear.contains("url") { e.url = nil }
        if let raw = try p.string("url") {
            guard let url = URL(string: raw), url.scheme != nil else { throw BridgeError.invalid("url is not valid") }
            e.url = url
        }
        if let a = try p.string("availability") {
            switch a {
            case "busy": e.availability = .busy
            case "free": e.availability = .free
            case "tentative": e.availability = .tentative
            case "unavailable": e.availability = .unavailable
            default: throw BridgeError.invalid("invalid availability")
            }
        }
        if clear.contains("recurrence") { e.recurrenceRules = nil }
        if let r = try p.object("recurrence") { e.recurrenceRules = [try EK.rule(r)] }
        if clear.contains("alarms") { e.alarms = nil }
        if p.has("alarms_minutes_before") {
            let minutes = try p.ints("alarms_minutes_before")
            guard minutes.count <= 10, minutes.allSatisfy({ (0...40320).contains($0) }) else { throw BridgeError.invalid("alarms_minutes_before must contain up to 10 values between 0 and 40320") }
            e.alarms = minutes.map { EKAlarm(relativeOffset: TimeInterval(-$0 * 60)) }
        }
    }

    public static func createEvent(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let e = EKEvent(eventStore: store)
        guard p.has("title"), p.has("start") else { throw BridgeError.invalid("title and start are required") }
        if !p.has("calendar_id") {
            guard let def = store.defaultCalendarForNewEvents else { throw BridgeError("not_found", "no default calendar is configured; pass calendar_id") }
            e.calendar = def
        }
        try apply(p, to: e, creating: true)
        try EK.save { try store.save(e, span: .thisEvent, commit: true) }
        return ["event": encode(e)] as JSONObject
    }

    public static func getEvent(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        return ["event": encode(try locate(p), notesLimit: 100_000)] as JSONObject
    }

    public static func updateEvent(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let (e, span, delta) = try target(p)
        guard e.calendar?.allowsContentModifications ?? false else { throw BridgeError("read_only", "this event's calendar is read-only") }
        if span == .futureEvents && !e.hasRecurrenceRules && !e.isDetached && p.has("occurrence_start") == false {
            // Non-recurring: span is irrelevant.
        }
        try apply(p, to: e, creating: false, seriesDelta: delta)
        try EK.save { try store.save(e, span: span, commit: true) }
        return ["event": encode(e)] as JSONObject
    }

    public static func cancelEvent(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let (e, span, _) = try target(p)
        guard e.calendar?.allowsContentModifications ?? false else { throw BridgeError("read_only", "this event's calendar is read-only") }
        let summary: JSONObject = ["event_id": e.eventIdentifier, "title": e.title, "start": ISO.optional(e.startDate)]
        try EK.save { try store.remove(e, span: span, commit: true) }
        let reported: Scope = span == .thisEvent ? .thisOccurrence : (try p.string("scope") == Scope.allOccurrences.rawValue ? .allOccurrences : .thisAndFuture)
        return ["removed": summary, "span": reported.rawValue] as JSONObject
    }

    public static func busyIntervals(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let (start, end) = try range(p)
        let cals = try calendars(p.strings("calendar_ids"))
        let events = store.events(matching: store.predicateForEvents(withStart: start, end: end, calendars: cals))
        let items: [JSONObject] = events.compactMap { e in
            guard e.status != .canceled, let s = e.startDate, let en = e.endDate else { return nil }
            if let me = e.attendees?.first(where: { $0.isCurrentUser }), me.participantStatus == .declined { return nil }
            return ["start": ISO.string(s), "end": ISO.string(en), "all_day": e.isAllDay,
                    "availability": availabilityName(e.availability), "status": statusName(e.status)]
        }
        return ["items": items] as JSONObject
    }

    static let openScript = """
    function main(input) {
      const cal = Application("Calendar");
      cal.viewCalendar({at: new Date(input.date)});
      let shown = false;
      try {
        let candidates = [];
        try { if (input.calendar_id) { candidates = cal.calendars.whose({calendarIdentifier: input.calendar_id})(); } } catch (e) {}
        if (candidates.length === 0) { candidates = cal.calendars.whose({name: input.calendar})(); }
        const uids = input.uids.filter(u => u);
        let found = null;
        if (input.series_start) {
          const start = new Date(input.series_start);
          const after = new Date(start.getTime() - 86400000), before = new Date(start.getTime() + 86400000);
          near: for (const c of candidates) {
            const nearby = c.events.whose({_and: [{startDate: {_greaterThan: after}}, {startDate: {_lessThan: before}}]})();
            for (const ev of nearby) {
              if (uids.indexOf(ev.uid()) >= 0) { found = ev; break near; }
            }
          }
        }
        if (!found) {
          full: for (const uid of uids) {
            for (const c of candidates) {
              const matches = c.events.whose({uid: uid})();
              if (matches.length > 0) { found = matches[0]; break full; }
            }
          }
        }
        if (found) { found.show(); shown = true; }
      } catch (e) {}
      cal.activate();
      return {shown: shown};
    }
    """

    public static func openEvent(_ p: Params) throws -> Any? {
        try EK.requireAccess(.event)
        let e = try locate(p)
        let result = try Scripting.run(openScript, params: [
            "uids": [e.calendarItemExternalIdentifier ?? "", e.calendarItemIdentifier], "calendar": e.calendar?.title ?? "", "calendar_id": e.calendar?.calendarIdentifier ?? "",
            "date": ISO.string(e.startDate ?? Date()),
            "series_start": (store.event(withIdentifier: e.eventIdentifier)?.startDate).map(ISO.string) ?? "",
        ], timeout: 20, app: "Calendar") as? [String: Any]
        return ["opened": true, "event_selected": result?["shown"] as? Bool ?? false] as JSONObject
    }
}
