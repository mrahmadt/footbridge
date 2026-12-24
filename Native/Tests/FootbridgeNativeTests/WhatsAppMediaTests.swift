import AVFAudio
import ImageIO
import UniformTypeIdentifiers
import XCTest
@testable import FootbridgeNative

/// Voice transcripts and attachments, on the synthetic data from WhatsAppReaderTests.
extension WhatsAppReaderTests {
    var media: URL { container.appendingPathComponent("Message/Media") }

    func useFakeSpeech(seconds: TimeInterval = 1, _ outcome: @escaping (String?) -> WhatsAppVoice.Outcome) -> () -> [String?] {
        var clock = Date(timeIntervalSince1970: 0)
        var languages: [String?] = []
        WhatsAppVoice.now = { clock }
        WhatsAppVoice.transcriberOverride = { _, language in
            languages.append(language)
            clock += seconds
            return outcome(language)
        }
        addTeardownBlock {
            WhatsAppVoice.transcriberOverride = nil
            WhatsAppVoice.now = Date.init
        }
        return { languages }
    }

    func addVoiceMessages() throws {
        fixture.exec("""
        INSERT INTO ZWAMEDIAITEM VALUES (7, 'audio/ogg; codecs=opus', NULL, 'Media/long.opus', 9000, 700, NULL, NULL),
                                        (8, 'audio/ogg; codecs=opus', NULL, 'Media/voice2.opus', 800, 4, NULL, NULL),
                                        (9, 'audio/ogg; codecs=opus', NULL, 'Media/voice3.opus', 700, 3, NULL, NULL);
        INSERT INTO ZWAMESSAGE VALUES (60, 1, 0, 3, \(base + 410), NULL, NULL, 7), (61, 1, 0, 3, \(base + 420), NULL, NULL, 8),
                                      (62, 1, 0, 3, \(base + 430), NULL, NULL, 9);
        """)
        for name in ["long.opus", "voice2.opus", "voice3.opus"] {
            try Data([0x4F, 0x67, 0x67, 0x53]).write(to: media.appendingPathComponent(name))
        }
    }

    static func jpeg(width: Int, height: Int, withLocation: Bool = false) -> Data {
        let context = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0,
                                space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        context.setFillColor(CGColor(red: 0.2, green: 0.5, blue: 0.8, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: width, height: height))
        let data = NSMutableData()
        let destination = CGImageDestinationCreateWithData(data, UTType.jpeg.identifier as CFString, 1, nil)!
        let properties: [CFString: Any] = withLocation
            ? [kCGImagePropertyGPSDictionary: [kCGImagePropertyGPSLatitude: 24.7, kCGImagePropertyGPSLatitudeRef: "N"]] : [:]
        CGImageDestinationAddImage(destination, context.makeImage()!, properties as CFDictionary)
        CGImageDestinationFinalize(destination)
        return data as Data
    }

    func image(_ result: JSONObject) -> (width: Int, height: Int, hasLocation: Bool)? {
        guard let encoded = result["base64"] as? String, let data = Data(base64Encoded: encoded),
              let source = CGImageSourceCreateWithData(data as CFData, nil),
              let properties = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any] else { return nil }
        return (properties[kCGImagePropertyPixelWidth] as? Int ?? 0, properties[kCGImagePropertyPixelHeight] as? Int ?? 0,
                properties[kCGImagePropertyGPSDictionary] != nil)
    }

    func testDownloadedVoiceMessagesCarryAKeyForTheEngine() throws {
        let direct = items(try WhatsAppOps.getChat(params(["chat_id": "15550100001@s.whatsapp.net"])))
        XCTAssertEqual(direct.first { $0["message_id"] as? String == "3" }?["voice_key"] as? String, "3:1200")
        let group = items(try WhatsAppOps.getChat(params(["chat_id": "120363000000000001@g.us"])))
        let missing = try XCTUnwrap(group.first { $0["message_id"] as? String == "11" })
        XCTAssertNil(missing["voice_key"] ?? nil)
    }

    func testTranscribeKeepsOrderAndSkipsLongOrHiddenMessages() throws {
        try addVoiceMessages()
        let languages = useFakeSpeech { WhatsAppVoice.Outcome(status: .ok, transcript: "see you at five", language: $0 ?? "en-US") }
        let out = items(try WhatsAppOps.transcribe(params(["message_ids": ["3", "11", "60", "999", "30", "1"], "language": "ar-SA"])))
        XCTAssertEqual(out.map { $0["message_id"] as? String }, ["3", "11", "60", "999", "30", "1"])
        XCTAssertEqual(out[0]["text"] as? String, "🎤 see you at five")
        XCTAssertEqual(out[0]["transcript_status"] as? String, "ok")
        XCTAssertEqual(out[0]["transcript_language"] as? String, "ar-SA")
        XCTAssertEqual(out[1]["text"] as? String, "🎤 [Voice message, 1:05, not downloaded on this Mac]")
        XCTAssertEqual(out[2]["transcript_status"] as? String, "skipped", "longer than 10 minutes")
        XCTAssertEqual(out[2]["text"] as? String, "🎤 [Voice message, 11:40, not transcribed]")
        XCTAssertEqual(out[3]["error"] as? String, "not_found")
        XCTAssertEqual(out[4]["error"] as? String, "not_found", "a message in a hidden chat")
        XCTAssertEqual(out[5]["error"] as? String, "not_found", "a text message")
        XCTAssertEqual(languages(), ["ar-SA"])

        let long = items(try WhatsAppOps.transcribe(params(["message_ids": ["60"], "max_duration_seconds": 3600])))
        XCTAssertEqual(long.first?["transcript_status"] as? String, "ok")
        XCTAssertThrowsError(try WhatsAppOps.transcribe(params(["message_ids": Array(repeating: "3", count: 11)])))
    }

    func testTranscribeStartsNothingNewAfterTheTimeBudget() throws {
        try addVoiceMessages()
        _ = useFakeSpeech(seconds: 30) { _ in WhatsAppVoice.Outcome(status: .ok, transcript: "ok", language: "en-US") }
        let out = items(try WhatsAppOps.transcribe(params(["message_ids": ["3", "61", "62"]])))
        XCTAssertEqual(out.map { $0["transcript_status"] as? String }, ["ok", "ok", "skipped"])
    }

    func testVoiceAudioIsReadWholeInTheAnalyzerFormat() throws {
        let file = FileManager.default.temporaryDirectory.appendingPathComponent("voice-\(UUID().uuidString).caf")
        defer { try? FileManager.default.removeItem(at: file) }
        let source = try XCTUnwrap(AVAudioFormat(standardFormatWithSampleRate: 48_000, channels: 1))
        let tone = try XCTUnwrap(AVAudioPCMBuffer(pcmFormat: source, frameCapacity: 48_000))
        tone.frameLength = 48_000
        for i in 0..<48_000 { tone.floatChannelData![0][i] = sin(Float(i) * 0.05) * 0.5 }
        do {
            let writer = try AVAudioFile(forWriting: file, settings: source.settings)
            try writer.write(from: tone)
        }
        let speech = try XCTUnwrap(AVAudioFormat(commonFormat: .pcmFormatInt16, sampleRate: 16_000, channels: 1, interleaved: true))
        var frames = 0
        try WhatsAppVoice.read(try AVAudioFile(forReading: file), as: speech) { buffer in
            XCTAssertEqual(buffer.format, speech)
            frames += Int(buffer.frameLength)
        }
        // One second of audio, give or take the converter's filter delay.
        XCTAssertEqual(Double(frames), 16_000, accuracy: 100)
    }

    func testEachTranscriptOutcomeHasItsOwnText() {
        let cases: [(WhatsAppVoice.Outcome, String)] = [
            (.init(status: .ok, transcript: "مرحبا", language: "ar-SA"), "🎤 مرحبا"),
            (.init(status: .noSpeech, language: "en-US"), "🎤 [Voice message, 0:07, no speech recognized]"),
            (.init(status: .failed), "🎤 [Voice message, 0:07, transcription failed]"),
            (.init(status: .unavailable), "🎤 [Voice message, 0:07, transcription needs macOS 26 or later]"),
            (.init(status: .languageUnavailable, language: "fr-FR"), "🎤 [Voice message, 0:07, no speech model for French (France) on this Mac]"),
        ]
        for (outcome, text) in cases {
            XCTAssertEqual(WhatsAppVoice.text(outcome, seconds: 7), text)
        }
        XCTAssertNil(WhatsAppVoice.fields(.init(status: .failed), seconds: 7)["transcript_language"] ?? nil)
    }

    func testAttachmentReturnsImagesScaledDownWithoutTheirMetadata() throws {
        fixture.exec("""
        ALTER TABLE ZWAMEDIAITEM ADD COLUMN ZXMPPTHUMBPATH TEXT;
        INSERT INTO ZWAMEDIAITEM VALUES (20, 'image/jpeg', 'Beach', 'Media/photo.jpg', 40000, NULL, NULL, NULL, 'Media/photo.thumb'),
                                        (21, 'video/mp4', NULL, NULL, 90000, 12, NULL, NULL, 'Media/clip.thumb'),
                                        (22, 'image/jpeg', NULL, NULL, 5000, NULL, NULL, NULL, 'Media/preview.thumb');
        INSERT INTO ZWAMESSAGE VALUES (70, 1, 0, 1, \(base + 440), NULL, NULL, 20), (71, 1, 0, 2, \(base + 450), NULL, NULL, 21),
                                      (72, 1, 0, 1, \(base + 460), NULL, NULL, 22);
        """)
        try Self.jpeg(width: 1600, height: 900, withLocation: true).write(to: media.appendingPathComponent("photo.jpg"))
        try Self.jpeg(width: 40, height: 30).write(to: media.appendingPathComponent("photo.thumb"))
        try Self.jpeg(width: 64, height: 36).write(to: media.appendingPathComponent("clip.thumb"))
        try Self.jpeg(width: 40, height: 30).write(to: media.appendingPathComponent("preview.thumb"))

        let thumbnail = obj(try WhatsAppOps.getAttachment(params(["message_id": "70"])))
        XCTAssertEqual(thumbnail["kind"] as? String, "image")
        XCTAssertEqual(thumbnail["mime_type"] as? String, "image/jpeg")
        XCTAssertNil(thumbnail["path"] ?? nil)
        let small = try XCTUnwrap(image(thumbnail))
        XCTAssertEqual(small.width, 512, "scaled from the downloaded image, not WhatsApp's small preview")
        XCTAssertFalse(small.hasLocation)
        let full = try XCTUnwrap(image(obj(try WhatsAppOps.getAttachment(params(["message_id": "70", "variant": "full"])))))
        XCTAssertEqual(full.width, 1600)
        XCTAssertFalse(full.hasLocation)

        XCTAssertEqual(image(obj(try WhatsAppOps.getAttachment(params(["message_id": "72"]))))?.width, 40, "WhatsApp's preview when not downloaded")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "72", "variant": "full"])) }?.code, "not_found")
        XCTAssertEqual(image(obj(try WhatsAppOps.getAttachment(params(["message_id": "71"]))))?.width, 64)
        let video = obj(try WhatsAppOps.getAttachment(params(["message_id": "71", "variant": "full"])))
        XCTAssertEqual(video["kind"] as? String, "metadata")
        XCTAssertNil(video["base64"] ?? nil)
    }

    func testAttachmentRefusesWhatItCannotReturn() throws {
        let voice = obj(try WhatsAppOps.getAttachment(params(["message_id": "3"])))
        XCTAssertEqual(voice["kind"] as? String, "voice")
        XCTAssertEqual(voice["voice_key"] as? String, "3:1200")
        XCTAssertEqual(voice["transcript_status"] as? String, "skipped")

        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "10"])) }?.code, "not_found", "not downloaded, no preview")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "1"])) }?.code, "invalid_input", "a text message")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "16"])) }?.code, "unsupported_format", "an unmapped type")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "30"])) }?.code, "not_found", "a hidden chat")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": "1", "avatar_of": "x"])) }?.code, "invalid_input")

        // Paths that leave WhatsApp's container are treated as missing files.
        let outside = FileManager.default.temporaryDirectory.appendingPathComponent("footbridge-outside-\(UUID().uuidString).jpg")
        try Self.jpeg(width: 10, height: 10).write(to: outside)
        addTeardownBlock { try? FileManager.default.removeItem(at: outside) }
        try FileManager.default.createSymbolicLink(at: media.appendingPathComponent("link.jpg"), withDestinationURL: outside)
        fixture.exec("""
        INSERT INTO ZWAMEDIAITEM VALUES (30, 'image/jpeg', NULL, '../../ChatStorage.sqlite', 10, NULL, NULL, NULL),
                                        (31, 'image/jpeg', NULL, 'Media/link.jpg', 10, NULL, NULL, NULL);
        INSERT INTO ZWAMESSAGE VALUES (80, 1, 0, 1, \(base + 470), NULL, NULL, 30), (81, 1, 0, 1, \(base + 480), NULL, NULL, 31);
        """)
        for id in ["80", "81"] {
            XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["message_id": id, "variant": "full"])) }?.code, "not_found")
        }
    }

    func testAvatarComesFromTheChatPhotoWhatsAppKeeps() throws {
        fixture.exec("""
        CREATE TABLE ZWAPROFILEPICTUREITEM (Z_PK INTEGER PRIMARY KEY, ZJID TEXT, ZPATH TEXT);
        INSERT INTO ZWAPROFILEPICTUREITEM VALUES (1, '15550100001@s.whatsapp.net', 'Media/Profile/15550100001-1'),
                                                 (2, '15550100003@s.whatsapp.net', 'Media/Profile/15550100003-1');
        """)
        let profile = container.appendingPathComponent("Media/Profile")
        try FileManager.default.createDirectory(at: profile, withIntermediateDirectories: true)
        try Self.jpeg(width: 96, height: 96).write(to: profile.appendingPathComponent("15550100001-1.thumb"))
        try Self.jpeg(width: 96, height: 96).write(to: profile.appendingPathComponent("15550100003-1.thumb"))

        let photo = obj(try WhatsAppOps.getAttachment(params(["avatar_of": "15550100001@s.whatsapp.net", "variant": "full"])))
        XCTAssertEqual(photo["kind"] as? String, "image")
        XCTAssertEqual(image(photo)?.width, 96)
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["avatar_of": "15550100003@s.whatsapp.net"])) }?.code, "not_found", "a hidden chat")
        XCTAssertEqual(code { try WhatsAppOps.getAttachment(params(["avatar_of": "120363000000000001@g.us"])) }?.message,
                       "No photo for this chat is stored on this Mac.")

        let chats = (obj(try WhatsAppOps.searchChats(params([:])))["items"] as? [JSONObject]) ?? []
        let flags = Dictionary(uniqueKeysWithValues: chats.compactMap { c in (c["chat_id"] as? String).map { ($0, c["has_photo"] as? Bool) } })
        XCTAssertEqual(flags["15550100001@s.whatsapp.net"], true)
        XCTAssertEqual(flags["120363000000000001@g.us"], false)
    }
}
