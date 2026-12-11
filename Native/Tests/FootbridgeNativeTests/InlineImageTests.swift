import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers
import XCTest
@testable import FootbridgeNative

final class InlineImageTests: XCTestCase {
    private func encoded(_ type: UTType, side: Int) throws -> Data {
        let context = try XCTUnwrap(CGContext(data: nil, width: side, height: side, bitsPerComponent: 8, bytesPerRow: 0,
                                              space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        for y in stride(from: 0, to: side, by: 8) {
            context.setFillColor(red: CGFloat(y % 255) / 255, green: 0.4, blue: CGFloat((y * 7) % 255) / 255, alpha: 1)
            context.fill(CGRect(x: 0, y: y, width: side, height: 8))
        }
        let image = try XCTUnwrap(context.makeImage())
        let out = NSMutableData()
        let destination = try XCTUnwrap(CGImageDestinationCreateWithData(out, type.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(destination, image, nil)
        XCTAssertTrue(CGImageDestinationFinalize(destination))
        return out as Data
    }

    func testWebImagesWithinLimitPassThrough() throws {
        let png = try encoded(.png, side: 64)
        let prepared = try XCTUnwrap(InlineImage.prepare(png, mime: "image/png"))
        XCTAssertEqual(prepared.mime, "image/png")
        XCTAssertEqual(prepared.data, png)
    }

    func testOtherFormatsAndLargeImagesBecomeBoundedJPEG() throws {
        let tiff = try encoded(.tiff, side: 3000)
        XCTAssertGreaterThan(tiff.count, InlineImage.maxBytes)
        let prepared = try XCTUnwrap(InlineImage.prepare(tiff, mime: "image/tiff"))
        XCTAssertEqual(prepared.mime, "image/jpeg")
        XCTAssertLessThanOrEqual(prepared.data.count, InlineImage.maxBytes)
        let source = try XCTUnwrap(CGImageSourceCreateWithData(prepared.data as CFData, nil))
        let props = try XCTUnwrap(CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any])
        XCTAssertLessThanOrEqual(props[kCGImagePropertyPixelWidth] as? Int ?? .max, 2048)
    }

    func testUndecodableDataIsUnsupported() {
        var out: JSONObject = [:]
        InlineImage.describe(Data("not an image".utf8), mime: "image/heic", into: &out)
        XCTAssertEqual(out["kind"] as? String, "unsupported")
        XCTAssertNil(out["base64"] as Any?)
    }
}
