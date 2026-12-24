import AppKit
import Contacts
import Foundation

/// Read-only access to WhatsApp for Mac's local data. WhatsApp offers no public
/// framework or scripting dictionary for its chats, so they are read from its
/// database with ReadOnlyDatabase. Nothing here writes to WhatsApp's files, and
/// nothing is marked as read.
public enum WhatsAppOps {
    public static let bundleIdentifier = "net.whatsapp.WhatsApp"
    public static let appStoreURL = URL(string: "macappstore://apps.apple.com/app/id310633997")!
    static let appleEpoch: TimeInterval = 978_307_200
    /// ZWACHATSESSION.ZFLAGS bit WhatsApp sets on a locked chat. Verified by locking and unlocking a test chat.
    static let lockedChatFlag = 0x20000
    static let mappedTypes: [Int64] = [0, 1, 2, 3, 4, 5, 7, 8, 11, 15]
    static let knownChatTypes: Set<Int64> = [0, 1, 2, 3, 5]

    static var containerOverride: String?
    static var installedOverride: Bool?

    static func container() -> URL {
        if let containerOverride { return URL(fileURLWithPath: containerOverride) }
        return FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/Group Containers/group.net.whatsapp.WhatsApp.shared")
    }

    // MARK: Installation

    public struct Installation {
        public let installed: Bool
        public let version: String?
    }

    /// WhatsApp for Mac from the App Store. WhatsApp Business and the older desktop app use other bundle IDs and count as not installed.
    public static func installation() -> Installation {
        if let installedOverride { return Installation(installed: installedOverride, version: installedOverride ? "0.0-test" : nil) }
        guard let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleIdentifier),
              !url.path.contains("/.Trash/"), FileManager.default.fileExists(atPath: url.path) else {
            return Installation(installed: false, version: nil)
        }
        let version = Bundle(url: url)?.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String
        return Installation(installed: true, version: version)
    }

    static func notInstalled() -> BridgeError {
        BridgeError("source_unavailable", "WhatsApp for Mac isn't installed. Install it from the App Store and sign in, then turn WhatsApp on again in Footbridge.",
                    details: ["reason": AnyCodable("not_installed")])
    }

    // MARK: Store

    static let schema: [String: [String]] = [
        "ZWACHATSESSION": ["Z_PK", "ZCONTACTJID", "ZPARTNERNAME", "ZSESSIONTYPE", "ZHIDDEN", "ZREMOVED", "ZFLAGS", "ZARCHIVED",
                           "ZUNREADCOUNT", "ZLASTMESSAGEDATE", "ZGROUPINFO"],
        "ZWAMESSAGE": ["Z_PK", "ZCHATSESSION", "ZISFROMME", "ZMESSAGETYPE", "ZMESSAGEDATE", "ZTEXT", "ZGROUPMEMBER", "ZMEDIAITEM"],
        "ZWAMEDIAITEM": ["Z_PK", "ZVCARDSTRING", "ZTITLE", "ZMEDIALOCALPATH", "ZFILESIZE", "ZMOVIEDURATION", "ZLATITUDE", "ZLONGITUDE"],
        "ZWAGROUPMEMBER": ["Z_PK", "ZMEMBERJID", "ZCONTACTNAME", "ZFIRSTNAME"],
        "ZWAGROUPINFO": ["Z_PK", "ZSTATE"],
    ]

    final class Store {
        let db: ReadOnlyDatabase
        let version: String?
        let container: URL
        let hasPushNames: Bool
        private var lids: [String: String]?
        private var pushNames: [String: String]?
        private var photos: [String: String]?
        private(set) var phoneLookupAvailable = true

        init(db: ReadOnlyDatabase, version: String?, container: URL, hasPushNames: Bool) {
            self.db = db
            self.version = version
            self.container = container
            self.hasPushNames = hasPushNames
        }

        /// LID address → phone number, from ContactsV2.sqlite. Missing or unreadable data leaves LID chats without a phone number.
        func lidPhones() -> [String: String] {
            if let lids { return lids }
            var map: [String: String] = [:]
            let path = container.appendingPathComponent("ContactsV2.sqlite").path
            if let contacts = try? ReadOnlyDatabase(path: path),
               let columns = try? contacts.columns("ZWAADDRESSBOOKCONTACT"), columns.isSuperset(of: ["ZLID", "ZWHATSAPPID", "ZPHONENUMBER"]) {
                _ = try? contacts.query("SELECT ZLID, ZWHATSAPPID, ZPHONENUMBER FROM ZWAADDRESSBOOKCONTACT WHERE ZLID LIKE '%@lid'") { r -> Int in
                    if let lid = r.text(0), let phone = WhatsAppOps.directPhone(r.text(1)) ?? WhatsAppOps.plainPhone(r.text(2)) { map[lid] = phone }
                    return 0
                }
            } else {
                phoneLookupAvailable = false
            }
            lids = map
            return map
        }

        func pushName(_ jid: String?) -> String? {
            guard let jid, hasPushNames else { return nil }
            if pushNames == nil {
                var map: [String: String] = [:]
                _ = try? db.query("SELECT ZJID, ZPUSHNAME FROM ZWAPROFILEPUSHNAME WHERE ZJID IS NOT NULL") { r -> Int in
                    if let j = r.text(0), let name = r.text(1)?.nilIfEmpty { map[j] = name }
                    return 0
                }
                pushNames = map
            }
            return pushNames?[jid]
        }

        /// Whether WhatsApp keeps a photo of a chat on this Mac, as avatar() reads it.
        func hasPhoto(_ jid: String) -> Bool {
            if photos == nil {
                var map: [String: String] = [:]
                if (try? db.columns("ZWAPROFILEPICTUREITEM"))?.isSuperset(of: ["ZJID", "ZPATH"]) == true {
                    _ = try? db.query("SELECT ZJID, ZPATH FROM ZWAPROFILEPICTUREITEM WHERE ZJID IS NOT NULL AND ZPATH IS NOT NULL ORDER BY Z_PK") { r -> Int in
                        if let j = r.text(0), let path = r.text(1)?.nilIfEmpty { map[j] = path }
                        return 0
                    }
                }
                photos = map
            }
            guard let base = photos?[jid] else { return false }
            return file(base + ".thumb", in: nil) != nil || file(base + ".jpg", in: nil) != nil
        }

        func phone(_ jid: String?) -> String? {
            guard let jid else { return nil }
            if let phone = WhatsAppOps.directPhone(jid) { return phone }
            return jid.hasSuffix("@lid") ? lidPhones()[jid] : nil
        }

        /// Whether a media file has been downloaded to this Mac. Paths are never returned.
        func downloaded(_ relative: String?) -> Bool { file(relative) != nil }

        /// A file WhatsApp stored, by its path relative to `folder` in the container. Paths that
        /// leave the container, including through a symbolic link, are refused.
        func file(_ relative: String?, in folder: String? = "Message") -> URL? {
            guard let relative = relative?.nilIfEmpty, !relative.hasPrefix("/"),
                  !relative.split(separator: "/").contains("..") else { return nil }
            let base = folder.map { container.appendingPathComponent($0) } ?? container
            let resolved = base.appendingPathComponent(relative).resolvingSymlinksInPath()
            guard resolved.path.hasPrefix(container.resolvingSymlinksInPath().path + "/") else { return nil }
            var isDirectory: ObjCBool = false
            guard FileManager.default.fileExists(atPath: resolved.path, isDirectory: &isDirectory), !isDirectory.boolValue else { return nil }
            return resolved
        }
    }

    static func open() throws -> Store {
        let install = installation()
        guard install.installed else { throw notInstalled() }
        let dir = container()
        let path = dir.appendingPathComponent("ChatStorage.sqlite").path
        if !FileManager.default.fileExists(atPath: path) {
            if FileManager.default.fileExists(atPath: dir.path), (try? FileManager.default.contentsOfDirectory(atPath: dir.path)) == nil {
                throw accessRequired()
            }
            throw BridgeError("source_unavailable", "WhatsApp for Mac hasn't stored any chats on this Mac yet. Open WhatsApp for Mac and sign in.",
                              details: ["reason": AnyCodable("not_signed_in")])
        }
        let db: ReadOnlyDatabase
        do {
            db = try ReadOnlyDatabase(path: path)
            _ = try db.require(schema)
        } catch let e as BridgeError {
            switch e.code {
            case "full_disk_access_required":
                throw accessRequired()
            case "unsupported_schema":
                var details = e.details ?? [:]
                details["whatsapp_version"] = AnyCodable(install.version)
                throw BridgeError("unsupported_schema",
                                  "WhatsApp \(install.version ?? "for Mac") changed how it stores chats. Footbridge can't read WhatsApp until Footbridge is updated.",
                                  details: details)
            default:
                throw e
            }
        }
        let push = try db.columns("ZWAPROFILEPUSHNAME").isSuperset(of: ["ZJID", "ZPUSHNAME"])
        return Store(db: db, version: install.version, container: dir, hasPushNames: push)
    }

    static func accessRequired() -> BridgeError {
        BridgeError("full_disk_access_required",
                    "Footbridge can't read WhatsApp's data. Allow Footbridge when macOS asks to access data from other apps, or turn on Footbridge in System Settings → Privacy & Security → Full Disk Access.")
    }

    // MARK: Values

    static func date(_ r: ReadOnlyDatabase.Row, _ i: Int32) -> String? {
        guard !r.isNull(i) else { return nil }
        let seconds = r.double(i)
        return seconds > 0 ? ISO.string(Date(timeIntervalSince1970: seconds + appleEpoch)) : nil
    }

    static func raw(_ date: Date) -> Double { date.timeIntervalSince1970 - appleEpoch }

    /// +digits for a phone-number address; nil for any other address.
    static func directPhone(_ jid: String?) -> String? {
        guard let jid, jid.hasSuffix("@s.whatsapp.net") else { return nil }
        let digits = jid.dropLast("@s.whatsapp.net".count)
        guard (7...15).contains(digits.count), digits.allSatisfy({ $0.isASCII && $0.isNumber }) else { return nil }
        return "+" + digits
    }

    static func plainPhone(_ value: String?) -> String? {
        guard let value, value.hasPrefix("+") else { return nil }
        let digits = value.dropFirst()
        guard (7...15).contains(digits.count), digits.allSatisfy({ $0.isASCII && $0.isNumber }) else { return nil }
        return value
    }

    /// The vCard column holds a MIME type for media files.
    static func mediaMIME(_ value: String?) -> String? {
        guard let value = value?.trimmingCharacters(in: .whitespaces), !value.isEmpty, value.count < 200,
              !value.uppercased().hasPrefix("BEGIN:"), value.contains("/") else { return nil }
        return value
    }

    static func kind(forMIME mime: String) -> String {
        let lower = mime.lowercased()
        if lower.hasPrefix("image/") { return "image" }
        if lower.hasPrefix("video/") { return "video" }
        if lower.hasPrefix("audio/") { return "audio" }
        return "document"
    }

    static func clock(_ seconds: Int64) -> String {
        let s = max(0, seconds)
        return s >= 3600 ? String(format: "%d:%02d:%02d", s / 3600, (s % 3600) / 60, s % 60) : String(format: "%d:%02d", s / 60, s % 60)
    }

    /// A shared contact's name and phone numbers, parsed with the Contacts framework.
    static func contactCard(_ vcard: String?) -> JSONObject? {
        guard let vcard, vcard.uppercased().hasPrefix("BEGIN:VCARD"), vcard.utf8.count <= 65_536,
              let data = vcard.data(using: .utf8),
              let contact = (try? CNContactVCardSerialization.contacts(with: data))?.first else { return nil }
        let name = CNContactFormatter.string(from: contact, style: .fullName)?.nilIfEmpty ?? contact.organizationName.nilIfEmpty
        return ["name": name, "phones": contact.phoneNumbers.prefix(10).map { $0.value.stringValue }]
    }

    // MARK: Text matching

    static func isInvisibleMark(_ s: Unicode.Scalar) -> Bool {
        switch s.value {
        case 0x200E, 0x200F, 0x202A...0x202E, 0x2066...0x2069, 0xFE0F: return true
        default: return false
        }
    }

    static func cleaned(_ s: String) -> String {
        let scalars = String(String.UnicodeScalarView(s.unicodeScalars.filter { !isInvisibleMark($0) }))
        return scalars.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    /// Group and contact names match only when they are the same name, ignoring case, width, spacing and direction marks.
    public static func nameKey(_ s: String) -> String {
        cleaned(s).precomposedStringWithCanonicalMapping.folding(options: [.caseInsensitive, .widthInsensitive], locale: nil)
    }

    /// Search text ignores case, diacritics and Arabic spelling variants.
    public static func searchKey(_ s: String) -> String {
        let folded = cleaned(s).folding(options: [.caseInsensitive, .diacriticInsensitive, .widthInsensitive], locale: nil)
        var out = String.UnicodeScalarView()
        for scalar in folded.unicodeScalars {
            switch scalar.value {
            case 0x0640, 0x064B...0x065F, 0x0670: continue
            case 0x0622, 0x0623, 0x0625, 0x0671: out.append("\u{0627}")
            case 0x0624: out.append("\u{0648}")
            case 0x0626, 0x0649: out.append("\u{064A}")
            case 0x0629: out.append("\u{0647}")
            case 0x0660...0x0669: out.append(Unicode.Scalar(scalar.value - 0x0660 + 0x30)!)
            case 0x06F0...0x06F9: out.append(Unicode.Scalar(scalar.value - 0x06F0 + 0x30)!)
            default: out.append(scalar)
            }
        }
        return String(out)
    }

    struct PhoneQuery {
        let digits: String
        let international: Bool

        func matches(_ phone: String?) -> Bool {
            guard let phone else { return false }
            let candidate = phone.filter { $0.isASCII && $0.isNumber }
            return international ? candidate == digits : candidate.hasSuffix(digits)
        }
    }

    static func phoneQuery(_ input: String) throws -> PhoneQuery {
        let trimmed = searchKey(input).trimmingCharacters(in: .whitespaces)
        guard !trimmed.isEmpty, trimmed.allSatisfy({ ($0.isASCII && $0.isNumber) || "+-(). ".contains($0) }) else {
            throw BridgeError.invalid("phone must be a phone number")
        }
        var digits = trimmed.filter { $0.isASCII && $0.isNumber }
        var international = trimmed.hasPrefix("+")
        if !international && digits.hasPrefix("00") {
            digits.removeFirst(2)
            international = true
        }
        if !international { digits = String(digits.drop { $0 == "0" }) }
        guard (7...15).contains(digits.count) else { throw BridgeError.invalid("phone must have 7 to 15 digits") }
        return PhoneQuery(digits: digits, international: international)
    }

    /// SQL matching an address column against a phone number, including LID addresses mapped to it.
    static func addressClause(_ column: String, _ q: PhoneQuery, _ store: Store) -> (String, [Any?]) {
        var parts = [q.international ? "\(column) = ?" : "\(column) LIKE ?"]
        var binds: [Any?] = [q.international ? q.digits + "@s.whatsapp.net" : "%" + q.digits + "@s.whatsapp.net"]
        let lids = store.lidPhones().filter { q.matches($0.value) }.map(\.key).sorted().prefix(500)
        if !lids.isEmpty {
            parts.append("\(column) IN (" + lids.map { _ in "?" }.joined(separator: ",") + ")")
            binds += lids.map { $0 as Any? }
        }
        return ("(" + parts.joined(separator: " OR ") + ")", binds)
    }

    // MARK: Chats

    /// Hidden, removed and locked chats, and broadcast lists, status updates, channels and unknown chat types, are never read.
    static let visibleChat = """
        c.ZSESSIONTYPE IN (0, 1) AND COALESCE(c.ZHIDDEN, 0) = 0 AND COALESCE(c.ZREMOVED, 0) = 0
        AND (COALESCE(c.ZFLAGS, 0) & \(lockedChatFlag)) = 0
        AND ((c.ZSESSIONTYPE = 0 AND (c.ZCONTACTJID LIKE '%@s.whatsapp.net' OR c.ZCONTACTJID LIKE '%@lid'))
             OR (c.ZSESSIONTYPE = 1 AND c.ZCONTACTJID LIKE '%@g.us'))
        """

    static let chatSelect = """
        SELECT c.Z_PK, c.ZCONTACTJID, c.ZPARTNERNAME, c.ZSESSIONTYPE, c.ZUNREADCOUNT, c.ZLASTMESSAGEDATE, COALESCE(c.ZARCHIVED, 0), gi.ZSTATE
        FROM ZWACHATSESSION c LEFT JOIN ZWAGROUPINFO gi ON gi.Z_PK = c.ZGROUPINFO
        """

    struct Chat {
        let pk: Int64
        let jid: String
        let name: String?
        let isGroup: Bool
        let unread: Int64
        let lastMessageAt: String?
        let archived: Bool
        let groupState: Int64?
    }

    static func chat(_ r: ReadOnlyDatabase.Row) -> Chat {
        Chat(pk: r.int(0), jid: r.text(1) ?? "", name: r.text(2)?.nilIfEmpty, isGroup: r.int(3) == 1, unread: r.int(4),
             lastMessageAt: date(r, 5), archived: r.int(6) != 0, groupState: r.optionalInt(7))
    }

    static func chatJSON(_ chat: Chat, _ store: Store) -> JSONObject {
        var out: JSONObject = [
            "chat_id": chat.jid,
            "name": chat.name,
            "kind": chat.isGroup ? "group" : "direct",
            "last_message_at": chat.lastMessageAt,
            "unread_count": max(0, chat.unread),
            "marked_unread": chat.unread == -1,
            "archived": chat.archived,
            "has_photo": store.hasPhoto(chat.jid),
        ]
        if chat.isGroup {
            out["is_member"] = (chat.groupState ?? 0) == 0
        } else {
            out["phone"] = store.phone(chat.jid)
        }
        return out
    }

    static func visibleChats(_ store: Store, where extra: String? = nil, _ binds: [Any?] = []) throws -> [Chat] {
        try store.db.query(chatSelect + " WHERE " + visibleChat + (extra.map { " AND " + $0 } ?? "") +
                           " ORDER BY c.ZLASTMESSAGEDATE IS NULL, c.ZLASTMESSAGEDATE DESC, c.Z_PK DESC", binds, row: chat)
    }

    static func suggestions(_ query: String, in chats: [Chat]) -> [String] {
        let key = searchKey(query)
        let words = Set(key.split(separator: " ").filter { $0.count >= 3 })
        var out: [String] = []
        for chat in chats {
            guard let name = chat.name else { continue }
            let candidate = searchKey(name)
            let close = !key.isEmpty && (candidate.contains(key) || key.contains(candidate))
            if close || !words.isDisjoint(with: candidate.split(separator: " ")), !out.contains(name) { out.append(name) }
            if out.count == 5 { break }
        }
        return out
    }

    static func ambiguous(_ matches: [Chat], _ store: Store, _ what: String) -> BridgeError {
        BridgeError("ambiguous_identifier", "more than one WhatsApp \(what) matches; pass chat_id",
                    details: ["candidates": AnyCodable(matches.prefix(10).map { chatJSON($0, store) })])
    }

    /// Resolves exactly one chat from chat_id, phone, contact or group_name.
    static func resolveChat(_ store: Store, _ p: Params) throws -> Chat {
        let chatID = try p.string("chat_id")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let phone = try p.string("phone")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let contact = try p.string("contact")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let group = try p.string("group_name")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        guard [chatID, phone, contact, group].compactMap({ $0 }).count == 1 else {
            throw BridgeError.invalid("pass exactly one of chat_id, phone, contact or group_name")
        }
        if let chatID {
            guard let found = try visibleChats(store, where: "c.ZCONTACTJID = ?", [chatID]).first else { throw BridgeError.notFound("WhatsApp chat") }
            return found
        }
        let chats = try visibleChats(store)
        var matches: [Chat]
        if let phone {
            let q = try phoneQuery(phone)
            matches = chats.filter { !$0.isGroup && q.matches(store.phone($0.jid)) }
            if matches.isEmpty {
                throw BridgeError("not_found", "No WhatsApp chat on this Mac has that phone number. Some chats don't store a phone number; try contact with the person's name.")
            }
        } else if let contact {
            let direct = chats.filter { !$0.isGroup }
            let key = nameKey(contact)
            matches = direct.filter { $0.name.map(nameKey) == key }
            if matches.isEmpty {
                let search = searchKey(contact)
                matches = direct.filter { $0.name.map { searchKey($0).contains(search) } ?? false }
            }
            if matches.isEmpty {
                throw BridgeError("not_found", "No WhatsApp chat with that contact name was found.",
                                  details: ["suggestions": AnyCodable(suggestions(contact, in: direct))])
            }
        } else {
            let groups = chats.filter(\.isGroup)
            let key = nameKey(group ?? "")
            matches = groups.filter { $0.name.map(nameKey) == key }
            if matches.isEmpty {
                throw BridgeError("not_found", "No WhatsApp group with that name was found.",
                                  details: ["suggestions": AnyCodable(suggestions(group ?? "", in: groups))])
            }
        }
        if matches.count > 1 { throw ambiguous(matches, store, matches[0].isGroup ? "group" : "chat") }
        return matches[0]
    }

    // MARK: Messages

    static let messageColumns = """
        SELECT m.Z_PK, m.ZISFROMME, m.ZMESSAGETYPE, m.ZMESSAGEDATE, m.ZTEXT,
               mi.ZVCARDSTRING, mi.ZTITLE, mi.ZMEDIALOCALPATH, mi.ZFILESIZE, mi.ZMOVIEDURATION, mi.ZLATITUDE, mi.ZLONGITUDE,
               gm.ZMEMBERJID, COALESCE(NULLIF(gm.ZCONTACTNAME, ''), NULLIF(gm.ZFIRSTNAME, '')),
               c.ZCONTACTJID, c.ZPARTNERNAME, c.ZSESSIONTYPE
        """

    static let messageSelect = messageColumns + "\n" + messageTables

    static let messageTables = """
        FROM ZWAMESSAGE m
        JOIN ZWACHATSESSION c ON c.Z_PK = m.ZCHATSESSION
        LEFT JOIN ZWAMEDIAITEM mi ON mi.Z_PK = m.ZMEDIAITEM
        LEFT JOIN ZWAGROUPMEMBER gm ON gm.Z_PK = m.ZGROUPMEMBER
        """

    /// System messages (types 6 and 10) are never returned.
    static let content = "m.ZMESSAGETYPE NOT IN (6, 10)"

    /// Incoming messages that can be unread: mapped types, or unmapped types that carry text or a file.
    static let countable = """
        m.ZISFROMME = 0 AND (m.ZMESSAGETYPE IN (\(mappedTypes.map(String.init).joined(separator: ", "))) OR COALESCE(m.ZTEXT, '') <> ''
        OR (COALESCE(mi.ZVCARDSTRING, '') LIKE '%/%' AND upper(COALESCE(mi.ZVCARDSTRING, '')) NOT LIKE 'BEGIN:%'))
        """

    static let newestFirst = " ORDER BY m.ZMESSAGEDATE DESC, m.Z_PK DESC"

    final class Collector {
        var unmapped = Set<Int64>()

        var warnings: [JSONObject]? {
            guard !unmapped.isEmpty else { return nil }
            return [["code": "unmapped_message_types", "raw_types": unmapped.sorted(),
                     "message": "Some messages have types this version of Footbridge doesn't recognize. They're returned with raw_type, and with kind other or a kind based on their file type."]]
        }
    }

    static func message(_ r: ReadOnlyDatabase.Row, _ store: Store, maxText: Int, includeChat: Bool, _ collector: Collector) -> JSONObject {
        let type = r.int(2)
        let fromMe = r.int(1) != 0
        let card = r.text(5)
        let mime = mediaMIME(card)
        let rawText = r.text(4)?.nilIfEmpty
        let title = r.text(6)?.nilIfEmpty
        var item: JSONObject = ["message_id": String(r.int(0)), "chat_id": r.text(14), "date": date(r, 3), "is_from_me": fromMe]
        if includeChat { item["chat_name"] = r.text(15)?.nilIfEmpty }
        if !fromMe {
            if r.int(16) == 1 {
                let member = r.text(12)
                item["sender"] = ["name": r.text(13) ?? store.pushName(member), "phone": store.phone(member)] as JSONObject
            } else {
                item["sender"] = ["name": r.text(15)?.nilIfEmpty, "phone": store.phone(r.text(14))] as JSONObject
            }
        }
        var text: String?
        var kind: String
        var media = false
        switch type {
        case 0:
            kind = "text"; text = rawText
        case 1:
            kind = "image"; text = title ?? rawText; media = true
        case 2, 11:
            kind = "video"; text = title ?? rawText; media = true
            item["duration_seconds"] = r.optionalInt(9)
            if type == 11 { item["gif"] = true }
        case 3:
            media = true
            let seconds = r.optionalInt(9)
            item["duration_seconds"] = seconds
            if mime?.lowercased().hasPrefix("audio/ogg") == true {
                kind = "voice"
                let downloaded = store.downloaded(r.text(7))
                let outcome = WhatsAppVoice.Outcome(status: downloaded ? .skipped : .notDownloaded)
                item["transcript_status"] = outcome.status.rawValue
                text = WhatsAppVoice.text(outcome, seconds: seconds)
                // The engine transcribes voice messages after the read and removes this key.
                if downloaded { item["voice_key"] = voiceKey(r.int(0), size: r.optionalInt(8)) }
            } else {
                kind = "audio"
            }
        case 4:
            kind = "contact"; text = rawText
            item["contact"] = contactCard(card)
        case 5:
            kind = "location"; text = rawText
            if !r.isNull(10), !r.isNull(11) {
                item["location"] = ["latitude": r.double(10), "longitude": r.double(11), "name": title] as JSONObject
            }
        case 7:
            kind = "link"; text = rawText
            item["link_title"] = title
        case 8:
            kind = "document"; text = rawText; media = true
            item["title"] = title
        case 15:
            kind = "sticker"; media = true
        default:
            item["raw_type"] = type
            collector.unmapped.insert(type)
            text = rawText
            media = mime != nil
            kind = rawText == nil && mime != nil ? self.kind(forMIME: mime!) : "other"
        }
        item["kind"] = kind
        let (shown, truncated) = bounded(text, maxText)
        item["text"] = shown
        item["text_truncated"] = truncated
        if media {
            item["media"] = ["mime_type": mime, "size_bytes": r.optionalInt(8), "downloaded": store.downloaded(r.text(7))] as JSONObject
        }
        return item
    }

    /// Identifies a voice message's audio, so a transcript is made again if WhatsApp replaces the file.
    static func voiceKey(_ pk: Int64, size: Int64?) -> String { "\(pk):\(size ?? 0)" }

    static func latestMessage(_ store: Store, chat: Chat, maxText: Int, _ collector: Collector) throws -> JSONObject? {
        try store.db.query(messageSelect + " WHERE m.ZCHATSESSION = ? AND " + content + newestFirst + " LIMIT 1", [chat.pk]) {
            message($0, store, maxText: maxText, includeChat: false, collector)
        }.first
    }

    /// A chat's unread messages are its N newest countable incoming messages, where N is WhatsApp's unread count.
    static func unread(_ store: Store, chat: Chat, offset: Int, limit: Int, maxText: Int, _ collector: Collector) throws -> (items: [JSONObject], more: Bool, incomplete: Bool) {
        let n = Int(chat.unread)
        guard n > 0 else { return ([], false, false) }
        let filter = " WHERE m.ZCHATSESSION = ? AND " + content + " AND " + countable
        let stored = try store.db.query("SELECT count(*) FROM (SELECT 1 FROM ZWAMESSAGE m LEFT JOIN ZWAMEDIAITEM mi ON mi.Z_PK = m.ZMEDIAITEM" +
                                        filter + " LIMIT ?)", [chat.pk, n]) { Int($0.int(0)) }.first ?? 0
        let remaining = n - offset
        guard remaining > 0 else { return ([], false, stored < n) }
        var items = try store.db.query(messageSelect + filter + newestFirst + " LIMIT ? OFFSET ?", [chat.pk, min(limit + 1, remaining), offset]) {
            message($0, store, maxText: maxText, includeChat: false, collector)
        }
        let more = items.count > limit
        if more { items.removeLast() }
        return (items, more, stored < n)
    }

    static func maxText(_ p: Params, _ def: Int) throws -> Int { min(max(try p.int("max_text_chars") ?? def, 1), 20_000) }

    // MARK: Operations

    /// whatsapp.status {deep?}: installation only, or with deep the health of WhatsApp's data.
    public static func status(_ p: Params) throws -> Any? {
        let install = installation()
        var out: JSONObject = ["installed": install.installed, "version": install.version]
        guard install.installed else {
            out["state"] = "not_installed"
            out["message"] = notInstalled().message
            return out
        }
        guard try p.bool("deep") == true else { return out }
        do {
            let store = try open()
            var warnings: [JSONObject] = []
            let types = try store.db.query("SELECT DISTINCT ZSESSIONTYPE FROM ZWACHATSESSION WHERE ZSESSIONTYPE IS NOT NULL") { $0.int(0) }
            let unknown = types.filter { !knownChatTypes.contains($0) }.sorted()
            if !unknown.isEmpty {
                warnings.append(["code": "unknown_chat_types", "chat_types": unknown,
                                 "message": "WhatsApp has chat types Footbridge doesn't recognize. Those chats are left out."])
            }
            let mapped = mappedTypes.map(String.init).joined(separator: ", ")
            let sample = try store.db.query("""
                SELECT count(*), COALESCE(sum(CASE WHEN ZMESSAGETYPE NOT IN (\(mapped)) THEN 1 ELSE 0 END), 0)
                FROM (SELECT ZMESSAGETYPE FROM ZWAMESSAGE WHERE ZMESSAGETYPE NOT IN (6, 10) ORDER BY Z_PK DESC LIMIT 2000)
                """) { ($0.int(0), $0.int(1)) }.first ?? (0, 0)
            if sample.0 >= 100, Double(sample.1) / Double(sample.0) > 0.15 {
                warnings.append(["code": "unmapped_message_types", "share": Double(sample.1) / Double(sample.0),
                                 "message": "This WhatsApp version may not be fully supported. Update Footbridge."])
            }
            _ = store.lidPhones()
            if !store.phoneLookupAvailable {
                warnings.append(["code": "phone_lookup_unavailable",
                                 "message": "Footbridge can't read WhatsApp's contact list, so some chats have no phone number."])
            }
            out["state"] = "ok"
            if !warnings.isEmpty { out["warnings"] = warnings }
        } catch let e as BridgeError {
            switch e.code {
            case "full_disk_access_required": out["state"] = "needs_permission"
            case "unsupported_schema": out["state"] = "unsupported_version"
            default: out["state"] = e.details?["reason"]?.value as? String ?? "unavailable"
            }
            out["error"] = ["code": e.code, "message": e.message, "details": e.details?.mapValues(\.value)] as JSONObject
        }
        return out
    }

    /// whatsapp.search_chats {query?, is_group?, unread_only?, offset, limit}
    public static func searchChats(_ p: Params) throws -> Any? {
        let store = try open()
        var chats = try visibleChats(store)
        if let query = try p.string("query")?.trimmingCharacters(in: .whitespaces).nilIfEmpty {
            let key = searchKey(query)
            let digits = key.filter { $0.isASCII && $0.isNumber }
            let phoneLike = digits.count >= 4 && key.allSatisfy { ($0.isASCII && $0.isNumber) || "+-(). ".contains($0) }
            let wanted = digits.hasPrefix("00") ? String(digits.dropFirst(2)) : digits
            chats = chats.filter { chat in
                if let name = chat.name, searchKey(name).contains(key) { return true }
                guard phoneLike, !chat.isGroup, let phone = store.phone(chat.jid) else { return false }
                return phone.contains(wanted)
            }
        }
        if let isGroup = try p.bool("is_group") { chats = chats.filter { $0.isGroup == isGroup } }
        if try p.bool("unread_only") == true { chats = chats.filter { $0.unread > 0 || $0.unread == -1 } }
        let (offset, limit) = try p.page()
        let (page, more) = pageSlice(chats, offset: offset, limit: limit)
        return ["items": page.map { chatJSON($0, store) }, "has_more": more] as JSONObject
    }

    /// whatsapp.get_chat {chat_id | phone | contact | group_name, after?, before?, unread_only?, max_text_chars?, offset, limit}
    public static func getChat(_ p: Params) throws -> Any? {
        let store = try open()
        let chat = try resolveChat(store, p)
        let maxText = try maxText(p, 4000)
        let (offset, limit) = try p.page()
        let collector = Collector()
        var out: JSONObject = ["chat": chatJSON(chat, store), "order": "newest_first"]
        if try p.bool("unread_only") == true {
            guard !p.has("after"), !p.has("before") else { throw BridgeError.invalid("unread_only can't be combined with after or before") }
            out["unread_only"] = true
            if chat.unread == -1 {
                out["items"] = [JSONObject]()
                out["latest_message"] = try latestMessage(store, chat: chat, maxText: maxText, collector)
            } else {
                let (items, more, incomplete) = try unread(store, chat: chat, offset: offset, limit: limit, maxText: maxText, collector)
                out["items"] = items
                out["has_more"] = more
                if incomplete { out["incomplete"] = true }
            }
        } else {
            var clauses = ["m.ZCHATSESSION = ?", content]
            var binds: [Any?] = [chat.pk]
            if let after = try p.date("after") { clauses.append("m.ZMESSAGEDATE >= ?"); binds.append(raw(after)) }
            if let before = try p.date("before") { clauses.append("m.ZMESSAGEDATE < ?"); binds.append(raw(before)) }
            var items = try store.db.query(messageSelect + " WHERE " + clauses.joined(separator: " AND ") + newestFirst + " LIMIT ? OFFSET ?",
                                           binds + [limit + 1, offset]) { message($0, store, maxText: maxText, includeChat: false, collector) }
            let more = items.count > limit
            if more { items.removeLast() }
            out["items"] = items
            out["has_more"] = more
        }
        out["warnings"] = collector.warnings
        return out
    }

    /// whatsapp.search_messages {query?, chat_id | phone | contact | group_name, sender?, is_from_me?, after?, before?, scan_limit?, max_text_chars?, offset, limit}
    public static func searchMessages(_ p: Params) throws -> Any? {
        let store = try open()
        var clauses = [visibleChat, content]
        var binds: [Any?] = []
        if ["chat_id", "phone", "contact", "group_name"].contains(where: p.has) {
            let chat = try resolveChat(store, p)
            clauses.append("m.ZCHATSESSION = ?"); binds.append(chat.pk)
        }
        if let sender = try p.string("sender")?.trimmingCharacters(in: .whitespaces).nilIfEmpty {
            if sender.lowercased() == "me" {
                clauses.append("m.ZISFROMME = 1")
            } else {
                let q = try phoneQuery(sender)
                let (member, b1) = addressClause("gm.ZMEMBERJID", q, store)
                let (partner, b2) = addressClause("c.ZCONTACTJID", q, store)
                clauses.append("m.ZISFROMME = 0 AND (\(member) OR (c.ZSESSIONTYPE = 0 AND \(partner)))")
                binds += b1 + b2
            }
        }
        if let fromMe = try p.bool("is_from_me") { clauses.append("m.ZISFROMME = ?"); binds.append(fromMe) }
        if let after = try p.date("after") { clauses.append("m.ZMESSAGEDATE >= ?"); binds.append(raw(after)) }
        if let before = try p.date("before") { clauses.append("m.ZMESSAGEDATE < ?"); binds.append(raw(before)) }
        let (offset, limit) = try p.page()
        let maxText = try maxText(p, 2000)
        let collector = Collector()
        let base = messageSelect + " WHERE " + clauses.joined(separator: " AND ") + newestFirst

        guard let query = try p.string("query")?.trimmingCharacters(in: .whitespacesAndNewlines).nilIfEmpty else {
            var items = try store.db.query(base + " LIMIT ? OFFSET ?", binds + [limit + 1, offset]) {
                message($0, store, maxText: maxText, includeChat: true, collector)
            }
            let more = items.count > limit
            if more { items.removeLast() }
            return ["items": items, "has_more": more, "warnings": collector.warnings] as JSONObject
        }

        // Matching folds Arabic spelling variants, which SQL can't do, so text search is a bounded newest-first scan.
        let key = searchKey(query)
        let scanLimit = min(max(try p.int("scan_limit") ?? 20_000, 100), 200_000)
        var page: [JSONObject] = []
        var scanned = 0
        var skipped = 0
        var more = false
        var scanLimitReached = false
        try store.db.scan(base + " LIMIT ?", binds + [scanLimit + 1]) { row in
            if scanned == scanLimit {
                scanLimitReached = true
                return false
            }
            scanned += 1
            let haystack = [row.text(4), row.text(6)].compactMap { $0 }.joined(separator: "\n")
            guard !haystack.isEmpty, searchKey(haystack).contains(key) else { return true }
            if skipped < offset {
                skipped += 1
            } else if page.count == limit {
                more = true
                return false
            } else {
                page.append(message(row, store, maxText: maxText, includeChat: true, collector))
            }
            return true
        }
        return ["items": page, "has_more": more, "scanned": scanned, "scan_limit_reached": scanLimitReached,
                "warnings": collector.warnings] as JSONObject
    }

    /// whatsapp.get_unread {include_groups?, include_archived?, per_chat_limit?, max_text_chars?, offset, limit}: unread chats, most recent first.
    public static func getUnread(_ p: Params) throws -> Any? {
        let store = try open()
        var filters = ["(c.ZUNREADCOUNT > 0 OR c.ZUNREADCOUNT = -1)"]
        if try p.bool("include_groups") == false { filters.append("c.ZSESSIONTYPE = 0") }
        if try p.bool("include_archived") != true { filters.append("COALESCE(c.ZARCHIVED, 0) = 0") }
        let perChat = min(max(try p.int("per_chat_limit") ?? 20, 1), 200)
        let maxText = try maxText(p, 2000)
        let (offset, limit) = try p.page()
        let filter = filters.joined(separator: " AND ")
        let total = try store.db.query("SELECT count(*) FROM ZWACHATSESSION c WHERE " + visibleChat + " AND " + filter) { Int($0.int(0)) }.first ?? 0
        var chats = try store.db.query(chatSelect + " WHERE " + visibleChat + " AND " + filter +
                                       " ORDER BY c.ZLASTMESSAGEDATE IS NULL, c.ZLASTMESSAGEDATE DESC, c.Z_PK DESC LIMIT ? OFFSET ?",
                                       [limit + 1, offset], row: chat)
        let more = chats.count > limit
        if more { chats.removeLast() }
        let collector = Collector()
        var items: [JSONObject] = []
        for chat in chats {
            var entry = chatJSON(chat, store)
            if chat.unread == -1 {
                entry["messages"] = [JSONObject]()
                entry["unread_returned"] = 0
                entry["latest_message"] = try latestMessage(store, chat: chat, maxText: maxText, collector)
            } else {
                let (messages, _, incomplete) = try unread(store, chat: chat, offset: 0, limit: perChat, maxText: maxText, collector)
                entry["messages"] = messages
                entry["unread_returned"] = messages.count
                if incomplete { entry["incomplete"] = true }
            }
            items.append(entry)
        }
        return ["items": items, "has_more": more, "unread_chats": total, "order": "most_recent_chat_first",
                "warnings": collector.warnings] as JSONObject
    }

    /// whatsapp.since {after_rowid, limit?, checkpoint_only?, max_text?}: incoming messages above a row, oldest first, for webhooks.
    /// It returns only what get_unread can return: messages you sent, system messages, unmapped types with no text or file,
    /// and messages in hidden, locked, removed or unsupported chats are left out. max_rowid covers every row, so a caller's
    /// checkpoint can move past rows that were left out.
    public static func since(_ p: Params) throws -> Any? {
        let store = try open()
        let after = try p.int("after_rowid") ?? 0
        let limit = min(max(try p.int("limit") ?? 200, 1), 500)
        let maxRow = try store.db.query("SELECT IFNULL(MAX(Z_PK), 0) FROM ZWAMESSAGE") { $0.int(0) }.first ?? 0
        if try p.bool("checkpoint_only") == true { return ["items": [JSONObject](), "max_rowid": maxRow] as JSONObject }
        let maxText = min(max(try p.int("max_text") ?? 20_000, 1), 100_000)
        // The stanza ID identifies a message across database rebuilds. Without it, callers fall back to the row.
        let stanza = try store.db.columns("ZWAMESSAGE").contains("ZSTANZAID") ? "m.ZSTANZAID" : "NULL"
        let collector = Collector()
        let items = try store.db.query(messageColumns + ", " + stanza + "\n" + messageTables + " WHERE m.Z_PK > ? AND " + visibleChat +
                                       " AND " + content + " AND " + countable + " ORDER BY m.Z_PK ASC LIMIT ?", [after, limit]) { r -> JSONObject in
            var item = message(r, store, maxText: maxText, includeChat: true, collector)
            item["rowid"] = r.int(0)
            item["stanza_id"] = r.text(17)?.nilIfEmpty
            item["is_group"] = r.int(16) == 1
            return item
        }
        return ["items": items, "max_rowid": maxRow] as JSONObject
    }
}
