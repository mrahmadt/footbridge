import Foundation

/// Runs the documented `/usr/bin/shortcuts` command for the shortcuts Footbridge provides.
enum ShortcutsCLI {
    struct Result {
        let status: Int32
        let output: Data
        let error: Data
        /// The command missed its deadline and was stopped.
        var timedOut = false
    }

    /// Runs `/usr/bin/shortcuts` with a deadline. A run that misses the deadline is stopped
    /// and returned with `timedOut`, so each caller decides what a timeout means.
    static func run(_ arguments: [String], timeout: TimeInterval) throws -> Result {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/shortcuts")
        process.arguments = arguments
        process.standardInput = FileHandle.nullDevice
        let outPipe = Pipe(), errPipe = Pipe()
        process.standardOutput = outPipe
        process.standardError = errPipe
        do { try process.run() } catch { throw BridgeError("app_unavailable", "Shortcuts could not be started") }

        var output = Data(), error = Data()
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async { output = outPipe.fileHandleForReading.readDataToEndOfFile(); group.leave() }
        group.enter()
        DispatchQueue.global().async { error = errPipe.fileHandleForReading.readDataToEndOfFile(); group.leave() }

        let deadline = Date().addingTimeInterval(timeout)
        while process.isRunning && Date() < deadline { Thread.sleep(forTimeInterval: 0.05) }
        if process.isRunning {
            process.terminate()
            Thread.sleep(forTimeInterval: 0.3)
            if process.isRunning { kill(process.processIdentifier, SIGKILL) }
            return Result(status: -1, output: Data(), error: Data(), timedOut: true)
        }
        _ = group.wait(timeout: .now() + 2)
        return Result(status: process.terminationStatus, output: output, error: error)
    }

    /// The number of shortcuts with exactly this name in the owner's library.
    static func count(named name: String) throws -> Int {
        let result = try run(["list"], timeout: 30)
        guard result.status == 0, !result.timedOut else {
            throw BridgeError("app_unavailable", "Shortcuts could not list your shortcuts")
        }
        return String(decoding: result.output, as: UTF8.self)
            .split(whereSeparator: \.isNewline)
            .filter { $0 == name }
            .count
    }

    /// Writes an unsigned shortcut, signs it on this Mac, and returns the signed file, named
    /// after the shortcut. The caller removes the returned file's folder when done with it.
    static func makeSigned(_ unsigned: Data, name: String, folderPrefix: String, what: String) throws -> URL {
        let fm = FileManager.default
        let folder = fm.temporaryDirectory.appendingPathComponent("\(folderPrefix)-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: folder, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        do {
            let input = folder.appendingPathComponent("unsigned.shortcut")
            try unsigned.write(to: input)
            let signed = folder.appendingPathComponent("\(name).shortcut")
            let result = try run(["sign", "--mode", "people-who-know-me", "--input", input.path, "--output", signed.path], timeout: 60)
            try? fm.removeItem(at: input)
            guard result.status == 0, !result.timedOut, fm.fileExists(atPath: signed.path) else {
                throw BridgeError("shortcut_failed", "Shortcuts could not sign the \(what) shortcut",
                                  details: ["detail": AnyCodable(errorDetail(result.error))])
            }
            return signed
        } catch {
            try? fm.removeItem(at: folder)
            throw error
        }
    }

    /// The run's output file. `shortcuts run` may add an extension to the requested path.
    static func outputFile(in work: URL, maxBytes: Int) -> Data? {
        let fm = FileManager.default
        guard let file = (try? fm.contentsOfDirectory(at: work, includingPropertiesForKeys: [.fileSizeKey]))?
                .first(where: { $0.lastPathComponent.hasPrefix("output") }),
              let size = try? file.resourceValues(forKeys: [.fileSizeKey]).fileSize, size <= maxBytes else { return nil }
        return try? Data(contentsOf: file)
    }

    static func errorDetail(_ stderr: Data) -> String {
        var text = String(decoding: stderr, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        if text.hasPrefix("Error: ") { text.removeFirst("Error: ".count) }
        return bounded(text, 500).0 ?? ""
    }
}

/// Builds parts of a shortcut's property list.
enum ShortcutWorkflow {
    static func output(_ action: String, _ name: String, _ aggrandizements: [[String: Any]] = []) -> [String: Any] {
        var ref: [String: Any] = ["Type": "ActionOutput", "OutputUUID": action, "OutputName": name]
        if !aggrandizements.isEmpty { ref["Aggrandizements"] = aggrandizements }
        return ref
    }

    static func attachment(_ value: [String: Any]) -> [String: Any] {
        ["Value": value, "WFSerializationType": "WFTextTokenAttachment"]
    }

    /// A text field made of literal strings and variable references. Each variable
    /// takes the place of one U+FFFC character, located by its UTF-16 offset.
    static func tokens(_ parts: [Any]) -> [String: Any] {
        var text = ""
        var attachments: [String: Any] = [:]
        for part in parts {
            if let literal = part as? String {
                text += literal
            } else {
                attachments["{\(text.utf16.count), 1}"] = part
                text += "\u{FFFC}"
            }
        }
        return ["Value": ["string": text, "attachmentsByRange": attachments], "WFSerializationType": "WFTextTokenString"]
    }
}
