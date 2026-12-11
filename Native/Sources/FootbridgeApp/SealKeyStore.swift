import Foundation
import Security

/// Holds the key the engine uses to encrypt stored secrets, such as webhook signing secrets and
/// destination URLs. The key lives only in the login Keychain and in engine memory; the engine
/// never writes it to disk. It is created once, on first use, and never synchronized.
enum SealKeyStore {
    private static let service = "Footbridge"
    private static let account = "engine-seal-key"
    private static let keyLength = 32

    enum Failure: LocalizedError {
        case keychain(OSStatus)
        case malformed

        var errorDescription: String? {
            switch self {
            case .keychain(errSecUserCanceled), .keychain(errSecAuthFailed):
                "Footbridge was not allowed to read its key from the Keychain. Webhooks stay paused until access is allowed."
            case .keychain(errSecInteractionNotAllowed):
                "The login Keychain is locked. Webhooks stay paused until it is unlocked."
            case .keychain(let status):
                "The Keychain could not provide Footbridge's key (\(SecCopyErrorMessageString(status, nil) as String? ?? "error \(status)")). Webhooks stay paused."
            case .malformed:
                "The Footbridge key in the Keychain is damaged. Webhooks stay paused. Delete the \"Footbridge\" item named engine-seal-key in Keychain Access, then delete and recreate your webhook subscriptions."
            }
        }
    }

    /// Returns the key, creating it only when no key exists. A key that exists but cannot be read
    /// is never replaced, because replacing it would make existing secrets unreadable.
    static func loadOrCreate() throws -> Data {
        if let existing = try read() {
            return existing
        }
        var bytes = Data(count: keyLength)
        let status = bytes.withUnsafeMutableBytes { buffer in
            SecRandomCopyBytes(kSecRandomDefault, keyLength, buffer.baseAddress!)
        }
        guard status == errSecSuccess else { throw Failure.keychain(status) }
        let attributes: [CFString: Any] = [
            kSecClass: kSecClassGenericPassword,
            kSecAttrService: service,
            kSecAttrAccount: account,
            kSecAttrLabel: "Footbridge secret storage key",
            kSecAttrAccessible: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            kSecAttrSynchronizable: false,
            kSecValueData: bytes,
        ]
        let added = SecItemAdd(attributes as CFDictionary, nil)
        if added == errSecDuplicateItem, let existing = try read() {
            return existing
        }
        guard added == errSecSuccess else { throw Failure.keychain(added) }
        return bytes
    }

    private static func read() throws -> Data? {
        let query: [CFString: Any] = [
            kSecClass: kSecClassGenericPassword,
            kSecAttrService: service,
            kSecAttrAccount: account,
            kSecAttrSynchronizable: false,
            kSecReturnData: true,
            kSecMatchLimit: kSecMatchLimitOne,
        ]
        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        switch status {
        case errSecSuccess:
            guard let data = result as? Data, data.count == keyLength else { throw Failure.malformed }
            return data
        case errSecItemNotFound:
            return nil
        default:
            throw Failure.keychain(status)
        }
    }
}
