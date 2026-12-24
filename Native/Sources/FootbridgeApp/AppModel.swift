import AppKit
import Combine
import Foundation
import FootbridgeNative
import ServiceManagement

struct KeyReveal: Identifiable, Equatable {
    let id = UUID()
    let clientName: String
    let apiKey: String
    let rotated: Bool
    let stdioConfiguration: String
    let httpConfiguration: String
}

@MainActor
final class AppModel: ObservableObject {
    private(set) static weak var current: AppModel?
    static let runAtLaunchKey = "service.runAtLaunch"
    static let keepAwakeKey = "power.keepAwake"

    let permissions = PermissionCenter()
    let updates = ReleaseUpdates()
    private let keepAwake = KeepAwake()

    @Published private(set) var engineState: EngineState = .stopped
    @Published private(set) var status: EngineStatus? {
        didSet { permissions.checksWhatsAppData = status?.isEnabled(.whatsapp) ?? false }
    }
    @Published private(set) var whatsAppInstalled = WhatsAppOps.installation().installed
    @Published private(set) var clients: [ClientInfo] = []
    @Published private(set) var settings: EngineSettings?
    @Published private(set) var tools: [ToolInfo] = []
    @Published private(set) var activity: [AuditEntry] = []
    @Published private(set) var isMutating = false
    @Published private(set) var opensAtLogin = false
    @Published private(set) var keepsMacAwake: Bool
    @Published private(set) var isOnAdapterPower = true
    @Published var keyReveal: KeyReveal?
    @Published var errorMessage: String?
    @Published var settingsSelection: SettingsSection? = .permissions
    @Published var activityVisible = false
    @Published private(set) var webhooks: [WebhookSubscription] = []
    @Published private(set) var deliveries: [String: [WebhookDelivery]] = [:]
    @Published private(set) var sealError: String?
    @Published var webhookSecretReveal: WebhookSecretReveal?
    @Published var webhooksVisible = false
    @Published private(set) var oauthRequests: [OAuthRequest] = []
    @Published private(set) var oauthConnections: [OAuthConnection] = []
    @Published var consentRequest: OAuthRequest?

    let engineExecutableURL: URL
    private var engine: EngineConnection?
    private var pollTimer: Timer?
    private var activationObserver: NSObjectProtocol?

    init() {
        keepsMacAwake = UserDefaults.standard.object(forKey: Self.keepAwakeKey) as? Bool ?? true
        let helpers = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers", isDirectory: true)
        engineExecutableURL = helpers.appendingPathComponent("footbridge-engine")
        do {
            let supportDirectory = try Self.prepareSupportDirectory()
            let engine = EngineConnection(
                executableURL: engineExecutableURL,
                bridgeURL: helpers.appendingPathComponent("footbridge-native-bridge"),
                supportDirectory: supportDirectory
            )
            engine.onStateChange = { [weak self] state in
                self?.engineStateChanged(state)
            }
            engine.onEvent = { [weak self] event, data in
                self?.handleEvent(event, data: data)
            }
            self.engine = engine
        } catch {
            engineState = .failed(error.localizedDescription)
        }
        Self.current = self
        updates.start()
        refreshLoginItem()
        isOnAdapterPower = keepAwake.isOnAdapterPower
        keepAwake.onPowerSourceChange = { [weak self] onAdapter in
            self?.isOnAdapterPower = onAdapter
        }
        if UserDefaults.standard.object(forKey: Self.runAtLaunchKey) as? Bool ?? true {
            engine?.start()
        }
        updateKeepAwake()
        activationObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshWhatsAppInstallation() }
        }
        pollTimer = Timer.scheduledTimer(withTimeInterval: 5, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self, self.engineState == .running else { return }
                Task { await self.refreshLive() }
            }
        }
    }

    // MARK: - Service lifecycle

    var isRunning: Bool { engineState == .running }

    var localURL: String? {
        guard isRunning, let local = status?.local, local.running else { return nil }
        return local.url
    }

    var activeClientCount: Int { clients.filter(\.active).count }

    var connectedClientCount: Int { clients.filter { $0.active && $0.recentlyActive }.count }

    func startService() {
        UserDefaults.standard.set(true, forKey: Self.runAtLaunchKey)
        engine?.start()
    }

    func stopService() {
        UserDefaults.standard.set(false, forKey: Self.runAtLaunchKey)
        guard let engine else { return }
        Task { await engine.stop() }
    }

    func stopForTermination() {
        pollTimer?.invalidate()
        keepAwake.setWanted(false)
        engine?.stopForTermination()
    }

    private func engineStateChanged(_ state: EngineState) {
        engineState = state
        updateKeepAwake()
        if state == .running {
            Task {
                await unlockSecrets()
                await refreshAll()
            }
        } else {
            status = nil
        }
    }

    private func handleEvent(_ event: String, data: Data) {
        switch event {
        case "status":
            if let decoded = try? EngineCoding.decoder.decode(EngineStatus.self, from: data) {
                status = decoded
            }
        case "oauth.pending":
            guard let request = try? EngineCoding.decoder.decode(OAuthRequest.self, from: data) else { return }
            if !oauthRequests.contains(where: { $0.id == request.id }) {
                oauthRequests.append(request)
            }
            review(request)
        case "oauth.changed":
            Task {
                do { try await loadOAuth() } catch { report(error) }
                await refreshClients()
            }
        case "remote":
            if let decoded = try? EngineCoding.decoder.decode(RemoteStatus.self, from: data) {
                applyRemote(decoded)
            }
        case "location.request":
            guard let request = try? EngineCoding.decoder.decode(LocationRequest.self, from: data) else { return }
            Task { await answerLocation(request) }
        default:
            break
        }
    }

    /// Location Services authorizes this app, not the engine's helpers, so the app reads each fix.
    private func answerLocation(_ request: LocationRequest) async {
        var answer = LocationAnswer(id: request.id)
        do {
            answer.result = try await LocationOps.current(approximate: request.precision == "approximate")
        } catch let error as BridgeError {
            answer.error = .init(code: error.code, message: error.message)
        } catch {
            answer.error = .init(code: "internal_error", message: "The location could not be read.")
        }
        try? await engine?.call("location.result", answer)
    }

    // MARK: - Refresh

    func refreshAll() async {
        guard let engine, isRunning else { return }
        do {
            async let status = engine.call("status", as: EngineStatus.self)
            async let clients = engine.call("clients.list", as: ItemList<ClientInfo>.self)
            async let settings = engine.call("settings.get", as: EngineSettings.self)
            async let tools = engine.call("tools.list", as: ItemList<ToolInfo>.self)
            self.status = try await status
            self.clients = try await clients.items
            self.settings = try await settings
            self.tools = try await tools.items
            try await loadWebhooks()
            try await loadOAuth()
            if activityVisible {
                try await loadActivity()
            }
        } catch {
            report(error)
        }
    }

    private func refreshLive() async {
        guard let engine, isRunning else { return }
        do {
            async let status = engine.call("status", as: EngineStatus.self)
            async let clients = engine.call("clients.list", as: ItemList<ClientInfo>.self)
            let newStatus = try await status
            let newClients = try await clients.items
            if newStatus != self.status { self.status = newStatus }
            if newClients != self.clients { self.clients = newClients }
            if let oauth = newStatus.services?.oauth,
               oauth.pending != oauthRequests.count || oauth.connections != oauthConnections.count {
                try await loadOAuth()
            }
            if webhooksVisible {
                try await loadWebhooks()
            }
            if activityVisible {
                try await loadActivity()
            }
        } catch {
            // Polling failures surface through the engine state; no alert is needed.
        }
    }

    func loadActivity() async throws {
        guard let engine, isRunning else { return }
        struct Query: Encodable { var limit: Int }
        let items = try await engine.call("activity.recent", Query(limit: 200), as: ItemList<AuditEntry>.self).items
        if items != activity { activity = items }
    }

    func refreshActivity() {
        Task {
            do { try await loadActivity() } catch { report(error) }
        }
    }

    func clearActivity() {
        mutate { engine in
            try await engine.call("activity.clear")
            self.activity = []
        }
    }

    // MARK: - Integrations

    func toolCount(for integration: Integration) -> Int {
        tools.filter { $0.integration == integration.rawValue }.count
    }

    func isIntegrationEnabled(_ integration: Integration) -> Bool {
        status?.isEnabled(integration) ?? false
    }

    /// Whether the app an integration reads is on this Mac. Only WhatsApp depends on a third-party app.
    func isAvailable(_ integration: Integration) -> Bool {
        integration != .whatsapp || whatsAppInstalled
    }

    /// WhatsApp for Mac can be installed or removed at any time. If it is gone while
    /// WhatsApp is on, the integration is turned off and stays off.
    func refreshWhatsAppInstallation() {
        whatsAppInstalled = WhatsAppOps.installation().installed
        if !whatsAppInstalled, isIntegrationEnabled(.whatsapp), !isMutating {
            setIntegration(.whatsapp, enabled: false)
        }
    }

    func setIntegration(_ integration: Integration, enabled: Bool) {
        struct Params: Encodable { var integration: String; var enabled: Bool }
        struct Reply: Decodable { var integrations: [String: Bool] }
        mutate { engine in
            let reply = try await engine.call("integrations.set", Params(integration: integration.rawValue, enabled: enabled), as: Reply.self)
            self.status?.integrations = reply.integrations
        }
    }

    // MARK: - WhatsApp sending

    /// Asks the engine to check the WhatsApp send shortcut now instead of within the minute.
    func refreshWhatsAppSendShortcut() async {
        guard let engine, isRunning else { return }
        struct Params: Encodable { var refresh = true }
        _ = try? await engine.call("whatsapp.send_status", Params(), as: WhatsAppSendServiceStatus.self)
        await refreshLive()
    }

    /// Sends the fixed test message to `phone`. It can take up to two minutes while Shortcuts asks for permission.
    func sendWhatsAppTest(to phone: String) async throws -> WhatsAppSendResult {
        guard let engine, isRunning else { throw EngineError.notRunning }
        struct Params: Encodable { var phone: String }
        let result = try await engine.call("whatsapp.send_test", Params(phone: phone), as: WhatsAppSendResult.self)
        await refreshLive()
        return result
    }

    // MARK: - Clients

    func createClient(
        name: String,
        access: [Integration: IntegrationAccess],
        icloudDriveFolders: [String] = [],
        icloudDriveShare: Bool = false,
        locationPrecision: LocationPrecision = .precise
    ) {
        struct Params: Encodable {
            var name: String
            var access: [String: IntegrationAccess]
            var icloudDriveFolders: [String]
            var icloudDriveShare: Bool
            var locationPrecision: LocationPrecision
        }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let grants = Set(access.filter { $0.value != .off }.map(\.key))
        let folders = grants.contains(.icloud_drive) ? icloudDriveFolders : []
        mutate { engine in
            let issued = try await engine.call(
                "clients.create",
                Params(
                    name: trimmed,
                    access: Dictionary(uniqueKeysWithValues: access.map { ($0.key.rawValue, $0.value) }),
                    icloudDriveFolders: folders,
                    icloudDriveShare: grants.contains(.icloud_drive) && icloudDriveShare,
                    locationPrecision: grants.contains(.location) ? locationPrecision : .precise
                ),
                as: IssuedKey.self
            )
            self.upsert(issued.client)
            self.keyReveal = self.reveal(issued, rotated: false)
        }
    }

    func rename(_ client: ClientInfo, to name: String) {
        struct Params: Encodable { var id: String; var name: String }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed != client.name else { return }
        mutate { engine in
            self.upsert(try await engine.call("clients.rename", Params(id: client.id, name: trimmed), as: ClientInfo.self))
        }
    }

    func rotateKey(for client: ClientInfo) {
        mutate { engine in
            let issued = try await engine.call("clients.rotate", ClientID(id: client.id), as: IssuedKey.self)
            self.upsert(issued.client)
            self.keyReveal = self.reveal(issued, rotated: true)
        }
    }

    func revoke(_ client: ClientInfo) {
        mutate { engine in
            self.upsert(try await engine.call("clients.revoke", ClientID(id: client.id), as: ClientInfo.self))
        }
    }

    func delete(_ client: ClientInfo) {
        mutate { engine in
            try await engine.call("clients.delete", ClientID(id: client.id))
            self.clients.removeAll { $0.id == client.id }
        }
    }

    func setAccess(_ integration: Integration, access: IntegrationAccess, for client: ClientInfo) {
        struct Params: Encodable { var id: String; var integration: String; var access: IntegrationAccess }
        mutate { engine in
            self.upsert(try await engine.call(
                "clients.access",
                Params(id: client.id, integration: integration.rawValue, access: access),
                as: ClientInfo.self
            ))
        }
    }

    func setPreferences(for client: ClientInfo, interactiveUI: InteractiveUIPreference, lowContext: Bool) {
        struct Params: Encodable { var id: String; var interactiveUi: InteractiveUIPreference; var lowContext: Bool }
        mutate { engine in
            self.upsert(try await engine.call(
                "clients.preferences",
                Params(id: client.id, interactiveUi: interactiveUI, lowContext: lowContext),
                as: ClientInfo.self
            ))
        }
    }

    func dismissKeyReveal() {
        keyReveal = nil
    }

    func copy(_ text: String) {
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        if !pasteboard.setString(text, forType: .string) {
            errorMessage = "Footbridge could not copy to the clipboard."
        }
    }

    private struct ClientID: Encodable { var id: String }

    private func upsert(_ client: ClientInfo) {
        if let index = clients.firstIndex(where: { $0.id == client.id }) {
            clients[index] = client
        } else {
            clients.append(client)
        }
    }

    private func reveal(_ issued: IssuedKey, rotated: Bool) -> KeyReveal {
        KeyReveal(
            clientName: issued.client.name,
            apiKey: issued.apiKey,
            rotated: rotated,
            stdioConfiguration: stdioConfiguration(apiKey: issued.apiKey),
            httpConfiguration: httpConfiguration(apiKey: issued.apiKey)
        )
    }

    func stdioConfiguration(apiKey: String) -> String {
        Self.json([
            "mcpServers": [
                "footbridge": [
                    "command": engineExecutableURL.path,
                    "args": ["stdio"],
                    "env": ["FOOTBRIDGE_API_KEY": apiKey],
                ] as [String: Any],
            ],
        ])
    }

    func httpConfiguration(apiKey: String) -> String {
        let port = settings?.localPort ?? 39281
        return Self.json([
            "mcpServers": [
                "footbridge": [
                    "type": "http",
                    "url": status?.local.url ?? "http://127.0.0.1:\(port)/mcp",
                    "headers": ["Authorization": "Bearer \(apiKey)"],
                ] as [String: Any],
            ],
        ])
    }

    private static func json(_ object: [String: Any]) -> String {
        guard let data = try? JSONSerialization.data(
            withJSONObject: object,
            options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        ) else {
            return "{}"
        }
        return String(decoding: data, as: UTF8.self)
    }

    // MARK: - OAuth

    var allowsNewConnections: Bool { status?.services?.oauth?.allowNew ?? true }

    func loadOAuth() async throws {
        guard let engine, isRunning else { return }
        struct Pending: Decodable { var requests: [OAuthRequest] }
        struct Connections: Decodable { var connections: [OAuthConnection] }
        async let pending = engine.call("oauth.pending", as: Pending.self)
        async let connections = engine.call("oauth.connections", as: Connections.self)
        let requests = try await pending.requests
        let approved = try await connections.connections
        if requests != oauthRequests { oauthRequests = requests }
        if approved != oauthConnections { oauthConnections = approved }
        if let shown = consentRequest, !requests.contains(where: { $0.id == shown.id }) {
            consentRequest = nil
        }
    }

    private func refreshClients() async {
        guard let engine, isRunning else { return }
        if let items = try? await engine.call("clients.list", as: ItemList<ClientInfo>.self).items, items != clients {
            clients = items
        }
    }

    /// Brings Settings forward with the request's approval sheet.
    func review(_ request: OAuthRequest) {
        SettingsWindowController.shared.show(model: self, section: .clients)
        if consentRequest == nil {
            consentRequest = request
        }
    }

    enum ConsentTarget {
        case newClient(name: String, access: [Integration: IntegrationAccess])
        case existingClient(id: String)
    }

    func approve(_ request: OAuthRequest, as target: ConsentTarget, completion: @escaping (Bool) -> Void) {
        struct NewParams: Encodable { var requestId: String; var name: String; var access: [String: IntegrationAccess] }
        struct LinkParams: Encodable { var requestId: String; var clientId: String }
        mutateReporting(completion) { engine in
            switch target {
            case .newClient(let name, let access):
                try await engine.call("oauth.approve", NewParams(
                    requestId: request.id,
                    name: name.trimmingCharacters(in: .whitespacesAndNewlines),
                    access: Dictionary(uniqueKeysWithValues: access.map { ($0.key.rawValue, $0.value) })
                ))
            case .existingClient(let id):
                try await engine.call("oauth.approve", LinkParams(requestId: request.id, clientId: id))
            }
            self.finishDecision(on: request)
            await self.refreshClients()
        }
    }

    func deny(_ request: OAuthRequest) {
        struct Params: Encodable { var requestId: String }
        mutate { engine in
            try await engine.call("oauth.deny", Params(requestId: request.id))
            self.finishDecision(on: request)
        }
    }

    private func finishDecision(on request: OAuthRequest) {
        oauthRequests.removeAll { $0.id == request.id }
        if consentRequest?.id == request.id {
            consentRequest = nil
        }
        if let next = oauthRequests.first {
            consentRequest = next
        }
    }

    func disconnect(_ connection: OAuthConnection) {
        struct Params: Encodable { var connectionId: String }
        mutate { engine in
            try await engine.call("oauth.disconnect", Params(connectionId: connection.id))
            self.oauthConnections.removeAll { $0.id == connection.id }
        }
    }

    func setAllowsNewConnections(_ allow: Bool) {
        struct Params: Encodable { var allowNew: Bool }
        struct Reply: Decodable { var allowNew: Bool }
        mutate { engine in
            let reply = try await engine.call("oauth.settings.set", Params(allowNew: allow), as: Reply.self)
            self.status?.services?.oauth?.allowNew = reply.allowNew
            if !reply.allowNew {
                self.consentRequest = nil
            }
            try await self.loadOAuth()
        }
    }

    // MARK: - Secrets

    /// Hands the Keychain-held storage key to the engine so it can open webhook secrets. Runs on
    /// every engine start, including automatic restarts.
    private func unlockSecrets() async {
        guard let engine, isRunning else { return }
        let key: Data
        do {
            key = try await Task.detached(priority: .userInitiated) { try SealKeyStore.loadOrCreate() }.value
        } catch {
            sealError = error.localizedDescription
            return
        }
        struct Params: Encodable { var key: String }
        do {
            try await engine.call("secrets.unlock", Params(key: key.base64EncodedString()))
            sealError = nil
        } catch let error as EngineError where error == .stopped || error == .notRunning {
            return
        } catch {
            sealError = "Footbridge could not unlock its stored secrets: \(Self.sentence(error.localizedDescription))"
        }
    }

    func retryUnlock() {
        Task {
            await unlockSecrets()
            await refreshAll()
        }
    }

    // MARK: - Webhooks

    var webhookStatus: WebhookServiceStatus? { status?.services?.webhooks }

    /// Active clients that may own a subscription for the given source.
    func webhookEligibleClients(for source: WebhookSource) -> [ClientInfo] {
        clients.filter { $0.active && $0.isGranted(source.integration) }
    }

    /// Sources new subscriptions can use: WhatsApp only while WhatsApp for Mac is installed.
    var webhookCreatableSources: [WebhookSource] {
        WebhookSource.allCases.filter { isAvailable($0.integration) }
    }

    /// Sources shown in Settings. A source whose app was removed stays visible while it has subscriptions.
    var webhookSources: [WebhookSource] {
        WebhookSource.allCases.filter { source in
            isAvailable(source.integration) || webhooks.contains { $0.integration == source }
        }
    }

    func client(withID id: String) -> ClientInfo? {
        clients.first { $0.id == id }
    }

    func loadWebhooks() async throws {
        guard let engine, isRunning else { return }
        let list = try await engine.call("webhooks.list", as: WebhookList.self)
        if list.items != webhooks { webhooks = list.items }
    }

    func loadDeliveries(for subscription: WebhookSubscription, state: String = "") async throws {
        guard let engine, isRunning else { return }
        struct Query: Encodable { var subscriptionId: String; var state: String; var limit: Int }
        let items = try await engine.call(
            "webhooks.deliveries",
            Query(subscriptionId: subscription.id, state: state, limit: 100),
            as: ItemList<WebhookDelivery>.self
        ).items
        if deliveries[subscription.id] != items { deliveries[subscription.id] = items }
    }

    func refreshDeliveries(for subscription: WebhookSubscription, state: String = "") {
        Task {
            do { try await loadDeliveries(for: subscription, state: state) } catch { report(error) }
        }
    }

    /// Accounts, mailboxes or chats that a filter for `source` can select.
    func webhookFilterOptions(for source: WebhookSource) async throws -> WebhookFilterOptions {
        guard let engine, isRunning else { throw EngineError.notRunning }
        struct Params: Encodable { var integration: String }
        return try await engine.call("webhooks.filter_options", Params(integration: source.rawValue), as: WebhookFilterOptions.self)
    }

    struct WebhookDraft: Encodable {
        var clientId: String
        var integration: String
        var name: String
        var url: String
        var includeBody: Bool
        var filter: WebhookFilter
        var approvePrivateDestination: Bool
    }

    private struct WebhookIssued: Decodable {
        var subscription: WebhookSubscription
        var secret: String
        var warnings: [String]?
    }

    private struct WebhookUpdated: Decodable {
        var subscription: WebhookSubscription
        var warnings: [String]?
    }

    private struct WebhookRotated: Decodable {
        var subscription: WebhookSubscription
        var secret: String
        var previousValidUntil: Date?
    }

    private struct WebhookID: Encodable { var id: String }

    /// Creates a subscription; `completion` receives its ID once the engine accepted it, or nil.
    func createWebhook(_ draft: WebhookDraft, completion: @escaping (String?) -> Void) {
        var createdID: String?
        mutateReporting({ completion($0 ? createdID : nil) }) { engine in
            let issued = try await engine.call("webhooks.create", draft, as: WebhookIssued.self)
            createdID = issued.subscription.id
            self.upsert(issued.subscription)
            self.webhookSecretReveal = WebhookSecretReveal(
                subscriptionName: issued.subscription.name,
                secret: issued.secret,
                previousValidUntil: nil,
                warnings: issued.warnings ?? []
            )
        }
    }

    struct WebhookChanges: Encodable {
        var id: String
        var name: String?
        var enabled: Bool?
        var includeBody: Bool?
        var filter: WebhookFilter?
        var url: String?
        var approvePrivateDestination: Bool?
    }

    func updateWebhook(_ changes: WebhookChanges, completion: @escaping (Bool) -> Void = { _ in }) {
        mutateReporting(completion) { engine in
            let updated = try await engine.call("webhooks.update", changes, as: WebhookUpdated.self)
            self.upsert(updated.subscription)
            if let warnings = updated.warnings, !warnings.isEmpty {
                self.errorMessage = warnings.map(Self.sentence).joined(separator: "\n")
            }
        }
    }

    func rotateSecret(for subscription: WebhookSubscription) {
        mutate { engine in
            let rotated = try await engine.call("webhooks.rotate_secret", WebhookID(id: subscription.id), as: WebhookRotated.self)
            self.upsert(rotated.subscription)
            self.webhookSecretReveal = WebhookSecretReveal(
                subscriptionName: rotated.subscription.name,
                secret: rotated.secret,
                previousValidUntil: rotated.previousValidUntil,
                warnings: []
            )
        }
    }

    func deleteWebhook(_ subscription: WebhookSubscription) {
        mutate { engine in
            try await engine.call("webhooks.delete", WebhookID(id: subscription.id))
            self.webhooks.removeAll { $0.id == subscription.id }
            self.deliveries[subscription.id] = nil
        }
    }

    func sendTest(to subscription: WebhookSubscription) {
        struct Reply: Decodable { var delivery: WebhookDelivery }
        mutate { engine in
            _ = try await engine.call("webhooks.test", WebhookID(id: subscription.id), as: Reply.self)
            try await self.loadDeliveries(for: subscription)
        }
    }

    func replay(_ delivery: WebhookDelivery, of subscription: WebhookSubscription) {
        struct Params: Encodable { var deliveryId: String }
        struct Reply: Decodable { var delivery: WebhookDelivery }
        mutate { engine in
            _ = try await engine.call("webhooks.replay", Params(deliveryId: delivery.id), as: Reply.self)
            try await self.loadDeliveries(for: subscription)
        }
    }

    func dismissWebhookSecret() {
        webhookSecretReveal = nil
    }

    private func upsert(_ subscription: WebhookSubscription) {
        if let index = webhooks.firstIndex(where: { $0.id == subscription.id }) {
            webhooks[index] = subscription
        } else {
            webhooks.append(subscription)
        }
    }

    // MARK: - Settings

    func setInteractiveDefault(_ enabled: Bool) {
        struct Params: Encodable { var interactiveUiDefault: Bool }
        updateSettings(Params(interactiveUiDefault: enabled))
    }

    /// Sets the language WhatsApp voice messages are transcribed in; empty means the Mac's language.
    func setWhatsAppVoiceLanguage(_ language: String) {
        struct Params: Encodable { var whatsappVoiceLanguage: String }
        updateSettings(Params(whatsappVoiceLanguage: language))
    }

    func setLocalPort(_ port: Int) {
        struct Params: Encodable { var localPort: Int }
        updateSettings(Params(localPort: port))
    }

    func setNetwork(_ network: NetworkSettings) {
        struct Params: Encodable { var network: NetworkSettings }
        updateSettings(Params(network: network))
    }

    func addAttachmentFolder(_ url: URL) {
        guard var folders = settings?.attachmentFolders else { return }
        let path = url.standardizedFileURL.path
        guard !folders.contains(path) else { return }
        folders.append(path)
        setAttachmentFolders(folders)
    }

    func removeAttachmentFolder(_ path: String) {
        guard var folders = settings?.attachmentFolders else { return }
        folders.removeAll { $0 == path }
        setAttachmentFolders(folders)
    }

    private func setAttachmentFolders(_ folders: [String]) {
        struct Params: Encodable { var attachmentFolders: [String] }
        updateSettings(Params(attachmentFolders: folders))
    }

    /// Returns the path to store for an iCloud Drive folder, or reports why it can't be used.
    func iCloudDriveFolderPath(_ url: URL) -> String? {
        guard ICloudDriveOps.isICloudDriveFolder(url) else {
            errorMessage = "Choose iCloud Drive or a folder inside it."
            return nil
        }
        return url.resolvingSymlinksInPath().standardizedFileURL.path
    }

    func addICloudDriveFolder(_ url: URL, for client: ClientInfo) {
        var folders = client.icloudDriveFolders ?? []
        guard let path = iCloudDriveFolderPath(url), !folders.contains(path), folders.count < 32 else { return }
        folders.append(path)
        setICloudDriveFolders(folders, for: client)
    }

    func removeICloudDriveFolder(_ path: String, for client: ClientInfo) {
        var folders = client.icloudDriveFolders ?? []
        folders.removeAll { $0 == path }
        setICloudDriveFolders(folders, for: client)
    }

    func setICloudDriveShare(_ enabled: Bool, for client: ClientInfo) {
        struct Params: Encodable { var id: String; var enabled: Bool }
        mutate { engine in
            self.upsert(try await engine.call(
                "clients.icloud_drive_share",
                Params(id: client.id, enabled: enabled),
                as: ClientInfo.self
            ))
        }
    }

    func setLocationPrecision(_ precision: LocationPrecision, for client: ClientInfo) {
        struct Params: Encodable { var id: String; var precision: LocationPrecision }
        mutate { engine in
            self.upsert(try await engine.call(
                "clients.location_precision",
                Params(id: client.id, precision: precision),
                as: ClientInfo.self
            ))
        }
    }

    private func setICloudDriveFolders(_ folders: [String], for client: ClientInfo) {
        struct Params: Encodable { var id: String; var folders: [String] }
        mutate { engine in
            self.upsert(try await engine.call(
                "clients.icloud_drive_folders",
                Params(id: client.id, folders: folders),
                as: ClientInfo.self
            ))
        }
    }

    private func updateSettings(_ params: some Encodable) {
        mutate { engine in
            self.settings = try await engine.call("settings.update", params, as: EngineSettings.self)
            self.status = try await engine.call("status", as: EngineStatus.self)
        }
    }

    // MARK: - Remote access

    var remote: RemoteStatus? { status?.services?.remote }

    func setRemote(enabled: Bool? = nil, autoStart: Bool? = nil, hostname: String? = nil) {
        struct Params: Encodable {
            var enabled: Bool?
            var autoStart: Bool?
            var hostname: String?
        }
        mutate { engine in
            let updated = try await engine.call("remote.set", Params(enabled: enabled, autoStart: autoStart, hostname: hostname), as: RemoteStatus.self)
            self.applyRemote(updated)
            self.settings = try await engine.call("settings.get", as: EngineSettings.self)
        }
    }

    /// Turns remote access off, signs this Mac out of the provider, and deletes its stored identity.
    func forgetRemote() {
        struct Params: Encodable { var confirm = true }
        mutate { engine in
            let result = try await engine.call("remote.forget", Params(), as: RemoteForgetResult.self)
            self.settings = try await engine.call("settings.get", as: EngineSettings.self)
            self.status = try await engine.call("status", as: EngineStatus.self)
            if result.wasSignedIn, !result.loggedOut {
                self.errorMessage = "Footbridge deleted this Mac's remote access identity but could not sign it out of Tailscale. Remove the device in the Tailscale admin console."
            }
        }
    }

    func openRemoteSignIn() {
        guard let text = remote?.authUrl, let url = URL(string: text), url.scheme == "https" else { return }
        NSWorkspace.shared.open(url)
    }

    private func applyRemote(_ remote: RemoteStatus) {
        guard var current = status else { return }
        var services = current.services ?? EngineServices()
        services.remote = remote
        current.services = services
        status = current
    }

    // MARK: - Login item

    func setOpensAtLogin(_ enabled: Bool) {
        do {
            if enabled {
                try SMAppService.mainApp.register()
            } else {
                try SMAppService.mainApp.unregister()
            }
        } catch {
            errorMessage = "macOS did not change the login item: \(error.localizedDescription)"
        }
        refreshLoginItem()
    }

    var loginItemNeedsApproval: Bool {
        SMAppService.mainApp.status == .requiresApproval
    }

    func refreshLoginItem() {
        let status = SMAppService.mainApp.status
        opensAtLogin = status == .enabled || status == .requiresApproval
    }

    func openLoginItemsSettings() {
        SMAppService.openSystemSettingsLoginItems()
    }

    // MARK: - Keep awake

    func setKeepsMacAwake(_ enabled: Bool) {
        UserDefaults.standard.set(enabled, forKey: Self.keepAwakeKey)
        keepsMacAwake = enabled
        updateKeepAwake()
    }

    /// Holds while the service is on, including while the engine restarts after a crash.
    private func updateKeepAwake() {
        keepAwake.setWanted(keepsMacAwake && engine?.wantsToRun == true)
    }

    // MARK: - Helpers

    private func mutate(_ work: @escaping (EngineConnection) async throws -> Void) {
        guard let engine, isRunning else {
            errorMessage = EngineError.notRunning.message
            return
        }
        isMutating = true
        Task {
            defer { isMutating = false }
            do {
                try await work(engine)
            } catch {
                report(error)
            }
        }
    }

    private func mutateReporting(_ completion: @escaping (Bool) -> Void, _ work: @escaping (EngineConnection) async throws -> Void) {
        guard let engine, isRunning else {
            errorMessage = EngineError.notRunning.message
            completion(false)
            return
        }
        isMutating = true
        Task {
            defer { isMutating = false }
            do {
                try await work(engine)
                completion(true)
            } catch {
                report(error)
                completion(false)
            }
        }
    }

    private func report(_ error: Error) {
        if let engineError = error as? EngineError, engineError == .stopped || engineError == .notRunning {
            return
        }
        errorMessage = Self.sentence(error.localizedDescription)
    }

    /// Engine messages are lowercase fragments; the UI shows them as sentences.
    nonisolated static func sentence(_ text: String) -> String {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let first = trimmed.first else { return trimmed }
        var result = first.uppercased() + trimmed.dropFirst()
        if let last = result.last, !".!?".contains(last) { result += "." }
        return result
    }

    private static func prepareSupportDirectory() throws -> URL {
        guard let applicationSupport = FileManager.default.urls(
            for: .applicationSupportDirectory,
            in: .userDomainMask
        ).first else {
            throw SupportDirectoryError.unavailable
        }
        let directory = applicationSupport.appendingPathComponent("Footbridge", isDirectory: true)
        do {
            try FileManager.default.createDirectory(
                at: directory,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
            let attributes = try FileManager.default.attributesOfItem(atPath: directory.path)
            let permissions = (attributes[.posixPermissions] as? NSNumber)?.intValue
            guard let permissions, permissions & 0o077 == 0 else {
                throw SupportDirectoryError.notPrivate
            }
        } catch let error as SupportDirectoryError {
            throw error
        } catch {
            throw SupportDirectoryError.unavailable
        }
        return directory
    }
}

private enum SupportDirectoryError: LocalizedError {
    case unavailable
    case notPrivate

    var errorDescription: String? {
        switch self {
        case .unavailable:
            "Footbridge could not create its private application-support folder."
        case .notPrivate:
            "Footbridge's application-support folder is readable by other users. Restrict its permissions, then restart Footbridge."
        }
    }
}

private struct LocationRequest: Decodable {
    let id: String
    let precision: String
}

private struct LocationAnswer: Encodable {
    struct Failure: Encodable {
        let code: String
        let message: String
    }

    let id: String
    var result: LocationFix?
    var error: Failure?
}
