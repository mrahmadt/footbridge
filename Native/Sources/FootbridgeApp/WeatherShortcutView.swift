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
        case failed(String)
    }

    @State private var state: Phase = .checking
    @ObservedObject private var setup = WeatherSetup.shared

    var body: some View {
        HStack(spacing: 8) {
            if let step = setup.step {
                ProgressView().controlSize(.small)
                Text(step.message)
                    .foregroundStyle(.secondary)
            } else {
                status
            }
        }
        .font(.callout)
        .fixedSize(horizontal: false, vertical: true)
        .onAppear(perform: refresh)
    }

    @ViewBuilder private var status: some View {
        switch state {
        case .checking:
            ProgressView().controlSize(.small)
            Text("Checking for the \(WeatherOps.shortcutName) shortcut…")
                .foregroundStyle(.secondary)
        case .installed:
            switch setup.outcome {
            case .failed(let kinds)?:
                Label("Shortcut added, but setup could not finish for \(kinds.joined(separator: ", ")).",
                      systemImage: "exclamationmark.circle")
                    .foregroundStyle(Palette.chromeYellow)
                Button("Try Setup Again", action: setup.start)
                    .buttonStyle(.link)
            case .needsApproval(let kinds)?:
                Label("Shortcuts asked again for \(kinds.joined(separator: ", ")), so the approval wasn't saved. Run setup again and choose Always Allow for each prompt.",
                      systemImage: "exclamationmark.circle")
                    .foregroundStyle(Palette.chromeYellow)
                Button("Run Setup Again", action: setup.start)
                    .buttonStyle(.link)
            case .ready?, nil:
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 8) {
                        Label("\(WeatherOps.shortcutName) shortcut added", systemImage: "checkmark.circle")
                            .foregroundStyle(.secondary)
                        Button("Run Permission Setup", action: setup.start)
                            .buttonStyle(.link)
                    }
                    Text("Checks current, daily, and hourly weather for Cupertino, California so Shortcuts can ask for any remaining approvals. These sample place details are sent to Apple.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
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
        case .failed(let message):
            Label(message, systemImage: "exclamationmark.circle")
                .foregroundStyle(Palette.chromeYellow)
            Button("Try Again", action: refresh)
                .buttonStyle(.link)
        }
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
                    state = Self.state(for: count)
                    if count == 1 { setup.start() }
                    return
                }
            }
            state = .missing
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

/// Weather permission setup. It lives outside the Settings row, which SwiftUI discards when the
/// owner switches sections, so a running setup keeps its progress and result, and only one runs.
@MainActor
final class WeatherSetup: ObservableObject {
    static let shared = WeatherSetup()

    enum Step: Equatable {
        case pausing, running, checking

        var message: String {
            switch self {
            case .pausing: "Waiting about a minute for Apple's location limit to clear before setup runs again."
            case .running: "Checking current, daily, and hourly weather. Choose Always Allow for each Shortcuts prompt."
            case .checking: "Checking that Shortcuts saved your approvals. This takes about a minute."
            }
        }
    }

    @Published private(set) var step: Step?
    @Published private(set) var outcome: WeatherOps.SetupOutcome?
    private var finishedAt: Date?

    /// Starts setup unless one is running. Setup looks a place up 6 times, so a setup started within
    /// `WeatherOps.checkDelay` of the last one first waits out the rest of that time.
    func start() {
        guard step == nil else { return }
        let pause = finishedAt.map { WeatherOps.checkDelay - Date().timeIntervalSince($0) } ?? 0
        outcome = nil
        step = pause > 0 ? .pausing : .running
        Task {
            if pause > 0 {
                try? await Task.sleep(nanoseconds: UInt64(pause * 1_000_000_000))
                step = .running
            }
            let result = await Task.detached(priority: .userInitiated) {
                WeatherOps.prepareShortcutAuthorization(checking: {
                    Task { @MainActor in WeatherSetup.shared.step = .checking }
                })
            }.value
            finishedAt = Date()
            outcome = result
            step = nil
        }
    }
}
