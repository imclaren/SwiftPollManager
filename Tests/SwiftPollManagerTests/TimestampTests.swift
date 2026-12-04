import XCTest
import SwiftKeyExchange
@testable import SwiftPollManager

final class TimestampTests: XCTestCase {

    func ad(_ offset: Int64) -> String {
        Data(String(KeyExchangeCurrentTimestamp() + offset).utf8).base64EncodedString()
    }

    /// A timestamp ahead of the clock is "in the future", and one behind it is "in the past".
    func testTimestampErrorNames() {
        let pm = PollManager()
        pm.timestamp = 0
        XCTAssertThrowsError(try pm.authTimestampThrows(ad(10_000))) { error in
            XCTAssertEqual(error as? PollManagerError, .timestampInFutureError)
        }
        XCTAssertThrowsError(try pm.authTimestampThrows(ad(-10_000))) { error in
            XCTAssertEqual(error as? PollManagerError, .timestampInPastError)
        }
        XCTAssertNoThrow(try pm.authTimestampThrows(ad(0)))
    }
}
