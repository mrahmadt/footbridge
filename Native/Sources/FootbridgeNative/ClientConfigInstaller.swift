import Darwin
import Foundation

public enum MCPClientConfigTarget: CaseIterable, Identifiable {
    case claudeDesktop
    case visualStudioCode
    case cursor

    public var id: Self { self }

    public var title: String {
        switch self {
        case .claudeDesktop: "Claude Desktop"
        case .visualStudioCode: "Visual Studio Code"
        case .cursor: "Cursor"
        }
    }

    func configurationURL(home: URL, copilotHome: URL?) -> URL {
        switch self {
        case .claudeDesktop:
            home.appendingPathComponent("Library/Application Support/Claude/claude_desktop_config.json")
        case .visualStudioCode:
            (copilotHome ?? home.appendingPathComponent(".copilot", isDirectory: true))
                .appendingPathComponent("mcp-config.json")
        case .cursor:
            home.appendingPathComponent(".cursor/mcp.json")
        }
    }

    var includesType: Bool { self != .claudeDesktop }
}

public struct MCPClientConfigInstallResult {
    public let configurationURL: URL
    public let backupURL: URL?
}

public enum MCPClientConfigInstallError: LocalizedError, Equatable {
    case invalidKey
    case invalidConfiguration
    case invalidServers
    case serverNameConflict
    case couldNotProtectFile

    public var errorDescription: String? {
        switch self {
        case .invalidKey:
            "The client key is invalid. Create or rotate the key before connecting."
        case .invalidConfiguration:
            "The client's configuration is not valid JSON. It was left unchanged."
        case .invalidServers:
            "The client's MCP server settings are not a JSON object. They were left unchanged."
        case .serverNameConflict:
            "The client already has a different server named footbridge. Rename or remove that entry before connecting."
        case .couldNotProtectFile:
            "Footbridge could not install a private configuration file. The previous configuration was left unchanged."
        }
    }
}

public enum MCPClientConfigInstaller {
    public static func install(
        target: MCPClientConfigTarget,
        apiKey: String,
        enginePath: String,
        home: URL = FileManager.default.homeDirectoryForCurrentUser,
        copilotHome: URL? = nil,
        fileManager: FileManager = .default
    ) throws -> MCPClientConfigInstallResult {
        guard apiKey.utf8.count == 64,
              apiKey.allSatisfy({ $0.isHexDigit && !$0.isUppercase }),
              !enginePath.isEmpty else {
            throw MCPClientConfigInstallError.invalidKey
        }

        let configuredCopilotHome = copilotHome ?? ProcessInfo.processInfo.environment["COPILOT_HOME"].map {
            URL(fileURLWithPath: ($0 as NSString).expandingTildeInPath, isDirectory: true)
        }
        let configurationURL = target.configurationURL(home: home, copilotHome: configuredCopilotHome)
        let directory = configurationURL.deletingLastPathComponent()
        try fileManager.createDirectory(
            at: directory,
            withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700]
        )

        let exists = fileManager.fileExists(atPath: configurationURL.path)
        let existingData = exists
            ? try Data(contentsOf: configurationURL)
            : Data("{}".utf8)
        let root: [String: Any]
        do {
            guard let decoded = try JSONSerialization.jsonObject(with: existingData) as? [String: Any] else {
                throw MCPClientConfigInstallError.invalidConfiguration
            }
            root = decoded
        } catch let error as MCPClientConfigInstallError {
            throw error
        } catch {
            throw MCPClientConfigInstallError.invalidConfiguration
        }

        var updated = root
        var servers: [String: Any]
        if let value = updated["mcpServers"] {
            guard let decoded = value as? [String: Any] else {
                throw MCPClientConfigInstallError.invalidServers
            }
            servers = decoded
        } else {
            servers = [:]
        }

        var entry = servers["footbridge"] as? [String: Any] ?? [:]
        if servers["footbridge"] != nil,
           entry["command"] as? String != enginePath ||
           (entry["args"] as? [String]) != ["stdio"] {
            throw MCPClientConfigInstallError.serverNameConflict
        }

        var environment: [String: String]
        if let configuredEnvironment = entry["env"] {
            guard let decodedEnvironment = configuredEnvironment as? [String: String] else {
                throw MCPClientConfigInstallError.serverNameConflict
            }
            environment = decodedEnvironment
        } else {
            environment = [:]
        }
        environment["FOOTBRIDGE_API_KEY"] = apiKey
        entry["command"] = enginePath
        entry["args"] = ["stdio"]
        entry["env"] = environment
        if target.includesType {
            entry["type"] = "stdio"
        }
        servers["footbridge"] = entry
        updated["mcpServers"] = servers

        let output = try JSONSerialization.data(
            withJSONObject: updated,
            options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
        ) + Data([0x0a])
        if exists, existingData == output,
           try fileManager.attributesOfItem(atPath: configurationURL.path)[.posixPermissions] as? NSNumber == 0o600 {
            return MCPClientConfigInstallResult(configurationURL: configurationURL, backupURL: nil)
        }

        let staged = directory.appendingPathComponent(".footbridge-config-" + UUID().uuidString)
        try writePrivateFile(output, at: staged)
        defer { _ = unlink(staged.path) }

        var backupURL: URL?
        if exists {
            let candidate = configurationURL.deletingLastPathComponent()
                .appendingPathComponent(
                    configurationURL.lastPathComponent + ".footbridge-backup-" + UUID().uuidString.lowercased()
                )
            try writePrivateFile(existingData, at: candidate)
            backupURL = candidate
        }
        guard rename(staged.path, configurationURL.path) == 0 else {
            throw MCPClientConfigInstallError.couldNotProtectFile
        }
        return MCPClientConfigInstallResult(configurationURL: configurationURL, backupURL: backupURL)
    }

    // Both the staged file and its backup can contain keys. Set their mode before writing any bytes.
    private static func writePrivateFile(_ data: Data, at url: URL) throws {
        let fd = open(url.path, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw MCPClientConfigInstallError.couldNotProtectFile }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        do {
            guard fchmod(fd, 0o600) == 0 else { throw MCPClientConfigInstallError.couldNotProtectFile }
            try handle.write(contentsOf: data)
            try handle.synchronize()
            try handle.close()
        } catch {
            _ = unlink(url.path)
            throw MCPClientConfigInstallError.couldNotProtectFile
        }
    }
}
