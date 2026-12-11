import AppKit
import SwiftUI

/// Hosts settings in an AppKit window because a menu-bar-only app must switch to a regular
/// activation policy before macOS will bring its window in front of other apps.
@MainActor
final class SettingsWindowController: NSObject, NSWindowDelegate {
    static let shared = SettingsWindowController()
    static let showAtLaunchKey = "setup.showSettingsAtLaunch"

    static var showsAtLaunch: Bool {
        UserDefaults.standard.object(forKey: showAtLaunchKey) as? Bool ?? true
    }

    private var window: NSWindow?

    func show(model: AppModel, section: SettingsSection? = nil) {
        if let section {
            model.settingsSelection = section
        }
        if window == nil {
            let hosting = NSHostingController(
                rootView: SettingsView(model: model, permissions: model.permissions)
                    .frame(minWidth: 760, minHeight: 540)
            )
            hosting.sceneBridgingOptions = [.toolbars, .title]
            let window = NSWindow(contentViewController: hosting)
            window.title = "Footbridge Settings"
            window.styleMask = [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView]
            window.isReleasedWhenClosed = false
            window.delegate = self
            window.setContentSize(NSSize(width: 900, height: 620))
            window.center()
            window.setFrameAutosaveName("FootbridgeSettingsWindow")
            self.window = window
        }
        guard let window else { return }
        closeMenuBarPanel()
        NSApp.setActivationPolicy(.regular)
        if window.isMiniaturized {
            window.deminiaturize(nil)
        }
        window.collectionBehavior.insert(.moveToActiveSpace)
        bringForward(window)
        // A menu-bar app's activation-policy change completes on a later run-loop turn, so a
        // first activation can be ignored. Repeat once after the change has settled.
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.15) { [weak self] in
            guard window.isVisible else { return }
            self?.bringForward(window)
        }
        model.permissions.refreshAll()
    }

    private func bringForward(_ window: NSWindow) {
        NSRunningApplication.current.activate(options: [.activateAllWindows])
        NSApp.activate(ignoringOtherApps: true)
        window.makeKeyAndOrderFront(nil)
        window.orderFrontRegardless()
    }

    /// The menu-bar panel stays above normal windows while open, which hides the settings window.
    private func closeMenuBarPanel() {
        for panel in NSApp.windows where panel !== window && String(describing: type(of: panel)).contains("MenuBarExtra") {
            panel.orderOut(nil)
        }
    }

    func windowWillClose(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory)
    }
}
