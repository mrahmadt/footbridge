import Foundation
import ImageIO
import UniformTypeIdentifiers

/// Prepares images for inline return to MCP clients: web-compatible formats
/// within a fixed size, downscaled and re-encoded as JPEG when necessary.
public enum InlineImage {
    public static let maxBytes = 1_400_000
    static let webTypes: Set<String> = ["image/png", "image/jpeg", "image/gif", "image/webp"]

    public static func prepare(_ data: Data, mime: String) -> (data: Data, mime: String)? {
        if webTypes.contains(mime), data.count <= maxBytes { return (data, mime) }
        guard let source = CGImageSourceCreateWithData(data as CFData, nil), CGImageSourceGetCount(source) > 0 else { return nil }
        for side in [2048, 1536, 1024, 768] {
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceCreateThumbnailWithTransform: true,
                kCGImageSourceThumbnailMaxPixelSize: side,
            ]
            guard let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) else { return nil }
            let out = NSMutableData()
            guard let destination = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil) else { return nil }
            CGImageDestinationAddImage(destination, image, [kCGImageDestinationLossyCompressionQuality: 0.82] as CFDictionary)
            guard CGImageDestinationFinalize(destination) else { return nil }
            if out.length <= maxBytes { return (out as Data, "image/jpeg") }
        }
        return nil
    }

    /// Fills `out` with kind/mime_type/base64, or an unsupported reason.
    static func describe(_ data: Data, mime: String, into out: inout JSONObject) {
        guard let prepared = prepare(data, mime: mime) else {
            out["kind"] = "unsupported"
            out["reason"] = "the image could not be converted to a supported format within 1.4 MB"
            return
        }
        out["kind"] = "image"
        out["mime_type"] = prepared.mime
        out["base64"] = prepared.data.base64EncodedString()
        if prepared.mime != mime { out["converted_from"] = mime }
    }
}
