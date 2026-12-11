import AppKit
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
            ICloudDriveFoldersSection(model: model)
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
                .disabled(model.isMutating)
            }
            if let note = integration.note {
                Label(note, systemImage: integration == .shortcuts ? "exclamationmark.triangle" : "info.circle")
                    .font(.callout)
                    .foregroundStyle(integration == .shortcuts ? Palette.oxideOrange : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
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

private struct ICloudDriveFoldersSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        let folders = model.settings?.icloudDriveFolders ?? []
        Section {
            if folders.isEmpty {
                Text("No approved folders. iCloud Drive tools return no files until you add one.")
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
                        model.removeICloudDriveFolder(path)
                    } label: {
                        Label("Remove", systemImage: "minus.circle")
                            .labelStyle(.iconOnly)
                    }
                    .buttonStyle(.borderless)
                    .help("Revoke iCloud Drive access to this folder")
                    .accessibilityLabel("Remove \(path)")
                    .disabled(model.isMutating)
                }
            }
            HStack {
                Spacer()
                Button("Add iCloud Drive Folder…") {
                    chooseFolder()
                }
                .disabled(model.isMutating || folders.count >= 32)
            }
        } header: {
            Text("iCloud Drive folders")
        } footer: {
            Text("Choose folders in iCloud Drive to make them available to clients granted this integration. Clients cannot access other folders. Cloud-only files start downloading when requested.")
        }
    }

    private func chooseFolder() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.prompt = "Allow Folder"
        panel.message = "Choose a folder in iCloud Drive that clients may browse and read."
        if panel.runModal() == .OK, let url = panel.url {
            model.addICloudDriveFolder(url)
        }
    }
}
