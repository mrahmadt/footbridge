import AppKit

/// The Keystone bridge mark from the application icon, drawn as a menu-bar template image.
/// Keep the shapes in step with `bridgePier` and `keystonePath` in Scripts/make-app-icon.swift.
enum MenuBarIcon {
    static let image: NSImage = {
        let markBounds = CGRect(x: 20, y: 38.2, width: 88, height: 49.8)
        let size = NSSize(width: 22, height: 16)
        let scale = size.width / markBounds.width
        let yOffset = (size.height - markBounds.height * scale) / 2

        let image = NSImage(size: size, flipped: true) { _ in
            func point(_ x: CGFloat, _ y: CGFloat) -> NSPoint {
                NSPoint(x: (x - markBounds.minX) * scale, y: yOffset + (y - markBounds.minY) * scale)
            }

            let path = NSBezierPath()
            for right in [false, true] {
                // Mirror the left pier across the mark's centre line, x = 64.
                func p(_ x: CGFloat, _ y: CGFloat) -> NSPoint { point(right ? 128 - x : x, y) }
                path.move(to: p(20, 53))
                path.line(to: p(30, 53))
                path.curve(to: p(52, 44), controlPoint1: p(39, 53), controlPoint2: p(44, 46))
                path.line(to: p(57.5, 62))
                path.curve(to: p(41, 85), controlPoint1: p(47, 65), controlPoint2: p(41, 74))
                path.line(to: p(41, 88))
                path.line(to: p(25, 88))
                path.line(to: p(25, 65))
                path.line(to: p(20, 65))
                path.close()
            }

            path.move(to: point(53.8, 39.5))
            path.curve(to: point(74.2, 39.5), controlPoint1: point(60.6, 37.77), controlPoint2: point(67.4, 37.77))
            path.line(to: point(67.9, 60.8))
            path.curve(to: point(60.1, 60.8), controlPoint1: point(65.3, 60.27), controlPoint2: point(62.7, 60.27))
            path.close()

            NSColor.black.setFill()
            path.fill()
            return true
        }
        image.isTemplate = true
        image.accessibilityDescription = "Footbridge"
        return image
    }()
}
