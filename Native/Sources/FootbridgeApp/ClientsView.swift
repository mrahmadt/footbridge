import AppKit
import SwiftUI
import FootbridgeNative

struct ClientsSettings: View {
    @ObservedObject var model: AppModel
    @State private var path: [String] = []
    @State private var creating = false

    var body: some View {
        NavigationStack(path: $path) {
            Form {
                Section {
                    if model.clients.isEmpty {
                        VStack(alignment: .leading, spacing: 6) {
                            Text("No clients yet")
                                .fontWeight(.medium)
                            Text("Create a client for each app that connects to Footbridge, such as an AI assistant or an automation. Each client gets its own key and only the integrations you choose.")
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .padding(.vertical, 4)
                    }
                    ForEach(sortedClients) { client in
                        NavigationLink(value: client.id) {
                            ClientRow(client: client, model: model)
                        }
                    }
                } header: {
                    HStack {
                        Text("Clients")
                        Spacer()
                        Button("New Client…") {
                            creating = true
                        }
                        .disabled(model.isMutating)
                    }
                }

                OAuthConnectionsSection(model: model)

                Section {
                    Toggle("Show interactive results", isOn: Binding(
                        get: { model.status?.interactiveUiDefault ?? true },
                        set: { model.setInteractiveDefault($0) }
                    ))
                    .disabled(model.isMutating)
                } header: {
                    Text("Default for clients")
                } footer: {
                    Text("Clients that support MCP Apps show Mail, Calendar, Notes, and Reminders results as interactive cards. Every client also gets plain results. Clients set to their own preference keep it when this default changes.")
                }
            }
            .formStyle(.grouped)
            .navigationTitle("Clients")
            .navigationDestination(for: String.self) { id in
                Group {
                    if let client = model.clients.first(where: { $0.id == id }) {
                        ClientDetail(client: client, model: model) {
                            path.removeAll()
                        }
                    } else {
                        Text("This client was deleted.")
                            .foregroundStyle(.secondary)
                            .frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                }
                .backBar("Clients") { path.removeAll() }
            }
        }
        .sheet(isPresented: $creating) {
            NewClientSheet(model: model)
        }
    }

    private var sortedClients: [ClientInfo] {
        model.clients.sorted { lhs, rhs in
            if lhs.active != rhs.active { return lhs.active }
            return lhs.name.localizedStandardCompare(rhs.name) == .orderedAscending
        }
    }
}

private struct ClientRow: View {
    let client: ClientInfo
    @ObservedObject var model: AppModel

    var body: some View {
        HStack(spacing: 12) {
            StateDot(color: dotColor)
            VStack(alignment: .leading, spacing: 3) {
                Text(client.name)
                    .fontWeight(.medium)
                    .foregroundStyle(client.active ? .primary : .secondary)
                Text(detail)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: 12)
            HStack(spacing: 6) {
                ForEach(client.grantedIntegrations) { integration in
                    IntegrationIcon(integration: integration, size: 14)
                        .saturation(model.isIntegrationEnabled(integration) ? 1 : 0)
                        .opacity(model.isIntegrationEnabled(integration) ? 1 : 0.5)
                        .help("\(integration.title): \(client.access(to: integration).title)")
                }
            }
            .accessibilityHidden(true)
        }
        .padding(.vertical, 2)
        .accessibilityElement(children: .combine)
        .accessibilityLabel(accessibilityText)
    }

    private var dotColor: Color {
        if !client.active { return .secondary }
        return client.recentlyActive ? Palette.grassGreen : Palette.paper
    }

    private var detail: String {
        if !client.active { return "Revoked" }
        return ClientFormatting.lastUse(client)
    }

    private var accessibilityText: String {
        let grants = client.grantedIntegrations.map { "\($0.title), \(client.access(to: $0).title)" }
        let access = grants.isEmpty ? "no integrations" : ListFormatter.localizedString(byJoining: grants)
        return "\(client.name), \(detail), \(access)"
    }
}

enum ClientFormatting {
    static func lastUse(_ client: ClientInfo) -> String {
        guard let last = client.lastUsedAt else { return "Never connected" }
        let relative = RelativeDateTimeFormatter()
        relative.unitsStyle = .full
        let when = relative.localizedString(for: last, relativeTo: Date())
        let via = client.lastVia.map { " via \(transportName($0))" } ?? ""
        return client.recentlyActive ? "Connected\(via), last request \(when)" : "Last used \(when)\(via)"
    }

    /// Describes the engine's "via" value, such as "local" or "network/dispatch".
    static func transportName(_ via: String) -> String {
        let parts = via.split(separator: "/", maxSplits: 1).map(String.init)
        let listener: String
        switch parts.first ?? via {
        case "local": listener = "this Mac"
        case "network": listener = "private network"
        case "remote": listener = "remote access"
        default: listener = parts.first ?? via
        }
        if parts.count > 1, parts[1] == "dispatch" {
            return "\(listener), low-context"
        }
        return listener
    }
}

private struct ClientDetail: View {
    let client: ClientInfo
    @ObservedObject var model: AppModel
    let onDeleted: () -> Void

    @State private var name = ""
    @State private var confirmation: Confirmation?

    private enum Confirmation: Identifiable {
        case rotate, revoke, delete
        var id: Self { self }
    }

    var body: some View {
        Form {
            Section("Client") {
                TextField("Name", text: $name)
                    .onSubmit(commitName)
                    .disabled(model.isMutating)
                LabeledContent("Status", value: client.active ? "Active" : "Revoked")
                LabeledContent("Activity", value: client.active ? ClientFormatting.lastUse(client) : "Revoked")
                LabeledContent("Created", value: client.createdAt.formatted(date: .abbreviated, time: .shortened))
            }

            Section {
                ForEach(Integration.allCases) { integration in
                    ClientIntegrationAccessRow(integration: integration, client: client, model: model)
                }
            } header: {
                Text("Allowed integrations")
            } footer: {
                Text("Read Only allows searching and reading, but not changing content or opening it in an app. Full Access also allows supported changes. Changes apply to this client's next request, including connections that are already open.")
            }

            if client.isGranted(.icloud_drive) {
                ICloudDriveFolderSection(
                    folders: client.icloudDriveFolders ?? [],
                    allowSharing: Binding(
                        get: { client.icloudDriveShare ?? false },
                        set: { model.setICloudDriveShare($0, for: client) }
                    ),
                    disabled: !client.active || model.isMutating,
                    onAdd: { model.addICloudDriveFolder($0, for: client) },
                    onRemove: { model.removeICloudDriveFolder($0, for: client) }
                )
            }

            if client.isGranted(.location) {
                LocationPrecisionSection(
                    precision: Binding(
                        get: { client.locationPrecision ?? .precise },
                        set: { model.setLocationPrecision($0, for: client) }
                    ),
                    disabled: !client.active || model.isMutating
                )
            }

            Section {
                Picker("Interactive results", selection: Binding(
                    get: { client.interactiveUi },
                    set: { model.setPreferences(for: client, interactiveUI: $0, lowContext: client.lowContext) }
                )) {
                    Text("Use default (\(model.status?.interactiveUiDefault ?? true ? "On" : "Off"))")
                        .tag(InteractiveUIPreference.inherit)
                    Text("On").tag(InteractiveUIPreference.on)
                    Text("Off").tag(InteractiveUIPreference.off)
                }
                Toggle("Low-context mode", isOn: Binding(
                    get: { client.lowContext },
                    set: { model.setPreferences(for: client, interactiveUI: client.interactiveUi, lowContext: $0) }
                ))
            } header: {
                Text("Results")
            } footer: {
                Text("Low-context mode replaces the full tool list with two tools that find and run tools on demand, which keeps the client's context small. Interactive results are not available in low-context mode; the client gets plain results instead.")
            }
            .disabled(!client.active || model.isMutating)

            Section {
                if client.active {
                    LabeledContent("Local endpoint") {
                        Text(model.localURL ?? "Service not listening")
                            .font(.system(.body, design: .monospaced))
                            .textSelection(.enabled)
                    }
                    HStack {
                        Button("Rotate Key…") { confirmation = .rotate }
                        Button("Revoke…") { confirmation = .revoke }
                        Spacer()
                    }
                    .disabled(model.isMutating)
                } else {
                    Text("This client's key no longer works. Delete it to remove it from the list.")
                        .foregroundStyle(.secondary)
                    HStack {
                        Button("Delete Client…", role: .destructive) { confirmation = .delete }
                            .disabled(model.isMutating)
                        Spacer()
                    }
                }
            } header: {
                Text("Access")
            } footer: {
                Text("Keys are shown once, when created or rotated. Footbridge stores only a hash, so a lost key must be rotated. To delete a client, revoke it first.")
            }
        }
        .formStyle(.grouped)
        .navigationTitle(client.name)
        .onAppear { name = client.name }
        .onChange(of: client.name) { _, newValue in name = newValue }
        .confirmationDialog(
            dialogTitle,
            isPresented: Binding(get: { confirmation != nil }, set: { if !$0 { confirmation = nil } }),
            presenting: confirmation
        ) { kind in
            switch kind {
            case .rotate:
                Button("Rotate Key") { model.rotateKey(for: client) }
            case .revoke:
                Button("Revoke", role: .destructive) { model.revoke(client) }
            case .delete:
                Button("Delete", role: .destructive) {
                    model.delete(client)
                    onDeleted()
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: { kind in
            switch kind {
            case .rotate:
                Text("The current key stops working immediately. Update the client with the new key.")
            case .revoke:
                Text("The key stops working immediately and cannot be restored. Requests already handed to an Apple app finish.")
            case .delete:
                Text("The client and its settings are removed from Footbridge. This can't be undone.")
            }
        }
    }

    private var dialogTitle: String {
        switch confirmation {
        case .rotate: "Rotate the key for \(client.name)?"
        case .revoke: "Revoke \(client.name)?"
        case .delete: "Delete \(client.name)?"
        case nil: ""
        }
    }

    private func commitName() {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.utf8.count <= 80 else {
            name = client.name
            return
        }
        model.rename(client, to: trimmed)
    }
}

struct IntegrationAccessControl<Label: View>: View {
    let integration: Integration
    @Binding var access: IntegrationAccess
    let label: () -> Label

    var body: some View {
        if integration.supportsAccessLevels {
            Picker(selection: $access, label: label()) {
                ForEach(IntegrationAccess.allCases) { Text($0.title).tag($0) }
            }
            .pickerStyle(.menu)
        } else {
            Toggle(isOn: Binding(
                get: { access != .off },
                set: { access = $0 ? .full : .off }
            ), label: label)
            .toggleStyle(.switch)
        }
    }
}

private struct ClientIntegrationAccessRow: View {
    let integration: Integration
    let client: ClientInfo
    @ObservedObject var model: AppModel

    var body: some View {
        let globallyEnabled = model.isIntegrationEnabled(integration)
        IntegrationAccessControl(integration: integration, access: Binding(
            get: { client.access(to: integration) },
            set: { model.setAccess(integration, access: $0, for: client) }
        )) {
            HStack(spacing: 10) {
                IntegrationIcon(integration: integration, size: 16)
                    .frame(width: 20)
                    .foregroundStyle(.secondary)
                VStack(alignment: .leading, spacing: 2) {
                    Text(integration.title)
                    if !model.isAvailable(integration) {
                        Text("WhatsApp for Mac isn't installed")
                            .font(.caption)
                            .foregroundStyle(Palette.chromeYellow)
                    } else if !globallyEnabled {
                        Text("Off for all clients in Integrations")
                            .font(.caption)
                            .foregroundStyle(Palette.chromeYellow)
                    } else if integration == .shortcuts {
                        Text("Broad trust: shortcuts can reach other apps and files")
                            .font(.caption)
                            .foregroundStyle(Palette.oxideOrange)
                    } else if integration == .icloud_drive, client.isGranted(integration), (client.icloudDriveFolders ?? []).isEmpty {
                        Text("Choose folders below")
                            .font(.caption)
                            .foregroundStyle(Palette.chromeYellow)
                    }
                }
            }
        }
        .disabled(!client.active || model.isMutating || (!model.isAvailable(integration) && client.access(to: integration) == .off))
    }
}

/// Chooses whether Location gives this client the Mac's precise or approximate position.
private struct LocationPrecisionSection: View {
    @Binding var precision: LocationPrecision
    var disabled: Bool

    var body: some View {
        Section {
            Picker("Location precision", selection: $precision) {
                ForEach(LocationPrecision.allCases) { Text($0.title).tag($0) }
            }
            .disabled(disabled)
        } footer: {
            Text("Approximate gives this client the area the Mac is in, not its exact position. It's accurate to about 5 km and can be up to 20 minutes old.")
        }
    }
}

private struct NewClientSheet: View {
    @ObservedObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var access: [Integration: IntegrationAccess] = [:]
    @State private var icloudDriveFolders: [String] = []
    @State private var icloudDriveShare = false
    @State private var locationPrecision: LocationPrecision = .precise

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Form {
                Section {
                    TextField("Name", text: $name, prompt: Text("For example, Claude Desktop"))
                } footer: {
                    Text("Use a name that tells you which app or device holds the key.")
                }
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
                    if grants.contains(.shortcuts) {
                        Text("Shortcuts is a broad trust grant. A shortcut can reach other apps, files, and network services even when this client is not allowed to use those integrations directly.")
                            .foregroundStyle(Palette.oxideOrange)
                    } else {
                        Text("All integrations start Off. Read Only is recommended: it lets this client search and read without making changes. Choose Full Access only where changes are needed.")
                    }
                }
                if grants.contains(.icloud_drive) {
                    ICloudDriveFolderSection(
                        folders: icloudDriveFolders,
                        allowSharing: $icloudDriveShare,
                        disabled: model.isMutating,
                        onAdd: { url in
                            if let path = model.iCloudDriveFolderPath(url), !icloudDriveFolders.contains(path), icloudDriveFolders.count < 32 {
                                icloudDriveFolders.append(path)
                            }
                        },
                        onRemove: { path in icloudDriveFolders.removeAll { $0 == path } }
                    )
                }
                if grants.contains(.location) {
                    LocationPrecisionSection(precision: $locationPrecision, disabled: model.isMutating)
                }
            }
            .formStyle(.grouped)

            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button("Create Client") {
                    model.createClient(
                        name: name,
                        access: access,
                        icloudDriveFolders: icloudDriveFolders,
                        icloudDriveShare: icloudDriveShare,
                        locationPrecision: locationPrecision
                    )
                    dismiss()
                }
                .keyboardShortcut(.defaultAction)
                .disabled(!isValid || model.isMutating)
            }
            .padding(20)
        }
        .frame(width: 480, height: 560)
    }

    private var isValid: Bool {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        return !trimmed.isEmpty && trimmed.utf8.count <= 80
    }

    private var grants: Set<Integration> {
        Set(access.filter { $0.value != .off }.map(\.key))
    }
}

private struct ICloudDriveFolderSection: View {
    let folders: [String]
    @Binding var allowSharing: Bool
    let disabled: Bool
    let onAdd: (URL) -> Void
    let onRemove: (String) -> Void

    var body: some View {
        Section {
            if folders.isEmpty {
                Text("No folders yet. This client can't see any iCloud Drive files until you add one.")
                    .foregroundStyle(.secondary)
            }
            ForEach(folders, id: \.self) { path in
                HStack {
                    Image(systemName: "folder")
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text(ICloudDriveOps.displayPath(path))
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .help(path)
                    Spacer()
                    Button {
                        onRemove(path)
                    } label: {
                        Label("Remove", systemImage: "minus.circle")
                            .labelStyle(.iconOnly)
                    }
                    .buttonStyle(.borderless)
                    .help("Stop sharing this folder with this client")
                    .accessibilityLabel("Remove \(ICloudDriveOps.displayPath(path))")
                }
            }
            HStack {
                Spacer()
                Button("Add Folder…", action: chooseFolder)
                    .disabled(folders.count >= 32)
            }
            Toggle("Allow sharing", isOn: $allowSharing)
        } header: {
            Text("iCloud Drive folders")
        } footer: {
            Text("This client can read and search only these folders and what's inside them. Choose iCloud Drive itself to share all of it, including app folders such as Pages. With Full Access, it can also create, upload, rename, move, copy, and move files and folders to the Trash here. When explicitly asked to replace a file, it moves the old file to the Trash first. It can't edit files in place, replace folders or packages, or empty the Trash. Allow sharing is separate: even with Read Only access, it lets this client create public links that anyone holding the link can download until expiry (up to 7 days). Sharing works only while Remote access is on.")
        }
        .disabled(disabled)
    }

    private func chooseFolder() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.directoryURL = ICloudDriveOps.iCloudDriveURL
        panel.prompt = "Share Folder"
        panel.message = "Choose iCloud Drive or a folder inside it."
        if panel.runModal() == .OK, let url = panel.url {
            onAdd(url)
        }
    }
}

struct KeyRevealView: View {
    let reveal: KeyReveal
    @ObservedObject var model: AppModel
    @State private var format = Format.http
    @State private var copied: String?
    @State private var setupStatus: String?
    @State private var showingChatGPTRequirements = false

    private enum Format: String, CaseIterable, Identifiable {
        case http, stdio
        var id: Self { self }
        var title: String { self == .http ? "HTTP" : "stdio" }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 6) {
                Text(reveal.rotated ? "New key for \(reveal.clientName)" : "Key for \(reveal.clientName)")
                    .font(.title2.weight(.semibold))
                Text("Copy it now. Footbridge cannot show this key again. \(reveal.rotated ? "The previous key has stopped working." : "")")
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack(spacing: 10) {
                Text(reveal.apiKey)
                    .font(.system(.body, design: .monospaced))
                    .textSelection(.enabled)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 7)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 6))
                copyButton("Copy Key", text: reveal.apiKey)
            }

            VStack(alignment: .leading, spacing: 8) {
                Picker("Client configuration", selection: $format) {
                    ForEach(Format.allCases) { Text($0.title).tag($0) }
                }
                .pickerStyle(.segmented)
                .fixedSize()
                Text(format == .http
                     ? "For clients that connect over HTTP with a bearer token. The service must be running."
                     : "For clients that launch a local command. The bundled helper connects to the running service.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                ScrollView {
                    Text(configuration)
                        .font(.system(.callout, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(10)
                }
                .frame(height: 170)
                .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 6))
                HStack {
                    Text("Connect writes a local configuration, backs up existing settings, and stores the key in that file.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    copyButton("Copy Configuration", text: configuration)
                    Menu("Connect in…") {
                        ForEach(MCPClientConfigTarget.allCases) { target in
                            Button(target.title) { install(target) }
                        }
                        Divider()
                        Button("ChatGPT…") { showingChatGPTRequirements = true }
                    }
                }
                if let setupStatus {
                    Text(setupStatus)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
            }

            HStack {
                Spacer()
                Button("Done") { model.dismissKeyReveal() }
                    .keyboardShortcut(.defaultAction)
            }
        }
        .padding(24)
        .frame(width: 560)
        .alert("ChatGPT uses remote MCP connections", isPresented: $showingChatGPTRequirements) {
            Button("OK", role: .cancel) {}
        } message: {
            Text("ChatGPT cannot connect to this Mac's local stdio server. It requires a reachable HTTPS MCP endpoint or an approved tunnel, plus an eligible ChatGPT workspace and permission to add a custom app. Configure it in ChatGPT; Footbridge does not change ChatGPT settings.")
        }
    }

    private var configuration: String {
        format == .http ? reveal.httpConfiguration : reveal.stdioConfiguration
    }

    private func copyButton(_ title: String, text: String) -> some View {
        Button(copied == title ? "Copied" : title) {
            model.copy(text)
            copied = title
        }
    }

    private func install(_ target: MCPClientConfigTarget) {
        do {
            let result = try MCPClientConfigInstaller.install(
                target: target,
                apiKey: reveal.apiKey,
                enginePath: model.engineExecutableURL.path
            )
            let backup = result.backupURL.map { " Backup: \($0.path)." } ?? " No previous file needed a backup."
            setupStatus = "\(target.title) is configured at \(result.configurationURL.path). Restart it to load the server.\(backup) The key is stored in this file, protected with macOS permissions."
        } catch {
            setupStatus = error.localizedDescription
        }
    }
}
