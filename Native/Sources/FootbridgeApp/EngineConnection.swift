import Foundation

struct EngineError: LocalizedError, Equatable {
    var code: String
    var message: String

    var errorDescription: String? { message }

    static let notRunning = EngineError(code: "not_running", message: "The Footbridge service is not running.")
    static let stopped = EngineError(code: "stopped", message: "The Footbridge service stopped before it answered.")
    static let malformed = EngineError(code: "malformed", message: "The Footbridge service sent an unreadable reply.")
}

enum EngineState: Equatable {
    case stopped
    case starting
    case running
    case failed(String)

    var label: String {
        switch self {
        case .stopped: "Stopped"
        case .starting: "Starting…"
        case .running: "Running"
        case .failed: "Not running"
        }
    }
}

/// Owns the bundled engine process and its private JSON-lines control channel on stdin/stdout.
/// The channel never leaves this process pair; MCP clients reach the engine only through its
/// authenticated listeners.
@MainActor
final class EngineConnection {
    var onStateChange: ((EngineState) -> Void)?
    var onEvent: ((String, Data) -> Void)?

    private(set) var state: EngineState = .stopped {
        didSet {
            if state != oldValue {
                onStateChange?(state)
            }
        }
    }

    private let executableURL: URL
    private let bridgeURL: URL
    private let supportDirectory: URL
    private var process: Process?
    private var input: FileHandle?
    private var buffer = Data()
    private var pending: [Int: CheckedContinuation<Data, Error>] = [:]
    private var nextID = 1
    private var generation = 0
    private var wantsRunning = false
    private var restartDelay: TimeInterval = 1
    private var restartWork: DispatchWorkItem?
    private var launchedAt = Date()
    private var lastErrorLine: String?
    private var log: FileHandle?

    init(executableURL: URL, bridgeURL: URL, supportDirectory: URL) {
        self.executableURL = executableURL
        self.bridgeURL = bridgeURL
        self.supportDirectory = supportDirectory
    }

    var isRunning: Bool { state == .running }

    var wantsToRun: Bool { wantsRunning }

    func start() {
        wantsRunning = true
        restartWork?.cancel()
        restartWork = nil
        guard process == nil else { return }
        launch()
    }

    /// Stops the engine and waits for it to close its listeners.
    func stop() async {
        wantsRunning = false
        restartWork?.cancel()
        restartWork = nil
        guard let process else {
            state = .stopped
            return
        }
        _ = try? await send("shutdown", params: Optional<[String: String]>.none)
        try? input?.close()
        for _ in 0..<30 where process.isRunning {
            try? await Task.sleep(nanoseconds: 100_000_000)
        }
        if process.isRunning {
            process.terminate()
        }
    }

    /// Synchronous shutdown for application termination, where async work cannot finish.
    func stopForTermination() {
        wantsRunning = false
        restartWork?.cancel()
        guard let process else { return }
        try? input?.close()
        let deadline = Date().addingTimeInterval(3)
        while process.isRunning, Date() < deadline {
            usleep(50_000)
        }
        if process.isRunning {
            process.terminate()
        }
    }

    func call<Result: Decodable>(_ op: String, _ params: (some Encodable)? = Optional<[String: String]>.none, as type: Result.Type) async throws -> Result {
        let data = try await send(op, params: params)
        do {
            return try EngineCoding.decoder.decode(Result.self, from: data)
        } catch {
            throw EngineError(code: "malformed", message: "Unexpected reply to \(op): \(error.localizedDescription)")
        }
    }

    func call(_ op: String, _ params: (some Encodable)? = Optional<[String: String]>.none) async throws {
        _ = try await send(op, params: params)
    }

    private func send(_ op: String, params: (some Encodable)?) async throws -> Data {
        guard let input, process?.isRunning == true else {
            throw EngineError.notRunning
        }
        let id = nextID
        nextID += 1
        var request: [String: Any] = ["id": id, "op": op]
        if let params {
            let encoded = try EngineCoding.encoder.encode(params)
            request["params"] = try JSONSerialization.jsonObject(with: encoded, options: [.fragmentsAllowed])
        }
        var line = try JSONSerialization.data(withJSONObject: request, options: [])
        line.append(0x0A)
        return try await withCheckedThrowingContinuation { continuation in
            pending[id] = continuation
            do {
                try input.write(contentsOf: line)
            } catch {
                pending[id] = nil
                continuation.resume(throwing: EngineError.notRunning)
            }
        }
    }

    private func launch() {
        guard FileManager.default.isExecutableFile(atPath: executableURL.path),
              FileManager.default.isExecutableFile(atPath: bridgeURL.path) else {
            state = .failed("The bundled engine is missing. Reinstall Footbridge.")
            wantsRunning = false
            return
        }
        generation += 1
        let current = generation
        buffer.removeAll()
        lastErrorLine = nil
        state = .starting

        let process = Process()
        process.executableURL = executableURL
        process.arguments = ["serve", "--support-dir", supportDirectory.path, "--bridge", bridgeURL.path]
        let stdinPipe = Pipe()
        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        process.standardInput = stdinPipe
        process.standardOutput = stdoutPipe
        process.standardError = stderrPipe

        stdoutPipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
            }
            DispatchQueue.main.async {
                MainActor.assumeIsolated { self?.receive(data, generation: current) }
            }
        }
        openLog()
        let log = self.log
        stderrPipe.fileHandleForReading.readabilityHandler = { [weak self] handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            try? log?.write(contentsOf: data)
            DispatchQueue.main.async {
                MainActor.assumeIsolated { self?.recordErrorOutput(data, generation: current) }
            }
        }
        process.terminationHandler = { [weak self] finished in
            let status = finished.terminationStatus
            DispatchQueue.main.async {
                MainActor.assumeIsolated { self?.processExited(status: status, generation: current) }
            }
        }

        do {
            try process.run()
        } catch {
            state = .failed("Could not start the engine: \(error.localizedDescription)")
            scheduleRestart()
            return
        }
        self.process = process
        self.input = stdinPipe.fileHandleForWriting
        launchedAt = Date()

        Task { @MainActor in
            do {
                struct Hello: Decodable { var controlProtocol: Int }
                let hello = try await call("hello", as: Hello.self)
                guard generation == current else { return }
                guard hello.controlProtocol == 1 else {
                    state = .failed("This engine version is not compatible with the app. Reinstall Footbridge.")
                    await stop()
                    return
                }
                state = .running
            } catch {
                guard generation == current, state == .starting else { return }
                state = .failed(lastErrorLine ?? error.localizedDescription)
            }
        }
    }

    private func receive(_ data: Data, generation current: Int) {
        guard current == generation else { return }
        buffer.append(data)
        while let newline = buffer.firstIndex(of: 0x0A) {
            let line = buffer[buffer.startIndex..<newline]
            buffer.removeSubrange(buffer.startIndex...newline)
            handleLine(Data(line))
        }
        if buffer.count > 4 << 20 {
            buffer.removeAll()
        }
    }

    private func handleLine(_ line: Data) {
        guard !line.isEmpty,
              let object = try? JSONSerialization.jsonObject(with: line) as? [String: Any] else {
            return
        }
        if let event = object["event"] as? String {
            let payload = object["data"].flatMap { try? JSONSerialization.data(withJSONObject: $0, options: [.fragmentsAllowed]) } ?? Data("null".utf8)
            onEvent?(event, payload)
            return
        }
        guard let id = (object["id"] as? NSNumber)?.intValue, let continuation = pending.removeValue(forKey: id) else {
            return
        }
        if object["ok"] as? Bool == true {
            let result = object["result"].flatMap { try? JSONSerialization.data(withJSONObject: $0, options: [.fragmentsAllowed]) } ?? Data("null".utf8)
            continuation.resume(returning: result)
        } else {
            let error = object["error"] as? [String: Any]
            continuation.resume(throwing: EngineError(
                code: error?["code"] as? String ?? "failed",
                message: error?["message"] as? String ?? "The request failed."
            ))
        }
    }

    private func recordErrorOutput(_ data: Data, generation current: Int) {
        guard current == generation, let text = String(data: data, encoding: .utf8) else { return }
        let lines = text.split(whereSeparator: \.isNewline).map(String.init).filter { !$0.isEmpty }
        if let last = lines.last {
            lastErrorLine = Self.stripLogPrefix(last)
        }
    }

    private func processExited(status: Int32, generation current: Int) {
        guard current == generation else { return }
        process = nil
        try? input?.close()
        input = nil
        try? log?.close()
        log = nil
        let waiting = pending
        pending.removeAll()
        for continuation in waiting.values {
            continuation.resume(throwing: EngineError.stopped)
        }
        if !wantsRunning {
            state = .stopped
            return
        }
        if Date().timeIntervalSince(launchedAt) > 30 {
            restartDelay = 1
        }
        state = .failed(lastErrorLine ?? "The engine stopped unexpectedly (status \(status)).")
        scheduleRestart()
    }

    private func scheduleRestart() {
        guard wantsRunning else { return }
        let delay = restartDelay
        restartDelay = min(restartDelay * 2, 60)
        let work = DispatchWorkItem { [weak self] in
            MainActor.assumeIsolated {
                guard let self, self.wantsRunning, self.process == nil else { return }
                self.launch()
            }
        }
        restartWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: work)
    }

    private func openLog() {
        let url = supportDirectory.appendingPathComponent("engine.log")
        let manager = FileManager.default
        if let size = (try? manager.attributesOfItem(atPath: url.path)[.size] as? NSNumber)?.intValue, size > 5 << 20 {
            let previous = supportDirectory.appendingPathComponent("engine.log.1")
            try? manager.removeItem(at: previous)
            try? manager.moveItem(at: url, to: previous)
        }
        if !manager.fileExists(atPath: url.path) {
            manager.createFile(atPath: url.path, contents: nil, attributes: [.posixPermissions: 0o600])
        }
        log = try? FileHandle(forWritingTo: url)
        _ = try? log?.seekToEnd()
    }

    /// Removes the "2006/01/02 15:04:05 " prefix the engine's logger writes.
    static func stripLogPrefix(_ line: String) -> String {
        let parts = line.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: false)
        if parts.count == 3, parts[0].count == 10, parts[0].contains("/"), parts[1].count == 8, parts[1].contains(":") {
            return String(parts[2])
        }
        return line
    }
}
