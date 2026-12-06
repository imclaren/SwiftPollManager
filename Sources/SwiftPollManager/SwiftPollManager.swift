//
//  SwiftPollManager.swift
//  calmdocs
//
//  Created by Iain McLaren on 25/3/2024.
//

import Foundation
import CryptoKit
import Combine
import SwiftProcessManager

/// PollManagerError error.
public enum PollManagerError: Error {
    case urlError
    case publishFailure

    case timestampInvalidFormat
    case timestampExpired
    case timestampInPastError
    case timestampInFutureError

    /// The additional data of a message was refused by the auth function.
    case invalidAdditionalData
    /// The nonce of a message is not 12 bytes long, or its ciphertext is shorter than the tag.
    case invalidMessage
    /// The PollManager was made without encryption, so it has no key.
    case encryptionDisabled
}

/// The secrets that the app writes to the binary's standard input as one line of JSON.
///
/// The key is a 256-bit AES key and the token is the bearer token, both in base64.
/// The key is left out when the messages are not encrypted.
public struct BinaryCredentials: Codable, Equatable {
    public let key: String?
    public let token: String

    public init(key: String?, token: String) {
        self.key = key
        self.token = token
    }
}

/// A message encrypted with AES-256-GCM, as it is sent in JSON.
///
/// JSONEncoder writes each field in base64. The ciphertext is followed by the 16-byte tag.
/// The additional data is authenticated but not encrypted. It holds the time of sending.
public struct EncryptedMessage: Codable, Equatable {
    public let nonce: Data
    public let ciphertext: Data
    public let additionalData: Data

    public init(nonce: Data, ciphertext: Data, additionalData: Data) {
        self.nonce = nonce
        self.ciphertext = ciphertext
        self.additionalData = additionalData
    }

    /// Encrypt plaintext with AES-256-GCM.
    /// - Parameters:
    ///   - plaintext: The data to encrypt.
    ///   - key: The 256-bit key.
    ///   - nonce: The 12-byte nonce. A random nonce is made unless one is given. A nonce must never be used twice with the same key.
    ///   - additionalData: Data that is authenticated with the message but not encrypted.
    /// - Returns: The encrypted message.
    public static func seal(
        _ plaintext: Data,
        using key: SymmetricKey,
        nonce: AES.GCM.Nonce = AES.GCM.Nonce(),
        additionalData: Data
    ) throws -> EncryptedMessage {
        let box = try AES.GCM.seal(plaintext, using: key, nonce: nonce, authenticating: additionalData)
        return EncryptedMessage(
            nonce: Data(box.nonce),
            ciphertext: box.ciphertext + box.tag,
            additionalData: additionalData
        )
    }

    /// Decrypt the message.
    /// - Parameter key: The 256-bit key.
    /// - Throws: An error if the message, its nonce or its additional data has been changed, or if it was encrypted with another key.
    /// - Returns: The plaintext.
    public func open(using key: SymmetricKey) throws -> Data {
        let tagSize = 16
        guard nonce.count == 12, ciphertext.count >= tagSize else {
            throw PollManagerError.invalidMessage
        }
        let box = try AES.GCM.SealedBox(
            nonce: AES.GCM.Nonce(data: nonce),
            ciphertext: ciphertext.prefix(ciphertext.count - tagSize),
            tag: ciphertext.suffix(tagSize)
        )
        return try AES.GCM.open(box, using: key, authenticating: additionalData)
    }
}

/// Return 32 random bytes from the system's secure random number generator, in base64.
public func RandomBearerToken() -> String {
    var generator = SystemRandomNumberGenerator()
    let bytes = (0..<32).map { _ in UInt8.random(in: .min ... .max, using: &generator) }
    return Data(bytes).base64EncodedString()
}

/// Get the current time since 1970 in milliseconds.
public func PollCurrentTimestamp() -> Int64 {
    return Int64((Date().timeIntervalSince1970 * 1000.0).rounded())
}

/// Get the current time since 1970 in milliseconds, as decimal text in UTF-8.
public func PollCurrentTimestampData() -> Data {
    return Data(String(PollCurrentTimestamp()).utf8)
}

/// PollManager runs a binary and exchanges messages with it by HTTP long polling on 127.0.0.1.
///
/// It makes a random 256-bit key and a random bearer token, and writes them to the binary's standard input each time the binary starts.
/// Messages in both directions are encrypted with AES-256-GCM and carry the time of sending as their additional data.
public class PollManager: ObservableObject {

    /// The bearer token. It is 32 random bytes in base64, and it reaches the binary through its standard input.
    public let bearerToken: String

    /// The 256-bit key that encrypts the messages. It is nil when the PollManager was made without encryption.
    public let key: SymmetricKey?

    // ProcessManager
    public var processManager = ProcessManager()
    public var timer: Timer?
    public var pingCount: Int = 0

    /// The timestamp of the last message accepted, in milliseconds since 1970.
    public var timestamp = PollCurrentTimestamp()

    /// Make a PollManager with a new random key and bearer token.
    /// - Parameter encrypted: If false, no key is made, the binary is told to send and receive plain JSON, and the bearer token is the only check on a request.
    public init(encrypted: Bool = true) {
        self.key = encrypted ? SymmetricKey(size: .bits256) : nil
        self.bearerToken = RandomBearerToken()
    }

    /// Set ping count to 0
    public func pong() {
        self.pingCount = 0
    }

    /// The credentials that are written to the binary's standard input.
    public var credentials: BinaryCredentials {
        let keyString = key.map { $0.withUnsafeBytes { Data($0).base64EncodedString() } }
        return BinaryCredentials(key: keyString, token: bearerToken)
    }

    /// The line of JSON, ending in a newline, that is written to the binary's standard input.
    public func credentialsLine() throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        return try encoder.encode(credentials) + Data("\n".utf8)
    }

    /// The timestamp of the last message sent, in milliseconds since 1970.
    private var sentTimestamp: Int64 = 0
    private let sentTimestampLock = NSLock()

    /// Get the timestamp for the next message sent: the current time since 1970 in milliseconds, or one millisecond after that of the last message sent if the clock has not passed it.
    /// The binary refuses a message whose timestamp is not later than that of the last one, so two messages sent in the same millisecond must still carry different timestamps.
    /// - Returns: Data timestamp (utf8 encoded).
    public func currentTimestampData() -> Data {
        sentTimestampLock.lock()
        defer { sentTimestampLock.unlock() }
        var t = PollCurrentTimestamp()
        if t <= sentTimestamp {
            t = sentTimestamp + 1
        }
        sentTimestamp = t
        return Data(String(t).utf8)
    }

    #if os(macOS)

    /// Get a random open port in the range (e.g. RandomOpenPort(8001..<9000))
    public func randomOpenPort(_ range: Range<Int>) -> Int {
        return RandomOpenPort(range)
    }

    /// Terminate the running executable if another copy of the executable is already running.
    public func exitAppIfAlreadyOpen() {
        ExitAppIfAlreadyOpen()
    }

    #endif

    /// Return the macOS system architecture.
    /// - Returns: The system architecture as a string (e.g. "arm64").
    public func systemArchitecture() -> String {
        return SystemArchitecture()
    }

    /// Converts an Encodeable object to a string
    /// - Parameter value: Object to encode.
    /// - Returns: encoded string.
    public func objectAsString<T>(_ value: T) throws -> String where T : Encodable {
        return String(data: try JSONEncoder().encode(value), encoding: .utf8)!
    }

    /// Authenticate using additional data that holds a timestamp, the current time since 1970 in milliseconds as decimal text.
    /// - Parameter additionalData: The additional data of a message.
    /// - Returns: Authentication success or failure Bool.
    public func authTimestamp(_ additionalData: Data) -> Bool {
        do {
            try authTimestampThrows(additionalData)
            return true
        } catch {
            print("authTimestamp error:", error)
            return false
        }
    }

    /// Accept a timestamp that is later than that of the last message accepted and within 50 milliseconds of the clock, or throw the reason for its refusal.
    /// - Parameter additionalData: The additional data of a message.
    public func authTimestampThrows(_ additionalData: Data) throws {

        // Only process new messages
        guard let s = String(data: additionalData, encoding: .utf8), let t = Int64(s) else {
            throw PollManagerError.timestampInvalidFormat
        }
        if t <= self.timestamp {
            throw PollManagerError.timestampExpired
        }

        // Allow up to 50 milliseconds of jitter.  A negative delta means that the timestamp is ahead of the local clock.
        let delta = PollCurrentTimestamp()-t
        if delta < -50 {
            throw PollManagerError.timestampInFutureError
        }
        if delta > 50 {
            throw PollManagerError.timestampInPastError
        }
        self.timestamp = t
    }

    /// Encode a value as JSON and encrypt it, with the current time as the additional data.
    /// - Parameter value: The value to encode.
    /// - Returns: The encrypted message, which publishLocal sends as JSON.
    public func encodeJSONAndEncrypt<T: Encodable>(_ value: T) throws -> EncryptedMessage {
        guard let key = key else {
            throw PollManagerError.encryptionDisabled
        }
        return try EncryptedMessage.seal(
            JSONEncoder().encode(value),
            using: key,
            additionalData: currentTimestampData()
        )
    }

    /// Decrypt an encrypted message in JSON and decode the JSON that it holds.
    ///
    /// - Parameters:
    ///   - data: The body of a response, which is an EncryptedMessage in JSON.
    ///   - auth: Function that validates the additional data of the message, such as authTimestamp.
    /// - Returns: The decoded JSON.
    public func decryptAndDecodeJSON<T: Decodable>(
        data: Data,
        auth: (Data) throws -> Bool = { _ in return true }
    ) throws -> T {
        guard let key = key else {
            throw PollManagerError.encryptionDisabled
        }
        let message = try JSONDecoder().decode(EncryptedMessage.self, from: data)
        let plaintext = try message.open(using: key)
        if try !auth(message.additionalData) {
            throw PollManagerError.invalidAdditionalData
        }
        return try JSONDecoder().decode(T.self, from: plaintext)
    }

    /// Publishes an Encodeable object to the localhost (i.e. http://127.0.0.1)
    /// - Parameters:
    ///   - value: Encodeable object to publish.
    ///   - port: URL port.
    ///   - path: URL path.
    ///   - bearerToken: Bearer token (defaults to none).
    /// - Returns: The server response as Data.
    public func publishLocal<T>(_ value: T, port: Int, path: String, bearerToken: String = "") async throws -> Data where T : Encodable {
        var components = URLComponents()
        components.scheme = "http"
        components.host = "127.0.0.1"
        components.port = port
        components.path = path
        guard let url = components.url else {
            throw PollManagerError.urlError
        }
        return try await publishWithURL(
            value,
            url: url,
            bearerToken: bearerToken
        )
    }

    /// Publishes an Encodeable object to the provided URL.
    /// - Parameters:
    ///   - value: Encodeable object to publish.
    ///   - url: The URL.
    ///   - bearerToken: Bearer token (defaults to none).
    /// - Returns: The server response as Data.
    public func publishWithURL<T>(_ value: T, url: URL, bearerToken: String = "") async throws -> Data where T : Encodable {

        // No timeout - long polling
        var request = URLRequest(url: url, timeoutInterval: 0.00)
        if bearerToken != "" {
            request.setValue("Bearer \(bearerToken)", forHTTPHeaderField: "Authorization")
        }

        request.httpMethod = "POST"
        request.httpBody = try JSONEncoder().encode(value)
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let (data, response) = try await URLSession.shared.data(for: request)
        guard let httpResponse = response as? HTTPURLResponse, httpResponse.statusCode == 200 else {
            throw PollManagerError.publishFailure
        }
        return data
    }

    /// Start the binary, and write the key and the bearer token to its standard input each time it starts.
    /// - Parameters:
    ///   - binURL: URL of the binary to run
    ///   - withRetry: If true, restarts the binary if it exits.
    ///   - pingTimeLimit: Time before the function calls pingTimeLimit - messages received will act as a pong() as will calling self.pong().
    ///   - pingTimeout: Triggers when pingTimeLimit is reached without any pongs.  Never triggered if pingTimeLimit <= 0.
    ///   - standardOutput: Send the binary standard output to the provided function.
    ///   - taskExitNotification: Send an Error? to the provided function each time the binary exits.
    public func subscribeWithBinary(
        binURL: URL,
        withRetry: Bool = false,
        pingTimeLimit: TimeInterval = 0,
        pingTimeout: @escaping () -> Void = {},
        standardOutput: @escaping (String) -> Void  = { _ in },
        taskExitNotification: @escaping (Error?) -> Void  = { _ in }
    ) async {

        // Ping with timeout.
        if pingTimeLimit > 0 {
            self.timer = Timer.scheduledTimer(
                withTimeInterval: pingTimeLimit / 5,
                repeats: true
            ) { timer in
                self.pingCount += 1
                if self.pingCount >= 5 {
                    self.pingCount = 0
                    pingTimeout()
                }
            }
        }

        // The credentials are a small struct of strings, so encoding them cannot fail.
        let line = try! self.credentialsLine()

        // Run the binary, and give it the key and the bearer token on its standard input.
        await self.processManager.RunProces(
            binURL: binURL,
            withRetry: withRetry,
            standardInput: line,
            standardOutput: { result in
                standardOutput(result)
                DispatchQueue.main.async {
                    self.pong()
                }
            },
            taskExitNotification: taskExitNotification
        )
    }
}
