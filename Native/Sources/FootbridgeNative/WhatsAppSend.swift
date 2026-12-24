import Foundation

/// Sends WhatsApp text through the owner's "Footbridge WhatsApp Send" shortcut, run with the
/// documented `/usr/bin/shortcuts` command. WhatsApp for Mac has no scripting dictionary, and no
/// framework call can run another app's SiriKit send, so the shortcut's Send Message action, with
/// WhatsApp as the app, does the sending. Recipients are looked up in WhatsApp's database
/// read-only, and nothing is written to WhatsApp's files.
public enum WhatsAppSendOps {
    public static let shortcutName = "Footbridge WhatsApp Send"
    static let shortcutVersion = "1"
    static let sentOutput = "SENT v1"
    static let invalidOutput = "INVALID"
    /// The signing team Shortcuts records for WhatsApp for Mac's Send Message action.
    static let whatsappTeam = "57T9237FN3"
    static let maxText = 20_000

    static var runOverride: ((_ arguments: [String], _ timeout: TimeInterval) throws -> ShortcutsCLI.Result)?
    static var shortcutCountOverride: Int?

    // MARK: Setup

    /// The number of shortcuts named "Footbridge WhatsApp Send" in the owner's library.
    public static func installedShortcutCount() throws -> Int {
        if let shortcutCountOverride { return shortcutCountOverride }
        return try ShortcutsCLI.count(named: shortcutName)
    }

    /// Writes the send shortcut, signs it on this Mac, and returns the signed file. Opening the
    /// file asks the owner to add it in Shortcuts. The caller removes the file's folder.
    public static func makeSignedShortcut() throws -> URL {
        try ShortcutsCLI.makeSigned(WhatsAppSendShortcut.data(), name: shortcutName, folderPrefix: "footbridge-whatsapp", what: "WhatsApp send")
    }

    /// The owner's own WhatsApp number, from WhatsApp's preferences, read-only. Nil when unknown.
    public static func ownPhone() -> String? {
        let url = WhatsAppOps.container().appendingPathComponent("Library/Preferences/group.net.whatsapp.WhatsApp.shared.plist")
        guard let data = try? Data(contentsOf: url), data.count <= 10_000_000,
              let prefs = try? PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any] else { return nil }
        return WhatsAppOps.directPhone(prefs["OwnJabberID"] as? String)
    }

    /// whatsapp.send_status {}: whether the send shortcut is set up.
    public static func sendStatus(_ p: Params) throws -> Any? {
        let count = try installedShortcutCount()
        return ["shortcut": count == 0 ? "missing" : count == 1 ? "installed" : "duplicates", "count": count] as JSONObject
    }

    // MARK: Recipient

    struct Recipient {
        /// What the shortcut receives: a phone number for a person, the group's address for a group.
        let address: String
        let isGroup: Bool
        var chatID: String?
        let name: String?
        let phone: String?
        /// For a phone number only: whether this Mac has a chat with it.
        let known: Bool?

        var json: JSONObject {
            var out: JSONObject = ["kind": isGroup ? "group" : "direct", "chat_id": chatID, "name": name]
            if !isGroup { out["phone"] = phone }
            return out
        }
    }

    static func notMember() -> BridgeError { BridgeError.invalid("You're not in this group anymore.") }

    /// Resolves exactly one of chat_id, phone or group_name, read-only. Groups the owner has
    /// left never match by name, and a phone number needs its country code.
    static func recipient(_ store: WhatsAppOps.Store, _ p: Params) throws -> Recipient {
        let chatID = try p.string("chat_id")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let phone = try p.string("phone")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let group = try p.string("group_name")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        guard [chatID, phone, group].compactMap({ $0 }).count == 1 else {
            throw BridgeError.invalid("pass exactly one of chat_id, phone or group_name")
        }
        if let chatID {
            guard let chat = try WhatsAppOps.visibleChats(store, where: "c.ZCONTACTJID = ?", [chatID]).first else {
                throw BridgeError.notFound("WhatsApp chat")
            }
            if chat.isGroup {
                guard (chat.groupState ?? 0) == 0 else { throw notMember() }
                return Recipient(address: chat.jid, isGroup: true, chatID: chat.jid, name: chat.name, phone: nil, known: nil)
            }
            guard let number = store.phone(chat.jid) else {
                throw BridgeError.invalid("WhatsApp doesn't store this chat's phone number on this Mac, so Footbridge can't send to it. If you know the number, send with phone instead.")
            }
            return Recipient(address: number, isGroup: false, chatID: chat.jid, name: chat.name, phone: number, known: nil)
        }
        if let phone {
            let query = try WhatsAppOps.phoneQuery(phone)
            guard query.international else {
                throw BridgeError.invalid("phone must include the country code, for example +15551234567")
            }
            let number = "+" + query.digits
            let chat = try WhatsAppOps.visibleChats(store).first { !$0.isGroup && store.phone($0.jid) == number }
            return Recipient(address: number, isGroup: false, chatID: chat?.jid, name: chat?.name, phone: number, known: chat != nil)
        }
        let groups = try WhatsAppOps.visibleChats(store).filter(\.isGroup)
        let key = WhatsAppOps.nameKey(group ?? "")
        let named = groups.filter { $0.name.map(WhatsAppOps.nameKey) == key }
        let matches = named.filter { ($0.groupState ?? 0) == 0 }
        if matches.isEmpty {
            if !named.isEmpty { throw notMember() }
            let members = groups.filter { ($0.groupState ?? 0) == 0 }
            throw BridgeError("not_found", "No WhatsApp group you're in has that name.",
                              details: ["suggestions": AnyCodable(WhatsAppOps.suggestions(group ?? "", in: members))])
        }
        if matches.count > 1 { throw WhatsAppOps.ambiguous(matches, store, "group") }
        return Recipient(address: matches[0].jid, isGroup: true, chatID: matches[0].jid, name: matches[0].name, phone: nil, known: nil)
    }

    // MARK: Sending

    struct Outcome {
        let status: String
        let reason: String?
        let detail: String?
    }

    /// The shortcut is required, and exactly once, before anything runs.
    static func requireShortcut() throws {
        switch try installedShortcutCount() {
        case 0:
            throw BridgeError("source_unavailable",
                              "The \(shortcutName) shortcut isn't set up. The owner can add it in Footbridge Settings › Integrations › WhatsApp.",
                              details: ["reason": AnyCodable("shortcut_not_set_up")])
        case 1:
            return
        default:
            throw BridgeError("ambiguous_identifier",
                              "More than one shortcut is named \(shortcutName). The owner should keep only the one Footbridge added.",
                              details: ["reason": AnyCodable("duplicate_shortcuts")])
        }
    }

    /// Runs the shortcut once. Shortcuts output decides the status: "SENT v1" means WhatsApp took the
    /// message, "INVALID" means the shortcut refused the request, and anything else is unknown,
    /// because a send that reports an error can still be delivered.
    static func runShortcut(to address: String, text: String, timeout: TimeInterval) throws -> Outcome {
        let fm = FileManager.default
        let work = fm.temporaryDirectory.appendingPathComponent("footbridge-whatsapp-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: work, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? fm.removeItem(at: work) }
        let input = work.appendingPathComponent("input.json")
        try JSONSerialization.data(withJSONObject: ["v": shortcutVersion, "to": address, "body": text]).write(to: input)
        let output = work.appendingPathComponent("output")
        let arguments = ["run", shortcutName, "--input-path", input.path, "--output-path", output.path]
        let result = try (runOverride ?? ShortcutsCLI.run)(arguments, timeout)
        if result.timedOut { return Outcome(status: "unknown", reason: "timeout", detail: nil) }
        guard result.status == 0 else {
            return Outcome(status: "unknown", reason: "shortcut_error", detail: ShortcutsCLI.errorDetail(result.error))
        }
        let said = ShortcutsCLI.outputFile(in: work, maxBytes: 1000)
            .map { String(decoding: $0, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines) }
        switch said {
        case sentOutput: return Outcome(status: "accepted_locally", reason: nil, detail: nil)
        case invalidOutput: return Outcome(status: "failed", reason: "shortcut_outdated", detail: nil)
        default: return Outcome(status: "unknown", reason: "unexpected_output", detail: nil)
        }
    }

    /// Looks read-only for the owner's new message: same text, created after the send started, in the
    /// group, or in any one-to-one chat, because a person's chat may be addressed by LID rather than number.
    static func recorded(_ store: WhatsAppOps.Store, _ target: Recipient, text: String, since start: Date, wait: TimeInterval) -> (id: String, chat: String?)? {
        var sql = """
            SELECT m.Z_PK, c.ZCONTACTJID FROM ZWAMESSAGE m JOIN ZWACHATSESSION c ON c.Z_PK = m.ZCHATSESSION
            WHERE m.ZISFROMME = 1 AND m.ZTEXT = ? AND m.ZMESSAGEDATE >= ? AND
            """
        var binds: [Any?] = [text, WhatsAppOps.raw(start) - 5]
        if target.isGroup {
            sql += " c.ZCONTACTJID = ?"
            binds.append(target.address)
        } else {
            sql += " c.ZSESSIONTYPE = 0"
        }
        sql += " ORDER BY m.Z_PK DESC LIMIT 1"
        let deadline = Date().addingTimeInterval(wait)
        while true {
            if let found = try? store.db.query(sql, binds, row: { (String($0.int(0)), $0.text(1)) }).first { return found }
            if Date() >= deadline { return nil }
            Thread.sleep(forTimeInterval: 0.5)
        }
    }

    /// whatsapp.send {chat_id | phone | group_name, text, timeout_seconds?, check_seconds?}: one text message.
    /// Errors mean nothing was sent. A result means the shortcut ran, whatever its status.
    public static func send(_ p: Params) throws -> Any? {
        let text = try p.requiredString("text")
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, text.count <= maxText else {
            throw BridgeError.invalid("text must be non-empty and at most \(maxText) characters")
        }
        let timeout = TimeInterval(try p.int("timeout_seconds") ?? 30)
        guard (5...300).contains(timeout) else { throw BridgeError.invalid("timeout_seconds must be 5-300") }
        let wait = TimeInterval(try p.int("check_seconds") ?? 10)
        guard (0...30).contains(wait) else { throw BridgeError.invalid("check_seconds must be 0-30") }

        let store = try WhatsAppOps.open()
        var target = try recipient(store, p)
        try requireShortcut()
        let started = Date()
        let outcome = try runShortcut(to: target.address, text: text, timeout: timeout)
        let duration = Int(Date().timeIntervalSince(started) * 1000)
        var out: JSONObject = ["status": outcome.status, "duration_ms": duration]
        if let reason = outcome.reason { out["reason"] = reason }
        if let detail = outcome.detail { out["detail"] = detail }
        if let known = target.known { out["known_recipient"] = known }
        if outcome.status != "failed" {
            let found = recorded(store, target, text: text, since: started, wait: wait)
            out["recorded_locally"] = found != nil
            if let found {
                out["message_id"] = found.id
                if target.chatID == nil { target.chatID = found.chat }
            }
        }
        out["recipient"] = target.json
        return out
    }
}

/// Builds the unsigned "Footbridge WhatsApp Send" shortcut. Its input is a JSON object with `v`, `to`
/// and `body`. When `v` is this version it sends `body` to `to` with the Send Message action, app set
/// to WhatsApp, and outputs "SENT v1"; otherwise it sends nothing and outputs "INVALID".
enum WhatsAppSendShortcut {
    static func data() throws -> Data {
        try PropertyListSerialization.data(fromPropertyList: workflow(), format: .binary, options: 0)
    }

    static func workflow() -> [String: Any] {
        var ids = 0
        func uid() -> String {
            ids += 1
            return String(format: "F00DB41D-0000-4000-8000-%012d", 100 + ids)
        }
        var actions: [[String: Any]] = []
        func add(_ identifier: String, _ params: [String: Any]) {
            actions.append(["WFWorkflowActionIdentifier": "is.workflow.actions." + identifier, "WFWorkflowActionParameters": params])
        }
        typealias W = ShortcutWorkflow

        let dictionary = uid()
        add("detect.dictionary", ["UUID": dictionary, "WFInput": W.attachment(["Type": "ExtensionInput"])])
        var text: [String: String] = [:]
        for key in ["v", "to", "body"] {
            let value = uid()
            add("getvalueforkey", [
                "UUID": value, "WFGetDictionaryValueType": "Value", "WFDictionaryKey": key,
                "WFInput": W.attachment(W.output(dictionary, "Dictionary")),
            ])
            text[key] = uid()
            add("gettext", ["UUID": text[key]!, "WFTextActionText": W.tokens([W.output(value, "Dictionary Value")])])
        }
        let group = uid()
        add("conditional", [
            "GroupingIdentifier": group, "WFControlFlowMode": 0, "WFCondition": 4,
            "WFConditionalActionString": WhatsAppSendOps.shortcutVersion,
            "WFInput": ["Type": "Variable", "Variable": W.attachment(W.output(text["v"]!, "Text"))],
        ])
        add("sendmessage", [
            "UUID": uid(),
            "IntentAppDefinition": [
                "BundleIdentifier": WhatsAppOps.bundleIdentifier, "Name": "WhatsApp", "TeamIdentifier": WhatsAppSendOps.whatsappTeam,
            ],
            "ShowWhenRun": false,
            "WFSendMessageActionRecipients": W.attachment(W.output(text["to"]!, "Text")),
            "WFSendMessageContent": W.tokens([W.output(text["body"]!, "Text")]),
        ])
        add("output", ["WFOutput": W.tokens([WhatsAppSendOps.sentOutput])])
        add("conditional", ["GroupingIdentifier": group, "WFControlFlowMode": 2, "UUID": uid()])
        add("output", ["WFOutput": W.tokens([WhatsAppSendOps.invalidOutput])])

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
}
