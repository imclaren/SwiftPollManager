import XCTest
import CryptoKit
@testable import SwiftPollManager

final class CryptoTests: XCTestCase {

    // The fixed example is also checked by the Go tests, in gobinary/gobinary_test.go, so that both sides are known to produce and accept the same messages.
    let exampleKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
    let exampleNonce = "AAECAwQFBgcICQoL"
    let exampleAdditionalData = "1700000000000"
    let examplePlaintext = #"{"Type":"ping","ID":"","Data":"[]"}"#
    let exampleCiphertext = "PCCCYrWA4CGvMf7l1stUT8qSpQ7SWXNefAaR5D9TIulcMtNdrZjKcZ1mLmeuzeljIWm1"

    /// CryptoKit gives the same ciphertext as Go's crypto/cipher for the fixed example, and opens it.
    func testFixedExample() throws {
        let key = SymmetricKey(data: Data(base64Encoded: exampleKey)!)
        let nonce = try AES.GCM.Nonce(data: Data(base64Encoded: exampleNonce)!)
        let message = try EncryptedMessage.seal(
            Data(examplePlaintext.utf8),
            using: key,
            nonce: nonce,
            additionalData: Data(exampleAdditionalData.utf8)
        )
        XCTAssertEqual(message.ciphertext.base64EncodedString(), exampleCiphertext)

        // The JSON of the message, as the Go binary writes it, decodes and opens.
        let json = #"{"nonce":"\#(exampleNonce)","ciphertext":"\#(exampleCiphertext)","additionalData":"\#(Data(exampleAdditionalData.utf8).base64EncodedString())"}"#
        let decoded = try JSONDecoder().decode(EncryptedMessage.self, from: Data(json.utf8))
        XCTAssertEqual(decoded, message)
        XCTAssertEqual(String(data: try decoded.open(using: key), encoding: .utf8), examplePlaintext)
    }

    /// Each message has a new random 12-byte nonce, and a changed message or another key is refused.
    func testRefusesChangedMessages() throws {
        let key = SymmetricKey(size: .bits256)
        let message = try EncryptedMessage.seal(Data("hello".utf8), using: key, additionalData: Data("123".utf8))
        let again = try EncryptedMessage.seal(Data("hello".utf8), using: key, additionalData: Data("123".utf8))
        XCTAssertEqual(message.nonce.count, 12)
        XCTAssertNotEqual(message.nonce, again.nonce)
        XCTAssertEqual(try message.open(using: key), Data("hello".utf8))

        func flipped(_ d: Data, _ i: Int) -> Data {
            var d = d
            d[d.startIndex + i] ^= 1
            return d
        }
        let changed = [
            EncryptedMessage(nonce: message.nonce, ciphertext: flipped(message.ciphertext, 0), additionalData: message.additionalData),
            EncryptedMessage(nonce: message.nonce, ciphertext: flipped(message.ciphertext, message.ciphertext.count - 1), additionalData: message.additionalData),
            EncryptedMessage(nonce: flipped(message.nonce, 0), ciphertext: message.ciphertext, additionalData: message.additionalData),
            EncryptedMessage(nonce: message.nonce, ciphertext: message.ciphertext, additionalData: Data("124".utf8)),
            EncryptedMessage(nonce: message.nonce.prefix(8), ciphertext: message.ciphertext, additionalData: message.additionalData),
            EncryptedMessage(nonce: message.nonce, ciphertext: message.ciphertext.prefix(4), additionalData: message.additionalData),
        ]
        for m in changed {
            XCTAssertThrowsError(try m.open(using: key))
        }
        XCTAssertThrowsError(try message.open(using: SymmetricKey(size: .bits256)))
    }

    /// A value sent by encodeJSONAndEncrypt is received by decryptAndDecodeJSON, after its timestamp is accepted.
    func testEncodeAndDecode() throws {
        let pm = PollManager()
        pm.timestamp = 0
        let message = try pm.encodeJSONAndEncrypt(TypeIDAndData(type: "ping", id: "", data: "[]"))
        let data = try JSONEncoder().encode(message)
        let decoded: TypeIDAndData = try pm.decryptAndDecodeJSON(data: data, auth: pm.authTimestamp)
        XCTAssertEqual(decoded.type, "ping")

        // The same message a second time is refused, because its timestamp is not new.
        XCTAssertThrowsError(try pm.decryptAndDecodeJSON(data: data, auth: pm.authTimestamp) as TypeIDAndData) { error in
            XCTAssertEqual(error as? PollManagerError, .invalidAdditionalData)
        }
    }

    /// Without encryption, the PollManager has no key and refuses to encrypt.
    func testWithoutEncryption() {
        let pm = PollManager(encrypted: false)
        XCTAssertNil(pm.key)
        XCTAssertThrowsError(try pm.encodeJSONAndEncrypt("x")) { error in
            XCTAssertEqual(error as? PollManagerError, .encryptionDisabled)
        }
    }
}
