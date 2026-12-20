import XCTest
import CoreGraphics
import ImageIO
@testable import DictationCore

final class LookFrameTests: XCTestCase {
    private func frame(_ r: CGRect, scale: CGFloat = 2, max: Int = 1280) -> LookFrame {
        LookFrame(windowFrame: r, scale: scale, maxLongSide: max)!
    }

    func testRetinaWindowThatFitsKeepsNativePixels() {
        let f = frame(CGRect(x: 100, y: 50, width: 400, height: 300))  // 800x600 px
        XCTAssertEqual(f.outputSize, CGSize(width: 800, height: 600))
        XCTAssertEqual(f.ringRadius, 11)  // round(18 * 800 / 1280)
    }

    func testDownscalesLongSideToMaxKeepingAspect() {
        let f = frame(CGRect(x: 0, y: 0, width: 1600, height: 900))  // 3200x1800 px
        XCTAssertEqual(f.outputSize, CGSize(width: 1280, height: 720))
        XCTAssertEqual(f.ringRadius, 18)
    }

    func testPortraitWindowUsesHeightAsLongSide() {
        let f = frame(CGRect(x: 0, y: 0, width: 500, height: 2000), scale: 1)
        XCTAssertEqual(f.outputSize, CGSize(width: 320, height: 1280))
    }

    func testNeverUpscales() {
        let f = frame(CGRect(x: 0, y: 0, width: 200, height: 100), scale: 1)
        XCTAssertEqual(f.outputSize, CGSize(width: 200, height: 100))
    }

    func testCursorMapsToImagePixels() {
        let f = frame(CGRect(x: 100, y: 50, width: 1600, height: 900))
        // Window centre -> image centre.
        XCTAssertEqual(f.cursorInImage(CGPoint(x: 900, y: 500)), CGPoint(x: 640, y: 360))
        // A quarter in from the left, a tenth down.
        XCTAssertEqual(f.cursorInImage(CGPoint(x: 500, y: 140)), CGPoint(x: 320, y: 72))
    }

    func testCursorOutsideWindowIsNil() {
        let f = frame(CGRect(x: 100, y: 50, width: 400, height: 300))
        XCTAssertNil(f.cursorInImage(CGPoint(x: 99, y: 100)))
        XCTAssertNil(f.cursorInImage(CGPoint(x: 200, y: 49)))
        XCTAssertNil(f.cursorInImage(CGPoint(x: 501, y: 100)))
        XCTAssertNil(f.cursorInImage(CGPoint(x: 200, y: 351)))
    }

    func testCursorAtEdgesIsInsideAndMapsToImageBounds() {
        let f = frame(CGRect(x: 100, y: 50, width: 400, height: 300))
        XCTAssertEqual(f.cursorInImage(CGPoint(x: 100, y: 50)), CGPoint(x: 0, y: 0))
        XCTAssertEqual(f.cursorInImage(CGPoint(x: 500, y: 350)), CGPoint(x: 800, y: 600))
    }

    func testMultiDisplayNegativeCoordinates() {
        // A display left of and above the main one.
        let f = frame(CGRect(x: -1800, y: -900, width: 1000, height: 500), scale: 1)
        XCTAssertEqual(f.cursorInImage(CGPoint(x: -1300, y: -650)), CGPoint(x: 500, y: 250))
        XCTAssertNil(f.cursorInImage(CGPoint(x: 100, y: 100)))
        XCTAssertNil(f.cursorInImage(CGPoint(x: -1801, y: -650)))
    }

    func testDegenerateInputsAreRejected() {
        XCTAssertNil(LookFrame(windowFrame: .zero, scale: 2))
        XCTAssertNil(LookFrame(windowFrame: CGRect(x: 0, y: 0, width: 10, height: 10), scale: 0))
        XCTAssertNil(LookFrame(windowFrame: CGRect(x: 0, y: 0, width: 10, height: 10), scale: 1, maxLongSide: 0))
    }

    // MARK: render

    private func solid(_ w: Int, _ h: Int) -> CGImage {
        let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                            space: CGColorSpaceCreateDeviceRGB(),
                            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        ctx.setFillColor(CGColor(red: 1, green: 1, blue: 1, alpha: 1))
        ctx.fill(CGRect(x: 0, y: 0, width: w, height: h))
        return ctx.makeImage()!
    }

    /// RGBA of the pixel at (x, y) counted from the TOP-left.
    private func pixel(_ img: CGImage, _ x: Int, _ y: Int) -> (r: UInt8, g: UInt8, b: UInt8) {
        var px = [UInt8](repeating: 0, count: 4)
        let ctx = CGContext(data: &px, width: 1, height: 1, bitsPerComponent: 8, bytesPerRow: 4,
                            space: CGColorSpaceCreateDeviceRGB(),
                            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        ctx.draw(img, in: CGRect(x: -x, y: -(img.height - 1 - y), width: img.width, height: img.height))
        return (px[0], px[1], px[2])
    }

    func testRenderDownscalesAndDrawsRingAroundCursor() {
        let f = frame(CGRect(x: 0, y: 0, width: 1600, height: 900))  // -> 1280x720, ring 18
        // Off-centre vertically, so a flipped y axis lands the ring somewhere else.
        let out = LookRender.render(solid(3200, 1800), frame: f, cursor: CGPoint(x: 800, y: 190))!
        XCTAssertEqual(out.width, 1280)
        XCTAssertEqual(out.height, 720)
        // Cursor lands at (640, 152), counted from the top-left.
        let ring = pixel(out, 640 + 18, 152)
        XCTAssertGreaterThan(ring.r, 200); XCTAssertLessThan(ring.g, 80); XCTAssertLessThan(ring.b, 80)
        let above = pixel(out, 640, 152 - 18)
        XCTAssertGreaterThan(above.r, 200); XCTAssertLessThan(above.g, 80)
        // Centre of the ring untouched; the mirrored spot (flipped y) stays white.
        XCTAssertGreaterThan(pixel(out, 640, 152).g, 200)
        XCTAssertGreaterThan(pixel(out, 640 + 18, 720 - 152).g, 200)
        XCTAssertGreaterThan(pixel(out, 100, 100).g, 200)
    }

    func testRenderWithoutCursorDrawsNoRing() {
        let f = frame(CGRect(x: 0, y: 0, width: 400, height: 300))
        let out = LookRender.render(solid(800, 600), frame: f, cursor: CGPoint(x: -5, y: -5))!
        for (x, y) in [(400, 300), (411, 300), (400, 289)] {
            XCTAssertGreaterThan(pixel(out, x, y).g, 200)
        }
    }

    func testJPEGEncodeProducesJPEGBytes() {
        let data = LookJPEG.encode(solid(64, 64), quality: 0.8)!
        XCTAssertEqual(Array(data.prefix(2)), [0xFF, 0xD8])
        let src = CGImageSourceCreateWithData(data as CFData, nil)!
        XCTAssertEqual(CGImageSourceGetType(src) as String?, "public.jpeg")
    }

    // MARK: window pick

    private func cand(_ id: UInt32, pid: Int32?, layer: Int = 0, w: CGFloat = 800, h: CGFloat = 600) -> LookWindowCandidate {
        LookWindowCandidate(id: id, pid: pid, layer: layer, width: w, height: h)
    }

    func testPickPrefersFrontmostAppAndSkipsOwnWindows() {
        let list = [cand(1, pid: 10), cand(2, pid: 20), cand(3, pid: 20)]
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 20, ownPID: 10), 2)
    }

    func testPickWhenOwnAppIsFrontTakesTopmostOtherWindow() {
        let list = [cand(1, pid: 10), cand(2, pid: 30), cand(3, pid: 20)]
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 10, ownPID: 10), 2)
    }

    func testPickIgnoresMenuBarLayersAndTinyWindows() {
        let list = [cand(1, pid: 20, layer: 25), cand(2, pid: 20, w: 20, h: 20), cand(3, pid: 20)]
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 20, ownPID: 10), 3)
    }

    func testPickNilWhenNothingUsable() {
        XCTAssertNil(LookWindowPick.pick([cand(1, pid: 10)], frontPID: 10, ownPID: 10))
        XCTAssertNil(LookWindowPick.pick([], frontPID: nil, ownPID: 10))
    }

    func testPickFollowsInputOrderNotWindowId() {
        // Z-order is the input order; ids carry no meaning.
        let list = [cand(900, pid: 20), cand(5, pid: 20), cand(7, pid: 30)]
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 20, ownPID: 10), 900)
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 10, ownPID: 10), 900)
        XCTAssertEqual(LookWindowPick.pick(list, frontPID: 30, ownPID: 10), 7)
    }

    func testRankedTriesFrontAppFirstThenOthersInZOrder() {
        let list = [cand(1, pid: 30), cand(2, pid: 20), cand(3, pid: 10), cand(4, pid: 20)]
        XCTAssertEqual(LookWindowPick.ranked(list, frontPID: 20, ownPID: 10), [2, 4, 1])
        XCTAssertEqual(LookWindowPick.ranked(list, frontPID: 10, ownPID: 10), [1, 2, 4])
    }

    func testDefaultsFavourLegibleText() {
        XCTAssertEqual(LookFrame.defaultMaxLongSide, 1568)
        XCTAssertEqual(LookJPEG.defaultQuality, 0.88)
        // Default frame: a 1568 px long side, ring proportional to the 1280 reference.
        let f = LookFrame(windowFrame: CGRect(x: 0, y: 0, width: 1600, height: 900), scale: 2)!
        XCTAssertEqual(f.outputSize, CGSize(width: 1568, height: 882))
        XCTAssertEqual(f.ringRadius, 22)  // round(18 * 1568 / 1280)
    }

    func testRenderedImageIsOpaqueSRGB() {
        let f = frame(CGRect(x: 0, y: 0, width: 100, height: 100), scale: 1)
        let out = LookRender.render(solid(100, 100), frame: f, cursor: nil)!
        XCTAssertEqual(out.alphaInfo, .noneSkipLast)
        XCTAssertEqual(out.colorSpace?.name as String?, CGColorSpace.sRGB as String)
    }

    /// Retina window, downscaled image: 1600x900 pt at scale 2 is 3200x1800 px, delivered as 1280x720.
    /// Mutation: mapping through the native pixel size instead of `outputSize` -> RED.
    func testNormalisedPointMapsThroughTheDownscaledImageToGlobalPoints() {
        let f = frame(CGRect(x: 100, y: 50, width: 1600, height: 900))
        XCTAssertEqual(f.imagePoint(x: 500, y: 500), CGPoint(x: 640, y: 360))
        XCTAssertEqual(f.imagePoint(x: 250, y: 100), CGPoint(x: 320, y: 72))
        XCTAssertEqual(f.globalPoint(inImage: CGPoint(x: 640, y: 360)), CGPoint(x: 900, y: 500))
        XCTAssertEqual(f.globalPoint(inImage: CGPoint(x: 320, y: 72)), CGPoint(x: 500, y: 140))
        XCTAssertEqual(f.globalPoint(inImage: f.imagePoint(x: 0, y: 0)!), CGPoint(x: 100, y: 50))
        XCTAssertEqual(f.globalPoint(inImage: f.imagePoint(x: 1000, y: 1000)!), CGPoint(x: 1700, y: 950))
    }

    func testNativeRetinaImageMapsToTheSameWindowPoint() {
        let f = frame(CGRect(x: 10, y: 20, width: 400, height: 300))  // 800x600 px, no downscale
        XCTAssertEqual(f.imagePoint(x: 750, y: 500), CGPoint(x: 600, y: 300))
        XCTAssertEqual(f.globalPoint(inImage: CGPoint(x: 600, y: 300)), CGPoint(x: 310, y: 170))
    }

    func testThePointRoundTripsThroughTheCursorMapping() {
        let f = frame(CGRect(x: 100, y: 50, width: 1600, height: 900))
        let global = f.globalPoint(inImage: f.imagePoint(x: 333, y: 777)!)
        let back = f.cursorInImage(global)!
        XCTAssertEqual(back.x, f.imagePoint(x: 333, y: 777)!.x, accuracy: 0.001)
        XCTAssertEqual(back.y, f.imagePoint(x: 333, y: 777)!.y, accuracy: 0.001)
    }

    func testOutsideTheGridHasNoPoint() {
        let f = frame(CGRect(x: 0, y: 0, width: 400, height: 300))
        XCTAssertNil(f.imagePoint(x: -1, y: 5))
        XCTAssertNil(f.imagePoint(x: 5, y: 1001))
    }

    /// Mutation: dropping the pid comparison in `LookAnchor.isCovered` -> RED.
    func testALookAnchorIsCoveredOnlyByAnotherProcess() {
        let anchor = LookAnchor(frame: frame(CGRect(x: 0, y: 0, width: 400, height: 300)), pid: 42, windowID: 7)
        XCTAssertFalse(anchor.isCovered(hitPID: 42))
        XCTAssertTrue(anchor.isCovered(hitPID: 43))
        XCTAssertFalse(anchor.isCovered(hitPID: nil))
    }

    /// Mutation: dropping the pid or the frame comparison in `LookAnchor.point` -> RED.
    func testALookIsStaleWhenAnotherAppIsFrontOrTheWindowMovedResizedOrLeft() {
        let window = CGRect(x: 100, y: 50, width: 400, height: 300)
        let anchor = LookAnchor(frame: frame(window), pid: 42, windowID: 7)
        XCTAssertEqual(anchor.point(x: 500, y: 500, windowNow: window, frontPID: 42), CGPoint(x: 300, y: 200))
        XCTAssertNotNil(anchor.point(x: 500, y: 500, windowNow: window.offsetBy(dx: 0.5, dy: -0.5), frontPID: 42), "sub-point drift is the same window")
        XCTAssertNil(anchor.point(x: 500, y: 500, windowNow: window, frontPID: 43), "another app is frontmost")
        XCTAssertNil(anchor.point(x: 500, y: 500, windowNow: window, frontPID: nil))
        XCTAssertNil(anchor.point(x: 500, y: 500, windowNow: nil, frontPID: 42), "the window left the screen")
        XCTAssertNil(anchor.point(x: 500, y: 500, windowNow: window.offsetBy(dx: 5, dy: 0), frontPID: 42), "moved")
        XCTAssertNil(anchor.point(x: 500, y: 500, windowNow: CGRect(x: 100, y: 50, width: 420, height: 300), frontPID: 42), "resized")
        XCTAssertNil(anchor.point(x: 1001, y: 5, windowNow: window, frontPID: 42))
    }
}
