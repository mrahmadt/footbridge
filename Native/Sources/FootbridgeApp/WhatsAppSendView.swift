import AppKit
import FootbridgeNative
import SwiftUI

/// Sets up sending in the WhatsApp row: adds the "Footbridge WhatsApp Send"
/// shortcut, then sends the owner a test message so Shortcuts can ask for
/// permission once, while the owner is watching, instead of during a client's send.
struct WhatsAppSendStatus: View {
    @ObservedObject var model: AppModel

    private enum Phase: Equatable {
        case checking
        case installed
        case missing
        case duplicates(Int)
        case waiting
        case testing
        case sending
        case failed(String)
    }

    private enum Outcome: Equatable {
        case sent(String)
        case problem(String)
    }

    @State private var phase: Phase = .checking
    @State private var phone = ""
    @State private var outcome: Outcome?

    private var name: String { WhatsAppSendOps.shortcutName }
    private var needsApproval: Bool { model.status?.services?.whatsappSend?.needsApproval == true }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            switch phase {
            case .checking:
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Checking for the \(name) shortcut…")
                        .foregroundStyle(.secondary)
                }
            case .missing:
                HStack(spacing: 8) {
                    Label("Sending needs the \(name) shortcut", systemImage: "exclamationmark.circle")
                        .foregroundStyle(Palette.chromeYellow)
                    Button("Add Shortcut…", action: add)
                }
                caption("Reading WhatsApp works without it. Clients with Full Access send messages through this shortcut. After you add it, send yourself a test message so Shortcuts can ask for permission.")
            case .duplicates(let count):
                HStack(spacing: 8) {
                    Label("\(count) shortcuts are named \(name). Delete the extra ones in Shortcuts.", systemImage: "exclamationmark.circle")
                        .foregroundStyle(Palette.chromeYellow)
                    Button("Check Again", action: refresh)
                        .buttonStyle(.link)
                }
            case .waiting:
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("In Shortcuts, click Add Shortcut.")
                        .foregroundStyle(.secondary)
                }
            case .installed:
                HStack(spacing: 8) {
                    Label("\(name) shortcut added", systemImage: "checkmark.circle")
                        .foregroundStyle(.secondary)
                    Button("Send Test Message…", action: startTest)
                        .buttonStyle(.link)
                }
                if needsApproval {
                    Label("Sending is paused because a message timed out, which usually means Shortcuts is waiting for permission. Send a test message and choose Always Allow.",
                          systemImage: "exclamationmark.circle")
                        .foregroundStyle(Palette.chromeYellow)
                        .fixedSize(horizontal: false, vertical: true)
                }
                switch outcome {
                case .sent(let message):
                    caption(message)
                case .problem(let message):
                    Label(message, systemImage: "exclamationmark.circle")
                        .foregroundStyle(Palette.chromeYellow)
                        .fixedSize(horizontal: false, vertical: true)
                case nil:
                    EmptyView()
                }
            case .testing:
                HStack(spacing: 8) {
                    TextField("Phone number", text: $phone, prompt: Text("+15551234567"))
                        .textFieldStyle(.roundedBorder)
                        .frame(maxWidth: 200)
                        .onSubmit(sendTest)
                    Button("Send Test", action: sendTest)
                        .disabled(!Self.isInternational(phone))
                    Button("Cancel") { phase = .installed }
                }
                caption("Sends a short Footbridge test message to this number, which is yours unless you change it. If Shortcuts asks for permission, choose Always Allow.")
            case .sending:
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Sending… If Shortcuts asks for permission, choose Always Allow.")
                        .foregroundStyle(.secondary)
                }
            case .failed(let message):
                HStack(spacing: 8) {
                    Label(message, systemImage: "exclamationmark.circle")
                        .foregroundStyle(Palette.chromeYellow)
                    Button("Try Again", action: refresh)
                        .buttonStyle(.link)
                }
            }
        }
        .font(.callout)
        .fixedSize(horizontal: false, vertical: true)
        .onAppear(perform: refresh)
    }

    private func caption(_ text: String) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func refresh() {
        phase = .checking
        Task {
            let count = await Self.installedCount()
            phase = Self.phase(for: count)
            if count == 1, model.status?.services?.whatsappSend?.shortcut != "installed" {
                await model.refreshWhatsAppSendShortcut()
            }
        }
    }

    private func add() {
        phase = .waiting
        Task {
            let made = await Task.detached(priority: .userInitiated) { Result { try WhatsAppSendOps.makeSignedShortcut() } }.value
            guard case .success(let file) = made else {
                phase = .failed("Footbridge couldn't prepare the shortcut.")
                return
            }
            defer { try? FileManager.default.removeItem(at: file.deletingLastPathComponent()) }
            guard NSWorkspace.shared.open(file) else {
                phase = .failed("Shortcuts couldn't open the shortcut.")
                return
            }
            // The owner adds the shortcut in Shortcuts' window; watch for it for up to five minutes.
            for _ in 0..<150 {
                try? await Task.sleep(nanoseconds: 2_000_000_000)
                let count = await Self.installedCount()
                if count != 0 {
                    await model.refreshWhatsAppSendShortcut()
                    if count == 1 {
                        startTest()
                    } else {
                        phase = Self.phase(for: count)
                    }
                    return
                }
            }
            phase = .missing
        }
    }

    private func startTest() {
        outcome = nil
        phase = .testing
        guard phone.isEmpty else { return }
        Task {
            let own = await Task.detached(priority: .userInitiated) { WhatsAppSendOps.ownPhone() }.value
            if phone.isEmpty, let own { phone = own }
        }
    }

    private func sendTest() {
        let number = phone.trimmingCharacters(in: .whitespacesAndNewlines)
        guard Self.isInternational(number) else { return }
        phase = .sending
        Task {
            do {
                outcome = Self.outcome(for: try await model.sendWhatsAppTest(to: number))
            } catch {
                outcome = .problem(error.localizedDescription)
            }
            phase = .installed
        }
    }

    private static func outcome(for result: WhatsAppSendResult) -> Outcome {
        switch (result.status, result.reason) {
        case ("accepted_locally", _):
            let seconds = (result.durationMs ?? 0) / 1000
            if seconds >= 15 {
                return .sent("Test message sent after \(seconds) seconds. If you chose Allow Once, send another test and choose Always Allow so clients' messages aren't held up.")
            }
            return .sent(result.recordedLocally == true ? "Test message sent. It's in your WhatsApp chat history." : "Test message sent.")
        case ("unknown", "timeout"):
            return .problem("Shortcuts didn't finish within 2 minutes, usually because it's waiting for permission. Look for a Shortcuts prompt and choose Always Allow, then check WhatsApp before sending another test.")
        case ("failed", "shortcut_outdated"):
            return .problem("The \(WhatsAppSendOps.shortcutName) shortcut is out of date. Delete it in Shortcuts, then add it again here.")
        case ("unknown", _):
            let detail = result.detail.map { " (\($0))" } ?? ""
            return .problem("Footbridge couldn't tell whether the test message was sent\(detail). Check WhatsApp before trying again.")
        default:
            return .problem("The test message wasn't sent.")
        }
    }

    private static func isInternational(_ phone: String) -> Bool {
        let trimmed = phone.trimmingCharacters(in: .whitespacesAndNewlines)
        let digits = trimmed.filter(\.isNumber).count
        return (trimmed.hasPrefix("+") || trimmed.hasPrefix("00")) && digits >= 7 && digits <= 17
    }

    private static func installedCount() async -> Int? {
        await Task.detached(priority: .utility) { try? WhatsAppSendOps.installedShortcutCount() }.value
    }

    private static func phase(for count: Int?) -> Phase {
        switch count {
        case nil: .failed("Footbridge couldn't read your shortcuts.")
        case 0: .missing
        case 1: .installed
        case let n?: .duplicates(n)
        }
    }
}
