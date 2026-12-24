import FootbridgeNative
import SwiftUI

/// Chooses the language WhatsApp voice messages are transcribed in, and downloads
/// Apple's speech model for it when it isn't on this Mac.
struct WhatsAppVoiceSettings: View {
    @ObservedObject var model: AppModel

    var body: some View {
        if #available(macOS 26.0, *) {
            WhatsAppVoiceLanguagePicker(model: model)
        } else {
            Label("Transcribing voice messages needs macOS 26 or later. Clients see that a voice message arrived, without its words.",
                  systemImage: "info.circle")
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

@available(macOS 26.0, *)
private struct WhatsAppVoiceLanguagePicker: View {
    @ObservedObject var model: AppModel

    private enum Download: Equatable {
        case idle
        case running(String)
        case failed(String)
    }

    @State private var languages: [WhatsAppVoice.Language] = []
    @State private var state: WhatsAppVoice.ModelState?
    @State private var download: Download = .idle

    private var selection: String { model.settings?.whatsappVoiceLanguage ?? "" }
    private var installed: [WhatsAppVoice.Language] { languages.filter(\.installed) }
    private var downloadable: [WhatsAppVoice.Language] { languages.filter { !$0.installed } }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                Picker("Voice messages", selection: Binding(
                    get: { selection },
                    set: { model.setWhatsAppVoiceLanguage($0) }
                )) {
                    Text("Mac's language (\(Self.macLanguage))").tag("")
                    if !selection.isEmpty, !languages.contains(where: { $0.id == selection }) {
                        Text(Self.name(selection)).tag(selection)
                    }
                    if !installed.isEmpty {
                        Section("On this Mac") {
                            ForEach(installed) { Text($0.name).tag($0.id) }
                        }
                    }
                    if !downloadable.isEmpty {
                        Section("Download needed") {
                            ForEach(downloadable) { Text($0.name).tag($0.id) }
                        }
                    }
                }
                .fixedSize()
                .disabled(model.isMutating || languages.isEmpty || isDownloading)
                status
            }
            Text("Footbridge transcribes voice messages on this Mac with Apple's speech recognition and gives clients the text, not the audio. Transcripts are kept in memory only.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .font(.callout)
        .fixedSize(horizontal: false, vertical: true)
        .task(id: selection) { await refresh() }
    }

    private var isDownloading: Bool {
        if case .running = download { return true }
        return false
    }

    @ViewBuilder private var status: some View {
        switch (download, state) {
        case (.running(let id), _):
            ProgressView().controlSize(.small)
            Text("Downloading \(Self.name(id))…")
                .foregroundStyle(.secondary)
        case (.failed(let message), _):
            Label(message, systemImage: "exclamationmark.circle")
                .foregroundStyle(Palette.chromeYellow)
            Button("Try Again") { Task { await refresh() } }
                .buttonStyle(.link)
        case (.idle, .downloadable(let id)?):
            Label("Not downloaded", systemImage: "exclamationmark.circle")
                .foregroundStyle(Palette.chromeYellow)
            Button("Download") { Task { await install(id) } }
        case (.idle, .unsupported?):
            Label("Apple's speech recognition doesn't support \(selection.isEmpty ? Self.macLanguage : Self.name(selection))",
                  systemImage: "exclamationmark.circle")
                .foregroundStyle(Palette.chromeYellow)
        case (.idle, .installed?), (.idle, nil):
            EmptyView()
        }
    }

    private func refresh() async {
        download = .idle
        async let list = WhatsAppVoice.languages()
        async let current = WhatsAppVoice.modelState(selection.isEmpty ? nil : selection)
        (languages, state) = await (list, current)
    }

    private func install(_ id: String) async {
        download = .running(id)
        do {
            try await WhatsAppVoice.install(id)
            await refresh()
        } catch {
            download = .failed("Couldn't download \(Self.name(id)).")
        }
    }

    private static var macLanguage: String {
        let code = Locale.current.language.languageCode?.identifier ?? "en"
        return Locale.current.localizedString(forLanguageCode: code) ?? code
    }

    private static func name(_ id: String) -> String {
        Locale.current.localizedString(forIdentifier: id) ?? id
    }
}
