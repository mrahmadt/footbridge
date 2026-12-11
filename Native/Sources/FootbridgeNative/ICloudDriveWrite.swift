import Foundation

/// File management inside the folders selected for a client. Everything goes
/// through FileManager and NSFileCoordinator on the synced iCloud Drive
/// folder, replaces an existing file only when asked (moving the old one to
/// the Trash), and never touches an item outside the selected folders.
extension ICloudDriveOps {
    static let maxInlineWriteBytes = 1_000_000
    static let maxImportBytes = 100_000_000
    static let maxCopyEntries = 5_000
    static let maxCopyBytes = 2_000_000_000

    /// Observes the Trash location of a trashed item; set only by tests.
    static var trashObserver: ((URL) -> Void)?

    enum ConflictPolicy {
        case fail
        case keepBoth
        /// Moves an existing file with the name to the Trash and puts the new
        /// file in its place. Folders and packages are never replaced.
        case replace
    }

    // MARK: - Operations

    /// Validates a destination without changing anything, so a download or
    /// upload link can be refused before it is issued.
    public static func checkDestination(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let parent = try writableParent(p, roots: roots)
        let name = try validatedName(p.requiredString("name"))
        let policy = try conflictPolicy(p, allowReplace: true)
        let target = try destinationURL(in: parent.url, name: name, isDirectory: false, policy: policy)
        return ["name": target.lastPathComponent, "replaces": policy == .replace && exists(target)]
    }

    public static func createFolder(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let parent = try writableParent(p, roots: roots)
        let name = try validatedName(p.requiredString("name"))
        let target = try destinationURL(in: parent.url, name: name, isDirectory: true, policy: try conflictPolicy(p))
        try coordinatedWrite(at: target) { url in
            try performWrite { try FileManager.default.createDirectory(at: url, withIntermediateDirectories: false) }
        }
        return try itemResult(for: target, root: parent.root)
    }

    public static func createFile(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let parent = try writableParent(p, roots: roots)
        let name = try validatedName(p.requiredString("name"))
        let policy = try conflictPolicy(p, allowReplace: true)
        let sources = ["text", "base64", "source_path"].filter { p.has($0) }
        guard sources.count == 1 else {
            throw BridgeError.invalid("provide exactly one of text, base64, or source_path")
        }

        var data: Data?
        var source: URL?
        switch sources[0] {
        case "text":
            data = Data((try p.string("text") ?? "").utf8)
        case "base64":
            guard let decoded = Data(base64Encoded: try p.requiredString("base64")) else {
                throw BridgeError.invalid("base64 is not valid base64")
            }
            data = decoded
        default:
            source = try importSource(try p.requiredString("source_path"))
        }
        if let data, data.count > maxInlineWriteBytes {
            throw BridgeError.invalid("inline content is limited to \(maxInlineWriteBytes) bytes; use an upload link for larger files")
        }

        let target = try destinationURL(in: parent.url, name: name, isDirectory: false, policy: policy)
        if policy == .replace, exists(target) {
            try replaceFile(at: target, data: data, source: source)
            var result = try itemResult(for: target, root: parent.root)
            result["replaced"] = true
            return result
        }
        try coordinatedWrite(at: target) { url in
            try performWrite {
                if let data {
                    try data.write(to: url, options: [.withoutOverwriting])
                } else if let source {
                    try FileManager.default.moveItem(at: source, to: url)
                }
            }
        }
        return try itemResult(for: target, root: parent.root)
    }

    public static func renameItem(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let item = try mutableItem(p, roots: roots)
        let name = try validatedName(p.requiredString("new_name"), field: "new_name")
        if name == item.url.lastPathComponent {
            return try itemResult(for: item.url, root: item.root)
        }
        let target = try destinationURL(
            in: item.url.deletingLastPathComponent(),
            name: name,
            isDirectory: isDirectory(item.url),
            policy: try conflictPolicy(p),
            renaming: item.url
        )
        try coordinatedMove(from: item.url, to: target)
        return try itemResult(for: target, root: item.root)
    }

    public static func moveItem(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let item = try mutableItem(p, roots: roots)
        let destination = try destinationFolder(p, roots: roots, for: item)
        let name = try p.string("new_name").map { try validatedName($0, field: "new_name") } ?? item.url.lastPathComponent
        if destination.url.path == item.url.deletingLastPathComponent().path, name == item.url.lastPathComponent {
            return try itemResult(for: item.url, root: item.root)
        }
        let target = try destinationURL(
            in: destination.url,
            name: name,
            isDirectory: isDirectory(item.url),
            policy: try conflictPolicy(p),
            renaming: item.url
        )
        try coordinatedMove(from: item.url, to: target)
        return try itemResult(for: target, root: destination.root)
    }

    public static func copyItem(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let item = try mutableItem(p, roots: roots)
        let destination = try destinationFolder(p, roots: roots, for: item)
        let name = try p.string("new_name").map { try validatedName($0, field: "new_name") } ?? item.url.lastPathComponent
        try requireCopyable(item.url)
        let target = try destinationURL(
            in: destination.url,
            name: name,
            isDirectory: isDirectory(item.url),
            policy: try conflictPolicy(p, copyDefault: true)
        )
        try coordinatedCopy(from: item.url, to: target)
        return try itemResult(for: target, root: destination.root)
    }

    public static func trashItem(_ p: Params) throws -> Any? {
        let roots = try approvedRoots(p)
        let item = try mutableItem(p, roots: roots)
        let name = item.url.lastPathComponent
        let wasDirectory = isDirectory(item.url)
        try coordinatedWrite(at: item.url, options: .forDeleting) { url in
            try performWrite {
                var trashed: NSURL?
                try FileManager.default.trashItem(at: url, resultingItemURL: &trashed)
                if let trashed { trashObserver?(trashed as URL) }
            }
        }
        return ["trashed": true, "name": name, "is_directory": wasDirectory]
    }

    // MARK: - Resolution and validation

    private static func writableParent(_ p: Params, roots: Roots) throws -> ResolvedItem {
        let parent = try resolve(p.requiredString("parent_id"), in: roots.all)
        try requireDirectory(parent.url)
        try requireOutsidePackage(parent.url, root: parent.root)
        return parent
    }

    /// An item the client may rename, move, copy, or trash: never a selected
    /// folder or an app folder itself, and never something inside a package.
    private static func mutableItem(_ p: Params, roots: Roots) throws -> ResolvedItem {
        let item = try resolve(p.requiredString("item_id"), in: roots.all)
        guard !item.relativePath.isEmpty else {
            throw BridgeError("unsupported_operation", "iCloud Drive itself and the folders selected for this client can't be renamed, moved, copied, or trashed")
        }
        try requireOutsidePackage(item.url.deletingLastPathComponent(), root: item.root)
        return item
    }

    private static func destinationFolder(_ p: Params, roots: Roots, for item: ResolvedItem) throws -> ResolvedItem {
        let destination = try resolve(p.requiredString("destination_id"), in: roots.all)
        try requireDirectory(destination.url)
        try requireOutsidePackage(destination.url, root: destination.root)
        if destination.url.path == item.url.path || destination.url.path.hasPrefix(item.url.path + "/") {
            throw BridgeError.invalid("a folder can't be moved or copied into itself")
        }
        return destination
    }

    private static func requireOutsidePackage(_ directory: URL, root: URL) throws {
        var current = directory
        while contains(current, in: root), current.path != root.path {
            if (try? current.resourceValues(forKeys: [.isPackageKey]))?.isPackage == true {
                throw BridgeError("unsupported_operation", "files inside a package such as a Pages or Numbers document can't be changed; change the document as a whole instead")
            }
            current = current.deletingLastPathComponent()
        }
    }

    static func validatedName(_ name: String, field: String = "name") throws -> String {
        guard !name.isEmpty, name.utf8.count <= 255 else {
            throw BridgeError.invalid("\(field) must be 1 to 255 bytes long")
        }
        guard name == name.trimmingCharacters(in: .whitespacesAndNewlines) else {
            throw BridgeError.invalid("\(field) must not start or end with whitespace")
        }
        guard !name.hasPrefix(".") else {
            throw BridgeError.invalid("\(field) must not start with a dot; hidden items are not supported")
        }
        guard !name.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7f || $0 == "/" || $0 == ":" }) else {
            throw BridgeError.invalid("\(field) must not contain /, :, or control characters")
        }
        guard !name.lowercased().hasSuffix(".icloud") else {
            throw BridgeError.invalid("\(field) must not end with .icloud")
        }
        return name
    }

    private static func conflictPolicy(_ p: Params, copyDefault: Bool = false, allowReplace: Bool = false) throws -> ConflictPolicy {
        switch try p.string("on_conflict") ?? (copyDefault ? "keep_both" : "fail") {
        case "fail": return .fail
        case "keep_both": return .keepBoth
        case "replace" where allowReplace: return .replace
        default:
            throw BridgeError.invalid(allowReplace ? "on_conflict must be fail, keep_both, or replace" : "on_conflict must be fail or keep_both")
        }
    }

    /// A plain file that `replace` may move to the Trash: not a folder, a
    /// package such as a Pages document, or a symbolic link.
    private static func isReplaceableFile(_ url: URL) -> Bool {
        (try? url.resourceValues(forKeys: [.isRegularFileKey]))?.isRegularFile == true
    }

    private static func exists(_ url: URL) -> Bool {
        (try? FileManager.default.attributesOfItem(atPath: url.path)) != nil
    }

    private static func isDirectory(_ url: URL) -> Bool {
        (try? url.resourceValues(forKeys: [.isDirectoryKey]))?.isDirectory == true
    }

    /// Picks the destination in `directory`. When the name is taken the call
    /// fails, keeps both by numbering the new name like Finder, or, for
    /// `replace`, returns the existing file's location.
    private static func destinationURL(
        in directory: URL,
        name: String,
        isDirectory: Bool,
        policy: ConflictPolicy,
        renaming source: URL? = nil
    ) throws -> URL {
        let first = directory.appendingPathComponent(name, isDirectory: isDirectory)
        if let source,
           source.deletingLastPathComponent().path == directory.path,
           source.lastPathComponent.compare(name, options: [.caseInsensitive]) == .orderedSame {
            return first
        }
        if !exists(first) { return first }
        if policy == .replace {
            guard isReplaceableFile(first) else {
                throw BridgeError("conflict", "\"\(name)\" is a folder or package in that folder; only files can be replaced")
            }
            return first
        }
        guard policy == .keepBoth else {
            throw BridgeError("conflict", "an item named \"\(name)\" already exists in that folder")
        }
        let nsName = name as NSString
        let ext = isDirectory ? "" : nsName.pathExtension
        let base = ext.isEmpty ? name : nsName.deletingPathExtension
        for number in 2...999 {
            let candidate = ext.isEmpty ? "\(base) \(number)" : "\(base) \(number).\(ext)"
            guard candidate.utf8.count <= 255 else { break }
            let url = directory.appendingPathComponent(candidate, isDirectory: isDirectory)
            if !exists(url) { return url }
        }
        throw BridgeError("conflict", "could not find a free name for \"\(name)\" in that folder")
    }

    private static func importSource(_ path: String) throws -> URL {
        guard path.hasPrefix("/") else { throw BridgeError.invalid("source_path must be absolute") }
        let url = URL(fileURLWithPath: path)
        guard let values = try? url.resourceValues(forKeys: [.isRegularFileKey, .isSymbolicLinkKey, .fileSizeKey]),
              values.isRegularFile == true, values.isSymbolicLink != true, let size = values.fileSize else {
            throw BridgeError("not_found", "the uploaded file was not found")
        }
        guard size <= maxImportBytes else {
            throw BridgeError.invalid("the uploaded file exceeds the maximum upload size")
        }
        return url
    }

    /// Refuses copies that could not finish quickly or would download a lot of
    /// cloud-only content; starts the downloads and asks to retry instead.
    private static func requireCopyable(_ url: URL) throws {
        guard isDirectory(url) else {
            let size = try readResourceValues(url, keys: [.fileSizeKey]).fileSize ?? 0
            guard size <= maxCopyBytes else {
                throw BridgeError("unsupported_operation", "the file is too large to copy here; copy it in Finder")
            }
            try ensureDownloaded(url)
            return
        }
        let keys: Set<URLResourceKey> = [.isRegularFileKey, .fileSizeKey, .isUbiquitousItemKey, .ubiquitousItemDownloadingStatusKey]
        guard let enumerator = FileManager.default.enumerator(at: url, includingPropertiesForKeys: Array(keys), options: [], errorHandler: { _, _ in false }) else {
            throw BridgeError("source_unavailable", "iCloud Drive could not read this folder")
        }
        var entries = 0
        var bytes = 0
        var cloudOnly: [URL] = []
        while let next = enumerator.nextObject() as? URL {
            entries += 1
            guard entries <= maxCopyEntries else {
                throw BridgeError("unsupported_operation", "the folder has more than \(maxCopyEntries) items; copy it in Finder")
            }
            guard let values = try? next.resourceValues(forKeys: keys) else { continue }
            if values.isRegularFile == true {
                bytes += values.fileSize ?? 0
                guard bytes <= maxCopyBytes else {
                    throw BridgeError("unsupported_operation", "the folder is too large to copy here; copy it in Finder")
                }
                if values.isUbiquitousItem == true, values.ubiquitousItemDownloadingStatus == .notDownloaded {
                    cloudOnly.append(next)
                }
            }
        }
        if !cloudOnly.isEmpty {
            for file in cloudOnly.prefix(100) { try? FileManager.default.startDownloadingUbiquitousItem(at: file) }
            throw BridgeError("content_unavailable", "\(cloudOnly.count) file(s) in this folder are still in iCloud; downloads started, retry after they finish")
        }
    }

    // MARK: - Coordinated changes

    private static func itemResult(for url: URL, root: URL) throws -> [String: Any] {
        guard let safe = safeItem(url, root: root) else {
            throw BridgeError("source_unavailable", "iCloud Drive could not find the changed item")
        }
        return try item(root: safe.root, relativePath: safe.relativePath, url: safe.url)
    }

    private static func performWrite<T>(_ body: () throws -> T) throws -> T {
        do {
            return try body()
        } catch let error as BridgeError {
            throw error
        } catch {
            throw writeError(error)
        }
    }

    private static func writeError(_ error: Error) -> BridgeError {
        switch (error as NSError).code {
        case NSFileWriteFileExistsError:
            return BridgeError("conflict", "an item with that name already exists")
        case NSFileWriteOutOfSpaceError:
            return BridgeError("source_unavailable", "there is not enough storage space for this change")
        case NSFileNoSuchFileError, NSFileReadNoSuchFileError:
            return BridgeError("not_found", "iCloud Drive item was not found")
        default:
            return BridgeError("source_unavailable", "iCloud Drive could not complete this change")
        }
    }

    private static func coordinatedWrite(
        at url: URL,
        options: NSFileCoordinator.WritingOptions = [],
        _ body: (URL) throws -> Void
    ) throws {
        var coordinationError: NSError?
        var failure: Error?
        NSFileCoordinator(filePresenter: nil).coordinate(writingItemAt: url, options: options, error: &coordinationError) { coordinated in
            do { try body(coordinated) } catch { failure = error }
        }
        if let failure { throw failure }
        if coordinationError != nil {
            throw BridgeError("source_unavailable", "iCloud Drive could not complete this change")
        }
    }

    /// Writes the new content beside the destination first, then, in one
    /// coordinated change, moves the existing file to the Trash and the new
    /// file into its place. If the new file can't be put in place, the old one
    /// is moved back.
    private static func replaceFile(at target: URL, data: Data?, source: URL?) throws {
        var staging: URL?
        defer { if let staging { try? FileManager.default.removeItem(at: staging) } }
        let newFile: URL
        if let data {
            let directory = try performWrite {
                try FileManager.default.url(for: .itemReplacementDirectory, in: .userDomainMask, appropriateFor: target.deletingLastPathComponent(), create: true)
            }
            staging = directory
            newFile = directory.appendingPathComponent(target.lastPathComponent)
            try performWrite { try data.write(to: newFile, options: [.withoutOverwriting]) }
        } else if let source {
            newFile = source
        } else {
            throw BridgeError.invalid("provide exactly one of text, base64, or source_path")
        }

        try coordinatedWrite(at: target, options: .forReplacing) { url in
            try performWrite {
                var trashed: URL?
                if exists(url) {
                    guard isReplaceableFile(url) else {
                        throw BridgeError("conflict", "\"\(url.lastPathComponent)\" is now a folder or package; only files can be replaced")
                    }
                    var result: NSURL?
                    try FileManager.default.trashItem(at: url, resultingItemURL: &result)
                    trashed = result as URL?
                }
                do {
                    try FileManager.default.moveItem(at: newFile, to: url)
                } catch {
                    if let trashed, !exists(url) { try? FileManager.default.moveItem(at: trashed, to: url) }
                    throw error
                }
                if let trashed { trashObserver?(trashed) }
            }
        }
    }

    private static func coordinatedMove(from source: URL, to target: URL) throws {
        var coordinationError: NSError?
        var failure: Error?
        NSFileCoordinator(filePresenter: nil).coordinate(
            writingItemAt: source, options: .forMoving,
            writingItemAt: target, options: [],
            error: &coordinationError
        ) { from, to in
            do { try performWrite { try FileManager.default.moveItem(at: from, to: to) } } catch { failure = error }
        }
        if let failure { throw failure }
        if coordinationError != nil {
            throw BridgeError("source_unavailable", "iCloud Drive could not complete this change")
        }
    }

    private static func coordinatedCopy(from source: URL, to target: URL) throws {
        var coordinationError: NSError?
        var failure: Error?
        NSFileCoordinator(filePresenter: nil).coordinate(
            readingItemAt: source, options: [],
            writingItemAt: target, options: [],
            error: &coordinationError
        ) { from, to in
            do { try performWrite { try FileManager.default.copyItem(at: from, to: to) } } catch { failure = error }
        }
        if let failure { throw failure }
        if coordinationError != nil {
            throw BridgeError("source_unavailable", "iCloud Drive could not complete this change")
        }
    }
}
