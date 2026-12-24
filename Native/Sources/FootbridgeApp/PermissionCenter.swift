import AppKit
import Contacts
import CoreLocation
import CoreServices
import EventKit
import Foundation
import FootbridgeNative
import Network

enum PermissionKind: String, CaseIterable, Identifiable {
    case contacts
    case calendars
    case reminders
    case location
    case mailAutomation
    case notesAutomation
    case messagesAutomation
    case calendarAutomation
    case remindersAutomation
    case shortcutsAutomation
    case mailFolder
    case messagesFolder
    case whatsappData
    case localNetwork

    var id: String { rawValue }

    var title: String {
        switch self {
        case .contacts: "Contacts"
        case .calendars: "Calendars"
        case .reminders: "Reminders"
        case .location: "Location Services"
        case .mailAutomation: "Mail"
        case .notesAutomation: "Notes"
        case .messagesAutomation: "Messages"
        case .calendarAutomation: "Calendar"
        case .remindersAutomation: "Reminders"
        case .shortcutsAutomation: "Shortcuts Events"
        case .mailFolder: "Mail folder"
        case .messagesFolder: "Messages folder"
        case .whatsappData: "WhatsApp data"
        case .localNetwork: "Local Network"
        }
    }

    var purpose: String {
        switch self {
        case .contacts:
            "Let clients you grant Contacts search, browse, create, and update contacts."
        case .calendars:
            "Read and change events for clients you grant Calendar."
        case .reminders:
            "Read and change reminders for clients you grant Reminders."
        case .location:
            "Share this Mac's current location with clients you grant Location."
        case .mailAutomation:
            "Compose drafts, send, move, and open messages through Mail's scripting interface."
        case .notesAutomation:
            "Read, create, update, delete, and open notes through Notes' scripting interface."
        case .messagesAutomation:
            "Send messages through Messages' scripting interface."
        case .calendarAutomation:
            "Show an event in the Calendar app when a client asks to open it."
        case .remindersAutomation:
            "Show a reminder in the Reminders app when a client asks to open it."
        case .shortcutsAutomation:
            "List your shortcuts and find the one a client asks to inspect or run."
        case .mailFolder:
            "Read Mail's local index and messages for search and new-mail events. On macOS 27.3 or later, allow just the Mail folder. On earlier versions, use Full Disk Access."
        case .messagesFolder:
            "Read Messages history for search and new-message events. On macOS 27.3 or later, allow just the Messages folder. On earlier versions, use Full Disk Access."
        case .whatsappData:
            "Read WhatsApp for Mac's chats when WhatsApp is on. Allow it when macOS asks about data from other apps, or use Full Disk Access."
        case .localNetwork:
            "Serve clients and deliver webhooks on your private network when you configure it."
        }
    }

    enum Icon {
        case integration(Integration)
        case system(String)
    }

    var icon: Icon {
        switch self {
        case .contacts: .integration(.contacts)
        case .calendars, .calendarAutomation: .integration(.calendar)
        case .reminders, .remindersAutomation: .integration(.reminders)
        case .mailAutomation: .integration(.mail)
        case .notesAutomation: .integration(.notes)
        case .messagesAutomation: .integration(.messages)
        case .shortcutsAutomation: .integration(.shortcuts)
        case .whatsappData: .integration(.whatsapp)
        case .location: .system("location")
        case .mailFolder, .messagesFolder: .system("folder")
        case .localNetwork: .system("network")
        }
    }

    /// Granted in System Settings through Full Disk Access, or from macOS 27.3 through access to just this folder.
    var isProtectedFolder: Bool {
        self == .mailFolder || self == .messagesFolder
    }

    var automationBundleIdentifier: String? {
        switch self {
        case .mailAutomation: "com.apple.mail"
        case .notesAutomation: "com.apple.Notes"
        case .messagesAutomation: "com.apple.MobileSMS"
        case .calendarAutomation: "com.apple.iCal"
        case .remindersAutomation: "com.apple.reminders"
        case .shortcutsAutomation: "com.apple.shortcuts.events"
        default: nil
        }
    }

    var settingsAnchor: String {
        switch self {
        case .contacts: "Privacy_Contacts"
        case .calendars: "Privacy_Calendars"
        case .reminders: "Privacy_Reminders"
        case .location: "Privacy_LocationServices"
        case .mailAutomation, .notesAutomation, .messagesAutomation,
             .calendarAutomation, .remindersAutomation, .shortcutsAutomation: "Privacy_Automation"
        case .mailFolder, .messagesFolder, .whatsappData: "Privacy_AllFiles"
        case .localNetwork: "Privacy_LocalNetwork"
        }
    }
}

enum PermissionStatus: Equatable {
    case granted
    case notRequested
    case requesting
    case checking
    case denied
    case restricted
    case limited(String)
    case notGrantedInSettings
    case appNotRunning
    case unavailable(String)

    var label: String {
        switch self {
        case .granted: "Allowed"
        case .notRequested: "Not requested"
        case .requesting: "Waiting for your answer…"
        case .checking: "Checking…"
        case .denied: "Denied"
        case .restricted: "Restricted by macOS"
        case .limited(let detail): detail
        case .notGrantedInSettings: "Not enabled"
        case .appNotRunning: "Not checked"
        case .unavailable(let detail): detail
        }
    }

    var isGranted: Bool { self == .granted }
}

@MainActor
final class PermissionCenter: ObservableObject {
    /// Starts a Local Network check and returns the object to keep alive until it completes.
    typealias LocalNetworkCheck = (@escaping (PermissionStatus) -> Void) -> AnyObject

    /// Set once macOS has answered for Local Network, so checking at launch doesn't show its prompt.
    static let localNetworkAnsweredKey = "permissions.localNetworkAnswered"

    @Published private(set) var statuses: [PermissionKind: PermissionStatus] = [:]

    var onContactsChanged: (() -> Void)?

    private let defaults: UserDefaults
    private let startLocalNetworkCheck: LocalNetworkCheck
    private let eventStore = EKEventStore()
    private var localNetworkCheck: AnyObject?
    private lazy var locationAuthorization = LocationAuthorization { [weak self] status in
        self?.statuses[.location] = status
    }
    private var activationObserver: NSObjectProtocol?

    /// Reading WhatsApp's data can make macOS ask about access to other apps' data,
    /// so it is checked only while the WhatsApp integration is on, or when asked to.
    nonisolated static let whatsAppNotInstalled = "WhatsApp for Mac isn't installed"
    private var whatsAppDataRequested = false
    var checksWhatsAppData = false {
        didSet {
            if checksWhatsAppData != oldValue { refreshWhatsAppData() }
        }
    }

    init(defaults: UserDefaults = .standard, localNetworkCheck: LocalNetworkCheck? = nil) {
        self.defaults = defaults
        startLocalNetworkCheck = localNetworkCheck ?? Self.probeLocalNetwork
        refreshAll()
        activationObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshAll() }
        }
    }

    func status(for kind: PermissionKind) -> PermissionStatus {
        statuses[kind] ?? .notRequested
    }

    var grantedCount: Int {
        PermissionKind.allCases.filter { status(for: $0).isGranted }.count
    }

    func refreshAll() {
        for kind in PermissionKind.allCases where status(for: kind) != .requesting {
            if kind == .localNetwork {
                refreshLocalNetwork()
                continue
            }
            if kind == .location {
                locationAuthorization.refresh()
                continue
            }
            if kind == .whatsappData {
                refreshWhatsAppData()
                continue
            }
            if let bundleIdentifier = kind.automationBundleIdentifier {
                refreshAutomation(kind, bundleIdentifier: bundleIdentifier)
            } else {
                statuses[kind] = Self.currentStatus(for: kind)
            }
        }
    }

    func request(_ kind: PermissionKind) {
        guard status(for: kind) != .requesting else { return }
        switch kind {
        case .contacts:
            statuses[kind] = .requesting
            CNContactStore().requestAccess(for: .contacts) { _, _ in
                DispatchQueue.main.async { [weak self] in
                    self?.statuses[kind] = Self.currentStatus(for: kind)
                    self?.onContactsChanged?()
                }
            }
        case .calendars, .reminders:
            statuses[kind] = .requesting
            let completion: @Sendable (Bool, (any Error)?) -> Void = { _, _ in
                Task { @MainActor [weak self] in
                    self?.statuses[kind] = Self.currentStatus(for: kind)
                }
            }
            if kind == .calendars {
                eventStore.requestFullAccessToEvents(completion: completion)
            } else {
                eventStore.requestFullAccessToReminders(completion: completion)
            }
        case .mailAutomation, .notesAutomation, .messagesAutomation,
             .calendarAutomation, .remindersAutomation, .shortcutsAutomation:
            guard let bundleIdentifier = kind.automationBundleIdentifier else { return }
            statuses[kind] = .requesting
            requestAutomation(kind, bundleIdentifier: bundleIdentifier)
        case .mailFolder, .messagesFolder:
            statuses[kind] = Self.currentStatus(for: kind)
            openSystemSettings(for: kind)
        case .location:
            statuses[kind] = .requesting
            locationAuthorization.request()
        case .localNetwork:
            statuses[kind] = .requesting
            checkLocalNetwork()
        case .whatsappData:
            guard status(for: kind) != .checking else { return }
            whatsAppDataRequested = true
            statuses[kind] = .checking
            checkWhatsAppData(openSettingsIfDenied: true)
        }
    }

    private func refreshWhatsAppData() {
        guard status(for: .whatsappData) != .checking else { return }
        if checksWhatsAppData || whatsAppDataRequested {
            if statuses[.whatsappData] == nil { statuses[.whatsappData] = .checking }
            checkWhatsAppData(openSettingsIfDenied: false)
        } else {
            statuses[.whatsappData] = WhatsAppOps.installation().installed ? .appNotRunning : .unavailable(Self.whatsAppNotInstalled)
        }
    }

    /// The check runs off the main thread because macOS may hold the read while it asks.
    private func checkWhatsAppData(openSettingsIfDenied: Bool) {
        Task { [weak self] in
            let result = await Task.detached(priority: .utility) { Self.whatsAppDataStatus() }.value
            guard let self else { return }
            statuses[.whatsappData] = result
            if openSettingsIfDenied, result == .notGrantedInSettings {
                openSystemSettings(for: .whatsappData)
            }
        }
    }

    /// macOS has no API that reports Local Network access, and checking before the person has answered shows the prompt.
    /// So a check runs on its own only after an earlier check recorded an answer.
    private func refreshLocalNetwork() {
        guard defaults.bool(forKey: Self.localNetworkAnsweredKey) else {
            if statuses[.localNetwork] == nil {
                statuses[.localNetwork] = .notRequested
            }
            return
        }
        if statuses[.localNetwork] == nil {
            statuses[.localNetwork] = .checking
        }
        checkLocalNetwork()
    }

    private func checkLocalNetwork() {
        guard localNetworkCheck == nil else { return }
        localNetworkCheck = startLocalNetworkCheck { [weak self] result in
            DispatchQueue.main.async {
                guard let self else { return }
                self.localNetworkCheck = nil
                self.statuses[.localNetwork] = result
                if result == .granted || result == .denied {
                    self.defaults.set(true, forKey: Self.localNetworkAnsweredKey)
                }
            }
        }
    }

    private static func probeLocalNetwork(completion: @escaping (PermissionStatus) -> Void) -> AnyObject {
        let probe = LocalNetworkProbe(completion: completion)
        probe.start()
        return probe
    }

    func canRequestInApp(_ kind: PermissionKind) -> Bool {
        switch status(for: kind) {
        case .notRequested, .appNotRunning:
            !kind.isProtectedFolder
        case .limited:
            kind == .calendars || kind == .reminders
        default:
            false
        }
    }

    func openSystemSettings(for kind: PermissionKind) {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?\(kind.settingsAnchor)"),
           NSWorkspace.shared.open(url) {
            return
        }
        if let settings = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "com.apple.systempreferences") {
            NSWorkspace.shared.openApplication(at: settings, configuration: NSWorkspace.OpenConfiguration())
        }
    }

    private func refreshAutomation(_ kind: PermissionKind, bundleIdentifier: String) {
        guard !NSRunningApplication.runningApplications(withBundleIdentifier: bundleIdentifier).isEmpty else {
            if statuses[kind] == nil || statuses[kind] == .requesting {
                statuses[kind] = .appNotRunning
            }
            return
        }
        Task.detached(priority: .utility) {
            let status = Self.automationStatus(bundleIdentifier: bundleIdentifier, askUserIfNeeded: false)
            await MainActor.run { [weak self] in
                guard self?.statuses[kind] != .requesting else { return }
                self?.statuses[kind] = status
            }
        }
    }

    private func requestAutomation(_ kind: PermissionKind, bundleIdentifier: String) {
        Task { @MainActor in
            let launched = await Self.ensureRunning(bundleIdentifier: bundleIdentifier)
            guard launched else {
                statuses[kind] = .unavailable("Could not open the app")
                return
            }
            let status = await Task.detached(priority: .userInitiated) {
                Self.automationStatus(bundleIdentifier: bundleIdentifier, askUserIfNeeded: true)
            }.value
            statuses[kind] = status
        }
    }

    private static func ensureRunning(bundleIdentifier: String) async -> Bool {
        if !NSRunningApplication.runningApplications(withBundleIdentifier: bundleIdentifier).isEmpty {
            return true
        }
        guard let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleIdentifier) else {
            return false
        }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = false
        configuration.hides = true
        do {
            _ = try await NSWorkspace.shared.openApplication(at: url, configuration: configuration)
        } catch {
            return false
        }
        for _ in 0..<40 {
            if NSRunningApplication.runningApplications(withBundleIdentifier: bundleIdentifier)
                .contains(where: { $0.isFinishedLaunching }) {
                return true
            }
            try? await Task.sleep(nanoseconds: 250_000_000)
        }
        return false
    }

    nonisolated private static func automationStatus(
        bundleIdentifier: String,
        askUserIfNeeded: Bool
    ) -> PermissionStatus {
        let target = NSAppleEventDescriptor(bundleIdentifier: bundleIdentifier)
        guard let descriptor = target.aeDesc else {
            return .unavailable("Unavailable")
        }
        let result = AEDeterminePermissionToAutomateTarget(
            descriptor,
            fourCharacterCode("core"),
            fourCharacterCode("getd"),
            askUserIfNeeded
        )
        switch result {
        case noErr:
            return .granted
        case OSStatus(errAEEventNotPermitted):
            return .denied
        case OSStatus(errAEEventWouldRequireUserConsent):
            return .notRequested
        case OSStatus(procNotFound):
            return .appNotRunning
        default:
            return .unavailable("Check failed (\(result))")
        }
    }

    nonisolated private static func fourCharacterCode(_ value: String) -> UInt32 {
        value.utf8.reduce(0) { ($0 << 8) | UInt32($1) }
    }

    static func currentStatus(for kind: PermissionKind,
                              home: URL = FileManager.default.homeDirectoryForCurrentUser) -> PermissionStatus {
        switch kind {
        case .contacts:
            switch CNContactStore.authorizationStatus(for: .contacts) {
            case .authorized: return .granted
            case .notDetermined: return .notRequested
            case .denied: return .denied
            case .restricted: return .restricted
            @unknown default: return .limited("Limited access")
            }
        case .calendars, .reminders:
            switch EKEventStore.authorizationStatus(for: kind == .calendars ? .event : .reminder) {
            case .fullAccess: return .granted
            case .writeOnly: return .limited("Add-only access")
            case .notDetermined: return .notRequested
            case .denied: return .denied
            case .restricted: return .restricted
            @unknown default: return .unavailable("Unknown state")
            }
        case .mailFolder:
            return mailFolderStatus(home: home)
        case .messagesFolder:
            return messagesFolderStatus(home: home)
        case .whatsappData:
            return .appNotRunning
        case .mailAutomation, .notesAutomation, .messagesAutomation,
             .calendarAutomation, .remindersAutomation, .shortcutsAutomation, .localNetwork, .location:
            return .notRequested
        }
    }

    /// Listing the folder, not just checking its existence, exercises the access Mail search needs.
    private static func mailFolderStatus(home: URL) -> PermissionStatus {
        let path = home.appendingPathComponent("Library/Mail").path
        do {
            _ = try FileManager.default.contentsOfDirectory(atPath: path)
            return .granted
        } catch CocoaError.fileReadNoPermission {
            return .notGrantedInSettings
        } catch CocoaError.fileReadNoSuchFile {
            return .unavailable("Mail isn't set up on this Mac")
        } catch {
            return .unavailable("Check failed")
        }
    }

    /// Opens WhatsApp's chat database without reading it. EPERM means macOS withheld access to WhatsApp's data.
    nonisolated static func whatsAppDataStatus(
        home: URL = FileManager.default.homeDirectoryForCurrentUser,
        installed: Bool = WhatsAppOps.installation().installed
    ) -> PermissionStatus {
        guard installed else { return .unavailable(whatsAppNotInstalled) }
        let path = home.appendingPathComponent("Library/Group Containers/group.net.whatsapp.WhatsApp.shared/ChatStorage.sqlite").path
        let descriptor = open(path, O_RDONLY)
        if descriptor >= 0 {
            close(descriptor)
            return .granted
        }
        switch errno {
        case EPERM, EACCES:
            return .notGrantedInSettings
        case ENOENT:
            return .unavailable("Open WhatsApp for Mac and sign in")
        default:
            return .unavailable("Check failed")
        }
    }

    /// Opens the Messages database without reading it. EPERM means macOS withheld access to ~/Library/Messages.
    private static func messagesFolderStatus(home: URL) -> PermissionStatus {
        let path = home.appendingPathComponent("Library/Messages/chat.db").path
        let descriptor = open(path, O_RDONLY)
        if descriptor >= 0 {
            close(descriptor)
            return .granted
        }
        switch errno {
        case EPERM, EACCES:
            return .notGrantedInSettings
        case ENOENT:
            return .unavailable("Messages database not found")
        default:
            return .unavailable("Check failed")
        }
    }
}

/// Tracks Footbridge's Location Services authorization and asks for it.
/// Core Location reports every change, including the first state, to the delegate.
@MainActor
private final class LocationAuthorization: NSObject, CLLocationManagerDelegate {
    private let manager = CLLocationManager()
    private let onChange: (PermissionStatus) -> Void
    private var servicesEnabled = true
    private var asking = false

    init(onChange: @escaping (PermissionStatus) -> Void) {
        self.onChange = onChange
        super.init()
        manager.delegate = self
    }

    /// Whether Location Services is on for the whole Mac; that check can block, so it runs off the main thread.
    func refresh() {
        publish()
        Task {
            servicesEnabled = await Task.detached(priority: .utility) { CLLocationManager.locationServicesEnabled() }.value
            publish()
        }
    }

    func request() {
        if manager.authorizationStatus == .notDetermined {
            asking = true
            manager.requestWhenInUseAuthorization()
        }
        refresh()
    }

    nonisolated func locationManagerDidChangeAuthorization(_ manager: CLLocationManager) {
        Task { @MainActor in self.publish() }
    }

    private func publish() {
        let authorization = manager.authorizationStatus
        if authorization != .notDetermined || !servicesEnabled { asking = false }
        let status: PermissionStatus
        switch authorization {
        case _ where !servicesEnabled: status = .unavailable("Location Services is off")
        case .authorizedAlways, .authorizedWhenInUse: status = .granted
        case .notDetermined: status = asking ? .requesting : .notRequested
        case .denied: status = .denied
        case .restricted: status = .restricted
        @unknown default: status = .unavailable("Unknown state")
        }
        onChange(status)
    }
}

/// Triggers the macOS Local Network prompt by advertising and browsing for this app's own Bonjour service.
/// Discovering the service proves access; a policy-denied browser state proves denial.
private final class LocalNetworkProbe: @unchecked Sendable {
    private let queue = DispatchQueue(label: "dev.footbridge.local-network-probe")
    private let completion: (PermissionStatus) -> Void
    private var listener: NWListener?
    private var browser: NWBrowser?
    private var finished = false
    private let serviceName = "Footbridge-\(UUID().uuidString.prefix(8))"

    init(completion: @escaping (PermissionStatus) -> Void) {
        self.completion = completion
    }

    func start() {
        queue.async { [self] in
            do {
                let parameters = NWParameters.tcp
                parameters.includePeerToPeer = false
                let listener = try NWListener(using: parameters)
                listener.service = NWListener.Service(name: serviceName, type: "_footbridge._tcp")
                listener.newConnectionHandler = { $0.cancel() }
                listener.stateUpdateHandler = { [weak self] state in
                    if case .failed = state { self?.finish(.unavailable("Probe failed")) }
                }
                self.listener = listener
                listener.start(queue: queue)
            } catch {
                finish(.unavailable("Probe failed"))
                return
            }

            let browser = NWBrowser(for: .bonjour(type: "_footbridge._tcp", domain: nil), using: .tcp)
            browser.stateUpdateHandler = { [weak self] state in
                if case .waiting(let error) = state, Self.isPolicyDenied(error) {
                    self?.finish(.denied)
                }
            }
            browser.browseResultsChangedHandler = { [weak self] results, _ in
                guard let self else { return }
                let found = results.contains { result in
                    if case .service(let name, _, _, _) = result.endpoint {
                        return name == self.serviceName
                    }
                    return false
                }
                if found { self.finish(.granted) }
            }
            self.browser = browser
            browser.start(queue: queue)

            queue.asyncAfter(deadline: .now() + 60) { [weak self] in
                self?.finish(.limited("No answer yet; try again"))
            }
        }
    }

    private static func isPolicyDenied(_ error: NWError) -> Bool {
        if case .dns(let code) = error {
            return code == DNSServiceErrorType(kDNSServiceErr_PolicyDenied)
        }
        return false
    }

    private func finish(_ status: PermissionStatus) {
        guard !finished else { return }
        finished = true
        browser?.cancel()
        listener?.cancel()
        completion(status)
    }
}
