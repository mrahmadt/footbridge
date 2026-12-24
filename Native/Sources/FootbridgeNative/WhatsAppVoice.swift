import AVFAudio
import Foundation
import Speech

/// Transcripts of WhatsApp voice messages, made on this Mac with Apple's Speech framework.
/// Audio never leaves the Mac. Nothing here stores transcripts: each bridge call is a new
/// process, so the engine keeps them in memory instead.
public enum WhatsAppVoice {
    public enum Status: String {
        case ok
        case noSpeech = "no_speech"
        case notDownloaded = "not_downloaded"
        case languageUnavailable = "language_unavailable"
        case failed
        case skipped
        case unavailable
    }

    struct Outcome: Equatable {
        var status: Status
        var transcript: String?
        /// The language used, or for language_unavailable the language asked for.
        var language: String?
    }

    /// Test seam that replaces Apple Speech.
    static var transcriberOverride: ((URL, String?) -> Outcome)?
    static var now: () -> Date = Date.init

    /// Whether this Mac can transcribe: Apple's on-device speech analyzer needs macOS 26.
    public static var isSupported: Bool {
        if #available(macOS 26.0, *) { return true }
        return false
    }

    static func text(_ outcome: Outcome, seconds: Int64?) -> String {
        if outcome.status == .ok, let transcript = outcome.transcript { return "🎤 " + transcript }
        var parts = ["Voice message"]
        if let seconds, seconds > 0 { parts.append(WhatsAppOps.clock(seconds)) }
        switch outcome.status {
        case .notDownloaded: parts.append("not downloaded on this Mac")
        case .skipped: parts.append("not transcribed")
        case .ok, .noSpeech: parts.append("no speech recognized")
        case .failed: parts.append("transcription failed")
        case .unavailable: parts.append("transcription needs macOS 26 or later")
        case .languageUnavailable: parts.append("no speech model for \(displayName(outcome.language)) on this Mac")
        }
        return "🎤 [" + parts.joined(separator: ", ") + "]"
    }

    static func displayName(_ language: String?) -> String {
        guard let language else { return "this language" }
        return Locale(identifier: "en_US").localizedString(forIdentifier: language) ?? language
    }

    /// The fields a voice message carries in results.
    static func fields(_ outcome: Outcome, seconds: Int64?) -> JSONObject {
        var out: JSONObject = ["transcript_status": outcome.status.rawValue, "text": text(outcome, seconds: seconds)]
        if [.ok, .noSpeech, .languageUnavailable].contains(outcome.status) { out["transcript_language"] = outcome.language }
        return out
    }

    /// Transcribes one audio file in `language` (BCP 47), or the Mac's language when nil.
    static func transcribe(_ file: URL, language: String?, deadline: TimeInterval) -> Outcome {
        if let transcriberOverride { return transcriberOverride(file, language) }
        guard #available(macOS 26.0, *) else { return Outcome(status: .unavailable) }
        let requested = language.map { Locale(identifier: $0) } ?? Locale.current
        let result = wait(timeout: deadline) { () async throws -> Outcome in
            guard let choice = await SpeechChoice.choose(requested) else {
                return Outcome(status: .languageUnavailable, language: requested.identifier(.bcp47))
            }
            let transcript = try await choice.transcribe(file)
            let used = choice.locale.identifier(.bcp47)
            return transcript.isEmpty ? Outcome(status: .noSpeech, language: used) : Outcome(status: .ok, transcript: transcript, language: used)
        }
        guard case .success(let outcome)? = result else { return Outcome(status: .failed) }
        return outcome
    }

    /// Runs async work from a synchronous bridge operation, giving up after `timeout`.
    static func wait(timeout: TimeInterval, _ work: @escaping () async throws -> Outcome) -> Result<Outcome, Error>? {
        final class Box: @unchecked Sendable {
            let lock = NSLock()
            var value: Result<Outcome, Error>?
        }
        let box = Box()
        let done = DispatchSemaphore(value: 0)
        let task = Task {
            let result: Result<Outcome, Error>
            do { result = .success(try await work()) } catch { result = .failure(error) }
            box.lock.withLock { box.value = result }
            done.signal()
        }
        if done.wait(timeout: .now() + timeout) == .timedOut {
            task.cancel()
            return nil
        }
        return box.lock.withLock { box.value }
    }

    /// Reads a whole audio file in `format`. WhatsApp's voice messages often report a length a little
    /// longer than their audio, or none at all, and AVAudioFile fails the read past the real end, so
    /// SpeechAnalyzer's own file reading fails or never finishes. Here a failed read after some audio
    /// ends the file instead.
    static func read(_ audio: AVAudioFile, as format: AVAudioFormat, _ deliver: (AVAudioPCMBuffer) -> Void) throws {
        let source = audio.processingFormat
        let converter = source == format ? nil : AVAudioConverter(from: source, to: format)
        if source != format, converter == nil {
            throw BridgeError("unsupported_format", "This voice message's audio format can't be converted.")
        }
        var frames = 0
        while true {
            guard let chunk = AVAudioPCMBuffer(pcmFormat: source, frameCapacity: 9600) else { break }
            do {
                try audio.read(into: chunk)
            } catch {
                if frames == 0 { throw error }
                break
            }
            if chunk.frameLength == 0 { break }
            frames += Int(chunk.frameLength)
            guard let converter else {
                deliver(chunk)
                continue
            }
            let capacity = AVAudioFrameCount((Double(chunk.frameLength) * format.sampleRate / source.sampleRate).rounded(.up)) + 32
            guard let converted = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: capacity) else { break }
            var given = false
            var failure: NSError?
            converter.convert(to: converted, error: &failure) { _, status in
                if given {
                    status.pointee = .noDataNow
                    return nil
                }
                given = true
                status.pointee = .haveData
                return chunk
            }
            if let failure { throw failure }
            if converted.frameLength > 0 { deliver(converted) }
        }
    }

    // MARK: Languages for Settings

    public struct Language: Identifiable, Hashable {
        public let id: String
        public let name: String
        public let installed: Bool
    }

    /// Languages Apple's speech models can transcribe, and whether each is installed on this Mac.
    @available(macOS 26.0, *)
    public static func languages() async -> [Language] {
        let supported = await SpeechTranscriber.supportedLocales + DictationTranscriber.supportedLocales
        let installed = Set((await SpeechTranscriber.installedLocales + DictationTranscriber.installedLocales).map { $0.identifier(.bcp47) })
        var seen = Set<String>()
        let names = Locale.current
        return supported.compactMap { locale -> Language? in
            let id = locale.identifier(.bcp47)
            guard seen.insert(id).inserted else { return nil }
            return Language(id: id, name: names.localizedString(forIdentifier: id) ?? id, installed: installed.contains(id))
        }.sorted { $0.name.localizedStandardCompare($1.name) == .orderedAscending }
    }

    /// Whether voice messages in a language can be transcribed now.
    public enum ModelState: Equatable {
        /// A speech model for this language is on this Mac; the ID is the language it transcribes.
        case installed(String)
        /// Apple has a model for this language that isn't downloaded; the ID is what to install.
        case downloadable(String)
        case unsupported
    }

    /// The speech model transcription would use for `id` (BCP 47), or for the Mac's language when nil.
    @available(macOS 26.0, *)
    public static func modelState(_ id: String?) async -> ModelState {
        let requested = id.map { Locale(identifier: $0) } ?? Locale.current
        if let choice = await SpeechChoice.choose(requested) { return .installed(choice.locale.identifier(.bcp47)) }
        if let match = await SpeechTranscriber.supportedLocale(equivalentTo: requested) { return .downloadable(match.identifier(.bcp47)) }
        if let match = await DictationTranscriber.supportedLocale(equivalentTo: requested) { return .downloadable(match.identifier(.bcp47)) }
        return .unsupported
    }

    /// Downloads Apple's speech model for a language, if it isn't installed.
    @available(macOS 26.0, *)
    public static func install(_ id: String) async throws {
        let locale = Locale(identifier: id)
        let module: any SpeechModule
        if let match = await SpeechTranscriber.supportedLocale(equivalentTo: locale) {
            module = SpeechTranscriber(locale: match, preset: .transcription)
        } else if let match = await DictationTranscriber.supportedLocale(equivalentTo: locale) {
            module = DictationTranscriber(locale: match, preset: .longDictation)
        } else {
            throw BridgeError("unsupported_format", "Apple's speech models don't support \(displayName(id)).")
        }
        try await AssetInventory.assetInstallationRequest(supporting: [module])?.downloadAndInstall()
    }
}

/// The installed speech model for a language. SpeechTranscriber is preferred; DictationTranscriber
/// covers languages it lacks, such as Arabic. A new module is made for every file, because reusing
/// one with a second analyzer crashed in testing.
@available(macOS 26.0, *)
enum SpeechChoice {
    case speech(Locale)
    case dictation(Locale)

    var locale: Locale {
        switch self {
        case .speech(let locale), .dictation(let locale): locale
        }
    }

    static func choose(_ requested: Locale) async -> SpeechChoice? {
        func installed(_ locales: [Locale], _ match: Locale) -> Bool {
            locales.contains { $0.identifier(.bcp47) == match.identifier(.bcp47) }
        }
        if let match = await SpeechTranscriber.supportedLocale(equivalentTo: requested),
           installed(await SpeechTranscriber.installedLocales, match) {
            return .speech(match)
        }
        if let match = await DictationTranscriber.supportedLocale(equivalentTo: requested),
           installed(await DictationTranscriber.installedLocales, match) {
            return .dictation(match)
        }
        return nil
    }

    func transcribe(_ file: URL) async throws -> String {
        let audio = try AVAudioFile(forReading: file)
        let module: any SpeechModule
        let collected: Task<[String], Error>
        switch self {
        case .speech(let locale):
            let transcriber = SpeechTranscriber(locale: locale, preset: .transcription)
            module = transcriber
            collected = Task {
                var parts: [String] = []
                for try await result in transcriber.results where result.isFinal { parts.append(String(result.text.characters)) }
                return parts
            }
        case .dictation(let locale):
            let transcriber = DictationTranscriber(locale: locale, preset: .longDictation)
            module = transcriber
            collected = Task {
                var parts: [String] = []
                for try await result in transcriber.results where result.isFinal { parts.append(String(result.text.characters)) }
                return parts
            }
        }
        let analyzer = SpeechAnalyzer(modules: [module])
        let (input, feed) = AsyncStream<AnalyzerInput>.makeStream()
        do {
            guard let format = await SpeechAnalyzer.bestAvailableAudioFormat(compatibleWith: [module]) else {
                throw BridgeError("unsupported_format", "No audio format is available for speech recognition.")
            }
            try await analyzer.start(inputSequence: input)
            try WhatsAppVoice.read(audio, as: format) { feed.yield(AnalyzerInput(buffer: $0)) }
            feed.finish()
            try await analyzer.finalizeAndFinishThroughEndOfInput()
        } catch {
            feed.finish()
            collected.cancel()
            await analyzer.cancelAndFinishNow()
            throw error
        }
        return try await collected.value
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
            .joined(separator: " ")
    }
}
