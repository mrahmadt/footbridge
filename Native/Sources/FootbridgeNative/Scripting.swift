import Foundation

/// Runs a fixed JavaScript for Automation program with a single JSON argument.
/// User data is never interpolated into script source; it is passed on standard input.
public enum Scripting {
    public static var defaultTimeout: TimeInterval = 30

    public static func run(_ source: String, params: JSONObject, timeout: TimeInterval = defaultTimeout, app: String) throws -> Any? {
        let argument = try JSONSerialization.data(withJSONObject: params.mapValues { $0 ?? NSNull() }, options: [])
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        let program = """
        function run(argv) {
          ObjC.import("Foundation");
          const data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
          const input = JSON.parse($.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js);
          const result = main(input);
          return JSON.stringify(result === undefined ? null : result);
        }
        \(source)
        """
        process.arguments = ["-l", "JavaScript", "-e", program]
        let stdout = Pipe()
        let stderr = Pipe()
        let stdin = Pipe()
        process.standardOutput = stdout
        process.standardError = stderr
        process.standardInput = stdin
        do {
            try process.run()
        } catch {
            throw BridgeError("internal_error", "the scripting runtime could not be started")
        }
        DispatchQueue.global().async {
            try? stdin.fileHandleForWriting.write(contentsOf: argument)
            try? stdin.fileHandleForWriting.close()
        }
        var outData = Data()
        var errData = Data()
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async {
            outData = stdout.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }
        group.enter()
        DispatchQueue.global().async {
            errData = stderr.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }
        let deadline = Date().addingTimeInterval(timeout)
        while process.isRunning && Date() < deadline {
            Thread.sleep(forTimeInterval: 0.02)
        }
        if process.isRunning {
            process.terminate()
            Thread.sleep(forTimeInterval: 0.2)
            if process.isRunning { kill(process.processIdentifier, SIGKILL) }
            throw BridgeError("timeout", "\(app) did not respond in time")
        }
        group.wait()
        if process.terminationStatus != 0 {
            throw mapError(String(decoding: errData, as: UTF8.self), app: app)
        }
        let text = String(decoding: outData, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        guard let data = text.data(using: .utf8),
              let value = try? JSONSerialization.jsonObject(with: data, options: [.fragmentsAllowed]) else {
            throw BridgeError("internal_error", "\(app) returned an unexpected result")
        }
        if let object = value as? [String: Any], let failure = object["__error"] as? [String: Any],
           let code = failure["code"] as? String {
            throw BridgeError(code, failure["message"] as? String ?? "\(app) reported an error")
        }
        return value is NSNull ? nil : value
    }

    static func mapError(_ stderr: String, app: String) -> BridgeError {
        let code = errorNumber(stderr)
        switch code {
        case -1743:
            return BridgeError("automation_denied", "Footbridge is not allowed to control \(app). Allow it in System Settings → Privacy & Security → Automation.")
        case -600, -609, -10810:
            return BridgeError("app_unavailable", "\(app) is not available")
        case -1728, -1719:
            return BridgeError("not_found", "the requested item was not found in \(app)")
        case -1712:
            return BridgeError("timeout", "\(app) did not respond in time")
        case -10000, -1708:
            return BridgeError("unsupported_operation", "\(app) does not support this operation")
        default:
            return BridgeError("app_unavailable", "\(app) reported an error (\(code.map(String.init) ?? "unknown"))")
        }
    }

    static func errorNumber(_ stderr: String) -> Int? {
        // osascript errors end with "(-1743)".
        guard let open = stderr.lastIndex(of: "("), let close = stderr.lastIndex(of: ")"), open < close else { return nil }
        return Int(stderr[stderr.index(after: open)..<close])
    }
}
