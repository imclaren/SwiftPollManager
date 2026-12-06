import XCTest
import CryptoKit
import SwiftProcessManager
@testable import SwiftPollManager

/// These tests run the example Go binary in gobinary, built for this Mac, and exchange messages with it.
final class EndToEndTests: XCTestCase {

    struct Item: Codable {
        let id: Int64
        let name: String

        enum CodingKeys: String, CodingKey {
            case id = "ID"
            case name = "Name"
        }
    }

    final class Box<T>: @unchecked Sendable {
        let lock = NSLock()
        var value: T
        init(_ value: T) { self.value = value }
        func update(_ f: (inout T) -> Void) { lock.lock(); f(&value); lock.unlock() }
        func get() -> T { lock.lock(); defer { lock.unlock() }; return value }
    }

    /// The binary in gobinary that is built for this Mac's architecture.
    func binaryURL() throws -> URL {
        let arch = SystemArchitecture() == "arm64" ? "arm64" : "amd64"
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("gobinary/gobinary-darwin-\(arch)")
        guard FileManager.default.isExecutableFile(atPath: url.path) else {
            throw XCTSkip("The example binary \(url.path) has not been built.")
        }
        return url
    }

    /// Start the binary, wait until it listens, and return its port, its output and the task that runs it.
    func start(_ pm: PollManager) async throws -> (Int, Box<String>, Task<Void, Never>) {
        let url = try binaryURL()
        let port = pm.randomOpenPort(20001..<30000)
        pm.processManager.addPIDAsArgument("pid")
        pm.processManager.addArgument("port", value: port)

        let output = Box("")
        let ready = expectation(description: "listening")
        let fulfilled = Box(false)
        let task = Task {
            await pm.subscribeWithBinary(
                binURL: url,
                standardOutput: { s in
                    output.update { $0 += s }
                    if output.get().contains("Listening on") && !fulfilled.get() {
                        fulfilled.update { $0 = true }
                        ready.fulfill()
                    }
                }
            )
        }
        await fulfillment(of: [ready], timeout: 10)
        return (port, output, task)
    }

    /// The app encrypts a request that the binary decrypts, and decrypts the binary's encrypted response.
    func testEncryptedMessagesInBothDirections() async throws {
        let pm = PollManager()
        let (port, output, task) = try await start(pm)
        defer {
            pm.processManager.cancel()
        }
        XCTAssertTrue(output.get().contains("with encryption"))

        // The key and the token are not passed as arguments.
        let arguments = pm.processManager.arguments.joined(separator: " ")
        XCTAssertFalse(arguments.contains(pm.bearerToken))
        XCTAssertFalse(arguments.contains(try XCTUnwrap(pm.credentials.key)))

        // App to binary: an encrypted request that adds an item.
        _ = try await pm.publishLocal(
            pm.encodeJSONAndEncrypt(TypeIDAndData(type: "addItem", id: "", data: "")),
            port: port,
            path: "/request",
            bearerToken: pm.bearerToken
        )

        // Binary to app: the encrypted list of items, which now holds two.
        let body = try await pm.publishLocal(
            pm.encodeJSONAndEncrypt(TypeIDAndData(type: "ping", id: "", data: "[]")),
            port: port,
            path: "/request",
            bearerToken: pm.bearerToken
        )
        XCTAssertNil(try? JSONDecoder().decode([Item].self, from: body), "The response is not encrypted.")
        let items: [Item] = try pm.decryptAndDecodeJSON(data: body, auth: { ad in
            try pm.authTimestampThrows(ad)
            return true
        })
        XCTAssertEqual(items.map(\.id).sorted(), [1, 2])

        // A request with another bearer token is refused.
        do {
            _ = try await pm.publishLocal(
                pm.encodeJSONAndEncrypt(TypeIDAndData(type: "addItem", id: "", data: "")),
                port: port,
                path: "/request",
                bearerToken: RandomBearerToken()
            )
            XCTFail("A request with another bearer token was accepted.")
        } catch {
            XCTAssertEqual(error as? PollManagerError, .publishFailure)
        }

        // A request encrypted with another key is refused.
        let other = PollManager()
        do {
            _ = try await pm.publishLocal(
                other.encodeJSONAndEncrypt(TypeIDAndData(type: "addItem", id: "", data: "")),
                port: port,
                path: "/request",
                bearerToken: pm.bearerToken
            )
            XCTFail("A request encrypted with another key was accepted.")
        } catch {
            XCTAssertEqual(error as? PollManagerError, .publishFailure)
        }

        pm.processManager.cancel()
        await task.value
    }

    /// Without encryption, the requests and the responses are plain JSON.
    func testWithoutEncryption() async throws {
        let pm = PollManager(encrypted: false)
        let (port, output, task) = try await start(pm)
        defer {
            pm.processManager.cancel()
        }
        XCTAssertTrue(output.get().contains("without encryption"))

        let body = try await pm.publishLocal(
            TypeIDAndData(type: "ping", id: "", data: "[]"),
            port: port,
            path: "/request",
            bearerToken: pm.bearerToken
        )
        let items = try JSONDecoder().decode([Item].self, from: body)
        XCTAssertEqual(items.map(\.id), [1])

        pm.processManager.cancel()
        await task.value
    }
}
