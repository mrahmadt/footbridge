import AppKit
import Contacts
import CoreServices
import EventKit
import Foundation

public enum PermissionsOps {
    static let automationTargets: [String: String] = [
        "mail": "com.apple.mail",
        "notes": "com.apple.Notes",
        "messages": "com.apple.MobileSMS",
        "shortcuts": "com.apple.shortcuts.events",
        "calendar": "com.apple.iCal",
        "reminders": "com.apple.reminders",
    ]

    static func automation(_ bundleID: String, ask: Bool) -> String {
        var target = AEAddressDesc()
        let status = bundleID.withCString { ptr -> OSStatus in
            OSStatus(AECreateDesc(DescType(typeApplicationBundleID), ptr, strlen(ptr), &target))
        }
        guard status == noErr else { return "unknown" }
        defer { AEDisposeDesc(&target) }
        let result = AEDeterminePermissionToAutomateTarget(&target, AEEventClass(typeWildCard), AEEventID(typeWildCard), ask)
        switch result {
        case noErr: return "authorized"
        case OSStatus(errAEEventNotPermitted): return "denied"
        case OSStatus(errAEEventWouldRequireUserConsent): return "not_determined"
        case OSStatus(procNotFound): return "app_not_running"
        default: return "unknown"
        }
    }

    static func fullDiskAccess() -> String {
        let home = FileManager.default.homeDirectoryForCurrentUser
        let probes = ["Library/Messages/chat.db", "Library/Mail", "Library/Safari/Bookmarks.plist"]
        var sawProtected = false
        for probe in probes {
            let path = home.appendingPathComponent(probe).path
            guard FileManager.default.fileExists(atPath: (path as NSString).deletingLastPathComponent) else { continue }
            sawProtected = true
            if FileManager.default.isReadableFile(atPath: path) {
                if probe.hasSuffix("Mail") { if (try? FileManager.default.contentsOfDirectory(atPath: path)) != nil { return "authorized" } }
                else if let h = FileHandle(forReadingAtPath: path) { try? h.close(); return "authorized" }
            }
        }
        return sawProtected ? "denied" : "unknown"
    }

    public static func status(_ p: Params) throws -> Any? {
        var apps: JSONObject = [:]
        for (key, bundle) in automationTargets { apps[key] = automation(bundle, ask: false) }
        return [
            "contacts": ContactsOps.status(),
            "calendars": EK.statusString(.event),
            "reminders": EK.statusString(.reminder),
            "automation": apps,
            "full_disk_access": fullDiskAccess(),
        ] as JSONObject
    }

    /// permissions.request {kind}: may show a system prompt; returns the resulting status.
    public static func request(_ p: Params) async throws -> Any? {
        let kind = try p.requiredString("kind")
        switch kind {
        case "contacts": return ["status": await ContactsOps.requestAccess()] as JSONObject
        case "calendars": return ["status": await EK.requestAccess(.event)] as JSONObject
        case "reminders": return ["status": await EK.requestAccess(.reminder)] as JSONObject
        case "full_disk_access":
            return ["status": fullDiskAccess(), "action": "open_settings"] as JSONObject
        default:
            guard kind.hasPrefix("automation."), let bundle = automationTargets[String(kind.dropFirst("automation.".count))] else {
                throw BridgeError.invalid("unknown permission kind")
            }
            var state = automation(bundle, ask: true)
            if state == "app_not_running", let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundle) {
                let config = NSWorkspace.OpenConfiguration()
                config.activates = false
                config.hides = true
                _ = try? await NSWorkspace.shared.openApplication(at: url, configuration: config)
                for _ in 0..<20 where state == "app_not_running" {
                    try? await Task.sleep(nanoseconds: 250_000_000)
                    state = automation(bundle, ask: true)
                }
            }
            return ["status": state] as JSONObject
        }
    }
}

public enum FilesOps {
    /// files.describe {path, name?, max_bytes?}: only for files the engine staged in the temporary directory.
    public static func describe(_ p: Params) throws -> Any? {
        let path = try p.requiredString("path")
        let url = URL(fileURLWithPath: path).resolvingSymlinksInPath()
        let temp = FileManager.default.temporaryDirectory.resolvingSymlinksInPath().path
        guard url.path.hasPrefix(temp + "/") else { throw BridgeError.invalid("path is outside the staging directory") }
        return try Attachments.describe(file: url, name: try p.string("name"), maxBytes: min(try p.int("max_bytes") ?? 25_000_000, 25_000_000))
    }
}

/// Converts adapter results (which may contain nested optionals) into JSONSerialization-compatible values.
public func jsonValue(_ value: Any?) -> Any {
    guard let value else { return NSNull() }
    let mirror = Mirror(reflecting: value)
    if mirror.displayStyle == .optional {
        guard let child = mirror.children.first else { return NSNull() }
        return jsonValue(child.value)
    }
    // Checked first: a JSON-parsed boolean also matches the integer cases below.
    if let n = value as? NSNumber, isJSONBool(n) { return n }
    switch value {
    case let d as [String: Any?]:
        var out: [String: Any] = [:]
        for (k, v) in d { let j = jsonValue(v); if !(j is NSNull) { out[k] = j } }
        return out
    case let d as [String: Any]:
        var out: [String: Any] = [:]
        for (k, v) in d { let j = jsonValue(v); if !(j is NSNull) { out[k] = j } }
        return out
    case let a as [Any?]: return a.map(jsonValue)
    case let a as [Any]: return a.map(jsonValue)
    case let d as Date: return ISO.string(d)
    case let d as Data: return d.base64EncodedString()
    case let i as Int64: return NSNumber(value: i)
    case let i as Int32: return NSNumber(value: i)
    case let s as Substring: return String(s)
    case let n as NSNumber: return n
    case let s as String: return s
    case let b as Bool: return b
    case let i as Int: return i
    case let x as Double: return x
    default: return String(describing: value)
    }
}
