import CoreLocation
import CryptoKit
import EventKit
import Foundation

public enum RemindersOps {
    static var store: EKEventStore { EK.store }

    static func encode(_ c: EKCalendar) -> JSONObject {
        [
            "id": c.calendarIdentifier,
            "title": c.title,
            "account": c.source?.title,
            "account_id": c.source?.sourceIdentifier,
            "color": EK.hex(c.color),
            "allows_modifications": c.allowsContentModifications,
            "is_default": store.defaultCalendarForNewReminders()?.calendarIdentifier == c.calendarIdentifier,
        ]
    }

    static func list(_ id: String) throws -> EKCalendar {
        guard let c = store.calendar(withIdentifier: id), c.allowedEntityTypes.contains(.reminder) else {
            throw BridgeError("not_found", "reminder list was not found")
        }
        return c
    }

    public static func listLists(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let lists = store.calendars(for: .reminder).sorted { ($0.source?.title ?? "", $0.title) < ($1.source?.title ?? "", $1.title) }
        return ["items": lists.map(encode)] as JSONObject
    }

    public static func createList(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let title = try p.requiredString("title")
        guard title.count <= 500 else { throw BridgeError.invalid("title is too long") }
        let c = EKCalendar(for: .reminder, eventStore: store)
        c.title = title
        if let color = try p.string("color") { c.color = try EK.color(color) }
        if let sid = try p.string("account_id") {
            guard let s = store.sources.first(where: { $0.sourceIdentifier == sid }) else { throw BridgeError("not_found", "account was not found") }
            c.source = s
        } else {
            guard let s = store.defaultCalendarForNewReminders()?.source else { throw BridgeError("not_found", "no default reminders account; pass account_id") }
            c.source = s
        }
        try EK.save { try store.saveCalendar(c, commit: true) }
        return ["list": encode(c)] as JSONObject
    }

    public static func updateList(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let c = try list(p.requiredString("list_id"))
        guard c.allowsContentModifications else { throw BridgeError("read_only", "this list cannot be changed") }
        if let t = try p.string("title") {
            guard !t.isEmpty, t.count <= 500 else { throw BridgeError.invalid("title must be 1-500 characters") }
            c.title = t
        }
        if let color = try p.string("color") { c.color = try EK.color(color) }
        try EK.save { try store.saveCalendar(c, commit: true) }
        return ["list": encode(c)] as JSONObject
    }

    static func fetch(_ predicate: NSPredicate) throws -> [EKReminder] {
        let semaphore = DispatchSemaphore(value: 0)
        var result: [EKReminder]?
        store.fetchReminders(matching: predicate) { reminders in
            result = reminders
            semaphore.signal()
        }
        guard semaphore.wait(timeout: .now() + 30) == .success else { throw BridgeError("timeout", "Reminders did not respond in time") }
        return result ?? []
    }

    /// A fingerprint of a list's identity and exact reminder membership. Used so a
    /// confirmed list deletion fails if reminders were added or removed meanwhile.
    static func fingerprint(_ c: EKCalendar, _ reminders: [EKReminder]) -> String {
        var hasher = SHA256()
        hasher.update(data: Data(c.calendarIdentifier.utf8))
        for id in reminders.map(\.calendarItemIdentifier).sorted() {
            hasher.update(data: Data([0]))
            hasher.update(data: Data(id.utf8))
        }
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
    }

    public static func listSnapshot(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let c = try list(p.requiredString("list_id"))
        let reminders = try fetch(store.predicateForReminders(in: [c]))
        return [
            "list": encode(c),
            "reminder_count": reminders.count,
            "incomplete_count": reminders.filter { !$0.isCompleted }.count,
            "fingerprint": fingerprint(c, reminders),
        ] as JSONObject
    }

    public static func deleteList(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let c = try list(p.requiredString("list_id"))
        let expected = try p.requiredString("expected_fingerprint")
        let reminders = try fetch(store.predicateForReminders(in: [c]))
        guard fingerprint(c, reminders) == expected else {
            throw BridgeError("confirmation_stale", "the list changed since deletion was confirmed; review it again")
        }
        guard !c.isImmutable else { throw BridgeError("read_only", "this list cannot be deleted") }
        let summary: JSONObject = ["list_id": c.calendarIdentifier, "title": c.title, "reminders_deleted": reminders.count]
        try EK.save { try store.removeCalendar(c, commit: true) }
        return ["deleted": summary] as JSONObject
    }

    static func encode(_ r: EKReminder, notesLimit: Int = 2000) -> JSONObject {
        let (notes, truncated) = bounded(r.notes, notesLimit)
        var o: JSONObject = [
            "reminder_id": r.calendarItemIdentifier,
            "external_id": r.calendarItemExternalIdentifier,
            "list_id": r.calendar?.calendarIdentifier,
            "list_title": r.calendar?.title,
            "title": r.title,
            "notes": notes,
            "notes_truncated": truncated,
            "completed": r.isCompleted,
            "completion_date": ISO.optional(r.completionDate),
            "due": EK.encode(r.dueDateComponents),
            "start": EK.encode(r.startDateComponents),
            "priority": priorityName(r.priority),
            "url": r.url?.absoluteString,
            "alarms": EK.alarms(r),
            "created": ISO.optional(r.creationDate),
            "last_modified": ISO.optional(r.lastModifiedDate),
        ]
        if let rules = r.recurrenceRules, !rules.isEmpty { o["recurrence"] = rules.map(EK.encode) }
        return o
    }

    static func priorityName(_ p: Int) -> String {
        switch p {
        case 0: return "none"
        case 1...4: return "high"
        case 5: return "medium"
        default: return "low"
        }
    }

    public static func search(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let ids = try p.strings("list_ids")
        let lists: [EKCalendar]? = ids.isEmpty ? nil : try ids.map(list)
        let status = try p.string("status") ?? "incomplete"
        let dueAfter = try p.date("due_after")
        let dueBefore = try p.date("due_before")
        let predicate: NSPredicate
        switch status {
        case "incomplete": predicate = store.predicateForIncompleteReminders(withDueDateStarting: nil, ending: nil, calendars: lists)
        case "completed": predicate = store.predicateForCompletedReminders(withCompletionDateStarting: try p.date("completed_after"), ending: try p.date("completed_before"), calendars: lists)
        case "all": predicate = store.predicateForReminders(in: lists)
        default: throw BridgeError.invalid("status must be incomplete, completed, or all")
        }
        var reminders = try fetch(predicate)
        if let q = try p.string("query")?.lowercased().trimmingCharacters(in: .whitespaces), !q.isEmpty {
            reminders = reminders.filter { ($0.title ?? "").lowercased().contains(q) || ($0.notes ?? "").lowercased().contains(q) }
        }
        let cal = Calendar.current
        func due(_ r: EKReminder) -> Date? {
            guard var c = r.dueDateComponents else { return nil }
            c.calendar = c.calendar ?? cal
            return c.date
        }
        if dueAfter != nil || dueBefore != nil {
            reminders = reminders.filter { r in
                guard let d = due(r) else { return false }
                if let a = dueAfter, d < a { return false }
                if let b = dueBefore, d >= b { return false }
                return true
            }
        }
        reminders.sort { l, r in
            switch (due(l), due(r)) {
            case let (a?, b?) where a != b: return a < b
            case (_?, nil): return true
            case (nil, _?): return false
            default: return l.calendarItemIdentifier < r.calendarItemIdentifier
            }
        }
        let (offset, limit) = try p.page()
        let (slice, more) = pageSlice(reminders, offset: offset, limit: limit)
        return ["items": slice.map { encode($0, notesLimit: 500) }, "has_more": more, "total": reminders.count] as JSONObject
    }

    static func reminder(_ id: String) throws -> EKReminder {
        guard let r = store.calendarItem(withIdentifier: id) as? EKReminder else { throw BridgeError.notFound("reminder") }
        return r
    }

    static func apply(_ p: Params, to r: EKReminder) throws {
        let clear = Set(try p.strings("clear"))
        guard clear.isSubset(of: ["notes", "due", "start", "url", "recurrence", "location", "alarms"]) else {
            throw BridgeError.invalid("clear may contain only notes, due, start, url, recurrence, location, alarms")
        }
        if let title = try p.string("title") {
            guard !title.trimmingCharacters(in: .whitespaces).isEmpty, title.count <= 1000 else { throw BridgeError.invalid("title must be 1-1000 characters") }
            r.title = title
        }
        if let listID = try p.string("list_id") {
            let c = try list(listID)
            guard c.allowsContentModifications else { throw BridgeError("read_only", "the target list is read-only") }
            r.calendar = c
        }
        if clear.contains("notes") { r.notes = nil }
        if let notes = try p.string("notes") {
            guard notes.count <= 100_000 else { throw BridgeError.invalid("notes are too long") }
            r.notes = notes
        }
        if clear.contains("due") {
            r.dueDateComponents = nil
            r.alarms = r.alarms?.filter { $0.absoluteDate == nil && $0.structuredLocation != nil }
        }
        if let due = try p.string("due") { r.dueDateComponents = try EK.components(due) }
        if clear.contains("start") { r.startDateComponents = nil }
        if let start = try p.string("start") { r.startDateComponents = try EK.components(start) }
        if let pr = try p.string("priority") {
            switch pr {
            case "none": r.priority = 0
            case "high": r.priority = 1
            case "medium": r.priority = 5
            case "low": r.priority = 9
            default: throw BridgeError.invalid("priority must be none, low, medium, or high")
            }
        }
        if clear.contains("url") { r.url = nil }
        if let raw = try p.string("url") {
            guard let url = URL(string: raw), url.scheme != nil else { throw BridgeError.invalid("url is not valid") }
            r.url = url
        }
        if clear.contains("recurrence") { r.recurrenceRules = nil }
        if let rule = try p.object("recurrence") {
            guard r.dueDateComponents != nil else { throw BridgeError.invalid("a recurring reminder requires a due date") }
            r.recurrenceRules = [try EK.rule(rule)]
        }
        var alarms = r.alarms ?? []
        if clear.contains("alarms") { alarms.removeAll { $0.structuredLocation == nil } }
        if clear.contains("location") { alarms.removeAll { $0.structuredLocation != nil } }
        if let remind = try p.string("remind_at") {
            guard let d = ISO.parse(remind) else { throw BridgeError.invalid("remind_at must be RFC 3339") }
            alarms.removeAll { $0.absoluteDate != nil }
            alarms.append(EKAlarm(absoluteDate: d))
        }
        if let loc = try p.object("location") {
            let title = try loc.requiredString("title")
            guard let lat = try loc.double("latitude"), let lon = try loc.double("longitude"),
                  (-90...90).contains(lat), (-180...180).contains(lon) else {
                throw BridgeError.invalid("location requires latitude and longitude")
            }
            let radius = try loc.double("radius_meters") ?? 100
            guard (10...100_000).contains(radius) else { throw BridgeError.invalid("radius_meters must be 10-100000") }
            let structured = EKStructuredLocation(title: title)
            structured.geoLocation = CLLocation(latitude: lat, longitude: lon)
            structured.radius = radius
            let alarm = EKAlarm()
            alarm.structuredLocation = structured
            switch try loc.string("proximity") ?? "arriving" {
            case "arriving": alarm.proximity = .enter
            case "leaving": alarm.proximity = .leave
            default: throw BridgeError.invalid("location.proximity must be arriving or leaving")
            }
            alarms.removeAll { $0.structuredLocation != nil }
            alarms.append(alarm)
        }
        r.alarms = alarms
    }

    public static func create(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let r = EKReminder(eventStore: store)
        guard p.has("title") else { throw BridgeError.invalid("title is required") }
        if !p.has("list_id") {
            guard let def = store.defaultCalendarForNewReminders() else { throw BridgeError("not_found", "no default reminders list; pass list_id") }
            r.calendar = def
        }
        try apply(p, to: r)
        try EK.save { try store.save(r, commit: true) }
        return ["reminder": encode(r)] as JSONObject
    }

    public static func get(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        return ["reminder": encode(try reminder(p.requiredString("reminder_id")), notesLimit: 100_000)] as JSONObject
    }

    public static func update(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let r = try reminder(p.requiredString("reminder_id"))
        guard r.calendar?.allowsContentModifications ?? false else { throw BridgeError("read_only", "this reminder's list is read-only") }
        try apply(p, to: r)
        if let completed = try p.bool("completed") { r.isCompleted = completed }
        try EK.save { try store.save(r, commit: true) }
        return ["reminder": encode(r)] as JSONObject
    }

    public static func complete(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let r = try reminder(p.requiredString("reminder_id"))
        guard r.calendar?.allowsContentModifications ?? false else { throw BridgeError("read_only", "this reminder's list is read-only") }
        r.isCompleted = try p.bool("completed") ?? true
        try EK.save { try store.save(r, commit: true) }
        return ["reminder": encode(r)] as JSONObject
    }

    public static func delete(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let r = try reminder(p.requiredString("reminder_id"))
        guard r.calendar?.allowsContentModifications ?? false else { throw BridgeError("read_only", "this reminder's list is read-only") }
        let summary: JSONObject = ["reminder_id": r.calendarItemIdentifier, "title": r.title]
        try EK.save { try store.remove(r, commit: true) }
        return ["deleted": summary] as JSONObject
    }

    static let openScript = """
    function main(input) {
      const app = Application("Reminders");
      const list = app.lists.byId(input.list_id);
      const r = list.reminders.byId("x-apple-reminder://" + input.id);
      r.show();
      app.activate();
      return {shown: true};
    }
    """

    public static func open(_ p: Params) throws -> Any? {
        try EK.requireAccess(.reminder)
        let r = try reminder(p.requiredString("reminder_id"))
        guard let listID = r.calendar?.calendarIdentifier else {
            throw BridgeError.notFound("reminder list")
        }
        _ = try Scripting.run(openScript,
                              params: ["id": r.calendarItemIdentifier, "list_id": listID],
                              timeout: 20,
                              app: "Reminders")
        return ["opened": true] as JSONObject
    }
}
