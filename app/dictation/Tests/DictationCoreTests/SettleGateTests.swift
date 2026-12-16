import XCTest
@testable import DictationCore

/// The pure settle state machine: every time is an argument, so these run on literals with no clock and no AX.
final class SettleGateTests: XCTestCase {
    private let gate = SettleGate(start: 10)

    func testWaitsForTheFirstNotificationInSlicesOfTheQuietGap() {
        XCTAssertEqual(gate.step(now: 10, lastEvent: nil, cancelled: false), .wait(0.15))
        XCTAssertEqual(gate.step(now: 10.25, lastEvent: nil, cancelled: false), .wait(0.05), accuracy: 1e-9)
    }

    func testSilenceForThreeHundredMillisecondsFallsBackToThePoll() {
        XCTAssertEqual(gate.step(now: 10.3, lastEvent: nil, cancelled: false), .fallback)
        XCTAssertEqual(gate.step(now: 11, lastEvent: nil, cancelled: false), .fallback)
    }

    func testSettlesOneQuietGapAfterTheLastNotification() {
        XCTAssertEqual(gate.step(now: 10.1, lastEvent: 10.05, cancelled: false), .wait(0.1), accuracy: 1e-9)
        XCTAssertEqual(gate.step(now: 10.2, lastEvent: 10.05, cancelled: false), .settled)
    }

    /// Mutation: measuring the gap from `start` instead of from `lastEvent` (no reset) -> settles at 10.2 -> RED.
    func testALaterNotificationResetsTheQuietGap() {
        XCTAssertEqual(gate.step(now: 10.2, lastEvent: 10.12, cancelled: false), .wait(0.07), accuracy: 1e-9)
        XCTAssertEqual(gate.step(now: 10.27, lastEvent: 10.12, cancelled: false), .settled)
    }

    func testANotificationLateInTheFirstWindowStillBeatsTheFallback() {
        XCTAssertEqual(gate.step(now: 10.35, lastEvent: 10.34, cancelled: false), .wait(0.14), accuracy: 1e-9)
    }

    func testTheCapEndsTheWaitWhileNotificationsKeepComing() {
        XCTAssertEqual(gate.step(now: 14.9, lastEvent: 14.89, cancelled: false), .wait(0.1), accuracy: 1e-9)
        XCTAssertEqual(gate.step(now: 15, lastEvent: 14.99, cancelled: false), .settled)
        XCTAssertEqual(gate.step(now: 16, lastEvent: nil, cancelled: false), .settled, "the cap beats the fallback too")
    }

    /// Mutation: dropping the `cancelled` check -> the first step waits instead -> RED.
    func testCancelEndsTheWaitAtOnce() {
        XCTAssertEqual(gate.step(now: 10, lastEvent: nil, cancelled: true), .cancelled)
        XCTAssertEqual(gate.step(now: 10.1, lastEvent: 10.05, cancelled: true), .cancelled)
    }
}

private func XCTAssertEqual(_ a: SettleGate.Step, _ b: SettleGate.Step, accuracy: Double, file: StaticString = #filePath, line: UInt = #line) {
    if case .wait(let x) = a, case .wait(let y) = b { XCTAssertEqual(x, y, accuracy: accuracy, file: file, line: line) } else {
        XCTAssertEqual(a, b, file: file, line: line)
    }
}
