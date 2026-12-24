import Foundation
import UniformTypeIdentifiers

public enum ShortcutsOps {
    static let listScript = """
    function main(input) {
      const app = Application("Shortcuts Events");
      const s = app.shortcuts;
      const names = s.name(), ids = s.id(), subtitles = s.subtitle(), accepts = s.acceptsInput(), counts = s.actionCount();
      const folders = s.folder();
      const out = [];
      for (let i = 0; i < names.length; i++) {
        let folder = null;
        try { folder = folders[i] ? folders[i].name() : null; } catch (e) { folder = null; }
        out.push({id: ids[i], name: names[i], subtitle: subtitles[i] || null, accepts_input: accepts[i], action_count: counts[i], folder: folder});
      }
      return out;
    }
    """

    /// Shortcuts Footbridge adds for its own integrations. Clients reach them only through those
    /// integrations' tools, which check grants and limits, so the Shortcuts tools neither list nor run them.
    static let managed: Set<String> = [WeatherOps.shortcutName, WhatsAppSendOps.shortcutName]

    /// Test seam: replaces the Shortcuts Events listing.
    static var listOverride: [[String: Any]]?

    static func all() throws -> [[String: Any]] {
        if let listOverride { return listOverride }
        guard let list = try Scripting.run(listScript, params: [:], timeout: 30, app: "Shortcuts") as? [[String: Any]] else {
            throw BridgeError("app_unavailable", "Shortcuts returned an unexpected result")
        }
        return list
    }

    public static func list(_ p: Params) throws -> Any? {
        var items = try all().filter { !managed.contains($0["name"] as? String ?? "") }
        if let q = try p.string("query")?.lowercased().trimmingCharacters(in: .whitespaces), !q.isEmpty {
            items = items.filter { ($0["name"] as? String ?? "").lowercased().contains(q) }
        }
        if let folder = try p.string("folder") {
            items = items.filter { ($0["folder"] as? String) == folder }
        }
        items.sort { (($0["name"] as? String) ?? "").localizedStandardCompare(($1["name"] as? String) ?? "") == .orderedAscending }
        let (offset, limit) = try p.page()
        let (slice, more) = pageSlice(items, offset: offset, limit: limit)
        return ["items": slice, "has_more": more, "total": items.count] as JSONObject
    }

    static func resolve(_ p: Params) throws -> [String: Any] {
        let items = try all()
        func refuseManaged(_ name: String?) throws {
            guard let name, managed.contains(name) else { return }
            throw BridgeError.invalid("\(name) belongs to Footbridge's own integrations and can't be used through the Shortcuts tools")
        }
        if let id = try p.string("shortcut_id") {
            guard let hit = items.first(where: { ($0["id"] as? String) == id }) else { throw BridgeError.notFound("shortcut") }
            try refuseManaged(hit["name"] as? String)
            return hit
        }
        let name = try p.requiredString("name")
        try refuseManaged(name)
        let hits = items.filter { ($0["name"] as? String) == name }
        if hits.count > 1 {
            throw BridgeError("ambiguous_identifier", "several shortcuts have this name; pass shortcut_id",
                              details: ["candidates": AnyCodable(hits.map { ["id": $0["id"], "name": $0["name"], "folder": $0["folder"]] })])
        }
        guard let hit = hits.first else { throw BridgeError.notFound("shortcut") }
        return hit
    }

    public static func get(_ p: Params) throws -> Any? {
        ["shortcut": try resolve(p)] as JSONObject
    }

    /// Runs a shortcut through the system `shortcuts` command with bounded time and output.
    public static func run(_ p: Params) throws -> Any? {
        let shortcut = try resolve(p)
        guard let id = shortcut["id"] as? String else { throw BridgeError.notFound("shortcut") }
        let timeout = TimeInterval(try p.int("timeout_seconds") ?? 60)
        guard (1...300).contains(timeout) else { throw BridgeError.invalid("timeout_seconds must be 1-300") }

        let fm = FileManager.default
        let work = fm.temporaryDirectory.appendingPathComponent("footbridge-shortcut-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: work, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? fm.removeItem(at: work) }

        var args = ["run", id]
        if let text = try p.string("input_text") {
            guard text.utf8.count <= 1_000_000 else { throw BridgeError.invalid("input_text is too large") }
            let input = work.appendingPathComponent("input.txt")
            try Data(text.utf8).write(to: input)
            args += ["--input-path", input.path]
        }
        let output = work.appendingPathComponent("output")
        args += ["--output-path", output.path]

        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/shortcuts")
        process.arguments = args
        process.standardInput = FileHandle.nullDevice
        let errPipe = Pipe()
        process.standardError = errPipe
        process.standardOutput = FileHandle.nullDevice
        do { try process.run() } catch { throw BridgeError("app_unavailable", "Shortcuts could not be started") }
        var errData = Data()
        let reader = DispatchQueue.global()
        let done = DispatchSemaphore(value: 0)
        reader.async { errData = errPipe.fileHandleForReading.readDataToEndOfFile(); done.signal() }
        let started = Date()
        let deadline = started.addingTimeInterval(timeout)
        while process.isRunning && Date() < deadline { Thread.sleep(forTimeInterval: 0.05) }
        if process.isRunning {
            process.terminate()
            Thread.sleep(forTimeInterval: 0.3)
            if process.isRunning { kill(process.processIdentifier, SIGKILL) }
            throw BridgeError("outcome_unknown", "the shortcut did not finish within \(Int(timeout)) seconds; it may still have performed some actions")
        }
        _ = done.wait(timeout: .now() + 2)
        let elapsed = Int(Date().timeIntervalSince(started) * 1000)
        if process.terminationStatus != 0 {
            let (detail, _) = bounded(String(decoding: errData, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines), 500)
            throw BridgeError("shortcut_failed", "the shortcut reported an error", details: ["detail": AnyCodable(detail), "duration_ms": AnyCodable(elapsed)])
        }
        var result: JSONObject = ["shortcut": ["id": id, "name": shortcut["name"]] as JSONObject, "duration_ms": elapsed]
        result["output"] = try readOutput(work: work, base: output)
        return result
    }

    static func readOutput(work: URL, base: URL) throws -> JSONObject? {
        let fm = FileManager.default
        let candidates = (try? fm.contentsOfDirectory(at: work, includingPropertiesForKeys: [.fileSizeKey, .isRegularFileKey]))?
            .filter { $0.lastPathComponent.hasPrefix("output") } ?? []
        guard let file = candidates.first else { return nil }
        let size = (try? file.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0
        let type = UTType(filenameExtension: file.pathExtension)
        let data = try Data(contentsOf: file, options: .mappedIfSafe)
        if let type, type.conforms(to: .image) {
            guard size <= 25_000_000 else { return ["kind": "unsupported", "size_bytes": size, "reason": "image output exceeds 25 MB"] }
            var out: JSONObject = ["size_bytes": size]
            InlineImage.describe(data, mime: type.preferredMIMEType ?? "image/png", into: &out)
            return out
        }
        if let text = String(data: data, encoding: .utf8) {
            let (t, truncated) = bounded(text, 300_000)
            return ["kind": "text", "text": t, "truncated": truncated]
        }
        return ["kind": "binary", "omitted": true, "size_bytes": size, "mime_type": type?.preferredMIMEType, "reason": "binary output is not returned"]
    }
}
