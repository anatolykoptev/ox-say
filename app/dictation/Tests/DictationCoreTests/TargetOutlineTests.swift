import XCTest
@testable import DictationCore

/// Layout in window space (origin bottom-left of the primary): primary 1440x900 at the origin, a display above it
/// (y 900...1800) and one to its left (x -1280...0, y 0...1024 in window space).
final class TargetOutlineTests: XCTestCase {
    private let primary = CGRect(x: 0, y: 0, width: 1440, height: 900)
    private let above = CGRect(x: 0, y: 900, width: 1440, height: 900)
    private let left = CGRect(x: -1280, y: 0, width: 1280, height: 1024)
    private var screens: [CGRect] { [primary, above, left] }
    private let pad = TargetOutline.padding

    private func frame(_ ax: CGRect) -> CGRect? {
        TargetOutline.panelFrame(forAXFrame: ax, primaryHeight: 900, screens: screens)
    }

    /// Mutation: panelFrame, use `ax.minY` instead of `primaryHeight - ax.maxY` -> RED (every case).
    func testPrimaryDisplayFlipsAboutItsHeight() {
        // 100 down from the top of the primary, 50 high: bottom edge at 900 - 150.
        XCTAssertEqual(frame(CGRect(x: 200, y: 100, width: 300, height: 50)),
                       CGRect(x: 200 - pad, y: 750 - pad, width: 300 + 2 * pad, height: 50 + 2 * pad))
    }

    /// A display above the primary has negative AX y.
    func testDisplayAboveThePrimaryHasNegativeAXY() {
        XCTAssertEqual(frame(CGRect(x: 10, y: -200, width: 100, height: 40)),
                       CGRect(x: 10 - pad, y: 1060 - pad, width: 100 + 2 * pad, height: 40 + 2 * pad))
    }

    /// A display left of the primary has negative AX x, and is taller, so it hangs below the primary's top edge.
    func testDisplayLeftOfThePrimaryHasNegativeAXX() {
        XCTAssertEqual(frame(CGRect(x: -500, y: 0, width: 100, height: 30)),
                       CGRect(x: -500 - pad, y: 870 - pad, width: 100 + 2 * pad, height: 30 + 2 * pad))
    }

    /// Mutation: delete the screens `guard` -> RED.
    func testAFrameOnNoDisplayDrawsNothing() {
        XCTAssertNil(frame(CGRect(x: 5000, y: 5000, width: 100, height: 40)))
    }

    func testDegenerateFramesDrawNothing() {
        XCTAssertNil(frame(CGRect(x: 10, y: 10, width: 0, height: 40)))
        XCTAssertNil(frame(CGRect(x: 10, y: 10, width: 40, height: 1)))
        XCTAssertNil(frame(CGRect(x: CGFloat.nan, y: 10, width: 40, height: 40)))
    }
}
