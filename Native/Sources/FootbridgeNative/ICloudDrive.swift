import CryptoKit
import Foundation
import PDFKit
import UniformTypeIdentifiers

public enum ICloudDriveOps {
    static let maxReadBytes = 8 * 1024 * 1024
    static let cloudDocsContainer = "com~apple~CloudDocs"

    /// Replaces `~/Library/Mobile Documents` in tests.
    static var mobileDocumentsOverride: URL?

    struct Locator: Codable {
        var rootID: String
        var relativePath: String
    }

    static let resourceKeys: Set<URLResourceKey> = [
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
            let folder = try resolve(folderID, in: roots.all)
            try requireDirectory(folder.url)
            items = try children(of: folder, roots: roots)
        } else {
            items = try roots.selected.map { root in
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
            let folder = try resolve(folderID, in: roots.all)
            try requireDirectory(folder.url)
            scopes = folder.relativePath.isEmpty && folder.root.path == roots.cloudDocs?.path
                ? [folder] + roots.appFolders
                : [folder]
        } else {
            scopes = roots.all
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
        let resolved = try resolve(p.requiredString("item_id"), in: roots.all)
        return try item(root: resolved.root, relativePath: resolved.relativePath, url: resolved.url)
    }

    public static func read(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let resolved = try resolve(p.requiredString("item_id"), in: roots.all)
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
        let resolved = try resolve(p.requiredString("item_id"), in: roots.all)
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

    /// Resolves a file for a download link the engine serves itself. The local
    /// path is returned only to the engine; clients receive an opaque link.
    public static func resolveForDownload(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let resolved = try resolve(p.requiredString("item_id"), in: roots.all)
        try requireFile(resolved.url)
        let maxBytes = try p.int("max_bytes") ?? 100_000_000
        guard (1...1_000_000_000).contains(maxBytes) else {
            throw BridgeError.invalid("max_bytes must be between 1 and 1000000000")
        }
        let values = try readResourceValues(resolved.url, keys: resourceKeys)
        guard let size = values.fileSize else {
            throw BridgeError("source_unavailable", "iCloud Drive could not determine this file's size")
        }
        guard size <= maxBytes else {
            throw BridgeError("content_unavailable", "the file exceeds the maximum download link size")
        }
        try ensureDownloaded(resolved.url)
        return [
            "path": resolved.url.path,
            "name": resolved.url.lastPathComponent,
            "size_bytes": size,
            "mime_type": UTType(filenameExtension: resolved.url.pathExtension)?.preferredMIMEType ?? "application/octet-stream",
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

    struct ResolvedItem {
        var root: URL
        var relativePath: String
        var url: URL
    }

    final class ErrorBox {
        var error: Error?
    }

    struct Roots {
        /// Folders selected for the client, shown at the top level.
        var selected: [ResolvedItem]
        /// App folders Finder shows inside iCloud Drive; included when the whole iCloud Drive is selected.
        var appFolders: [ResolvedItem]
        var cloudDocs: URL?
        var all: [ResolvedItem] { selected + appFolders }
    }

    /// Reports whether a folder is iCloud Drive, a folder inside it, or an app folder Finder shows in iCloud Drive.
    public static func isICloudDriveFolder(_ url: URL) -> Bool {
        let folder = url.resolvingSymlinksInPath().standardizedFileURL
        var isDirectory: ObjCBool = false
        return FileManager.default.fileExists(atPath: folder.path, isDirectory: &isDirectory)
            && isDirectory.boolValue
            && isInsideICloudDrive(folder)
    }

    /// The iCloud Drive folder Finder shows in its sidebar.
    public static var iCloudDriveURL: URL {
        mobileDocumentsURL().appendingPathComponent(cloudDocsContainer, isDirectory: true)
    }

    /// A Finder-style label such as "iCloud Drive › Work" or "Pages › Drafts".
    public static func displayPath(_ path: String) -> String {
        let base = mobileDocumentsURL()
        let folder = URL(fileURLWithPath: path).standardizedFileURL
        guard folder.path.hasPrefix(base.path + "/") else { return path }
        let components = folder.path.dropFirst(base.path.count + 1).split(separator: "/").map(String.init)
        guard let container = components.first else { return path }
        if container == cloudDocsContainer {
            return (["iCloud Drive"] + components.dropFirst()).joined(separator: " › ")
        }
        guard components.count >= 2, components[1] == "Documents" else { return path }
        let app = displayName(ofRoot: base.appendingPathComponent(container).appendingPathComponent("Documents"))
        return ([app] + components.dropFirst(2)).joined(separator: " › ")
    }

    static func mobileDocumentsURL() -> URL {
        let base = mobileDocumentsOverride
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Mobile Documents", isDirectory: true)
        return base.resolvingSymlinksInPath().standardizedFileURL
    }

    static func isInsideICloudDrive(_ folder: URL) -> Bool {
        let base = mobileDocumentsURL()
        guard folder.path.hasPrefix(base.path + "/") else { return false }
        let components = folder.path.dropFirst(base.path.count + 1).split(separator: "/").map(String.init)
        guard let container = components.first, !components.contains(where: { $0.hasPrefix(".") }) else { return false }
        if container == cloudDocsContainer { return true }
        guard components.count >= 2, components[1] == "Documents" else { return false }
        return isVisibleContainer(base.appendingPathComponent(container, isDirectory: true))
    }

    static func isVisibleContainer(_ container: URL) -> Bool {
        guard let values = try? container.resourceValues(forKeys: [.isHiddenKey, .isSymbolicLinkKey, .isDirectoryKey]) else {
            return false
        }
        return values.isHidden != true && values.isSymbolicLink != true && values.isDirectory == true
    }

    static func visibleAppFolders() -> [ResolvedItem] {
        let base = mobileDocumentsURL()
        let containers = (try? FileManager.default.contentsOfDirectory(
            at: base,
            includingPropertiesForKeys: [.isHiddenKey, .isSymbolicLinkKey, .isDirectoryKey],
            options: [.skipsHiddenFiles]
        )) ?? []
        return containers
            .filter { $0.lastPathComponent != cloudDocsContainer && isVisibleContainer($0) }
            .compactMap { container in
                let documents = container.appendingPathComponent("Documents", isDirectory: true).standardizedFileURL
                guard let values = try? documents.resourceValues(forKeys: [.isSymbolicLinkKey, .isDirectoryKey]),
                      values.isDirectory == true, values.isSymbolicLink != true else { return nil }
                return ResolvedItem(root: documents, relativePath: "", url: documents)
            }
            .sorted { $0.url.path < $1.url.path }
    }

    static func displayName(ofRoot root: URL) -> String {
        let base = mobileDocumentsURL()
        if root.path == base.appendingPathComponent(cloudDocsContainer).path {
            return "iCloud Drive"
        }
        let container = root.deletingLastPathComponent()
        guard root.lastPathComponent == "Documents",
              container.deletingLastPathComponent().path == base.path else {
            return root.lastPathComponent
        }
        let raw = container.lastPathComponent
        if let localized = (try? container.resourceValues(forKeys: [.localizedNameKey]))?.localizedName,
           !localized.isEmpty, localized != raw {
            return localized
        }
        return raw.split(separator: "~").last.map(String.init) ?? raw
    }

    static func approvedRoots(_ p: Params) throws -> Roots {
        let paths = try p.strings("allowed_roots")
        guard !paths.isEmpty else {
            throw BridgeError("source_unavailable", "No iCloud Drive folders are selected for this client")
        }
        guard paths.count <= 32 else { throw BridgeError.invalid("too many iCloud Drive folders are selected") }
        var candidates: [URL] = []
        for path in paths {
            guard path.hasPrefix("/") else { throw BridgeError.invalid("selected folder must be an absolute path") }
            let root = URL(fileURLWithPath: path).resolvingSymlinksInPath().standardizedFileURL
            var isDirectory: ObjCBool = false
            guard FileManager.default.fileExists(atPath: root.path, isDirectory: &isDirectory), isDirectory.boolValue else {
                throw BridgeError("source_unavailable", "A selected iCloud Drive folder is no longer available")
            }
            guard isInsideICloudDrive(root) else {
                throw BridgeError("source_unavailable", "A selected folder is not in iCloud Drive")
            }
            candidates.append(root)
        }
        let cloudDocs = mobileDocumentsURL().appendingPathComponent(cloudDocsContainer, isDirectory: true).standardizedFileURL
        let wholeDrive = candidates.contains { $0.path == cloudDocs.path }
        let appFolders = wholeDrive ? visibleAppFolders() : []
        var selected: [ResolvedItem] = []
        var seen = Set<String>()
        for root in candidates where !seen.contains(root.path) {
            seen.insert(root.path)
            let nested = candidates.contains { $0.path != root.path && contains(root, in: $0) }
                || appFolders.contains { contains(root, in: $0.root) }
            if !nested {
                selected.append(ResolvedItem(root: root, relativePath: "", url: root))
            }
        }
        return Roots(
            selected: selected,
            appFolders: appFolders,
            cloudDocs: wholeDrive ? cloudDocs : nil
        )
    }

    static func resolve(_ id: String, in roots: [ResolvedItem]) throws -> ResolvedItem {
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

    static func safeItem(_ url: URL, root: URL) -> ResolvedItem? {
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

    static func contains(_ url: URL, in root: URL) -> Bool {
        url.path == root.path || url.path.hasPrefix(root.path + "/")
    }

    static func rootID(_ root: URL) -> String {
        SHA256.hash(data: Data(root.path.utf8)).prefix(16).map { String(format: "%02x", $0) }.joined()
    }

    static func children(of folder: ResolvedItem, roots: Roots) throws -> [[String: Any]] {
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
        if folder.relativePath.isEmpty, folder.root.path == roots.cloudDocs?.path {
            for app in roots.appFolders {
                items.append(try item(root: app.root, relativePath: "", url: app.url))
            }
        }
        return items.sorted {
                let comparison = ($0["name"] as? String ?? "").localizedStandardCompare($1["name"] as? String ?? "")
                if comparison != .orderedSame { return comparison == .orderedAscending }
                return ($0["item_id"] as? String ?? "") < ($1["item_id"] as? String ?? "")
            }
    }

    static func item(root: URL, relativePath: String, url: URL) throws -> [String: Any] {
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
            "name": relativePath.isEmpty ? displayName(ofRoot: root) : url.lastPathComponent,
            "is_directory": values.isDirectory == true,
            "size_bytes": values.fileSize ?? 0,
            "created": ISO.optional(values.creationDate).map { $0 as Any } ?? NSNull(),
            "modified": ISO.optional(values.contentModificationDate).map { $0 as Any } ?? NSNull(),
            "is_icloud_item": values.isUbiquitousItem == true,
            "download_status": downloadStatus,
        ]
    }

    static func requireDirectory(_ url: URL) throws {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDirectory), isDirectory.boolValue else {
            throw BridgeError("not_found", "iCloud Drive folder was not found")
        }
    }

    static func requireFile(_ url: URL) throws {
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDirectory), !isDirectory.boolValue else {
            throw BridgeError("not_found", "iCloud Drive file was not found")
        }
    }

    static func ensureDownloaded(_ url: URL) throws {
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

    static func coordinatedRead<T>(_ url: URL, read: (URL) throws -> T) throws -> T {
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

    static func readResourceValues(_ url: URL, keys: Set<URLResourceKey>) throws -> URLResourceValues {
        do {
            return try url.resourceValues(forKeys: keys)
        } catch {
            throw BridgeError("source_unavailable", "iCloud Drive could not read item metadata")
        }
    }
}
