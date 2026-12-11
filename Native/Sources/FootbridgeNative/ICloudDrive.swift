import CryptoKit
import Foundation
import PDFKit
import UniformTypeIdentifiers

public enum ICloudDriveOps {
    private static let maxReadBytes = 8 * 1024 * 1024

    private struct Locator: Codable {
        var rootID: String
        var relativePath: String
    }

    private static let resourceKeys: Set<URLResourceKey> = [
        .isDirectoryKey,
        .isSymbolicLinkKey,
        .fileSizeKey,
        .creationDateKey,
        .contentModificationDateKey,
        .isUbiquitousItemKey,
        .ubiquitousItemDownloadingStatusKey,
        .ubiquitousItemIsDownloadingKey,
    ]

    public static func list(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let page = try p.page()
        let items: [[String: Any]]
        if let folderID = try p.string("folder_id"), !folderID.isEmpty {
            let folder = try resolve(folderID, in: roots)
            try requireDirectory(folder.url)
            items = try children(of: folder)
        } else {
            items = try roots.map { root in
                try item(root: root.url, relativePath: "", url: root.url)
            }
        }
        let (pageItems, more) = pageSlice(items, offset: page.offset, limit: page.limit)
        return ["items": pageItems, "has_more": more, "total": items.count]
    }

    public static func search(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let query = try p.requiredString("query")
        guard query.count <= 256 else { throw BridgeError.invalid("query must not exceed 256 characters") }

        let scopes: [ResolvedItem]
        if let folderID = try p.string("folder_id"), !folderID.isEmpty {
            let folder = try resolve(folderID, in: roots)
            try requireDirectory(folder.url)
            scopes = [folder]
        } else {
            scopes = roots.map { ResolvedItem(root: $0.url, relativePath: "", url: $0.url) }
        }

        var results: [[String: Any]] = []
        var scanned = 0
        var scanLimited = false
        for scope in scopes {
            let enumeratorError = ErrorBox()
            guard let enumerator = FileManager.default.enumerator(
                at: scope.url,
                includingPropertiesForKeys: Array(resourceKeys),
                options: [.skipsHiddenFiles, .skipsPackageDescendants],
                errorHandler: { _, error in
                    enumeratorError.error = error
                    return false
                }
            ) else {
                throw BridgeError("source_unavailable", "iCloud Drive could not read an approved folder")
            }
            while let next = enumerator.nextObject() as? URL {
                scanned += 1
                if scanned > 10_000 {
                    scanLimited = true
                    break
                }
                guard let resolved = safeItem(next, root: scope.root) else { continue }
                guard resolved.url.lastPathComponent.localizedCaseInsensitiveContains(query) else { continue }
                results.append(try item(root: scope.root, relativePath: resolved.relativePath, url: resolved.url))
            }
            if let error = enumeratorError.error {
                _ = error
                throw BridgeError("source_unavailable", "iCloud Drive could not read an approved folder")
            }
            if scanLimited { break }
        }
        results.sort {
            let left = ($0["name"] as? String ?? "").localizedStandardCompare($1["name"] as? String ?? "")
            if left != .orderedSame { return left == .orderedAscending }
            return ($0["item_id"] as? String ?? "") < ($1["item_id"] as? String ?? "")
        }
        let page = try p.page()
        let (pageItems, more) = pageSlice(results, offset: page.offset, limit: page.limit)
        return ["items": pageItems, "has_more": more, "total": results.count, "scan_limited": scanLimited]
    }

    public static func metadata(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let resolved = try resolve(p.requiredString("item_id"), in: roots)
        return try item(root: resolved.root, relativePath: resolved.relativePath, url: resolved.url)
    }

    public static func read(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let resolved = try resolve(p.requiredString("item_id"), in: roots)
        try requireFile(resolved.url)
        let values = try readResourceValues(resolved.url, keys: [.fileSizeKey])
        guard let size = values.fileSize else {
            throw BridgeError("source_unavailable", "iCloud Drive could not determine this file's size")
        }
        guard size <= maxReadBytes else {
            throw BridgeError("content_unavailable", "the file exceeds the maximum text read size")
        }
        try ensureDownloaded(resolved.url)

        let maxChars = try p.int("max_chars") ?? 100_000
        guard (1...500_000).contains(maxChars) else {
            throw BridgeError.invalid("max_chars must be between 1 and 500000")
        }
        let ext = resolved.url.pathExtension
        let type = UTType(filenameExtension: ext)
        let content: String
        let format: String
        if type?.conforms(to: .pdf) == true {
            content = try coordinatedRead(resolved.url) { url in
                guard let document = PDFDocument(url: url), let text = document.string else {
                    throw BridgeError("unsupported_format", "the PDF has no extractable text")
                }
                return text
            }
            format = "text"
        } else if type?.conforms(to: .text) == true && type?.conforms(to: .html) != true {
            content = try coordinatedRead(resolved.url) { url in
                do {
                    return try String(contentsOf: url, encoding: .utf8)
                } catch {
                    throw BridgeError("source_unavailable", "iCloud Drive could not read this file")
                }
            }
            format = "text"
        } else {
            throw BridgeError("unsupported_format", "this file type cannot be read as text")
        }
        let truncated = content.count > maxChars
        return [
            "item_id": try itemID(root: resolved.root, relativePath: resolved.relativePath),
            "name": resolved.url.lastPathComponent,
            "format": format,
            "content": truncated ? String(content.prefix(maxChars)) : content,
            "truncated": truncated,
        ]
    }

    public static func download(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let resolved = try resolve(p.requiredString("item_id"), in: roots)
        try requireFile(resolved.url)

        let maxBytes = try p.int("max_bytes") ?? 512 * 1024
        guard (1...1_000_000).contains(maxBytes) else {
            throw BridgeError.invalid("max_bytes must be between 1 and 1000000")
        }
        let values = try readResourceValues(resolved.url, keys: resourceKeys)
        guard let size = values.fileSize else {
            throw BridgeError("source_unavailable", "iCloud Drive could not determine this file's size")
        }
        if size > maxBytes {
            throw BridgeError("content_unavailable", "the file exceeds the maximum inline download size")
        }
        try ensureDownloaded(resolved.url)
        let data = try coordinatedRead(resolved.url) { url in
            do {
                return try Data(contentsOf: url, options: [.mappedIfSafe])
            } catch {
                throw BridgeError("source_unavailable", "iCloud Drive could not read this file")
            }
        }
        guard data.count <= maxBytes else {
            throw BridgeError("content_unavailable", "the file exceeds the maximum inline download size")
        }
        return [
            "item_id": try itemID(root: resolved.root, relativePath: resolved.relativePath),
            "name": resolved.url.lastPathComponent,
            "mime_type": UTType(filenameExtension: resolved.url.pathExtension)?.preferredMIMEType ?? "application/octet-stream",
            "size_bytes": data.count,
            "base64": data.base64EncodedString(),
        ]
    }

    static func itemID(root: URL, relativePath: String) throws -> String {
        guard !relativePath.hasPrefix("/"),
              !relativePath.split(separator: "/", omittingEmptySubsequences: false).contains(".."),
              !relativePath.split(separator: "/", omittingEmptySubsequences: false).contains(".") else {
            throw BridgeError("not_found", "iCloud Drive item was not found")
        }
        let locator = Locator(rootID: rootID(root), relativePath: relativePath)
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let data = try encoder.encode(locator)
        return data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    private struct ResolvedItem {
        var root: URL
        var relativePath: String
        var url: URL
    }

    private final class ErrorBox {
        var error: Error?
    }

    private static func approvedRoots(_ p: Params) throws -> [ResolvedItem] {
        let paths = try p.strings("allowed_roots")
        guard !paths.isEmpty else {
            throw BridgeError("source_unavailable", "No iCloud Drive folders are approved in Settings")
        }
        guard paths.count <= 32 else { throw BridgeError.invalid("too many approved iCloud Drive folders") }
        var roots: [ResolvedItem] = []
        var seen = Set<String>()
        for path in paths {
            guard path.hasPrefix("/") else { throw BridgeError.invalid("approved folder must be an absolute path") }
            let root = URL(fileURLWithPath: path).resolvingSymlinksInPath().standardizedFileURL
            guard root.path != "/", !seen.contains(root.path) else { continue }
            var isDirectory: ObjCBool = false
            guard FileManager.default.fileExists(atPath: root.path, isDirectory: &isDirectory), isDirectory.boolValue else {
                throw BridgeError("source_unavailable", "An approved iCloud Drive folder is no longer available")
            }
            roots.append(ResolvedItem(root: root, relativePath: "", url: root))
            seen.insert(root.path)
        }
        guard !roots.isEmpty else {
            throw BridgeError("source_unavailable", "No iCloud Drive folders are approved in Settings")
        }
        return roots
    }

    private static func resolve(_ id: String, in roots: [ResolvedItem]) throws -> ResolvedItem {
        guard id.count <= 4096,
              let data: Data = {
                  var encoded = id.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
                  while encoded.utf8.count % 4 != 0 { encoded.append("=") }
                  return Data(base64Encoded: encoded) ?? Data()
              }(), !data.isEmpty else {
            throw BridgeError("not_found", "iCloud Drive item was not found")
        }
        guard let locator = try? JSONDecoder().decode(Locator.self, from: data),
              !locator.relativePath.hasPrefix("/"),
              !locator.relativePath.split(separator: "/", omittingEmptySubsequences: false).contains(".."),
              !locator.relativePath.split(separator: "/", omittingEmptySubsequences: false).contains("."),
              !locator.relativePath.split(separator: "/", omittingEmptySubsequences: false).contains(where: { $0.hasPrefix(".") }),
              let root = roots.first(where: { rootID($0.root) == locator.rootID })?.root else {
            throw BridgeError("not_found", "iCloud Drive item was not found")
        }
        let url = locator.relativePath.isEmpty
            ? root
            : root.appendingPathComponent(locator.relativePath).standardizedFileURL
        guard contains(url, in: root),
              let safe = safeItem(url, root: root),
              safe.relativePath == locator.relativePath else {
            throw BridgeError("not_found", "iCloud Drive item was not found")
        }
        return safe
    }

    private static func safeItem(_ url: URL, root: URL) -> ResolvedItem? {
        let standardized = url.standardizedFileURL
        guard contains(standardized, in: root) else { return nil }
        let resolved = standardized.resolvingSymlinksInPath().standardizedFileURL
        guard contains(resolved, in: root),
              let values = try? standardized.resourceValues(forKeys: [.isSymbolicLinkKey]),
              values.isSymbolicLink != true else { return nil }
        let relative = resolved.path == root.path
            ? ""
            : String(resolved.path.dropFirst(root.path.count + 1))
        guard !relative.split(separator: "/", omittingEmptySubsequences: false).contains(where: { $0.hasPrefix(".") }) else {
            return nil
        }
        return ResolvedItem(root: root, relativePath: relative, url: resolved)
    }

    private static func contains(_ url: URL, in root: URL) -> Bool {
        url.path == root.path || url.path.hasPrefix(root.path + "/")
    }

    private static func rootID(_ root: URL) -> String {
        SHA256.hash(data: Data(root.path.utf8)).prefix(16).map { String(format: "%02x", $0) }.joined()
    }

    private static func children(of folder: ResolvedItem) throws -> [[String: Any]] {
        let urls: [URL]
        do {
            urls = try FileManager.default.contentsOfDirectory(
                at: folder.url,
                includingPropertiesForKeys: Array(resourceKeys),
                options: [.skipsHiddenFiles]
            )
        } catch {
            throw BridgeError("source_unavailable", "iCloud Drive could not list this folder")
        }
        var items: [[String: Any]] = []
        for url in urls {
            guard let safe = safeItem(url, root: folder.root) else { continue }
            items.append(try item(root: safe.root, relativePath: safe.relativePath, url: safe.url))
        }
        return items.sorted {
                let comparison = ($0["name"] as? String ?? "").localizedStandardCompare($1["name"] as? String ?? "")
                if comparison != .orderedSame { return comparison == .orderedAscending }
                return ($0["item_id"] as? String ?? "") < ($1["item_id"] as? String ?? "")
            }
    }

    private static func item(root: URL, relativePath: String, url: URL) throws -> [String: Any] {
        let values = try readResourceValues(url, keys: resourceKeys)
        let downloadStatus: String
        if values.isUbiquitousItem != true {
            downloadStatus = "local"
        } else if values.ubiquitousItemIsDownloading == true {
            downloadStatus = "downloading"
        } else if values.ubiquitousItemDownloadingStatus == .current {
            downloadStatus = "current"
        } else if values.ubiquitousItemDownloadingStatus == .downloaded {
            downloadStatus = "downloaded"
        } else if values.ubiquitousItemDownloadingStatus == .notDownloaded {
            downloadStatus = "not_downloaded"
        } else {
            downloadStatus = "unknown"
        }
        return [
            "item_id": try itemID(root: root, relativePath: relativePath),
            "name": url.lastPathComponent,
            "is_directory": values.isDirectory == true,
            "size_bytes": values.fileSize ?? 0,
            "created": ISO.optional(values.creationDate).map { $0 as Any } ?? NSNull(),
            "modified": ISO.optional(values.contentModificationDate).map { $0 as Any } ?? NSNull(),
            "is_icloud_item": values.isUbiquitousItem == true,
            "download_status": downloadStatus,
        ]
    }

    private static func requireDirectory(_ url: URL) throws {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDirectory), isDirectory.boolValue else {
            throw BridgeError("not_found", "iCloud Drive folder was not found")
        }
    }

    private static func requireFile(_ url: URL) throws {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDirectory), !isDirectory.boolValue else {
            throw BridgeError("not_found", "iCloud Drive file was not found")
        }
    }

    private static func ensureDownloaded(_ url: URL) throws {
        let values = try readResourceValues(url, keys: resourceKeys)
        guard values.isUbiquitousItem == true else { return }
        if values.ubiquitousItemDownloadingStatus == .notDownloaded {
            do {
                try FileManager.default.startDownloadingUbiquitousItem(at: url)
            } catch {
                throw BridgeError("source_unavailable", "iCloud could not start downloading this file")
            }
            throw BridgeError("content_unavailable", "iCloud is downloading this file; retry after its download completes")
        }
        if values.ubiquitousItemIsDownloading == true {
            throw BridgeError("content_unavailable", "iCloud is downloading this file; retry after its download completes")
        }
    }

    private static func coordinatedRead<T>(_ url: URL, read: (URL) throws -> T) throws -> T {
        let coordinator = NSFileCoordinator(filePresenter: nil)
        var coordinationError: NSError?
        var result: Result<T, Error>?
        coordinator.coordinate(readingItemAt: url, options: [], error: &coordinationError) { coordinatedURL in
            do {
                result = .success(try read(coordinatedURL))
            } catch {
                result = .failure(error)
            }
        }
        if coordinationError != nil {
            throw BridgeError("source_unavailable", "iCloud Drive could not read this file")
        }
        guard let result else {
            throw BridgeError("source_unavailable", "iCloud Drive did not provide the requested file")
        }
        return try result.get()
    }

    private static func readResourceValues(_ url: URL, keys: Set<URLResourceKey>) throws -> URLResourceValues {
        do {
            return try url.resourceValues(forKeys: keys)
        } catch {
            throw BridgeError("source_unavailable", "iCloud Drive could not read item metadata")
        }
    }
}
