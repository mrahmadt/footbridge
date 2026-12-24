import Foundation

enum Integration: String, CaseIterable, Identifiable, Codable {
    case messages
    case whatsapp
    case mail
    case calendar
    case reminders
    case notes
    case contacts
    case shortcuts
    case icloud_drive
    case maps
    case location
    case weather

    var id: String { rawValue }

    var supportsAccessLevels: Bool {
        switch self {
        case .messages, .whatsapp, .mail, .calendar, .reminders, .notes, .contacts, .icloud_drive: true
        default: false
        }
    }

    var title: String {
        switch self {
        case .messages: "Messages"
        case .whatsapp: "WhatsApp"
        case .mail: "Mail"
        case .calendar: "Calendar"
        case .reminders: "Reminders"
        case .notes: "Notes"
        case .contacts: "Contacts"
        case .shortcuts: "Shortcuts"
        case .icloud_drive: "iCloud Drive"
        case .maps: "Maps"
        case .location: "Location"
        case .weather: "Weather"
        }
    }

    var symbol: String {
        switch self {
        case .messages: "message"
        case .whatsapp: "bubble.left.and.text.bubble.right"
        case .mail: "envelope"
        case .calendar: "calendar"
        case .reminders: "checklist"
        case .notes: "note.text"
        case .contacts: "person.crop.rectangle"
        case .shortcuts: "square.stack.3d.up"
        case .icloud_drive: "icloud"
        case .maps: "map"
        case .location: "location"
        case .weather: "cloud.sun"
        }
    }

    var summary: String {
        switch self {
        case .messages:
            "Search chats and messages, read conversations, and send iMessage or SMS."
        case .whatsapp:
            "Find chats, read conversations and unread messages, search messages, and send text messages in WhatsApp for Mac."
        case .mail:
            "Search and read mail, compose drafts, send, reply, forward, move, and open messages."
        case .calendar:
            "Search, create, update, and cancel events, and find free time."
        case .reminders:
            "Manage reminder lists and reminders, including due dates and completion."
        case .notes:
            "Search, read, create, update, delete, and restore notes."
        case .contacts:
            "Search, browse, create, and update contacts."
        case .shortcuts:
            "List and run your shortcuts."
        case .icloud_drive:
            "Browse, search, read, and download files from folders you approve."
        case .maps:
            "Search places, find what's nearby, get directions and travel times, and look up addresses."
        case .location:
            "Get this Mac's current location."
        case .weather:
            "Get the current weather and forecasts for any city."
        }
    }

    /// macOS permissions this integration needs to work fully.
    var permissions: [PermissionKind] {
        switch self {
        case .messages: [.messagesFolder, .messagesAutomation]
        case .whatsapp: [.whatsappData]
        case .mail: [.mailFolder, .mailAutomation]
        case .calendar: [.calendars, .calendarAutomation]
        case .reminders: [.reminders, .remindersAutomation]
        case .notes: [.notesAutomation]
        case .contacts: [.contacts]
        case .shortcuts: [.shortcutsAutomation]
        case .icloud_drive: []
        case .maps: []
        case .location: [.location]
        case .weather: []
        }
    }

    var note: String? {
        switch self {
        case .messages:
            "SMS needs Text Message Forwarding turned on for this Mac on your iPhone. A sent message is accepted by Messages; delivery is not confirmed."
        case .whatsapp:
            "Reads WhatsApp for Mac's data on this Mac. Nothing is marked as read, and locked and hidden chats are never read. Sending goes through the Footbridge WhatsApp Send shortcut, and delivery is not confirmed."
        case .shortcuts:
            "Broad trust: a shortcut can reach other apps, files, and network services on its own. Turning other integrations off does not stop a shortcut from using them."
        case .maps:
            "Searches, addresses, and coordinates a client sends are passed to Apple Maps to answer the request."
        case .location:
            "Gives a client your precise position. Grant it only to clients you trust with where you are."
        case .weather:
            "Uses the Footbridge Weather shortcut on this Mac. The cities clients ask about are sent to Apple to get their weather."
        default:
            nil
        }
    }
}

struct ListenerStatus: Codable, Equatable {
    var running: Bool
    var url: String?
    var certificateSha256: String?
    var error: String?
}

struct EngineStatus: Codable, Equatable {
    var version: String
    var pid: Int
    var controlProtocol: Int
    var local: ListenerStatus
    var network: ListenerStatus
    var integrations: [String: Bool]
    var interactiveUiDefault: Bool
    var clients: Int
    var services: EngineServices?
    var secretsUnlocked: Bool?

    func isEnabled(_ integration: Integration) -> Bool {
        integrations[integration.rawValue] == true
    }
}

struct EngineServices: Codable, Equatable {
    var webhooks: WebhookServiceStatus?
    var oauth: OAuthServiceStatus?
    var remote: RemoteStatus?
    var whatsappSend: WhatsAppSendServiceStatus?
}

// MARK: - WhatsApp sending

/// The engine's view of sending through the WhatsApp send shortcut.
struct WhatsAppSendServiceStatus: Codable, Equatable {
    /// missing, installed, duplicates, or unknown: the engine's last check.
    var shortcut: String
    /// A send timed out; the engine holds sends until a test send succeeds.
    var needsApproval: Bool
}

/// The outcome of the owner's test send.
struct WhatsAppSendResult: Decodable, Equatable {
    /// accepted_locally, unknown, or failed.
    var status: String
    var reason: String?
    var detail: String?
    var durationMs: Int?
    var recordedLocally: Bool?
}

// MARK: - Remote access

struct RemoteStatus: Codable, Equatable {
    var state: String
    var url: String?
    var authUrl: String?
    var problem: String?
    var message: String?
    var hasIdentity: Bool
    var signedIn: Bool
    var enabled: Bool
    var autoStart: Bool
    var hostname: String
    var since: Date

    var isOnline: Bool { state == "online" }

    /// True when a tailnet policy change is needed, rather than a retry Footbridge makes itself.
    var needsTailnetSetting: Bool {
        state == "blocked" && ["https_disabled", "funnel_not_allowed", "funnel_port_not_allowed"].contains(problem ?? "")
    }

    /// True when the owner must do something before the endpoint can come online.
    var needsAttention: Bool {
        ["needs_login", "needs_machine_approval", "error"].contains(state) || needsTailnetSetting
    }

    var label: String {
        switch state {
        case "off": "Off"
        case "starting": "Starting"
        case "needs_login": "Waiting for sign-in"
        case "needs_machine_approval": "Waiting for device approval"
        case "connecting": "Connecting"
        case "online": "Online"
        case "reconnecting": "Reconnecting"
        case "blocked": needsTailnetSetting ? "Needs a tailnet setting" : "Retrying"
        case "error": "Stopped by an error"
        case "stopping": "Turning off"
        default: state
        }
    }
}

struct RemoteForgetResult: Codable, Equatable {
    var hadIdentity: Bool
    var wasSignedIn: Bool
    var loggedOut: Bool
}

// MARK: - OAuth

struct OAuthServiceStatus: Codable, Equatable {
    var allowNew: Bool
    var pending: Int
    var connections: Int
}

/// A sign-in waiting for the owner's decision. The client name is chosen by the requesting
/// software and is not verified.
struct OAuthRequest: Codable, Equatable, Identifiable {
    var id: String
    var clientName: String
    var oauthClientId: String
    var redirectHost: String
    var via: String
    var resource: String
    var matchCode: String
    var scopes: [String]
    var createdAt: Date
    var expiresAt: Date
}

struct OAuthConnection: Codable, Equatable, Identifiable {
    var id: String
    var clientId: String
    var clientName: String
    var oauthClientName: String
    var oauthClientId: String
    var redirectHost: String
    var resource: String
    var via: String
    var refreshable: Bool
    var createdAt: Date
    var lastUsedAt: Date
}

// MARK: - Webhooks

/// The integrations that can deliver webhooks.
enum WebhookSource: String, CaseIterable, Identifiable, Codable {
    case mail
    case messages
    case whatsapp

    var id: String { rawValue }
    var integration: Integration {
        switch self {
        case .mail: .mail
        case .messages: .messages
        case .whatsapp: .whatsapp
        }
    }
    var title: String { integration.title }
    /// The macOS access detection needs: a folder for Mail and Messages, WhatsApp's app data for WhatsApp.
    var accessPermission: PermissionKind {
        switch self {
        case .mail: .mailFolder
        case .messages: .messagesFolder
        case .whatsapp: .whatsappData
        }
    }
}

struct WebhookGap: Codable, Equatable, Hashable {
    var at: Date
    var reason: String
}

struct WebhookSourceStatus: Codable, Equatable {
    var active: Bool
    var baselined: Bool
    var lastPollAt: Date?
    var lastSuccessAt: Date?
    var lastError: String?
    var lastErrorAt: Date?
    var captured: Int
    var skipped: [String: Int]
    var gaps: [WebhookGap]
    var warning: String?
}

struct WebhookServiceStatus: Codable, Equatable {
    var locked: Bool
    var subscriptions: Int
    var pending: Int
    var inFlight: Int
    var failed: Int
    var backpressure: Bool
    var sources: [String: WebhookSourceStatus]

    func source(_ source: WebhookSource) -> WebhookSourceStatus? {
        sources[source.rawValue]
    }

    func missingAccess(_ permissions: [PermissionKind: PermissionStatus]) -> [WebhookSource] {
        WebhookSource.allCases.filter {
            source($0)?.active == true && permissions[$0.accessPermission] == .notGrantedInSettings
        }
    }
}

struct WebhookFilter: Codable, Equatable {
    var accountIds: [String]?
    var mailboxes: [String]?
    var chatIds: [String]?

    var isEmpty: Bool {
        (accountIds ?? []).isEmpty && (mailboxes ?? []).isEmpty && (chatIds ?? []).isEmpty
    }
}

struct WebhookSubscription: Codable, Identifiable, Equatable {
    var id: String
    var clientId: String
    var integration: WebhookSource
    var name: String
    var enabled: Bool
    var includeBody: Bool
    var filter: WebhookFilter
    var url: String?
    var privateDestinationApproved: Bool
    var keyId: String
    var previousKeyValidUntil: Date?
    var createdAt: Date
    var updatedAt: Date
    var deliveries: [String: Int]
    var authorizationError: String?

    func count(_ state: String) -> Int { deliveries[state] ?? 0 }
}

struct WebhookDelivery: Codable, Identifiable, Equatable {
    var id: String
    var eventId: String
    var eventType: String
    var subscriptionId: String
    var clientId: String
    var state: String
    var attempts: Int
    var createdAt: Date
    var updatedAt: Date
    var nextAttemptAt: Date?
    var deliveredAt: Date?
    var lastStatus: Int?
    var lastError: String?
    var reason: String?
    var replayOf: String?
}

struct WebhookList: Decodable {
    var items: [WebhookSubscription]
    var locked: Bool
}

/// A value a subscription filter can select, read from the same source detection uses.
struct WebhookFilterOption: Decodable, Identifiable, Hashable {
    var id: String
    var name: String?
    var detail: String?

    var label: String { name ?? id }
}

struct WebhookFilterOptions: Decodable, Equatable {
    var accounts: [WebhookFilterOption]
    var mailboxes: [WebhookFilterOption]
    var chats: [WebhookFilterOption]
}

struct WebhookSecretReveal: Identifiable, Equatable {
    let id = UUID()
    let subscriptionName: String
    let secret: String
    /// Set after a rotation: when the previous secret stops being used.
    let previousValidUntil: Date?
    let warnings: [String]
}

/// How exactly the Location integration reports this Mac's position to a client.
enum LocationPrecision: String, Codable, CaseIterable, Identifiable {
    case precise
    case approximate

    var id: String { rawValue }

    var title: String {
        switch self {
        case .precise: "Precise"
        case .approximate: "Approximate (about 5 km)"
        }
    }
}

enum InteractiveUIPreference: String, Codable, CaseIterable, Identifiable {
    case inherit
    case on
    case off

    var id: String { rawValue }
}

enum IntegrationAccess: String, Codable, CaseIterable, Identifiable {
    case off
    case readOnly = "read_only"
    case full

    var id: String { rawValue }

    var title: String {
        switch self {
        case .off: "Off"
        case .readOnly: "Read Only"
        case .full: "Full Access"
        }
    }
}

struct ClientInfo: Codable, Identifiable, Equatable {
    var id: String
    var name: String
    var createdAt: Date
    var active: Bool
    var integrationGrants: [String: Bool]?
    var integrationAccess: [String: IntegrationAccess]?
    var interactiveUi: InteractiveUIPreference
    var lowContext: Bool
    var lastUsedAt: Date?
    var lastVia: String?
    var recentlyActive: Bool
    var icloudDriveFolders: [String]?
    var icloudDriveWrite: Bool?
    var icloudDriveShare: Bool?
    var locationPrecision: LocationPrecision?

    func isGranted(_ integration: Integration) -> Bool {
        integrationGrants?[integration.rawValue] == true
    }

    func access(to integration: Integration) -> IntegrationAccess {
        guard isGranted(integration) else { return .off }
        if integration == .icloud_drive {
            return icloudDriveWrite == true ? .full : .readOnly
        }
        guard integration.supportsAccessLevels else { return .full }
        return integrationAccess?[integration.rawValue] == .full ? .full : .readOnly
    }

    var grantedIntegrations: [Integration] {
        Integration.allCases.filter(isGranted)
    }
}

struct IssuedKey: Codable, Equatable {
    var client: ClientInfo
    var apiKey: String
}

struct NetworkSettings: Codable, Hashable {
    var enabled: Bool
    var address: String
    var port: Int
    var allowlist: [String]
    var tlsMode: String
    var certFile: String?
    var keyFile: String?
    var hostnames: [String]
}

struct RemoteSettings: Codable, Equatable {
    var enabled: Bool
    var autoStart: Bool
    var hostname: String
}

struct EngineSettings: Codable, Equatable {
    var version: Int
    var localPort: Int
    var attachmentFolders: [String]
    var network: NetworkSettings
    var remote: RemoteSettings
    var interactiveUiDefault: Bool
    /// BCP 47 language for WhatsApp voice message transcripts; empty means the Mac's language.
    var whatsappVoiceLanguage: String?
}

struct ToolInfo: Codable, Identifiable, Equatable {
    var name: String
    var title: String
    var integration: String
    var readOnly: Bool

    var id: String { name }
}

struct AuditEntry: Codable, Identifiable, Equatable {
    var time: Date
    var clientId: String
    var tool: String
    var integration: String?
    var outcome: String
    var via: String

    var id: String { "\(time.timeIntervalSince1970)-\(clientId)-\(tool)" }
}

struct ItemList<Item: Decodable>: Decodable {
    var items: [Item]
}

enum EngineCoding {
    static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let text = try container.decode(String.self)
            guard let date = parseTimestamp(text) else {
                throw DecodingError.dataCorruptedError(in: container, debugDescription: "Invalid timestamp \(text)")
            }
            return date
        }
        return decoder
    }()

    static let encoder: JSONEncoder = {
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        encoder.dateEncodingStrategy = .iso8601
        return encoder
    }()

    /// Parses RFC 3339 timestamps, including the nanosecond fractions the engine writes.
    static func parseTimestamp(_ text: String) -> Date? {
        var normalized = text
        if let dot = text.firstIndex(of: "."), let timeStart = text.firstIndex(of: "T"), dot > timeStart {
            let digitsEnd = text[text.index(after: dot)...].firstIndex { !$0.isNumber } ?? text.endIndex
            let digits = text[text.index(after: dot)..<digitsEnd]
            let millis = String(digits.prefix(3)).padding(toLength: 3, withPad: "0", startingAt: 0)
            normalized = String(text[..<dot]) + "." + millis + String(text[digitsEnd...])
            let formatter = ISO8601DateFormatter()
            formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            return formatter.date(from: normalized)
        }
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.date(from: normalized)
    }
}
