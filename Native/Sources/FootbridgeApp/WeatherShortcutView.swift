import AppKit
import FootbridgeNative
import SwiftUI

/// Shows whether the "Footbridge Weather" shortcut is in the owner's library,
/// and adds it: Footbridge signs the shortcut on this Mac and opens it in
/// Shortcuts, where the owner clicks Add Shortcut.
struct WeatherShortcutStatus: View {
    private enum Phase: Equatable {
        case checking
        case installed
        case missing
        case duplicates(Int)
        case waiting
        case preparing
        case setupNeeded([String])
        case failed(String)
    }

    @State private var state: Phase = .checking

    var body: some View {
        HStack(spacing: 8) {
            switch state {
            case .checking:
                ProgressView().controlSize(.small)
                Text("Checking for the \(WeatherOps.shortcutName) shortcut…")
                    .foregroundStyle(.secondary)
            case .installed:
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 8) {
                        Label("\(WeatherOps.shortcutName) shortcut added", systemImage: "checkmark.circle")
                            .foregroundStyle(.secondary)
                        Button("Run Permission Setup", action: prepareAuthorization)
                            .buttonStyle(.link)
                    }
                    Text("Checks current, daily, and hourly weather for Cupertino, California so Shortcuts can ask for any remaining approvals. These sample place details are sent to Apple.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            case .missing:
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 8) {
                        Label("Needs the \(WeatherOps.shortcutName) shortcut", systemImage: "exclamationmark.circle")
                            .foregroundStyle(Palette.chromeYellow)
                        Button("Add Shortcut…", action: add)
                    }
                    Text("After you add it, Footbridge checks current, daily, and hourly weather for Cupertino, California. Shortcuts may ask you to allow each action; choose Always Allow. These sample place details are sent to Apple.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            case .duplicates(let count):
                Label("\(count) shortcuts are named \(WeatherOps.shortcutName). Delete the extra ones in Shortcuts.",
                      systemImage: "exclamationmark.circle")
                    .foregroundStyle(Palette.chromeYellow)
                Button("Check Again", action: refresh)
                    .buttonStyle(.link)
            case .waiting:
                ProgressView().controlSize(.small)
                Text("In Shortcuts, click Add Shortcut.")
                    .foregroundStyle(.secondary)
            case .preparing:
                ProgressView().controlSize(.small)
                Text("Checking current, daily, and hourly weather. Allow each Shortcuts prompt.")
                    .foregroundStyle(.secondary)
            case .setupNeeded(let kinds):
                Label("Shortcut added, but setup could not finish for \(kinds.joined(separator: ", ")).",
                      systemImage: "exclamationmark.circle")
                    .foregroundStyle(Palette.chromeYellow)
                Button("Try Setup Again", action: prepareAuthorization)
                    .buttonStyle(.link)
            case .failed(let message):
                Label(message, systemImage: "exclamationmark.circle")
                    .foregroundStyle(Palette.chromeYellow)
                Button("Try Again", action: refresh)
                    .buttonStyle(.link)
            }
        }
        .font(.callout)
        .fixedSize(horizontal: false, vertical: true)
        .onAppear(perform: refresh)
    }

    private func refresh() {
        state = .checking
        Task {
            state = Self.state(for: await Self.installedCount())
        }
    }

    private func add() {
        state = .waiting
        Task {
            let made = await Task.detached(priority: .userInitiated) { Result { try WeatherOps.makeSignedShortcut() } }.value
            guard case .success(let file) = made else {
                state = .failed("Footbridge couldn't prepare the shortcut.")
                return
            }
            defer { try? FileManager.default.removeItem(at: file.deletingLastPathComponent()) }
            guard NSWorkspace.shared.open(file) else {
                state = .failed("Shortcuts couldn't open the shortcut.")
                return
            }
            // The owner adds the shortcut in Shortcuts' window; watch for it for up to five minutes.
            for _ in 0..<150 {
                try? await Task.sleep(nanoseconds: 2_000_000_000)
                let count = await Self.installedCount()
                if count != 0 {
                    if count == 1 {
                        prepareAuthorization()
                    } else {
                        state = Self.state(for: count)
                    }
                    return
                }
            }
            state = .missing
        }
    }

    private func prepareAuthorization() {
        state = .preparing
        Task {
            let failed = await Task.detached(priority: .userInitiated) {
                WeatherOps.prepareShortcutAuthorization()
            }.value
            state = failed.isEmpty ? .installed : .setupNeeded(failed)
        }
    }

    private static func installedCount() async -> Int? {
        await Task.detached(priority: .utility) { try? WeatherOps.installedShortcutCount() }.value
    }

    private static func state(for count: Int?) -> Phase {
        switch count {
        case nil: .failed("Footbridge couldn't read your shortcuts.")
        case 0: .missing
        case 1: .installed
        case let n?: .duplicates(n)
        }
    }
}
