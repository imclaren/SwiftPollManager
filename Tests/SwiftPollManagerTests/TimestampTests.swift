import XCTest
@testable import SwiftPollManager

final class TimestampTests: XCTestCase {

    func ad(_ offset: Int64) -> Data {
        Data(String(PollCurrentTimestamp() + offset).utf8)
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

    /// A timestamp that is not later than that of the last message accepted is refused, and so is one that is not a number.
    func testTimestampExpiredAndInvalid() {
        let pm = PollManager()
        pm.timestamp = 0
        let now = ad(0)
        XCTAssertNoThrow(try pm.authTimestampThrows(now))
        XCTAssertThrowsError(try pm.authTimestampThrows(now)) { error in
            XCTAssertEqual(error as? PollManagerError, .timestampExpired)
        }
        XCTAssertThrowsError(try pm.authTimestampThrows(Data("abc".utf8))) { error in
            XCTAssertEqual(error as? PollManagerError, .timestampInvalidFormat)
        }
        XCTAssertFalse(pm.authTimestamp(now))
    }
}
