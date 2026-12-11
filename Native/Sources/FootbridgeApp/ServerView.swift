import AppKit
import Darwin
import SwiftUI

struct ServerSettings: View {
    @ObservedObject var model: AppModel

    var body: some View {
        Form {
            LocalServerSection(model: model)
            SleepSection(model: model)
            if let settings = model.settings {
                NetworkSection(model: model, saved: settings.network, localPort: settings.localPort)
                    .id(settings.network)
                RemoteSection(model: model, savedHostname: settings.remote.hostname)
                    .id(settings.remote.hostname)
            }
        }
        .formStyle(.grouped)
        .navigationTitle("Server")
    }
}

private struct LocalServerSection: View {
    @ObservedObject var model: AppModel
    @State private var port = ""

    var body: some View {
        let local = model.status?.local
        Section {
            LabeledContent("Status") {
                HStack(spacing: 6) {
                    StateDot(color: local?.running == true ? Palette.grassGreen : Palette.oxideOrange)
                    Text(local?.running == true ? "Listening on this Mac only" : "Not listening")
                }
            }
            if let error = local?.error, !error.isEmpty {
                Text(error)
                    .foregroundStyle(Palette.oxideOrange)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let url = local?.url, local?.running == true {
                LabeledContent("Endpoint") {
                    HStack(spacing: 8) {
                        Text(url)
                            .font(.system(.body, design: .monospaced))
                            .textSelection(.enabled)
                        Button("Copy") { model.copy(url) }
                    }
                }
            }
            LabeledContent("Port") {
                HStack(spacing: 8) {
                    TextField("Port", text: $port)
                        .labelsHidden()
                        .frame(width: 80)
                        .multilineTextAlignment(.trailing)
                        .onSubmit(apply)
                    Button("Apply", action: apply)
                        .disabled(!portChanged || model.isMutating)
                }
            }
            Toggle("Open Footbridge at login", isOn: Binding(
                get: { model.opensAtLogin },
                set: { model.setOpensAtLogin($0) }
            ))
            if model.loginItemNeedsApproval {
                HStack {
                    Text("Allow Footbridge in Login Items to finish turning this on.")
                        .foregroundStyle(Palette.chromeYellow)
                    Spacer()
                    Button("Open Login Items") { model.openLoginItemsSettings() }
                }
            }
            HStack {
                Spacer()
                Button("Stop Service", role: .destructive) { model.stopService() }
            }
        } header: {
            Text("This Mac")
        } footer: {
            Text("The local endpoint accepts connections only from this Mac. Every request still needs a client key. Stopping the service disconnects every client until you start it again.")
        }
        .onAppear { port = String(model.settings?.localPort ?? 39281) }
        .onChange(of: model.settings?.localPort) { _, newValue in
            if let newValue { port = String(newValue) }
        }
    }

    private var portChanged: Bool {
        guard let value = Int(port.trimmingCharacters(in: .whitespaces)) else { return false }
        return value != model.settings?.localPort
    }

    private func apply() {
        guard let value = Int(port.trimmingCharacters(in: .whitespaces)), (1024...65535).contains(value) else {
            model.errorMessage = "Choose a port between 1024 and 65535."
            return
        }
        model.setLocalPort(value)
    }
}

private struct SleepSection: View {
    @ObservedObject var model: AppModel

    var body: some View {
        Section {
            Toggle("Keep this Mac awake while plugged in", isOn: Binding(
                get: { model.keepsMacAwake },
                set: { model.setKeepsMacAwake($0) }
            ))
            if model.keepsMacAwake, !model.isOnAdapterPower {
                Text("Footbridge can only keep this Mac awake when it can confirm adapter power.")
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } header: {
            Text("Sleep")
        } footer: {
            Text("Clients can't connect, and new messages aren't detected, while the Mac is asleep. When this is on, the Mac doesn't go to sleep on its own while the service is on and the Mac is plugged in. The display can still turn off. Closing the lid or choosing Sleep still puts the Mac to sleep.")
        }
    }
}

private struct NetworkSection: View {
    @ObservedObject var model: AppModel
    let saved: NetworkSettings
    let localPort: Int

    @State private var draft: NetworkSettings
    @State private var port: String
    @State private var allowlist: String
    @State private var hostnames: String
    @State private var interfaces = NetworkInterface.current()

    init(model: AppModel, saved: NetworkSettings, localPort: Int) {
        self.model = model
        self.saved = saved
        self.localPort = localPort
        _draft = State(initialValue: saved)
        _port = State(initialValue: String(saved.port))
        _allowlist = State(initialValue: saved.allowlist.joined(separator: "\n"))
        _hostnames = State(initialValue: saved.hostnames.joined(separator: ", "))
    }

    var body: some View {
        let status = model.status?.network
        Section {
            Toggle("Allow connections from other devices", isOn: $draft.enabled)

            Picker("Address", selection: $draft.address) {
                if draft.address.isEmpty {
                    Text("Choose an address").tag("")
                }
                ForEach(interfaces) { interface in
                    Text("\(interface.address) (\(interface.name))").tag(interface.address)
                }
                if !draft.address.isEmpty, !interfaces.contains(where: { $0.address == draft.address }) {
                    Text("\(draft.address) (not on this Mac now)").tag(draft.address)
                }
            }
            .onAppear { interfaces = NetworkInterface.current() }

            LabeledContent("Port") {
                TextField("Port", text: $port)
                    .labelsHidden()
                    .frame(width: 80)
                    .multilineTextAlignment(.trailing)
            }

            Picker("Encryption", selection: $draft.tlsMode) {
                Text("HTTPS with a Footbridge certificate").tag("self_signed")
                Text("HTTPS with my certificate").tag("custom")
                Text("None; my network path is already encrypted").tag("encrypted_path")
            }
            if draft.tlsMode == "custom" {
                FileChooserRow(title: "Certificate", path: Binding(
                    get: { draft.certFile ?? "" },
                    set: { draft.certFile = $0.isEmpty ? nil : $0 }
                ))
                FileChooserRow(title: "Private key", path: Binding(
                    get: { draft.keyFile ?? "" },
                    set: { draft.keyFile = $0.isEmpty ? nil : $0 }
                ))
            }
            if draft.tlsMode == "encrypted_path" {
                Label("Requests and keys cross the network unencrypted between the client and the VPN or tunnel endpoint. Use this only on an interface that belongs to an encrypted VPN, such as WireGuard.", systemImage: "exclamationmark.triangle")
                    .foregroundStyle(Palette.oxideOrange)
                    .fixedSize(horizontal: false, vertical: true)
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Allowed devices")
                TextEditor(text: $allowlist)
                    .font(.system(.body, design: .monospaced))
                    .frame(minHeight: 70)
                    .scrollContentBackground(.hidden)
                    .padding(4)
                    .background(.quaternary.opacity(0.4), in: RoundedRectangle(cornerRadius: 6))
                    .accessibilityLabel("Allowed devices")
                Text(allowlistEntries.isEmpty
                     ? "No entries: every device is refused. Add one IPv4 or IPv6 address or CIDR range per line, such as 192.168.1.20 or 10.0.8.0/24."
                     : "One IPv4 or IPv6 address or CIDR range per line. Other devices are refused before authentication.")
                    .font(.caption)
                    .foregroundStyle(allowlistEntries.isEmpty ? Palette.chromeYellow : .secondary)
            }

            LabeledContent("Extra hostnames") {
                TextField("Hostnames", text: $hostnames, prompt: Text("mac.lan, studio.local"))
                    .labelsHidden()
            }

            HStack {
                if let error = status?.error, !error.isEmpty {
                    Text(error)
                        .foregroundStyle(Palette.oxideOrange)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer()
                Button("Revert") { revert() }
                    .disabled(!hasChanges)
                Button("Apply") { apply() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!hasChanges || model.isMutating)
            }

            if let status, status.running, let url = status.url {
                LabeledContent("Endpoint") {
                    HStack(spacing: 8) {
                        Text(url)
                            .font(.system(.body, design: .monospaced))
                            .textSelection(.enabled)
                        Button("Copy") { model.copy(url) }
                    }
                }
                if let fingerprint = status.certificateSha256 {
                    LabeledContent("Certificate SHA-256") {
                        Text(fingerprint)
                            .font(.system(.caption, design: .monospaced))
                            .textSelection(.enabled)
                            .multilineTextAlignment(.trailing)
                    }
                }
            }
        } header: {
            Text("Private network")
        } footer: {
            Text("Footbridge listens only on the address you choose and refuses devices outside the allowed list; each request still needs a client key. Network isolation, such as a VLAN, is set up on your router or switch. Footbridge cannot create or verify it. With a Footbridge certificate, compare the fingerprint above when a client first connects.")
        }
    }

    private var allowlistEntries: [String] {
        allowlist.split(whereSeparator: { $0.isNewline || $0 == "," })
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.isEmpty }
    }

    private var hostnameEntries: [String] {
        hostnames.split(whereSeparator: { $0 == "," || $0.isWhitespace })
            .map(String.init)
            .filter { !$0.isEmpty }
    }

    private var candidate: NetworkSettings? {
        guard let portValue = Int(port.trimmingCharacters(in: .whitespaces)) else { return nil }
        var next = draft
        next.port = portValue
        next.allowlist = allowlistEntries
        next.hostnames = hostnameEntries
        if next.tlsMode != "custom" {
            next.certFile = nil
            next.keyFile = nil
        }
        return next
    }

    private var hasChanges: Bool {
        candidate != saved
    }

    private func revert() {
        draft = saved
        port = String(saved.port)
        allowlist = saved.allowlist.joined(separator: "\n")
        hostnames = saved.hostnames.joined(separator: ", ")
    }

    private func apply() {
        guard let next = candidate else {
            model.errorMessage = "Choose a port between 1024 and 65535."
            return
        }
        if next.enabled, next.address.isEmpty {
            model.errorMessage = "Choose the address Footbridge should listen on."
            return
        }
        if next.port == localPort {
            model.errorMessage = "The private-network port must differ from the local port (\(localPort))."
            return
        }
        model.setNetwork(next)
    }
}

private struct RemoteSection: View {
    @ObservedObject var model: AppModel
    let savedHostname: String

    @State private var hostname: String
    @State private var confirmingForget = false

    init(model: AppModel, savedHostname: String) {
        self.model = model
        self.savedHostname = savedHostname
        _hostname = State(initialValue: savedHostname)
    }

    var body: some View {
        let remote = model.remote
        Section {
            Toggle("Allow connections from the internet", isOn: Binding(
                get: { remote?.enabled ?? model.settings?.remote.enabled ?? false },
                set: { model.setRemote(enabled: $0) }
            ))
            .disabled(model.isMutating || remote?.state == "stopping")

            if let remote {
                LabeledContent("Status") {
                    HStack(spacing: 6) {
                        StateDot(color: remote.tint)
                        Text(remote.label)
                    }
                }
                .accessibilityElement(children: .combine)

                if let message = remote.message, !message.isEmpty {
                    Text(message)
                        .foregroundStyle(remote.state == "error" ? Palette.oxideOrange : .primary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                guidance(for: remote)

                if remote.isOnline, let url = remote.url {
                    LabeledContent("Endpoint") {
                        HStack(spacing: 8) {
                            Text(url)
                                .font(.system(.body, design: .monospaced))
                                .textSelection(.enabled)
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Button("Copy") { model.copy(url) }
                        }
                    }
                }
            }

            LabeledContent("Device name") {
                HStack(spacing: 8) {
                    TextField("Device name", text: $hostname, prompt: Text("footbridge"))
                        .labelsHidden()
                        .frame(width: 180)
                        .onSubmit(applyHostname)
                    Button("Apply", action: applyHostname)
                        .disabled(!hostnameChanged || model.isMutating)
                }
            }
            if !hostnameValid {
                Text("Use 1 to 63 letters, digits, or hyphens, without a hyphen at the start or end.")
                    .font(.caption)
                    .foregroundStyle(Palette.oxideOrange)
            }

            Toggle("Turn on when Footbridge opens", isOn: Binding(
                get: { remote?.autoStart ?? model.settings?.remote.autoStart ?? false },
                set: { model.setRemote(autoStart: $0) }
            ))
            .disabled(model.isMutating || remote?.signedIn != true)
            if remote?.signedIn != true {
                Text("Available after this Mac has signed in to Tailscale once.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            HStack {
                Spacer()
                Button("Forget This Mac…", role: .destructive) { confirmingForget = true }
                    .disabled(model.isMutating || (remote?.hasIdentity != true && remote?.signedIn != true))
            }
        } header: {
            Text("Public remote access")
        } footer: {
            VStack(alignment: .leading, spacing: 6) {
                Text("Gives this Mac a public HTTPS address through Tailscale Funnel. You need a Tailscale account. The first time, sign in from this page, then turn on HTTPS certificates and allow Funnel for this device in the Tailscale admin console. The address ends in your tailnet's ts.net name and appears in public certificate logs.")
                Text("Encryption ends on this Mac: Tailscale relays requests without reading them, but sees the device name, client IP addresses, and the timing and volume of traffic. Every request still needs a client key or an approved sign-in. The private-network device list does not apply here, because Footbridge cannot verify a public client's address. Funnel is a beta service with bandwidth limits.")
            }
        }
        .confirmationDialog("Forget this Mac's remote access?", isPresented: $confirmingForget) {
            Button("Forget This Mac", role: .destructive) { model.forgetRemote() }
        } message: {
            Text("Footbridge turns remote access off, signs this Mac out of Tailscale, and deletes its stored identity and certificates. The public address stops working, and you will need to sign in again to use it.")
        }
    }

    @ViewBuilder
    private func guidance(for remote: RemoteStatus) -> some View {
        switch remote.state {
        case "needs_login" where remote.authUrl != nil:
            HStack(alignment: .firstTextBaseline) {
                Text("Sign in to Tailscale in your browser to connect this Mac. Nothing is public until sign-in finishes and Funnel is allowed.")
                    .fixedSize(horizontal: false, vertical: true)
                Spacer()
                Button("Sign In in Browser") { model.openRemoteSignIn() }
                    .keyboardShortcut(.defaultAction)
            }
        case "needs_login":
            Text("Waiting for Tailscale to provide a sign-in link.")
                .foregroundStyle(.secondary)
        case "needs_machine_approval":
            HStack(alignment: .firstTextBaseline) {
                Text("Your tailnet requires an administrator to approve new devices.")
                    .fixedSize(horizontal: false, vertical: true)
                Spacer()
                Button("Open Admin Console") { open(TailscaleConsole.machines) }
            }
        case "blocked" where remote.needsTailnetSetting:
            HStack(alignment: .firstTextBaseline) {
                Spacer()
                if remote.problem == "https_disabled" {
                    Button("Open DNS Settings") { open(TailscaleConsole.dns) }
                } else {
                    Button("Open Access Controls") { open(TailscaleConsole.accessControls) }
                }
            }
        default:
            EmptyView()
        }
    }

    private func open(_ url: URL) {
        NSWorkspace.shared.open(url)
    }

    private var trimmedHostname: String {
        hostname.trimmingCharacters(in: .whitespaces).lowercased()
    }

    private var hostnameValid: Bool {
        let name = trimmedHostname
        guard !name.isEmpty, name.count <= 63, !name.hasPrefix("-"), !name.hasSuffix("-") else { return name.isEmpty }
        return name.allSatisfy { ($0.isASCII && ($0.isLetter || $0.isNumber)) || $0 == "-" }
    }

    private var hostnameChanged: Bool {
        hostnameValid && !trimmedHostname.isEmpty && trimmedHostname != savedHostname
    }

    private func applyHostname() {
        guard hostnameChanged else { return }
        model.setRemote(hostname: trimmedHostname)
    }
}

private enum TailscaleConsole {
    static let machines = URL(string: "https://login.tailscale.com/admin/machines")!
    static let dns = URL(string: "https://login.tailscale.com/admin/dns")!
    static let accessControls = URL(string: "https://login.tailscale.com/admin/acls/file")!
}

extension RemoteStatus {
    var tint: Color {
        switch state {
        case "online": Palette.grassGreen
        case "off": .secondary
        case "error": Palette.oxideOrange
        default: needsAttention ? Palette.chromeYellow : Palette.teal
        }
    }
}

private struct FileChooserRow: View {
    let title: String
    @Binding var path: String

    var body: some View {
        LabeledContent(title) {
            HStack(spacing: 8) {
                Text(path.isEmpty ? "None" : path)
                    .font(.system(.callout, design: .monospaced))
                    .foregroundStyle(path.isEmpty ? .secondary : .primary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                Button("Choose…") {
                    let panel = NSOpenPanel()
                    panel.canChooseFiles = true
                    panel.canChooseDirectories = false
                    panel.allowsMultipleSelection = false
                    panel.message = "Choose the PEM-encoded \(title.lowercased()) file."
                    if panel.runModal() == .OK, let url = panel.url {
                        path = url.path
                    }
                }
            }
        }
    }
}

struct NetworkInterface: Identifiable, Hashable {
    let name: String
    let address: String
    var id: String { address }

    /// Lists this Mac's active, non-loopback interface addresses.
    static func current() -> [NetworkInterface] {
        var head: UnsafeMutablePointer<ifaddrs>?
        guard getifaddrs(&head) == 0, let first = head else { return [] }
        defer { freeifaddrs(head) }
        var results: [NetworkInterface] = []
        var cursor: UnsafeMutablePointer<ifaddrs>? = first
        while let entry = cursor {
            defer { cursor = entry.pointee.ifa_next }
            let flags = Int32(entry.pointee.ifa_flags)
            guard flags & IFF_UP != 0, flags & IFF_LOOPBACK == 0, let socketAddress = entry.pointee.ifa_addr else {
                continue
            }
            let family = Int32(socketAddress.pointee.sa_family)
            guard family == AF_INET || family == AF_INET6 else { continue }
            var host = [CChar](repeating: 0, count: Int(NI_MAXHOST))
            let length = socklen_t(family == AF_INET ? MemoryLayout<sockaddr_in>.size : MemoryLayout<sockaddr_in6>.size)
            guard getnameinfo(socketAddress, length, &host, socklen_t(host.count), nil, 0, NI_NUMERICHOST) == 0 else {
                continue
            }
            let address = String(cString: host)
            // Link-local IPv6 addresses need a zone and are not useful as a listening address here.
            if address.lowercased().hasPrefix("fe80:") { continue }
            let name = String(cString: entry.pointee.ifa_name)
            results.append(NetworkInterface(name: name, address: address))
        }
        return results.sorted { lhs, rhs in
            let lhsV4 = !lhs.address.contains(":")
            let rhsV4 = !rhs.address.contains(":")
            if lhsV4 != rhsV4 { return lhsV4 }
            return (lhs.name, lhs.address) < (rhs.name, rhs.address)
        }
    }
}
