// Draws the Footbridge application icon and writes Native/Resources/AppIcon.icns.
//
//   swift Scripts/make-app-icon.swift
//
// The icon is drawn entirely by this script, so it has no other source asset. Rerun it after
// changing the drawing and commit the regenerated AppIcon.icns.
import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

struct RGB {
    let r: CGFloat, g: CGFloat, b: CGFloat
    func cg(_ alpha: CGFloat = 1) -> CGColor { CGColor(srgbRed: r, green: g, blue: b, alpha: alpha) }
    func scaled(_ k: CGFloat) -> RGB { RGB(r: r * k, g: g * k, b: b * k) }
}

// The same palette as the app's settings window.
let paperTop = RGB(r: 0.985, g: 0.965, b: 0.905)
let paperBottom = RGB(r: 0.925, g: 0.895, b: 0.805)
let dividers = [
    RGB(r: 0.10, g: 0.31, b: 0.66),  // ultramarine
    RGB(r: 0.04, g: 0.48, b: 0.48),  // teal
    RGB(r: 0.23, g: 0.52, b: 0.27),  // green
    RGB(r: 0.87, g: 0.34, b: 0.12),  // orange
    RGB(r: 0.96, g: 0.70, b: 0.12),  // yellow, the front divider
]

/// A superellipse with the proportions of a macOS app-icon tile.
func tilePath(in rect: CGRect) -> CGPath {
    let path = CGMutablePath()
    let n: CGFloat = 5
    let cx = rect.midX, cy = rect.midY, a = rect.width / 2, b = rect.height / 2
    let steps = 720
    for i in 0...steps {
        let t = CGFloat(i) / CGFloat(steps) * 2 * .pi
        let c = cos(t), s = sin(t)
        let x = cx + a * (c < 0 ? -1 : 1) * pow(abs(c), 2 / n)
        let y = cy + b * (s < 0 ? -1 : 1) * pow(abs(s), 2 / n)
        i == 0 ? path.move(to: CGPoint(x: x, y: y)) : path.addLine(to: CGPoint(x: x, y: y))
    }
    path.closeSubpath()
    return path
}

/// A divider card with a tab on its top edge, in top-left-origin coordinates.
func dividerPath(card: CGRect, tabX: CGFloat, tabWidth: CGFloat, tabHeight: CGFloat) -> CGPath {
    let r: CGFloat = 34, tr: CGFloat = 22, fillet: CGFloat = 18
    let p = CGMutablePath()
    let top = card.minY, bottom = card.maxY, left = card.minX, right = card.maxX
    let tabLeft = tabX, tabRight = tabX + tabWidth, tabTop = top - tabHeight
    if tabLeft - fillet > left + r {
        p.move(to: CGPoint(x: left, y: top + r))
        p.addArc(tangent1End: CGPoint(x: left, y: top), tangent2End: CGPoint(x: left + r, y: top), radius: r)
        p.addLine(to: CGPoint(x: tabLeft - fillet, y: top))
        p.addQuadCurve(to: CGPoint(x: tabLeft, y: top - fillet), control: CGPoint(x: tabLeft, y: top))
    } else {
        // A tab flush with the left edge continues that edge straight up.
        p.move(to: CGPoint(x: tabLeft, y: top))
    }
    p.addArc(tangent1End: CGPoint(x: tabLeft, y: tabTop), tangent2End: CGPoint(x: tabLeft + tr, y: tabTop), radius: tr)
    p.addArc(tangent1End: CGPoint(x: tabRight, y: tabTop), tangent2End: CGPoint(x: tabRight, y: tabTop + tr), radius: tr)
    if tabRight + fillet < right - r {
        p.addLine(to: CGPoint(x: tabRight, y: top - fillet))
        p.addQuadCurve(to: CGPoint(x: tabRight + fillet, y: top), control: CGPoint(x: tabRight, y: top))
        p.addArc(tangent1End: CGPoint(x: right, y: top), tangent2End: CGPoint(x: right, y: top + r), radius: r)
    } else {
        p.addArc(tangent1End: CGPoint(x: right, y: top), tangent2End: CGPoint(x: right, y: top + r), radius: tr)
    }
    p.addArc(tangent1End: CGPoint(x: right, y: bottom), tangent2End: CGPoint(x: right - r, y: bottom), radius: r)
    p.addArc(tangent1End: CGPoint(x: left, y: bottom), tangent2End: CGPoint(x: left, y: bottom - r), radius: r)
    p.closeSubpath()
    return p
}

func drawIcon(pixels: Int) -> CGImage {
    let ctx = CGContext(
        data: nil, width: pixels, height: pixels, bitsPerComponent: 8, bytesPerRow: 0,
        space: CGColorSpace(name: CGColorSpace.sRGB)!,
        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    let s = CGFloat(pixels) / 1024
    // Draw in a 1024-point, top-left-origin space.
    ctx.translateBy(x: 0, y: CGFloat(pixels))
    ctx.scaleBy(x: s, y: -s)

    let tile = CGRect(x: 100, y: 100, width: 824, height: 824)
    let tileShape = tilePath(in: tile)

    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0, height: 10), blur: 24, color: CGColor(gray: 0, alpha: 0.28))
    ctx.addPath(tileShape)
    ctx.setFillColor(paperBottom.cg())
    ctx.fillPath()
    ctx.restoreGState()

    ctx.saveGState()
    ctx.addPath(tileShape)
    ctx.clip()
    let paper = CGGradient(
        colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
        colors: [paperTop.cg(), paperBottom.cg()] as CFArray, locations: [0, 1])!
    ctx.drawLinearGradient(paper, start: CGPoint(x: 0, y: tile.minY), end: CGPoint(x: 0, y: tile.maxY), options: [])

    let cardLeft: CGFloat = 196, cardRight: CGFloat = 828, cardBottom: CGFloat = 812
    let firstTop: CGFloat = 282, step: CGFloat = 86
    let tabWidth: CGFloat = 196, tabHeight: CGFloat = 74
    let tabStride = (cardRight - cardLeft - tabWidth) / CGFloat(dividers.count - 1)
    for (i, color) in dividers.enumerated() {
        let card = CGRect(x: cardLeft, y: firstTop + CGFloat(i) * step, width: cardRight - cardLeft,
                          height: cardBottom - (firstTop + CGFloat(i) * step))
        let shape = dividerPath(card: card, tabX: cardLeft + CGFloat(i) * tabStride, tabWidth: tabWidth, tabHeight: tabHeight)

        ctx.saveGState()
        ctx.setShadow(offset: .zero, blur: 18, color: CGColor(gray: 0, alpha: 0.24))
        ctx.addPath(shape)
        ctx.setFillColor(color.cg())
        ctx.fillPath()
        ctx.restoreGState()

        ctx.saveGState()
        ctx.addPath(shape)
        ctx.clip()
        let sheen = CGGradient(
            colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
            colors: [CGColor(gray: 1, alpha: 0.20), CGColor(gray: 1, alpha: 0)] as CFArray, locations: [0, 1])!
        ctx.drawLinearGradient(sheen, start: CGPoint(x: 0, y: card.minY - tabHeight),
                               end: CGPoint(x: 0, y: card.minY + step), options: [])
        ctx.restoreGState()

        ctx.addPath(shape)
        ctx.setStrokeColor(color.scaled(0.78).cg(0.55))
        ctx.setLineWidth(3)
        ctx.strokePath()
    }

    // Ruled lines on the front divider read as a record without adding text to the icon.
    let front = dividers[dividers.count - 1].scaled(0.80)
    let frontTop = firstTop + CGFloat(dividers.count - 1) * step
    ctx.setStrokeColor(front.cg(0.55))
    ctx.setLineWidth(14)
    ctx.setLineCap(.round)
    for (j, width) in [360.0, 250.0].enumerated() {
        let y = frontTop + 76 + CGFloat(j) * 52
        ctx.move(to: CGPoint(x: cardLeft + 60, y: y))
        ctx.addLine(to: CGPoint(x: cardLeft + 60 + CGFloat(width), y: y))
    }
    ctx.strokePath()
    ctx.restoreGState()

    ctx.addPath(tileShape)
    ctx.setStrokeColor(CGColor(gray: 0, alpha: 0.10))
    ctx.setLineWidth(2)
    ctx.strokePath()

    return ctx.makeImage()!
}

func writePNG(_ image: CGImage, to url: URL) throws {
    guard let dest = CGImageDestinationCreateWithURL(url as CFURL, UTType.png.identifier as CFString, 1, nil) else {
        throw CocoaError(.fileWriteUnknown)
    }
    CGImageDestinationAddImage(dest, image, nil)
    guard CGImageDestinationFinalize(dest) else { throw CocoaError(.fileWriteUnknown) }
}

let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
let output = root.appendingPathComponent("Native/Resources/AppIcon.icns")
let iconset = FileManager.default.temporaryDirectory.appendingPathComponent("FootbridgeIcon-\(UUID().uuidString).iconset")
try FileManager.default.createDirectory(at: iconset, withIntermediateDirectories: true)
defer { try? FileManager.default.removeItem(at: iconset) }

for points in [16, 32, 128, 256, 512] {
    try writePNG(drawIcon(pixels: points), to: iconset.appendingPathComponent("icon_\(points)x\(points).png"))
    try writePNG(drawIcon(pixels: points * 2), to: iconset.appendingPathComponent("icon_\(points)x\(points)@2x.png"))
}
if let preview = ProcessInfo.processInfo.environment["FOOTBRIDGE_ICON_PREVIEW"] {
    try writePNG(drawIcon(pixels: 1024), to: URL(fileURLWithPath: preview))
}

try FileManager.default.createDirectory(at: output.deletingLastPathComponent(), withIntermediateDirectories: true)
let iconutil = Process()
iconutil.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
iconutil.arguments = ["--convert", "icns", "--output", output.path, iconset.path]
try iconutil.run()
iconutil.waitUntilExit()
guard iconutil.terminationStatus == 0 else {
    FileHandle.standardError.write("iconutil failed\n".data(using: .utf8)!)
    exit(1)
}
print("Wrote \(output.path)")
