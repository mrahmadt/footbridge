import AppKit
import SwiftUI

struct AboutSettings: View {
    @ObservedObject var updates: ReleaseUpdates

    var body: some View {
        Form {
            Section {
                HStack(spacing: 14) {
                    Image(nsImage: NSApp.applicationIconImage)
                        .resizable()
                        .frame(width: 56, height: 56)
                        .accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 3) {
                        Text("Footbridge")
                            .font(.title2.weight(.semibold))
                        Text(versionLabel)
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                    }
                }
                Text("Connect MCP clients to the Apple apps you choose on this Mac.")
                Link("Footbridge on GitHub", destination: ReleaseUpdates.repository)
            }
            Section {
                Toggle("Automatically check for updates", isOn: Binding(get: { updates.automatic }, set: updates.setAutomatic))
                if updates.supportsInstallation {
                    Toggle("Download and install updates automatically", isOn: Binding(
                        get: { updates.automaticallyInstalls }, set: updates.setAutomaticallyInstalls
                    ))
                    .disabled(!updates.automatic)
                } else if let tag = updates.availableTag, let url = updates.availableReleaseURL {
                    LabeledContent("Update available: \(tag)") {
                        Link("View Release on GitHub", destination: url)
                    }
                }
                if let message = updates.message {
                    Text(message)
                        .foregroundStyle(.secondary)
                }
                Button(updates.checking ? "Checking…" : "Check Now") {
                    Task { await updates.check() }
                }
                .disabled(updates.checking || !updates.canCheck)
            } header: {
                Text("Software updates")
            } footer: {
                if updates.supportsInstallation {
                    Text("With automatic installation on, signed updates download in the background and install when you quit. To update sooner, choose Check Now.")
                } else {
                    Text("This testing build can check GitHub for new versions, but won’t replace itself. Automatic installation is available in release builds.")
                }
            }
        }
        .formStyle(.grouped)
        .padding(24)
        .navigationTitle("About")
    }

    private var versionLabel: String {
        guard let version = updates.version else { return "Version unavailable" }
        if let build = updates.build { return "Version \(version) (build \(build))" }
        return "Version \(version)"
    }
}
