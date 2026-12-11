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

let tileTop = CGColor(srgbRed: 1, green: 0.976, blue: 0.91, alpha: 1)
let tileBottom = CGColor(srgbRed: 0.929, green: 0.882, blue: 0.773, alpha: 1)
let bridgeColor = CGColor(srgbRed: 0.094, green: 0.235, blue: 0.314, alpha: 1)
let keystoneColor = CGColor(srgbRed: 0.851, green: 0.322, blue: 0.169, alpha: 1)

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

func markPoint(_ x: CGFloat, _ y: CGFloat) -> CGPoint {
    let scale: CGFloat = 824 / 114
    return CGPoint(x: 100 + (x - 7) * scale, y: 100 + (y - 7) * scale)
}

func bridgePier(right: Bool) -> CGPath {
    let p = CGMutablePath()
    if right {
        p.move(to: markPoint(108, 53))
        p.addLine(to: markPoint(98, 53))
        p.addCurve(to: markPoint(76, 44), control1: markPoint(89, 53), control2: markPoint(84, 46))
        p.addLine(to: markPoint(70.5, 62))
        p.addCurve(to: markPoint(87, 85), control1: markPoint(81, 65), control2: markPoint(87, 74))
        p.addLine(to: markPoint(87, 88))
        p.addLine(to: markPoint(103, 88))
        p.addLine(to: markPoint(103, 65))
        p.addLine(to: markPoint(108, 65))
    } else {
        p.move(to: markPoint(20, 53))
        p.addLine(to: markPoint(30, 53))
        p.addCurve(to: markPoint(52, 44), control1: markPoint(39, 53), control2: markPoint(44, 46))
        p.addLine(to: markPoint(57.5, 62))
        p.addCurve(to: markPoint(41, 85), control1: markPoint(47, 65), control2: markPoint(41, 74))
        p.addLine(to: markPoint(41, 88))
        p.addLine(to: markPoint(25, 88))
        p.addLine(to: markPoint(25, 65))
        p.addLine(to: markPoint(20, 65))
    }
    p.closeSubpath()
    return p
}

func keystonePath() -> CGPath {
    let p = CGMutablePath()
    p.move(to: markPoint(53.8, 39.5))
    p.addQuadCurve(to: markPoint(74.2, 39.5), control: markPoint(64, 36.9))
    p.addLine(to: markPoint(67.9, 60.8))
    p.addQuadCurve(to: markPoint(60.1, 60.8), control: markPoint(64, 60))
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
    ctx.setShadow(offset: CGSize(width: 0, height: 10), blur: 24, color: CGColor(gray: 0, alpha: 0.16))
    ctx.addPath(tileShape)
    ctx.setFillColor(tileBottom)
    ctx.fillPath()
    ctx.restoreGState()

    ctx.saveGState()
    ctx.addPath(tileShape)
    ctx.clip()
    let tileGradient = CGGradient(
        colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
        colors: [tileTop, tileBottom] as CFArray, locations: [0, 1])!
    ctx.drawLinearGradient(tileGradient, start: CGPoint(x: 0, y: tile.minY), end: CGPoint(x: 0, y: tile.maxY), options: [])

    ctx.addPath(bridgePier(right: false))
    ctx.addPath(bridgePier(right: true))
    ctx.setFillColor(bridgeColor)
    ctx.fillPath()

    ctx.addPath(keystonePath())
    ctx.setFillColor(keystoneColor)
    ctx.fillPath()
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
