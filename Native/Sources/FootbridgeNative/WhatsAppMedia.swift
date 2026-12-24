import Foundation
import ImageIO
import UniformTypeIdentifiers

/// Voice transcripts, images and file details for single WhatsApp messages, and chat photos.
/// Files are read with FileManager from WhatsApp's container, only for chats the reader returns,
/// and their paths are never returned.
extension WhatsAppOps {
    struct MediaRow {
        let id: String
        let type: Int64
        let mime: String?
        let title: String?
        let path: String?
        let size: Int64?
        let seconds: Int64?
        let thumbnail: String?

        /// The kind of file the message carries: nil for messages without a file, and unmapped
        /// for types Footbridge doesn't recognize, whose files aren't returned.
        var kind: String? {
            switch type {
            case 1: return "image"
            case 2, 11: return "video"
            case 3: return mime?.lowercased().hasPrefix("audio/ogg") == true ? "voice" : "audio"
            case 8: return "document"
            case 15: return "sticker"
            case _ where WhatsAppOps.mappedTypes.contains(type): return nil
            default: return mime == nil ? nil : "unmapped"
            }
        }
    }

    static func mediaRow(_ store: Store, _ id: String) throws -> MediaRow? {
        guard let pk = Int64(id), pk > 0 else { return nil }
        let thumbnail = try store.db.columns("ZWAMEDIAITEM").contains("ZXMPPTHUMBPATH") ? "mi.ZXMPPTHUMBPATH" : "NULL"
        return try store.db.query("""
            SELECT m.Z_PK, m.ZMESSAGETYPE, mi.ZVCARDSTRING, mi.ZTITLE, mi.ZMEDIALOCALPATH, mi.ZFILESIZE, mi.ZMOVIEDURATION, \(thumbnail)
            \(messageTables) WHERE m.Z_PK = ? AND \(visibleChat) AND \(content)
            """, [pk]) { r in
            MediaRow(id: String(r.int(0)), type: r.int(1), mime: mediaMIME(r.text(2)), title: r.text(3)?.nilIfEmpty, path: r.text(4),
                     size: r.optionalInt(5), seconds: r.optionalInt(6), thumbnail: r.text(7))
        }.first
    }

    static func messageNotFound() -> BridgeError {
        BridgeError("not_found", "No WhatsApp message with that message_id was found in the chats Footbridge can read.")
    }

    /// whatsapp.transcribe {message_ids, language?, time_budget_seconds?, max_duration_seconds?}: transcripts for voice
    /// messages, in order. No new transcription starts after the time budget, and longer voice messages are skipped.
    public static func transcribe(_ p: Params) throws -> Any? {
        let ids = try p.strings("message_ids")
        guard !ids.isEmpty, ids.count <= 10 else { throw BridgeError.invalid("message_ids must list 1 to 10 messages") }
        let language = try p.string("language")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let budget = TimeInterval(min(max(try p.int("time_budget_seconds") ?? 40, 1), 110))
        let longest = Int64(min(max(try p.int("max_duration_seconds") ?? 600, 1), 14_400))
        let store = try open()
        let start = WhatsAppVoice.now()
        var items: [JSONObject] = []
        for id in ids {
            guard let row = try mediaRow(store, id), row.kind == "voice" else {
                items.append(["message_id": id, "error": "not_found"])
                continue
            }
            let elapsed = WhatsAppVoice.now().timeIntervalSince(start)
            let outcome: WhatsAppVoice.Outcome
            if let file = store.file(row.path) {
                if (row.seconds ?? 0) > longest || elapsed >= budget {
                    outcome = WhatsAppVoice.Outcome(status: .skipped)
                } else {
                    // Transcription runs many times faster than real time, so a file that takes longer than its
                    // own length is stuck; it mustn't use up the time left for the others.
                    let ownLimit = 20 + TimeInterval(row.seconds ?? 60)
                    outcome = WhatsAppVoice.transcribe(file, language: language, deadline: min(budget + 15 - elapsed, ownLimit))
                }
            } else {
                outcome = WhatsAppVoice.Outcome(status: .notDownloaded)
            }
            var item = WhatsAppVoice.fields(outcome, seconds: row.seconds)
            item["message_id"] = row.id
            items.append(item)
        }
        return ["items": items] as JSONObject
    }

    /// whatsapp.get_attachment {message_id | avatar_of, variant?}: an image as inline image data, a voice message's
    /// details for the engine to transcribe, or the details of another file.
    public static func getAttachment(_ p: Params) throws -> Any? {
        let messageID = try p.string("message_id")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        let avatarOf = try p.string("avatar_of")?.trimmingCharacters(in: .whitespaces).nilIfEmpty
        guard (messageID == nil) != (avatarOf == nil) else { throw BridgeError.invalid("provide exactly one of message_id or avatar_of") }
        let variant = try p.string("variant") ?? "thumbnail"
        guard variant == "thumbnail" || variant == "full" else { throw BridgeError.invalid("variant must be thumbnail or full") }
        let store = try open()
        if let avatarOf { return try avatar(store, chatID: avatarOf, variant: variant) }
        guard let row = try mediaRow(store, messageID!) else { throw messageNotFound() }
        guard let kind = row.kind else { throw BridgeError.invalid("This WhatsApp message has no attachment.") }
        guard kind != "unmapped" else {
            throw BridgeError("unsupported_format", "Footbridge doesn't return files from this kind of WhatsApp message.")
        }
        let downloaded = store.file(row.path) != nil
        var out: JSONObject = ["message_id": row.id, "message_kind": kind, "original_mime_type": row.mime,
                               "size_bytes": row.size, "downloaded": downloaded]
        switch kind {
        case "voice":
            let outcome = WhatsAppVoice.Outcome(status: downloaded ? .skipped : .notDownloaded)
            out.merge(WhatsAppVoice.fields(outcome, seconds: row.seconds)) { $1 }
            out["kind"] = "voice"
            out["duration_seconds"] = row.seconds
            if downloaded { out["voice_key"] = voiceKey(Int64(row.id) ?? 0, size: row.size) }
            return out
        case "image", "sticker", "video":
            if kind == "video" { out["duration_seconds"] = row.seconds }
            if kind == "video" && variant == "full" {
                out["kind"] = "metadata"
                out["note"] = "Videos aren't returned. Ask for the thumbnail variant for a still image."
                return out
            }
            // WhatsApp's own preview is a small blurred image, so a downloaded image is scaled down instead.
            let full = kind == "video" ? nil : store.file(row.path)
            let source = variant == "thumbnail" ? full ?? store.file(row.thumbnail) : full
            guard let source else {
                throw BridgeError("not_found", variant == "full"
                                  ? "This file hasn't been downloaded on this Mac. Open the chat in WhatsApp for Mac to download it, or ask for the thumbnail."
                                  : "No preview of this file is stored on this Mac.",
                                  details: ["reason": AnyCodable("not_downloaded")])
            }
            out["variant"] = variant
            try addImage(source, maxPixels: variant == "thumbnail" ? 512 : 2048, png: kind == "sticker", to: &out)
            return out
        default:
            out["kind"] = "metadata"
            if kind == "document" { out["title"] = row.title }
            if kind == "audio" { out["duration_seconds"] = row.seconds }
            out["note"] = "Footbridge returns only the details of audio files and documents."
            return out
        }
    }

    /// A chat's photo, from the copy WhatsApp keeps for the chat list.
    static func avatar(_ store: Store, chatID: String, variant: String) throws -> Any? {
        guard try !visibleChats(store, where: "c.ZCONTACTJID = ?", [chatID]).isEmpty else {
            throw BridgeError("not_found", "No WhatsApp chat with that chat_id was found.")
        }
        let none = BridgeError("not_found", "No photo for this chat is stored on this Mac.")
        guard try store.db.columns("ZWAPROFILEPICTUREITEM").isSuperset(of: ["ZJID", "ZPATH"]) else { throw none }
        let paths = try store.db.query("SELECT ZPATH FROM ZWAPROFILEPICTUREITEM WHERE ZJID = ? AND ZPATH IS NOT NULL ORDER BY Z_PK DESC LIMIT 1",
                                       [chatID]) { $0.text(0) }
        guard let base = paths.first ?? nil else { throw none }
        let names = variant == "full" ? [base + ".jpg", base + ".thumb"] : [base + ".thumb", base + ".jpg"]
        guard let file = names.lazy.compactMap({ store.file($0, in: nil) }).first else { throw none }
        var out: JSONObject = ["avatar_of": chatID, "variant": variant]
        try addImage(file, maxPixels: variant == "thumbnail" ? 256 : 1024, png: false, to: &out)
        return out
    }

    /// Adds a re-encoded copy of an image, which drops its metadata, within the inline image size limit.
    static func addImage(_ file: URL, maxPixels: Int, png: Bool, to out: inout JSONObject) throws {
        let failed = BridgeError("unsupported_format", "This image couldn't be converted to a supported format.")
        guard let source = CGImageSourceCreateWithURL(file as CFURL, nil), CGImageSourceGetCount(source) > 0 else { throw failed }
        for side in [maxPixels, maxPixels * 3 / 4, maxPixels / 2, maxPixels / 3] {
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceCreateThumbnailWithTransform: true,
                kCGImageSourceThumbnailMaxPixelSize: side,
            ]
            guard let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) else { throw failed }
            let data = NSMutableData()
            let type = png ? UTType.png : UTType.jpeg
            guard let destination = CGImageDestinationCreateWithData(data, type.identifier as CFString, 1, nil) else { throw failed }
            CGImageDestinationAddImage(destination, image, png ? nil : [kCGImageDestinationLossyCompressionQuality: 0.82] as CFDictionary)
            guard CGImageDestinationFinalize(destination) else { throw failed }
            if data.length <= InlineImage.maxBytes {
                out["kind"] = "image"
                out["mime_type"] = png ? "image/png" : "image/jpeg"
                out["base64"] = (data as Data).base64EncodedString()
                out["width"] = image.width
                out["height"] = image.height
                return
            }
        }
        throw failed
    }
}
