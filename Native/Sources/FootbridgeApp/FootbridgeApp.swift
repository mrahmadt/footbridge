import AppKit
import SwiftUI

@MainActor
private final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        guard SettingsWindowController.showsAtLaunch else { return }
        DispatchQueue.main.async {
            guard let model = AppModel.current else { return }
            SettingsWindowController.shared.show(model: model, section: .permissions)
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if let model = AppModel.current {
            SettingsWindowController.shared.show(model: model)
        }
        return false
    }

    func applicationWillTerminate(_ notification: Notification) {
        AppModel.current?.stopForTermination()
    }
}

@main
struct FootbridgeApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @StateObject private var model = AppModel()

    var body: some Scene {
        MenuBarExtra {
            MenuPopover(model: model)
        } label: {
            MenuBarLabel(updates: model.updates)
        }
        .menuBarExtraStyle(.window)
    }
}

private struct MenuBarLabel: View {
    @ObservedObject var updates: ReleaseUpdates

    var body: some View {
        if let tag = updates.availableTag {
            Label("Footbridge update available: \(tag)", systemImage: "arrow.down.circle.fill")
        } else {
            Label {
                Text("Footbridge")
            } icon: {
                Image(nsImage: MenuBarIcon.image)
            }
        }
    }
}

private struct MenuPopover: View {
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter
    @ObservedObject var updates: ReleaseUpdates

    init(model: AppModel) {
        self.model = model
        self.permissions = model.permissions
        self.updates = model.updates
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(alignment: .center) {
                Text("Footbridge")
                    .font(.headline)
                Spacer()
                StateDot(color: model.engineState.tint)
                Text(model.engineState.label)
                    .foregroundStyle(.secondary)
            }
            .accessibilityElement(children: .combine)

            if case .failed(let reason) = model.engineState {
                Text(reason)
                    .font(.callout)
                    .foregroundStyle(Palette.oxideOrange)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if model.isRunning {
                if let url = model.localURL {
                    HStack(spacing: 6) {
                        Text(url)
                            .font(.system(.caption, design: .monospaced))
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .textSelection(.enabled)
                        Spacer(minLength: 4)
                        Button {
                            model.copy(url)
                        } label: {
                            Label("Copy endpoint", systemImage: "doc.on.doc")
                                .labelStyle(.iconOnly)
                        }
                        .buttonStyle(.borderless)
                        .help("Copy the local endpoint")
                    }
                }
                if let networkURL = model.status?.network.url, model.status?.network.running == true {
                    Text("Private network: \(networkURL)")
                        .font(.system(.caption, design: .monospaced))
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                }
                if let remote = model.remote, remote.enabled {
                    if remote.isOnline, let remoteURL = remote.url {
                        HStack(spacing: 6) {
                            Text("Public: \(remoteURL)")
                                .font(.system(.caption, design: .monospaced))
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                                .textSelection(.enabled)
                            Spacer(minLength: 4)
                            Button {
                                model.copy(remoteURL)
                            } label: {
                                Label("Copy public endpoint", systemImage: "doc.on.doc")
                                    .labelStyle(.iconOnly)
                            }
                            .buttonStyle(.borderless)
                            .help("Copy the public endpoint")
                        }
                    } else {
                        Button {
                            SettingsWindowController.shared.show(model: model, section: .server)
                        } label: {
                            HStack(spacing: 8) {
                                StateDot(color: remote.tint)
                                Text("Remote access: \(remote.label.lowercased())")
                                Spacer()
                                if remote.needsAttention {
                                    Text("Review")
                                        .foregroundStyle(.secondary)
                                }
                            }
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                        .accessibilityHint("Opens Server settings")
                    }
                }
            }

            if let request = model.oauthRequests.first {
                Button {
                    model.review(request)
                } label: {
                    HStack(spacing: 8) {
                        StateDot(color: Palette.chromeYellow)
                        Text(model.oauthRequests.count == 1 ? "A sign-in is waiting for approval" : "\(model.oauthRequests.count) sign-ins are waiting for approval")
                        Spacer()
                        Text("Review")
                            .foregroundStyle(.secondary)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityHint("Opens the approval sheet")
            }

            Divider()

            PopoverLink(title: "Clients", value: clientSummary) {
                SettingsWindowController.shared.show(model: model, section: .clients)
            }
            PopoverLink(title: "Integrations", value: integrationSummary) {
                SettingsWindowController.shared.show(model: model, section: .integrations)
            }
            PopoverLink(
                title: "Permissions",
                value: "\(permissions.grantedCount) of \(PermissionKind.allCases.count) allowed"
            ) {
                SettingsWindowController.shared.show(model: model, section: .permissions)
            }
            PopoverLink(
                title: "About Footbridge",
                value: updates.availableTag.map { "Update: \($0)" } ?? updates.version ?? "Version unavailable"
            ) {
                SettingsWindowController.shared.show(model: model, section: .about)
            }

            Divider()

            HStack {
                switch model.engineState {
                case .running:
                    Button("Stop Service") { model.stopService() }
                case .starting:
                    Button("Starting…") {}
                        .disabled(true)
                case .stopped, .failed:
                    Button("Start Service") { model.startService() }
                        .buttonStyle(.borderedProminent)
                        .tint(Palette.teal)
                }
                Spacer()
                Button("Settings…") {
                    SettingsWindowController.shared.show(model: model)
                }
                .keyboardShortcut(",", modifiers: .command)
                Button("Quit") {
                    NSApplication.shared.terminate(nil)
                }
                .keyboardShortcut("q", modifiers: .command)
            }
        }
        .padding(16)
        .frame(width: 320)
        .onAppear { permissions.refreshAll() }
    }

    private var clientSummary: String {
        guard model.isRunning else { return "Service off" }
        let active = model.activeClientCount
        let connected = model.connectedClientCount
        if active == 0 { return "None yet" }
        let base = active == 1 ? "1 client" : "\(active) clients"
        return connected > 0 ? "\(base), \(connected) connected" : base
    }

    private var integrationSummary: String {
        guard model.isRunning else { return "Service off" }
        let on = Integration.allCases.filter(model.isIntegrationEnabled).count
        return "\(on) of \(Integration.allCases.count) on"
    }
}

private struct PopoverLink: View {
    let title: String
    let value: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack {
                Text(title)
                Spacer()
                Text(value)
                    .foregroundStyle(.secondary)
                Image(systemName: "chevron.right")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("\(title), \(value)")
        .accessibilityHint("Opens settings")
    }
}

struct StateDot: View {
    let color: Color

    var body: some View {
        Circle()
            .fill(color)
            .frame(width: 9, height: 9)
            .accessibilityHidden(true)
    }
}

enum Palette {
    static let chromeYellow = Color(red: 0.96, green: 0.70, blue: 0.12)
    static let oxideOrange = Color(red: 0.87, green: 0.34, blue: 0.12)
    static let grassGreen = Color(red: 0.23, green: 0.52, blue: 0.27)
    static let teal = Color(red: 0.04, green: 0.48, blue: 0.48)
    static let ultramarine = Color(red: 0.10, green: 0.31, blue: 0.66)
    static let violet = Color(red: 0.39, green: 0.28, blue: 0.66)
    static let paper = Color(red: 0.96, green: 0.94, blue: 0.87)
}
