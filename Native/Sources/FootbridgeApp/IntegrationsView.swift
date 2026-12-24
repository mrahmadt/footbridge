import AppKit
import FootbridgeNative
import SwiftUI

struct IntegrationsSettings: View {
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter

    var body: some View {
        Form {
            Section {
                ForEach(Integration.allCases) { integration in
                    IntegrationRow(integration: integration, model: model, permissions: permissions)
                }
            } header: {
                Text("Integrations")
            } footer: {
                Text("Turning an integration off blocks it for every client, whatever the client's own grants say. New clients only get the integrations you select for them.")
            }

            AttachmentFoldersSection(model: model)
        }
        .formStyle(.grouped)
        .navigationTitle("Integrations")
    }
}

private struct IntegrationRow: View {
    let integration: Integration
    @ObservedObject var model: AppModel
    @ObservedObject var permissions: PermissionCenter

    var body: some View {
        let enabled = model.isIntegrationEnabled(integration)
        let available = model.isAvailable(integration)
        let missing = integration.permissions.filter { !permissions.status(for: $0).isGranted }
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                IntegrationIcon(integration: integration, size: 24)
                    .frame(width: 26)
                    .foregroundStyle(enabled ? Palette.teal : .secondary)
                    .saturation(enabled ? 1 : 0)
                    .opacity(enabled ? 1 : 0.6)
                VStack(alignment: .leading, spacing: 3) {
                    Text(integration.title)
                        .fontWeight(.medium)
                    Text(integration.summary)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(toolSummary)
                        .font(.caption)
                        .foregroundStyle(.tertiary)
                }
                Spacer(minLength: 12)
                Toggle(integration.title, isOn: Binding(
                    get: { enabled },
                    set: { model.setIntegration(integration, enabled: $0) }
                ))
                .labelsHidden()
                .toggleStyle(.switch)
                .disabled(model.isMutating || (!available && !enabled))
            }
            if !available {
                HStack(spacing: 8) {
                    Label("WhatsApp for Mac isn't installed", systemImage: "exclamationmark.circle")
                        .font(.callout)
                        .foregroundStyle(Palette.chromeYellow)
                    Button("Get WhatsApp") {
                        NSWorkspace.shared.open(WhatsAppOps.appStoreURL)
                    }
                    .buttonStyle(.link)
                }
                .padding(.leading, 38)
            }
            if let note = integration.note {
                Label(note, systemImage: integration == .shortcuts ? "exclamationmark.triangle" : "info.circle")
                    .font(.callout)
                    .foregroundStyle(integration == .shortcuts ? Palette.oxideOrange : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, 38)
            }
            if integration == .weather {
                WeatherShortcutStatus()
                    .padding(.leading, 38)
            }
            if integration == .whatsapp, available, enabled {
                WhatsAppSendStatus(model: model)
                    .padding(.leading, 38)
                WhatsAppVoiceSettings(model: model)
                    .padding(.leading, 38)
            }
            if enabled, !missing.isEmpty {
                HStack(spacing: 8) {
                    Label(
                        "Needs \(ListFormatter.localizedString(byJoining: missing.map(\.title)))",
                        systemImage: "exclamationmark.circle"
                    )
                    .font(.callout)
                    .foregroundStyle(Palette.chromeYellow)
                    Button("Review Permissions") {
                        model.settingsSelection = .permissions
                    }
                    .buttonStyle(.link)
                }
                .padding(.leading, 38)
            }
        }
        .padding(.vertical, 4)
        .accessibilityElement(children: .contain)
    }

    private var toolSummary: String {
        let count = model.toolCount(for: integration)
        return count == 1 ? "1 tool" : "\(count) tools"
    }
}

private struct AttachmentFoldersSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let folders = model.settings?.attachmentFolders ?? []
        Section {
            if folders.isEmpty {
                Text("No folders. Clients cannot attach local files to Mail drafts.")
                    .foregroundStyle(.secondary)
            }
            ForEach(folders, id: \.self) { path in
                HStack {
                    Image(systemName: "folder")
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text(path)
                        .font(.system(.body, design: .monospaced))
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .textSelection(.enabled)
                    Spacer()
                    Button {
                        model.removeAttachmentFolder(path)
                    } label: {
                        Label("Remove", systemImage: "minus.circle")
                            .labelStyle(.iconOnly)
                    }
                    .buttonStyle(.borderless)
                    .help("Stop allowing attachments from this folder")
                    .accessibilityLabel("Remove \(path)")
                    .disabled(model.isMutating)
                }
            }
            HStack {
                Spacer()
                Button("Add Folder…") {
                    chooseFolder()
                }
                .disabled(model.isMutating || folders.count >= 32)
            }
        } header: {
            Text("Mail attachment folders")
        } footer: {
            Text("Clients can attach files to Mail drafts only from these folders. Files elsewhere on your Mac are refused.")
        }
    }

    private func chooseFolder() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.prompt = "Allow Folder"
        panel.message = "Choose a folder that clients may attach files from."
        if panel.runModal() == .OK, let url = panel.url {
            model.addAttachmentFolder(url)
        }
    }
}
