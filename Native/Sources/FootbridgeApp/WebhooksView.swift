import AppKit
import SwiftUI

private enum WebhookRoute: Hashable {
    case subscription(String)
    case create
}

struct WebhooksSettings: View {
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter
    @State private var path: [WebhookRoute] = []

    var body: some View {
        NavigationStack(path: $path) {
            Form {
                if let sealError = model.sealError {
                    Section {
                        VStack(alignment: .leading, spacing: 8) {
                            Label("Webhooks are paused", systemImage: "lock.trianglebadge.exclamationmark")
                                .fontWeight(.medium)
                                .foregroundStyle(Palette.oxideOrange)
                            Text(sealError)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            Text("Deliveries wait without using up retries until the secrets are unlocked.")
                                .font(.callout)
                                .foregroundStyle(.secondary)
                            Button("Try Again") { model.retryUnlock() }
                        }
                        .padding(.vertical, 4)
                    }
                } else if model.webhookStatus?.locked == true {
                    Section {
                        Label("Unlocking stored secrets…", systemImage: "lock")
                            .foregroundStyle(.secondary)
                    }
                }

                Section {
                    if model.webhooks.isEmpty {
                        VStack(alignment: .leading, spacing: 6) {
                            Text("No subscriptions yet")
                                .fontWeight(.medium)
                            Text(emptyText)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .padding(.vertical, 4)
                    }
                    ForEach(sortedSubscriptions) { subscription in
                        NavigationLink(value: WebhookRoute.subscription(subscription.id)) {
                            SubscriptionRow(subscription: subscription, model: model)
                        }
                    }
                } header: {
                    HStack {
                        Text("Subscriptions")
                        Spacer()
                        Button("New Subscription…") { path.append(.create) }
                            .disabled(!canCreate || model.isMutating)
                            .help(canCreate ? "Send new mail or messages to your own HTTPS service" : "First allow a client to use Mail or Messages")
                    }
                } footer: {
                    if !canCreate {
                        Text("A subscription belongs to a client that is allowed to use Mail or Messages. Allow one in Clients first.")
                    } else {
                        Text("Each delivery is a signed JSON POST. Receivers can verify it with the subscription's secret.")
                    }
                }

                DetectionSection(model: model, permissions: permissions)

                if let status = model.webhookStatus {
                    Section {
                        LabeledContent("Waiting", value: status.pending.formatted())
                        LabeledContent("Sending now", value: status.inFlight.formatted())
                        LabeledContent("Failed, last 14 days", value: status.failed.formatted())
                        if status.backpressure {
                            Label("Detection is paused because 100,000 deliveries are waiting. It resumes as receivers catch up.", systemImage: "exclamationmark.triangle")
                                .foregroundStyle(Palette.oxideOrange)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    } header: {
                        Text("Delivery queue")
                    } footer: {
                        Text("Events and delivery records are kept for 14 days. Message text is read when a delivery is sent and is not stored in the queue.")
                    }
                }
            }
            .formStyle(.grouped)
            .navigationTitle("Webhooks")
            .navigationDestination(for: WebhookRoute.self) { route in
                Group {
                    switch route {
                    case .create:
                        NewSubscriptionForm(model: model) { id in
                            path = [.subscription(id)]
                        }
                    case .subscription(let id):
                        if let subscription = model.webhooks.first(where: { $0.id == id }) {
                            SubscriptionDetail(subscription: subscription, model: model) {
                                path.removeAll()
                            }
                        } else {
                            Text("This subscription was deleted.")
                                .foregroundStyle(.secondary)
                                .frame(maxWidth: .infinity, maxHeight: .infinity)
                        }
                    }
                }
                .backBar("Webhooks") { path.removeAll() }
            }
        }
        .onAppear {
            model.webhooksVisible = true
            permissions.refreshAll()
            Task { try? await model.loadWebhooks() }
        }
        .onDisappear { model.webhooksVisible = false }
    }

    private var canCreate: Bool {
        model.webhookCreatableSources.contains { !model.webhookEligibleClients(for: $0).isEmpty }
    }

    private var emptyText: String {
        let news = model.whatsAppInstalled ? "new mail, a new SMS or iMessage, or a new WhatsApp message" : "new mail or a new SMS or iMessage"
        return "Footbridge can tell your own service when \(news) arrives on this Mac. Existing mail and messages are not sent."
    }

    private var sortedSubscriptions: [WebhookSubscription] {
        model.webhooks.sorted { lhs, rhs in
            if lhs.enabled != rhs.enabled { return lhs.enabled }
            return lhs.name.localizedStandardCompare(rhs.name) == .orderedAscending
        }
    }
}

private struct SubscriptionRow: View {
    let subscription: WebhookSubscription
    @ObservedObject var model: AppModel

    var body: some View {
        HStack(spacing: 12) {
            StateDot(color: dotColor)
            IntegrationIcon(integration: subscription.integration.integration, size: 16)
                .frame(width: 20)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 3) {
                Text(subscription.name)
                    .fontWeight(.medium)
                    .foregroundStyle(subscription.enabled ? .primary : .secondary)
                Text(detail)
                    .font(.callout)
                    .foregroundStyle(problem == nil ? .secondary : Palette.oxideOrange)
                    .lineLimit(1)
            }
            Spacer(minLength: 12)
            if subscription.count("failed") > 0 {
                Text("\(subscription.count("failed")) failed")
                    .font(.callout)
                    .foregroundStyle(Palette.oxideOrange)
            }
        }
        .padding(.vertical, 2)
        .accessibilityElement(children: .combine)
    }

    private var problem: String? {
        if let reason = subscription.authorizationError {
            return WebhookText.authorization(reason, source: subscription.integration)
        }
        if subscription.url == nil, model.webhookStatus?.locked == false {
            return "Destination unavailable"
        }
        return nil
    }

    private var dotColor: Color {
        if !subscription.enabled { return .secondary }
        if problem != nil { return Palette.oxideOrange }
        if subscription.count("pending") > 0 { return Palette.chromeYellow }
        return Palette.grassGreen
    }

    private var detail: String {
        if let problem { return problem }
        let client = model.client(withID: subscription.clientId)?.name ?? "Unknown client"
        let state = subscription.enabled ? subscription.integration.title : "Off"
        return "\(state) · \(client) · \(WebhookText.host(subscription.url))"
    }
}

// MARK: - Detection

private struct DetectionSection: View {
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter

    var body: some View {
        Section {
            ForEach(model.webhookSources) { source in
                DetectionRow(source: source, status: model.webhookStatus?.source(source))
            }
            if let missing = model.webhookStatus?.missingAccess(permissions.statuses), let first = missing.first {
                HStack(alignment: .firstTextBaseline) {
                    Text(Self.accessText(missing))
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("Open System Settings…") { permissions.request(first.accessPermission) }
                }
            }
        } header: {
            Text("Detection")
        } footer: {
            Text("Footbridge checks the \(databases) databases read-only every few seconds while you are logged in and it is open. Messages need Text Message Forwarding on your iPhone for SMS. Nothing is detected while the Mac is asleep; messages are caught up after it wakes.")
        }
    }

    private var databases: String {
        ListFormatter.localizedString(byJoining: model.webhookSources.map(\.title))
    }

    static func accessText(_ missing: [WebhookSource]) -> String {
        let folders = missing.filter { $0 != .whatsapp }
        var parts: [String] = []
        if !folders.isEmpty {
            let names = ListFormatter.localizedString(byJoining: folders.map { $0.accessPermission.title })
            parts.append("Detection needs access to: \(names). On macOS 27.3 or later, grant folder access. On earlier versions, use Full Disk Access.")
        }
        if missing.contains(.whatsapp) {
            parts.append("WhatsApp detection needs access to WhatsApp's data. Allow Footbridge when macOS asks, or turn on Full Disk Access.")
        }
        return parts.joined(separator: " ")
    }
}

private struct DetectionRow: View {
    let source: WebhookSource
    let status: WebhookSourceStatus?

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 10) {
                StateDot(color: dotColor)
                IntegrationIcon(integration: source.integration, size: 16)
                    .frame(width: 20)
                    .foregroundStyle(.secondary)
                Text(source.title)
                    .fontWeight(.medium)
                Spacer()
                Text(summary)
                    .foregroundStyle(.secondary)
            }
            if let status {
                if let code = status.lastError {
                    Text(WebhookText.sourceError(code, source: source) + checkedAt(status.lastErrorAt))
                        .font(.callout)
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let warning = status.warning {
                    Text(WebhookText.warning(warning))
                        .font(.callout)
                        .foregroundStyle(Palette.chromeYellow)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if status.captured > 0 || !status.skipped.isEmpty {
                    Text(counts(status))
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                ForEach(status.gaps, id: \.self) { gap in
                    Text("Gap \(gap.at.formatted(date: .abbreviated, time: .shortened)): \(WebhookText.gap(gap.reason, source: source))")
                        .font(.callout)
                        .foregroundStyle(Palette.chromeYellow)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .padding(.vertical, 2)
        .accessibilityElement(children: .combine)
    }

    private var dotColor: Color {
        guard let status, status.active else { return .secondary }
        if status.lastError != nil { return Palette.oxideOrange }
        return status.baselined ? Palette.grassGreen : Palette.chromeYellow
    }

    private var summary: String {
        guard let status, status.active else { return "Idle, no subscriptions" }
        if !status.baselined { return "Starting" }
        if let last = status.lastSuccessAt { return "Checked \(WebhookText.relative(last))" }
        return "Waiting for first check"
    }

    private func checkedAt(_ date: Date?) -> String {
        guard let date else { return "" }
        return " (\(WebhookText.relative(date)))"
    }

    private func counts(_ status: WebhookSourceStatus) -> String {
        var parts = ["\(status.captured.formatted()) captured since Footbridge started"]
        for (key, count) in status.skipped.sorted(by: { $0.key < $1.key }) where count > 0 {
            parts.append("\(count.formatted()) skipped: \(WebhookText.skip(key))")
        }
        return parts.joined(separator: " · ")
    }
}

// MARK: - Detail

private struct SubscriptionDetail: View {
    let subscription: WebhookSubscription
    @ObservedObject var model: AppModel
    let onDeleted: () -> Void

    @State private var name = ""
    @State private var url = ""
    @State private var approvePrivate = false
    @State private var filter = WebhookFilter()
    @State private var stateFilter = ""
    @State private var confirmation: Confirmation?

    private enum Confirmation: Identifiable {
        case rotate, delete
        var id: Self { self }
    }

    var body: some View {
        Form {
            Section("Subscription") {
                TextField("Name", text: $name)
                    .onSubmit(commitName)
                Toggle("Enabled", isOn: Binding(
                    get: { subscription.enabled },
                    set: { model.updateWebhook(.init(id: subscription.id, enabled: $0)) }
                ))
                .toggleStyle(.switch)
                LabeledContent("Client", value: model.client(withID: subscription.clientId)?.name ?? "Unknown client")
                LabeledContent("Integration") {
                    Label {
                        Text(subscription.integration.title)
                    } icon: {
                        IntegrationIcon(integration: subscription.integration.integration)
                    }
                }
                if let reason = subscription.authorizationError {
                    Label(WebhookText.authorization(reason, source: subscription.integration) + " Queued deliveries were cancelled.", systemImage: "exclamationmark.triangle")
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .disabled(model.isMutating)

            Section {
                if subscription.url == nil, model.webhookStatus?.locked != true {
                    Text("Destination unavailable. The key that protects it is missing from the Keychain, so this subscription cannot deliver. Delete it and create it again.")
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    TextField("URL", text: $url, prompt: Text("https://example.com/hooks/footbridge"))
                        .font(.system(.body, design: .monospaced))
                        .disableAutocorrection(true)
                        .onSubmit(commitDestination)
                    Toggle("Allow private-network destination", isOn: $approvePrivate)
                        .toggleStyle(.switch)
                    HStack {
                        Spacer()
                        Button("Save Destination", action: commitDestination)
                            .disabled(!destinationChanged || url.isEmpty)
                    }
                }
            } header: {
                Text("Destination")
            } footer: {
                Text("HTTPS is required unless you allow a private-network destination. Approval covers this exact host and port; link-local and other unsafe addresses are always blocked. Redirects are not followed.")
            }
            .disabled(model.isMutating || model.webhookStatus?.locked == true)

            Section {
                Toggle("Include message text", isOn: Binding(
                    get: { subscription.includeBody },
                    set: { model.updateWebhook(.init(id: subscription.id, includeBody: $0)) }
                ))
                .toggleStyle(.switch)
            } header: {
                Text("Payload")
            } footer: {
                Text(WebhookText.payloadFooter(subscription.integration))
            }
            .disabled(model.isMutating)

            FilterEditor(source: subscription.integration, filter: $filter, model: model)
            Section {
                HStack {
                    Text(filter == subscription.filter ? "No unsaved filter changes." : "Queued deliveries that no longer match are cancelled when you save.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                    Spacer()
                    Button("Revert") { filter = subscription.filter }
                        .disabled(filter == subscription.filter)
                    Button("Save Filters") {
                        model.updateWebhook(.init(id: subscription.id, filter: normalized(filter)))
                    }
                    .disabled(filter == subscription.filter || model.isMutating)
                }
            }

            DeliveriesSection(subscription: subscription, model: model, stateFilter: $stateFilter)

            Section {
                HStack {
                    Button("Send Test") { model.sendTest(to: subscription) }
                        .help("Deliver a webhook.test event without reading Mail or Messages")
                        .disabled(!subscription.enabled || subscription.authorizationError != nil)
                    Button("Rotate Secret…") { confirmation = .rotate }
                    Spacer()
                    Button("Delete Subscription…", role: .destructive) { confirmation = .delete }
                }
                .disabled(model.isMutating || model.webhookStatus?.locked == true && confirmation == nil)
                LabeledContent("Signing key ID") {
                    Text(subscription.keyId)
                        .font(.system(.callout, design: .monospaced))
                        .textSelection(.enabled)
                }
                if let until = subscription.previousKeyValidUntil {
                    LabeledContent("Previous secret", value: "Also signs until \(until.formatted(date: .abbreviated, time: .shortened))")
                }
            } header: {
                Text("Secret")
            } footer: {
                Text("The secret is shown once, when the subscription is created or its secret is rotated. Footbridge keeps it encrypted with a key in your Keychain.")
            }
        }
        .formStyle(.grouped)
        .navigationTitle(subscription.name)
        .onAppear(perform: load)
        .onChange(of: subscription) { old, new in
            if name == old.name { name = new.name }
            if url == (old.url ?? "") { url = new.url ?? "" }
            if approvePrivate == old.privateDestinationApproved { approvePrivate = new.privateDestinationApproved }
            if filter == old.filter { filter = new.filter }
        }
        .confirmationDialog(
            dialogTitle,
            isPresented: Binding(get: { confirmation != nil }, set: { if !$0 { confirmation = nil } }),
            presenting: confirmation
        ) { kind in
            switch kind {
            case .rotate:
                Button("Rotate Secret") { model.rotateSecret(for: subscription) }
            case .delete:
                Button("Delete", role: .destructive) {
                    model.deleteWebhook(subscription)
                    onDeleted()
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: { kind in
            switch kind {
            case .rotate:
                Text("A new secret is created now. For the next 24 hours requests are signed with both secrets, so give your receiver the new one before then.")
            case .delete:
                Text("Queued deliveries are cancelled and the subscription is removed. Requests already sent cannot be recalled.")
            }
        }
    }

    private var destinationChanged: Bool {
        url.trimmingCharacters(in: .whitespacesAndNewlines) != (subscription.url ?? "") ||
            approvePrivate != subscription.privateDestinationApproved
    }

    private var dialogTitle: String {
        switch confirmation {
        case .rotate: "Rotate the secret for \(subscription.name)?"
        case .delete: "Delete \(subscription.name)?"
        case nil: ""
        }
    }

    private func load() {
        name = subscription.name
        url = subscription.url ?? ""
        approvePrivate = subscription.privateDestinationApproved
        filter = subscription.filter
    }

    private func commitName() {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.count <= 100 else {
            name = subscription.name
            return
        }
        guard trimmed != subscription.name else { return }
        model.updateWebhook(.init(id: subscription.id, name: trimmed))
    }

    private func commitDestination() {
        guard destinationChanged else { return }
        let trimmed = url.trimmingCharacters(in: .whitespacesAndNewlines)
        model.updateWebhook(.init(
            id: subscription.id,
            url: trimmed == subscription.url ? nil : trimmed,
            approvePrivateDestination: approvePrivate
        )) { ok in
            if !ok {
                url = subscription.url ?? ""
                approvePrivate = subscription.privateDestinationApproved
            }
        }
    }
}

private func normalized(_ filter: WebhookFilter) -> WebhookFilter {
    WebhookFilter(accountIds: filter.accountIds ?? [], mailboxes: filter.mailboxes ?? [], chatIds: filter.chatIds ?? [])
}

// MARK: - Deliveries

private struct DeliveriesSection: View {
    let subscription: WebhookSubscription
    @ObservedObject var model: AppModel
    @Binding var stateFilter: String

    private let states: [(String, String)] = [("", "All"), ("pending", "Waiting"), ("delivered", "Delivered"), ("failed", "Failed"), ("cancelled", "Cancelled")]

    var body: some View {
        Section {
            let items = model.deliveries[subscription.id] ?? []
            if items.isEmpty {
                Text(stateFilter.isEmpty ? "No deliveries in the last 14 days." : "No deliveries in this state.")
                    .foregroundStyle(.secondary)
            }
            ForEach(items) { delivery in
                DeliveryRow(delivery: delivery) {
                    model.replay(delivery, of: subscription)
                }
                .disabled(model.isMutating)
            }
        } header: {
            HStack {
                Text("Deliveries")
                Spacer()
                Picker("Show", selection: $stateFilter) {
                    ForEach(states, id: \.0) { state in
                        Text(state.1).tag(state.0)
                    }
                }
                .labelsHidden()
                .fixedSize()
            }
        } footer: {
            Text("Showing up to 100 recent deliveries. Replay sends a delivered or failed event again with the same event ID, so receivers that deduplicate handle it once.")
        }
        .task(id: "\(subscription.id)|\(stateFilter)") {
            while !Task.isCancelled {
                try? await model.loadDeliveries(for: subscription, state: stateFilter)
                try? await Task.sleep(for: .seconds(5))
            }
        }
    }
}

private struct DeliveryRow: View {
    let delivery: WebhookDelivery
    let replay: () -> Void

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            StateDot(color: color)
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(WebhookText.eventType(delivery.eventType))
                        .fontWeight(.medium)
                    if delivery.replayOf != nil {
                        Text("Replay")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                Text(detail)
                    .font(.callout)
                    .foregroundStyle(delivery.state == "failed" ? Palette.oxideOrange : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Text(delivery.eventId)
                    .font(.system(.caption, design: .monospaced))
                    .foregroundStyle(.tertiary)
                    .textSelection(.enabled)
            }
            Spacer(minLength: 12)
            Text(delivery.createdAt.formatted(date: .abbreviated, time: .shortened))
                .font(.callout)
                .foregroundStyle(.secondary)
                .monospacedDigit()
            if delivery.state == "failed" || delivery.state == "delivered" {
                Button("Replay", action: replay)
            }
        }
        .padding(.vertical, 2)
    }

    private var color: Color {
        switch delivery.state {
        case "delivered": Palette.grassGreen
        case "failed": Palette.oxideOrange
        case "pending": Palette.chromeYellow
        default: .secondary
        }
    }

    private var detail: String {
        let attempts = delivery.attempts == 1 ? "1 attempt" : "\(delivery.attempts) attempts"
        switch delivery.state {
        case "delivered":
            let when = delivery.deliveredAt.map { WebhookText.relative($0) } ?? ""
            return "Delivered \(when) · \(attempts)"
        case "failed":
            return "\(WebhookText.reason(delivery.reason, status: delivery.lastStatus)) · \(attempts)"
        case "cancelled":
            return "Cancelled: \(WebhookText.reason(delivery.reason, status: delivery.lastStatus))"
        default:
            var parts = [delivery.attempts == 0 ? "Waiting" : "Retrying after \(attempts)"]
            if let error = WebhookText.attemptError(delivery.lastError, status: delivery.lastStatus) {
                parts.append(error)
            }
            if let next = delivery.nextAttemptAt {
                parts.append("next \(WebhookText.relative(next))")
            }
            return parts.joined(separator: " · ")
        }
    }
}

// MARK: - Filters

private struct FilterEditor: View {
    let source: WebhookSource
    @Binding var filter: WebhookFilter
    @ObservedObject var model: AppModel

    @State private var options: WebhookFilterOptions?
    @State private var loadError: String?
    @State private var loading = false

    var body: some View {
        Section {
            if source == .mail {
                FilterList(
                    title: "Accounts",
                    addTitle: "Add Account",
                    manualPrompt: "Account ID",
                    values: binding(\.accountIds),
                    options: options?.accounts ?? []
                )
                FilterList(
                    title: "Mailboxes",
                    addTitle: "Add Mailbox",
                    manualPrompt: "Mailbox path, such as INBOX",
                    values: binding(\.mailboxes),
                    options: options?.mailboxes ?? []
                )
            } else {
                FilterList(
                    title: "Conversations",
                    addTitle: "Add Conversation",
                    manualPrompt: "Chat ID",
                    values: binding(\.chatIds),
                    options: options?.chats ?? []
                )
            }
            if loading {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(source == .mail ? "Reading mailboxes…" : "Reading conversations…")
                        .foregroundStyle(.secondary)
                }
            } else if let loadError {
                HStack(alignment: .firstTextBaseline) {
                    Text(loadError)
                        .font(.callout)
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("Try Again") { Task { await load() } }
                }
            }
        } header: {
            Text("Filters")
        } footer: {
            Text(footer)
        }
        .task(id: source) { await load() }
    }

    private var footer: String {
        switch source {
        case .mail:
            "With no filters, mail to every account and mailbox is sent, except Sent, Drafts, Trash, Junk and similar mailboxes. Mailbox names match without regard to case."
        case .messages:
            "With no filters, every conversation is sent. Messages you send are never included."
        case .whatsapp:
            "With no filters, every chat is sent except hidden and locked chats, broadcast lists, status updates and channels. Messages you send and system notices are never included."
        }
    }

    private func binding(_ keyPath: WritableKeyPath<WebhookFilter, [String]?>) -> Binding<[String]> {
        Binding(
            get: { filter[keyPath: keyPath] ?? [] },
            set: { filter[keyPath: keyPath] = $0 }
        )
    }

    private func load() async {
        loading = true
        defer { loading = false }
        do {
            options = try await model.webhookFilterOptions(for: source)
            loadError = nil
        } catch {
            loadError = "Choices could not be listed: \(AppModel.sentence(error.localizedDescription)) You can still type a value."
        }
    }
}

private struct FilterList: View {
    let title: String
    let addTitle: String
    let manualPrompt: String
    @Binding var values: [String]
    let options: [WebhookFilterOption]
    @State private var manual = ""

    private let limit = 50

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(title)
                Spacer()
                Text(values.isEmpty ? "Any" : "\(values.count) selected")
                    .foregroundStyle(.secondary)
            }
            ForEach(values, id: \.self) { value in
                HStack(spacing: 8) {
                    VStack(alignment: .leading, spacing: 1) {
                        Text(label(for: value))
                        if label(for: value) != value {
                            Text(value)
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    Button {
                        values.removeAll { $0 == value }
                    } label: {
                        Image(systemName: "minus.circle")
                    }
                    .buttonStyle(.borderless)
                    .accessibilityLabel("Remove \(label(for: value))")
                }
                .padding(.leading, 12)
            }
            HStack(spacing: 8) {
                Menu(addTitle) {
                    ForEach(available) { option in
                        Button {
                            add(option.id)
                        } label: {
                            if let detail = option.detail, !detail.isEmpty {
                                Text("\(option.label) — \(detail)")
                            } else {
                                Text(option.label)
                            }
                        }
                    }
                }
                .fixedSize()
                .disabled(available.isEmpty || values.count >= limit)
                TextField(manualPrompt, text: $manual)
                    .textFieldStyle(.roundedBorder)
                    .labelsHidden()
                    .onSubmit { add(manual) }
                Button("Add") { add(manual) }
                    .disabled(manual.trimmingCharacters(in: .whitespaces).isEmpty || values.count >= limit)
            }
        }
        .padding(.vertical, 2)
    }

    private var available: [WebhookFilterOption] {
        options.filter { option in !values.contains { $0.caseInsensitiveCompare(option.id) == .orderedSame } }
    }

    private func label(for value: String) -> String {
        options.first { $0.id.caseInsensitiveCompare(value) == .orderedSame }?.label ?? value
    }

    private func add(_ raw: String) {
        let value = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !value.isEmpty, value.count <= 512, values.count < limit,
              !values.contains(where: { $0.caseInsensitiveCompare(value) == .orderedSame }) else { return }
        values.append(value)
        if value == raw.trimmingCharacters(in: .whitespacesAndNewlines) { manual = "" }
    }
}

// MARK: - New subscription

private struct NewSubscriptionForm: View {
    @ObservedObject var model: AppModel
    let onCreated: (String) -> Void

    @State private var source: WebhookSource = .mail
    @State private var clientID = ""
    @State private var name = ""
    @State private var url = ""
    @State private var approvePrivate = false
    @State private var includeBody = false
    @State private var filter = WebhookFilter()

    var body: some View {
        Form {
            Section {
                Picker("Integration", selection: $source) {
                    ForEach(model.webhookCreatableSources) { source in
                        Label {
                            Text(source.title)
                        } icon: {
                            IntegrationIcon(integration: source.integration)
                        }
                        .tag(source)
                    }
                }
                .pickerStyle(.segmented)
                Picker("Client", selection: $clientID) {
                    if clients.isEmpty {
                        Text("No client can use \(source.title)").tag("")
                    }
                    ForEach(clients) { client in
                        Text(client.name).tag(client.id)
                    }
                }
                TextField("Name", text: $name, prompt: Text("For example, Support inbox to n8n"))
            } footer: {
                Text("The subscription stops delivering if this client is revoked or loses its \(source.title) access.")
            }

            Section {
                TextField("URL", text: $url, prompt: Text("https://example.com/hooks/footbridge"))
                    .font(.system(.body, design: .monospaced))
                    .disableAutocorrection(true)
                Toggle("Allow private-network destination", isOn: $approvePrivate)
                    .toggleStyle(.switch)
            } header: {
                Text("Destination")
            } footer: {
                Text("HTTPS is required unless you allow a private-network destination, such as a server on your LAN. Approval covers this exact host and port.")
            }

            Section {
                Toggle("Include message text", isOn: $includeBody)
                    .toggleStyle(.switch)
            } header: {
                Text("Payload")
            } footer: {
                Text(WebhookText.payloadFooter(source))
            }

            FilterEditor(source: source, filter: $filter, model: model)

            Section {
                HStack {
                    Text("Existing mail and messages are not sent. The secret is shown once after you create the subscription.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("Create Subscription", action: create)
                        .keyboardShortcut(.defaultAction)
                        .disabled(!isValid || model.isMutating)
                }
            }
        }
        .formStyle(.grouped)
        .navigationTitle("New Subscription")
        .onAppear {
            if clients.isEmpty, let other = model.webhookCreatableSources.first(where: { !model.webhookEligibleClients(for: $0).isEmpty }) {
                source = other
            }
            selectClient()
        }
        .onChange(of: source) { _, _ in
            filter = WebhookFilter()
            selectClient()
        }
    }

    private var clients: [ClientInfo] {
        model.webhookEligibleClients(for: source)
    }

    private var isValid: Bool {
        let trimmedName = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedURL = url.trimmingCharacters(in: .whitespacesAndNewlines)
        return clients.contains { $0.id == clientID } && !trimmedName.isEmpty && trimmedName.count <= 100 && !trimmedURL.isEmpty
    }

    private func selectClient() {
        if !clients.contains(where: { $0.id == clientID }) {
            clientID = clients.first?.id ?? ""
        }
    }

    private func create() {
        let draft = AppModel.WebhookDraft(
            clientId: clientID,
            integration: source.rawValue,
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            url: url.trimmingCharacters(in: .whitespacesAndNewlines),
            includeBody: includeBody,
            filter: normalized(filter),
            approvePrivateDestination: approvePrivate
        )
        model.createWebhook(draft) { id in
            if let id { onCreated(id) }
        }
    }
}

// MARK: - Secret reveal

struct WebhookSecretRevealView: View {
    let reveal: WebhookSecretReveal
    @ObservedObject var model: AppModel
    @State private var copied = false

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 6) {
                Text(reveal.previousValidUntil == nil ? "Signing secret for \(reveal.subscriptionName)" : "New signing secret for \(reveal.subscriptionName)")
                    .font(.title2.weight(.semibold))
                Text(explanation)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 10) {
                Text(reveal.secret)
                    .font(.system(.body, design: .monospaced))
                    .textSelection(.enabled)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 7)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 6))
                Button(copied ? "Copied" : "Copy Secret") {
                    model.copy(reveal.secret)
                    copied = true
                }
            }

            ForEach(reveal.warnings, id: \.self) { warning in
                Label(AppModel.sentence(warning), systemImage: "exclamationmark.triangle")
                    .foregroundStyle(Palette.chromeYellow)
                    .fixedSize(horizontal: false, vertical: true)
            }

            Text("Verify each request by computing HMAC-SHA256 over the webhook-id, webhook-timestamp and raw body. The webhooks guide has receiver examples.")
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            HStack {
                Spacer()
                Button("Done") { model.dismissWebhookSecret() }
                    .keyboardShortcut(.defaultAction)
            }
        }
        .padding(24)
        .frame(width: 560)
    }

    private var explanation: String {
        if let until = reveal.previousValidUntil {
            return "Copy it now; Footbridge cannot show it again. Requests carry signatures from both the new and previous secrets until \(until.formatted(date: .abbreviated, time: .shortened)). Configure your receiver with both, separated by a space, then remove the old one."
        }
        return "Copy it now; Footbridge cannot show it again. Give it to your receiver so it can verify that requests come from this Mac."
    }
}

// MARK: - Text

enum WebhookText {
    static func relative(_ date: Date) -> String {
        if abs(date.timeIntervalSinceNow) < 5 { return "just now" }
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .full
        return formatter.localizedString(for: date, relativeTo: Date())
    }

    static func host(_ url: String?) -> String {
        guard let url else { return "destination hidden" }
        guard let components = URLComponents(string: url), let host = components.host else { return url }
        return components.port.map { "\(host):\($0)" } ?? host
    }

    static func payloadFooter(_ source: WebhookSource) -> String {
        let metadata = switch source {
        case .mail:
            "sender and recipient names and addresses, subject, mailbox, and attachment count"
        case .messages:
            "sender handle, chat ID, service, and attachment count, plus a sender name when the client has Contacts access and a match is available"
        case .whatsapp:
            "chat ID and name, whether it's a group, the sender's name and phone number as WhatsApp stores them, and the kind of message"
        }
        return "Every delivery includes \(metadata). That is personal data too. Message text is sent only when this is on; attachments are never included."
    }

    static func eventType(_ type: String) -> String {
        switch type {
        case "mail.message.received": "New mail"
        case "messages.message.received": "New message"
        case "whatsapp.message.received": "New WhatsApp message"
        case "webhook.test": "Test"
        default: type
        }
    }

    static func sourceError(_ code: String, source: WebhookSource) -> String {
        switch code {
        case "full_disk_access_required":
            source == .whatsapp
                ? "Allow Footbridge to access WhatsApp's data when macOS asks, or turn on Full Disk Access."
                : "Allow access to the \(source.title) folder, or Full Disk Access on macOS versions before 27.3."
        case "permission_denied", "permission_required":
            "macOS denied access to \(source.title) data."
        case "source_unavailable":
            switch source {
            case .mail: "Mail has not been set up on this Mac."
            case .messages: "Messages has no history on this Mac yet."
            case .whatsapp: "WhatsApp for Mac isn't installed or isn't signed in on this Mac."
            }
        case "unsupported_schema":
            "This version of \(source.title) stores data in a format Footbridge does not read yet. Nothing is being detected."
        case "timeout":
            "The last check timed out."
        case "automation_denied":
            "Footbridge is not allowed to control \(source.title)."
        case "app_unavailable":
            "\(source.title) did not respond."
        default:
            "The last check failed."
        }
    }

    static func warning(_ warning: String) -> String {
        if warning.hasPrefix("file_monitor_unavailable") {
            return "File monitoring is unavailable. Footbridge is checking for changes every 5 seconds and will retry monitoring automatically."
        }
        if warning.hasPrefix("own_addresses_unavailable") {
            let reason = warning.hasSuffix("automation_denied")
                ? "Footbridge is not allowed to control Mail"
                : "Mail did not provide them"
            return "Mail detection is paused because your account addresses could not be read (\(reason)). Footbridge will retry without advancing past these messages."
        }
        return AppModel.sentence(warning)
    }

    /// Skip-reason keys arrive camel-cased from the decoder; compare without case or underscores.
    static func skip(_ key: String) -> String {
        switch key.lowercased().replacingOccurrences(of: "_", with: "") {
        case "sentbyme": "sent by you"
        case "excludedmailbox": "in Sent, Drafts, Trash or Junk"
        case "deleted": "deleted before delivery"
        case "historical": "older history"
        case "outsidecatchupwindow": "older than the catch-up window"
        default: key
        }
    }

    static func gap(_ reason: String, source: WebhookSource) -> String {
        switch reason {
        case "catch_up_window_exceeded": "Footbridge was not running for more than 7 days; messages from that time were not sent."
        case "source_reset": "\(source.title) rebuilt its database; detection restarted from the newest message."
        default: reason
        }
    }

    static func authorization(_ reason: String, source: WebhookSource) -> String {
        switch reason {
        case "client_removed": "The client was deleted."
        case "client_revoked": "The client was revoked."
        default: "\(source.title) is turned off for this client or for all clients."
        }
    }

    static func reason(_ reason: String?, status: Int?) -> String {
        switch reason {
        case "rejected_by_receiver": status.map { "Receiver rejected it with HTTP \($0)" } ?? "Receiver rejected it"
        case "redirect_rejected": "Receiver redirected it; redirects are not followed"
        case "retry_window_exhausted": "Gave up after retrying for 72 hours"
        case "event_expired": "The event expired before it could be delivered"
        case "destination_invalid": "The destination URL is not valid"
        case "configuration_unreadable": "Destination unavailable; delete and recreate the subscription"
        case "subscription_deleted": "the subscription was deleted"
        case "subscription_disabled": "the subscription was turned off"
        case "client_revoked": "the client was revoked"
        case "client_removed": "the client was deleted"
        case "integration_disabled": "the integration was turned off"
        case "filter_changed": "it no longer matches the filters"
        case let other?: other
        case nil: "No reason recorded"
        }
    }

    static func attemptError(_ code: String?, status: Int?) -> String? {
        if let status, status > 0 { return "HTTP \(status)" }
        guard let code, !code.isEmpty else { return nil }
        switch code {
        case "timeout": return "timed out"
        case "dns_failure", "destination:dns_failure": return "host name did not resolve"
        case "connection_refused": return "connection refused"
        case "connection_reset": return "connection reset"
        case "tls_error": return "certificate not trusted"
        case "destination:destination_private": return "host now resolves to a private address"
        case "destination:destination_denied": return "host resolves to a blocked address"
        case "destination:approval_required": return "needs private-network approval"
        default: return "network error"
        }
    }
}
