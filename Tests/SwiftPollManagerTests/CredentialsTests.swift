import XCTest
import CryptoKit
@testable import SwiftPollManager

final class CredentialsTests: XCTestCase {

    /// The line holds a 32-byte key and a 32-byte token in base64, as one line of JSON.
    func testCredentialsLine() throws {
        let pm = PollManager()
        let line = try pm.credentialsLine()
        XCTAssertEqual(line.last, UInt8(ascii: "\n"))
        XCTAssertEqual(line.filter { $0 == UInt8(ascii: "\n") }.count, 1)

        let credentials = try JSONDecoder().decode(BinaryCredentials.self, from: line)
        XCTAssertEqual(credentials.token, pm.bearerToken)
        XCTAssertEqual(Data(base64Encoded: credentials.token)?.count, 32)
        let key = try XCTUnwrap(credentials.key.flatMap { Data(base64Encoded: $0) })
        XCTAssertEqual(key.count, 32)
        XCTAssertEqual(key, pm.key?.withUnsafeBytes { Data($0) })

        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: line) as? [String: String])
        XCTAssertEqual(Set(object.keys), ["key", "token"])
    }

    /// Without encryption, the line holds only the token.
    func testCredentialsLineWithoutEncryption() throws {
        let line = try PollManager(encrypted: false).credentialsLine()
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: line) as? [String: String])
        XCTAssertEqual(Set(object.keys), ["token"])
    }

    /// Each PollManager has its own key and token.
    func testRandomness() {
        let a = PollManager()
        let b = PollManager()
        XCTAssertNotEqual(a.bearerToken, b.bearerToken)
        XCTAssertNotEqual(a.credentials.key, b.credentials.key)
    }
}
