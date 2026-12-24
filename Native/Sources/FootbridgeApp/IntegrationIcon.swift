import AppKit
import SwiftUI

struct IntegrationIcon: View {
    let integration: Integration
    var size: CGFloat = 16

    var body: some View {
        Group {
            if let icon = Self.appIcons[integration.rawValue] {
                Image(nsImage: icon)
                    .renderingMode(.original)
                    .resizable()
                    .aspectRatio(contentMode: .fit)
            } else {
                Image(systemName: integration.symbol)
                    .font(.system(size: size))
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }

    private static let appIcons: [String: NSImage] = {
        let bundleIdentifiers = [
            "messages": "com.apple.MobileSMS",
            "whatsapp": "net.whatsapp.WhatsApp",
            "mail": "com.apple.mail",
            "calendar": "com.apple.iCal",
            "reminders": "com.apple.reminders",
            "notes": "com.apple.Notes",
            "contacts": "com.apple.AddressBook",
            "shortcuts": "com.apple.shortcuts",
            "maps": "com.apple.Maps",
            "weather": "com.apple.weather",
        ]
        let workspace = NSWorkspace.shared
        return bundleIdentifiers.compactMapValues { bundleID in
            workspace.urlForApplication(withBundleIdentifier: bundleID).map { workspace.icon(forFile: $0.path) }
        }
    }()
}
