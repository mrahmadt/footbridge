import AppKit
import FootbridgeNative
import SwiftUI

enum SettingsSection: String, CaseIterable, Identifiable {
    case permissions
    case integrations
    case clients
    case server
    case webhooks
    case activity
    case about

    var id: String { rawValue }

    var title: String {
        switch self {
        case .permissions: "Permissions"
        case .integrations: "Integrations"
        case .clients: "Clients"
        case .server: "Server"
        case .webhooks: "Webhooks"
        case .activity: "Activity"
        case .about: "About"
        }
    }

    var symbol: String {
        switch self {
        case .permissions: "lock.shield"
        case .integrations: "square.grid.2x2"
        case .clients: "person.2"
        case .server: "network"
        case .webhooks: "paperplane"
        case .activity: "list.bullet.rectangle"
        case .about: "info.circle"
        }
    }

    var needsService: Bool { self != .permissions && self != .about }
}

struct SettingsView: View {
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter

    var body: some View {
        NavigationSplitView {
            List(selection: $model.settingsSelection) {
                ForEach(SettingsSection.allCases) { section in
                    Label(section.title, systemImage: section.symbol)
                        .tag(section)
                }
            }
            .navigationSplitViewColumnWidth(min: 180, ideal: 200, max: 240)
            .listStyle(.sidebar)
            .safeAreaInset(edge: .bottom) {
                ServiceFooter(model: model)
            }
        } detail: {
            detail
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
        .alert("Footbridge", isPresented: errorBinding) {
            Button("OK", role: .cancel) {
                model.errorMessage = nil
            }
        } message: {
            Text(model.errorMessage ?? "")
        }
        .sheet(item: $model.keyReveal) { reveal in
            KeyRevealView(reveal: reveal, model: model)
        }
        .background {
            Color.clear
                .sheet(item: $model.webhookSecretReveal) { reveal in
                    WebhookSecretRevealView(reveal: reveal, model: model)
                        .interactiveDismissDisabled()
                }
                .background {
                    Color.clear
                        .sheet(item: $model.consentRequest) { request in
                            OAuthConsentSheet(request: request, model: model)
                                .interactiveDismissDisabled()
                        }
                }
        }
    }

    @ViewBuilder
    private var detail: some View {
        let section = model.settingsSelection ?? .permissions
        if section.needsService, !model.isRunning {
            ServiceUnavailableView(model: model, section: section)
        } else {
            switch section {
            case .permissions:
                PermissionsSettings(permissions: permissions)
            case .integrations:
                IntegrationsSettings(model: model, permissions: permissions)
            case .clients:
                ClientsSettings(model: model)
            case .server:
                ServerSettings(model: model)
            case .webhooks:
                WebhooksSettings(model: model, permissions: permissions)
            case .activity:
                ActivitySettings(model: model)
            case .about:
                AboutSettings(updates: model.updates)
            }
        }
    }

    private var errorBinding: Binding<Bool> {
        Binding(
            get: { model.errorMessage != nil },
            set: { if !$0 { model.errorMessage = nil } }
        )
    }
}

private struct ServiceFooter: View {
    @ObservedObject var model: AppModel

    var body: some View {
        HStack(spacing: 8) {
            StateDot(color: model.engineState.tint)
            Text(model.engineState.label)
                .font(.callout)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            Spacer()
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Service: \(model.engineState.label)")
    }
}

private struct ServiceUnavailableView: View {
    @ObservedObject var model: AppModel
    let section: SettingsSection

    var body: some View {
        VStack(spacing: 14) {
            Image(systemName: section.symbol)
                .font(.system(size: 34, weight: .regular))
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text(headline)
                .font(.title3.weight(.semibold))
            Text(explanation)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .frame(maxWidth: 420)
                .fixedSize(horizontal: false, vertical: true)
            switch model.engineState {
            case .starting:
                ProgressView()
                    .controlSize(.small)
            case .stopped, .failed:
                Button("Start Service") {
                    model.startService()
                }
                .keyboardShortcut(.defaultAction)
            case .running:
                EmptyView()
            }
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .navigationTitle(section.title)
    }

    private var headline: String {
        switch model.engineState {
        case .starting: "Starting the service…"
        case .failed: "The service stopped unexpectedly"
        default: "The service is off"
        }
    }

    private var explanation: String {
        switch model.engineState {
        case .failed(let reason):
            "\(reason)\n\nFootbridge retries automatically. Details are in engine.log in the Footbridge application-support folder."
        case .starting:
            "Settings appear when the service is ready."
        default:
            "\(section.title) settings are managed by the Footbridge service. Clients cannot connect while it is off."
        }
    }
}

extension EngineState {
    var tint: Color {
        switch self {
        case .running: Palette.grassGreen
        case .starting: Palette.chromeYellow
        case .stopped: .secondary
        case .failed: Palette.oxideOrange
        }
    }
}

private struct PermissionsSettings: View {
    @ObservedObject var permissions: PermissionCenter
    @AppStorage(SettingsWindowController.showAtLaunchKey) private var showSetupAtLaunch = true

    var body: some View {
        Form {
            Section {
                ForEach(PermissionKind.allCases) { kind in
                    PermissionRow(kind: kind, permissions: permissions)
                }
            } header: {
                Text("macOS permissions")
            } footer: {
                Text("Each permission only lets Footbridge reach that data. Clients still need the integration switched on and an explicit per-client grant. Footbridge never writes to the Apple app or WhatsApp databases it reads.")
            }

            Section("Shortcuts") {
                Text("Shortcuts run with the access you gave them in the Shortcuts app, not the permissions above. A shortcut can reach other apps, files, and network services on its own, so granting Shortcuts to a client is a broad trust decision.")
                    .foregroundStyle(.secondary)
            }

            Section {
                Toggle("Show this window when Footbridge starts", isOn: $showSetupAtLaunch)
            }
        }
        .formStyle(.grouped)
        .padding(24)
        .navigationTitle("Permissions")
    }
}

private struct PermissionRow: View {
    let kind: PermissionKind
    @ObservedObject var permissions: PermissionCenter

    var body: some View {
        let status = permissions.status(for: kind)
        HStack(alignment: .center, spacing: 14) {
            Group {
                switch kind.icon {
                case .integration(let integration):
                    IntegrationIcon(integration: integration, size: 24)
                case .system(let name):
                    Image(systemName: name)
                        .font(.title3)
                }
            }
            .frame(width: 26)
            .foregroundStyle(Palette.teal)
            .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text(kind.title)
                    .fontWeight(.medium)
                Text(kind.purpose)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 12)
            Text(status.label)
                .font(.callout.weight(.medium))
                .foregroundStyle(tint(for: status))
            action(for: status)
                .frame(minWidth: 150, alignment: .trailing)
        }
        .padding(.vertical, 4)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(kind.title): \(status.label)")
    }

    @ViewBuilder
    private func action(for status: PermissionStatus) -> some View {
        if status == .requesting || status == .checking {
            ProgressView()
                .controlSize(.small)
        } else if status.isGranted {
            Image(systemName: "checkmark.circle.fill")
                .foregroundStyle(Palette.grassGreen)
                .accessibilityHidden(true)
        } else if kind == .whatsappData, status == .unavailable(PermissionCenter.whatsAppNotInstalled) {
            Button("Get WhatsApp") {
                NSWorkspace.shared.open(WhatsAppOps.appStoreURL)
            }
        } else if kind == .whatsappData, case .unavailable = status {
            Button("Check Again") {
                permissions.request(kind)
            }
        } else if permissions.canRequestInApp(kind) {
            Button("Request") {
                permissions.request(kind)
            }
        } else if kind.isProtectedFolder {
            Button("Open System Settings") {
                permissions.request(kind)
            }
        } else {
            Button("Open System Settings") {
                permissions.openSystemSettings(for: kind)
            }
        }
    }

    private func tint(for status: PermissionStatus) -> Color {
        switch status {
        case .granted: Palette.grassGreen
        case .notRequested, .requesting, .checking, .appNotRunning, .limited: Palette.chromeYellow
        default: Palette.oxideOrange
        }
    }
}
