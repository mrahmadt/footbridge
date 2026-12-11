import Combine
import Foundation
import Sparkle

@MainActor
final class ReleaseUpdates: NSObject, ObservableObject, SPUUpdaterDelegate, SPUStandardUserDriverDelegate {
    static let repository = URL(string: "https://github.com/mrahmadt/footbridge")!
    private static let interval: TimeInterval = 24 * 60 * 60
    private let defaults: UserDefaults
    private let fetch: () async throws -> (Data, URLResponse)
    private var timer: Timer?
    private var installer: SPUStandardUpdaterController?

    let version: String?
    let build: String?
    @Published private(set) var availableTag: String?
    @Published private(set) var message: String?
    @Published private(set) var checking = false
    @Published private(set) var automatic: Bool
    @Published private(set) var automaticallyInstalls = false
    @Published private(set) var canCheck = true
    var supportsInstallation: Bool { installer != nil }

    init(version: String? = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String,
         build: String? = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String,
         defaults: UserDefaults = .standard,
         fetch: @escaping () async throws -> (Data, URLResponse) = ReleaseUpdates.fetchLatest) {
        self.version = version
        self.build = build
        self.defaults = defaults
        self.fetch = fetch
        automatic = defaults.object(forKey: "updates.automatic") as? Bool ?? true
        super.init()
        if let tag = defaults.string(forKey: "updates.latestTag"), isNewer(tag) == true {
            availableTag = tag
        }
    }

    func start() {
        // Only the distribution build embeds a feed and its signing key before code signing.
        guard Bundle.main.object(forInfoDictionaryKey: "SUFeedURL") != nil else { schedule(); return }
        let controller = SPUStandardUpdaterController(startingUpdater: false, updaterDelegate: self, userDriverDelegate: self)
        installer = controller
        availableTag = nil
        let updater = controller.updater
        if !automatic, defaults.object(forKey: "SUEnableAutomaticChecks") == nil {
            updater.automaticallyChecksForUpdates = false
        }
        do {
            try updater.start()
            updater.publisher(for: \.canCheckForUpdates).assign(to: &$canCheck)
            updater.publisher(for: \.automaticallyChecksForUpdates).assign(to: &$automatic)
            updater.publisher(for: \.automaticallyDownloadsUpdates).assign(to: &$automaticallyInstalls)
        } catch {
            canCheck = false
            message = "Couldn’t start the software updater. \(error.localizedDescription)"
        }
    }

    func setAutomatic(_ enabled: Bool) {
        if let installer {
            installer.updater.automaticallyChecksForUpdates = enabled
        } else {
            automatic = enabled
            defaults.set(enabled, forKey: "updates.automatic")
            schedule()
        }
    }

    func setAutomaticallyInstalls(_ enabled: Bool) {
        installer?.updater.automaticallyDownloadsUpdates = enabled
    }

    nonisolated var supportsGentleScheduledUpdateReminders: Bool { true }

    func updater(_ updater: SPUUpdater, didFindValidUpdate item: SUAppcastItem) {
        availableTag = item.displayVersionString
        message = "Version \(item.displayVersionString) is available."
    }

    func updater(_ updater: SPUUpdater, willInstallUpdateOnQuit item: SUAppcastItem,
                 immediateInstallationBlock: @escaping () -> Void) -> Bool {
        availableTag = item.displayVersionString
        message = "Version \(item.displayVersionString) is ready to install when Footbridge quits."
        return false // Keep Sparkle's normal on-quit installation and reminders.
    }

    func updater(_ updater: SPUUpdater, didAbortWithError error: Error) {
        availableTag = nil
        message = error.localizedDescription
    }

    func updater(_ updater: SPUUpdater, userDidMake choice: SPUUserUpdateChoice,
                 forUpdate item: SUAppcastItem, state: SPUUserUpdateState) {
        if choice == .skip {
            availableTag = nil
            message = "Skipped version \(item.displayVersionString)."
        }
    }

    var availableReleaseURL: URL? {
        availableTag.map { Self.repository.appendingPathComponent("releases/tag").appendingPathComponent($0) }
    }

    func nextAutomaticCheck(at now: Date) -> Date? {
        guard installer == nil, automatic, version != nil else { return nil }
        guard let last = defaults.object(forKey: "updates.lastAttempt") as? Date else { return now }
        // A clock change shouldn't postpone the next check for more than a day.
        return max(now, min(last, now).addingTimeInterval(Self.interval))
    }

    func schedule() {
        timer?.invalidate()
        guard let next = nextAutomaticCheck(at: Date()) else { return }
        let timer = Timer(fire: next, interval: 0, repeats: false) { [weak self] _ in
            Task { @MainActor in
                guard let self, self.automatic else { return }
                await self.check()
            }
        }
        self.timer = timer
        RunLoop.main.add(timer, forMode: .common)
    }

    func check() async {
        if let installer {
            if canCheck { installer.checkForUpdates(nil) }
            return
        }
        guard !checking else { return }
        guard let version, Self.components(version) != nil else {
            message = "This build has no comparable version. Check the GitHub project for releases."
            return
        }
        checking = true
        defaults.set(Date(), forKey: "updates.lastAttempt")
        defer {
            checking = false
            schedule()
        }
        do {
            let (data, response) = try await fetch()
            guard let http = response as? HTTPURLResponse else { throw URLError(.badServerResponse) }
            switch http.statusCode {
            case 200:
                struct Release: Decodable { let tag_name: String }
                let tag = try JSONDecoder().decode(Release.self, from: data).tag_name
                guard let newer = isNewer(tag) else {
                    message = "The latest release tag isn’t a version Footbridge can compare."
                    return
                }
                availableTag = newer ? tag : nil
                defaults.set(tag, forKey: "updates.latestTag")
                message = newer ? nil : "Footbridge is up to date."
            case 404:
                availableTag = nil
                defaults.removeObject(forKey: "updates.latestTag")
                message = "No public release is available to check."
            default:
                message = "GitHub returned HTTP \(http.statusCode). Try again later."
            }
        } catch {
            message = "Couldn’t check for updates. \(error.localizedDescription)"
        }
    }

    private func isNewer(_ tag: String) -> Bool? {
        let candidate = tag.hasPrefix("v") ? String(tag.dropFirst()) : tag
        guard let version, let installed = Self.components(version),
              let released = Self.components(candidate) else { return nil }
        return installed.lexicographicallyPrecedes(released)
    }

    private static func components(_ value: String) -> [UInt]? {
        let parts = value.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3 else { return nil }
        var numbers: [UInt] = []
        for part in parts {
            guard part.utf8.allSatisfy({ (48...57).contains($0) }), let number = UInt(part) else { return nil }
            numbers.append(number)
        }
        return numbers
    }

    private nonisolated static func fetchLatest() async throws -> (Data, URLResponse) {
        let url = URL(string: "https://api.github.com/repos/mrahmadt/footbridge/releases/latest")!
        var request = URLRequest(url: url, timeoutInterval: 20)
        request.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
        request.setValue("Footbridge", forHTTPHeaderField: "User-Agent")
        let config = URLSessionConfiguration.ephemeral
        config.httpShouldSetCookies = false
        config.urlCredentialStorage = nil
        let session = URLSession(configuration: config)
        defer { session.finishTasksAndInvalidate() }
        return try await session.data(for: request)
    }
}
