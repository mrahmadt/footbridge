import SwiftUI

/// Asks the Mac owner to approve or deny a sign-in from an app that supports OAuth.
struct OAuthConsentSheet: View {
    let request: OAuthRequest
    @ObservedObject var model: AppModel
    @Environment(\.dismiss) private var dismiss

    private enum Mode: String, CaseIterable, Identifiable {
        case newClient
        case existingClient
        var id: String { rawValue }
        var title: String { self == .newClient ? "New client" : "Existing client" }
    }

    @State private var mode: Mode = .newClient
    @State private var name = ""
    @State private var access: [Integration: IntegrationAccess] = [:]
    @State private var existingID = ""
    @State private var submitting = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Form {
                Section {
                    VStack(alignment: .leading, spacing: 6) {
                        Text("Allow this app to connect?")
                            .font(.title3.weight(.semibold))
                        Text("Approve only if you just started signing in from an AI app or tool. Footbridge never asks for approval on its own.")
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(.vertical, 4)

                    LabeledContent("Calls itself") {
                        Text("“\(request.clientName)”")
                            .lineLimit(2)
                            .truncationMode(.tail)
                            .textSelection(.enabled)
                    }
                    LabeledContent("Returns to", value: request.redirectHost)
                    LabeledContent("Connecting through", value: ClientFormatting.transportName(request.via))
                    LabeledContent("Expires in") {
                        Text(request.expiresAt, style: .relative)
                    }
                } footer: {
                    Text("The app chose its own name, so it is not proof of who is asking.")
                }

                Section {
                    HStack(alignment: .firstTextBaseline) {
                        Text(request.matchCode)
                            .font(.system(size: 28, weight: .semibold, design: .monospaced))
                            .textSelection(.enabled)
                            .accessibilityLabel("Match code \(request.matchCode.filter { $0 != "-" }.map(String.init).joined(separator: " "))")
                        Spacer()
                    }
                    .padding(.vertical, 2)
                } header: {
                    Text("Match code")
                } footer: {
                    Text("Your browser shows a code too. If the codes don’t match, deny the request.")
                }

                Section {
                    Picker("Use", selection: $mode) {
                        ForEach(Mode.allCases) { mode in
                            Text(mode.title).tag(mode)
                        }
                    }
                    .pickerStyle(.segmented)
                    .disabled(activeClients.isEmpty)

                    switch mode {
                    case .newClient:
                        TextField("Name", text: $name, prompt: Text("For example, Claude on my laptop"))
                    case .existingClient:
                        Picker("Client", selection: $existingID) {
                            ForEach(activeClients) { client in
                                Text(client.name).tag(client.id)
                            }
                        }
                    }
                } header: {
                    Text("Connect as")
                } footer: {
                    switch mode {
                    case .newClient:
                        Text("Creates a client for this app. You can rename it or change its integrations later in Clients.")
                    case .existingClient:
                        Text("The app gets the integrations this client already has. Rotating or revoking the client’s key also signs this app out.")
                    }
                }

                if mode == .newClient {
                    Section {
                        ForEach(Integration.allCases) { integration in
                            IntegrationAccessControl(integration: integration, access: Binding(
                                get: { access[integration] ?? .off },
                                set: { access[integration] = $0 }
                            )) {
                                HStack(spacing: 10) {
                                    IntegrationIcon(integration: integration, size: 16)
                                        .frame(width: 20)
                                        .foregroundStyle(.secondary)
                                    Text(integration.title)
                                    if !model.isAvailable(integration) {
                                        Text("Not installed")
                                            .font(.caption)
                                            .foregroundStyle(.secondary)
                                    } else if !model.isIntegrationEnabled(integration) {
                                        Text("Off for all clients")
                                            .font(.caption)
                                            .foregroundStyle(.secondary)
                                    }
                                }
                            }
                            .disabled(!model.isAvailable(integration))
                        }
                    } header: {
                        Text("Allowed integrations")
                    } footer: {
                        if access[.shortcuts] == .full {
                            Text("Shortcuts is a broad trust grant. A shortcut can reach other apps, files, and network services even when this client is not allowed to use those integrations directly.")
                                .foregroundStyle(Palette.oxideOrange)
                        } else {
                            Text("All integrations start Off. Read Only is recommended; choose Full Access only where changes are needed. Choose iCloud Drive folders in Clients after approval.")
                        }
                    }
                }
            }
            .formStyle(.grouped)

            HStack {
                Button("Decide Later") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .help("Keep the request waiting until it expires")
                Spacer()
                Button("Deny", role: .destructive) {
                    model.deny(request)
                    dismiss()
                }
                .disabled(submitting)
                Button("Approve") {
                    submitting = true
                    model.approve(request, as: target) { approved in
                        submitting = false
                        if approved { dismiss() }
                    }
                }
                .buttonStyle(.borderedProminent)
                .tint(Palette.teal)
                .disabled(!isValid || submitting)
            }
            .padding(20)
        }
        .frame(width: 520, height: 680)
        .onAppear {
            name = String(request.clientName.trimmingCharacters(in: .whitespacesAndNewlines).prefix(60))
            existingID = activeClients.first?.id ?? ""
        }
    }

    private var activeClients: [ClientInfo] {
        model.clients
            .filter(\.active)
            .sorted { $0.name.localizedStandardCompare($1.name) == .orderedAscending }
    }

    private var target: AppModel.ConsentTarget {
        switch mode {
        case .newClient: .newClient(name: name, access: access)
        case .existingClient: .existingClient(id: existingID)
        }
    }

    private var isValid: Bool {
        switch mode {
        case .newClient:
            let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
            return !trimmed.isEmpty && trimmed.utf8.count <= 80
        case .existingClient:
            return activeClients.contains { $0.id == existingID }
        }
    }
}

/// OAuth settings, waiting requests, and approved connections for the Clients pane.
struct OAuthConnectionsSection: View {
    @ObservedObject var model: AppModel
    @State private var disconnecting: OAuthConnection?

    var body: some View {
        Section {
            Toggle("Allow new sign-ins", isOn: Binding(
                get: { model.allowsNewConnections },
                set: { model.setAllowsNewConnections($0) }
            ))
            .toggleStyle(.switch)
            .disabled(model.isMutating)

            ForEach(model.oauthRequests) { request in
                HStack(spacing: 12) {
                    StateDot(color: Palette.chromeYellow)
                    VStack(alignment: .leading, spacing: 3) {
                        Text("“\(request.clientName)” is waiting for approval")
                            .fontWeight(.medium)
                            .lineLimit(1)
                        Text("Code \(request.matchCode) · returns to \(request.redirectHost)")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                    Spacer(minLength: 12)
                    Button("Review…") { model.consentRequest = request }
                }
                .padding(.vertical, 2)
            }

            ForEach(model.oauthConnections) { connection in
                HStack(spacing: 12) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(connection.oauthClientName.isEmpty ? connection.oauthClientId : connection.oauthClientName)
                            .fontWeight(.medium)
                            .lineLimit(1)
                        Text(detail(for: connection))
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                    Spacer(minLength: 12)
                    Button("Sign Out…") { disconnecting = connection }
                        .disabled(model.isMutating)
                }
                .padding(.vertical, 2)
                .accessibilityElement(children: .combine)
            }

            if model.oauthConnections.isEmpty && model.oauthRequests.isEmpty {
                Text("No apps have signed in with OAuth.")
                    .foregroundStyle(.secondary)
            }
        } header: {
            Text("OAuth sign-ins")
        } footer: {
            Text("Apps that support OAuth can sign in from the browser instead of using a key. You approve each sign-in here and choose its client. Signing out, or rotating or revoking that client’s key, ends the sign-in. Turning off new sign-ins keeps existing ones.")
        }
        .confirmationDialog(
            "Sign out this app?",
            isPresented: Binding(get: { disconnecting != nil }, set: { if !$0 { disconnecting = nil } }),
            presenting: disconnecting
        ) { connection in
            Button("Sign Out", role: .destructive) { model.disconnect(connection) }
        } message: { connection in
            Text("\(connection.oauthClientName) loses access immediately and must sign in again. The client “\(connection.clientName)” and its other keys are unchanged.")
        }
    }

    private func detail(for connection: OAuthConnection) -> String {
        let relative = RelativeDateTimeFormatter()
        relative.unitsStyle = .full
        let when = relative.localizedString(for: connection.lastUsedAt, relativeTo: Date())
        return "As \(connection.clientName) · \(ClientFormatting.transportName(connection.via)) · last used \(when)"
    }
}
