import SwiftUI

/// Settings is hosted in an AppKit window without a toolbar, so SwiftUI's own NavigationStack
/// back button has nowhere to appear. Pushed pages show this control instead.
private struct BackBar: ViewModifier {
    let title: String
    let action: () -> Void

    func body(content: Content) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Button(action: action) {
                Label(title, systemImage: "chevron.backward")
            }
            .buttonStyle(.borderless)
            .keyboardShortcut("[", modifiers: .command)
            .help("Back to \(title) (⌘[)")
            .accessibilityLabel("Back to \(title)")
            .padding(.horizontal, 20)
            .padding(.vertical, 8)
            Divider()
            content
        }
        .navigationBarBackButtonHidden(true)
    }
}

extension View {
    func backBar(_ title: String, action: @escaping () -> Void) -> some View {
        modifier(BackBar(title: title, action: action))
    }
}
