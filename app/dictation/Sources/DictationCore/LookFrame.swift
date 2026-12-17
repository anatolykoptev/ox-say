import Foundation
import CoreGraphics
import ImageIO

/// Geometry of one "look" screenshot of a window. The window frame and the cursor are
/// in the SAME global point space with a top-left origin (what ScreenCaptureKit and
/// CGEvent report); the caller converts `NSEvent.mouseLocation` (bottom-left) first.
public struct LookFrame: Equatable {
    /// 1568 keeps 11-13 pt UI text legible on a full-screen Retina window.
    public static let defaultMaxLongSide = 1568
    /// Ring radius at `referenceLongSide`; other sizes scale proportionally.
    public static let referenceRingRadius: CGFloat = 18
    public static let referenceLongSide = 1280

    public let windowFrame: CGRect
    public let scale: CGFloat
    public let maxLongSide: Int

    /// nil for an empty window, a non-positive scale or a non-positive limit.
    public init?(windowFrame: CGRect, scale: CGFloat, maxLongSide: Int = LookFrame.defaultMaxLongSide) {
        guard windowFrame.width > 0, windowFrame.height > 0, scale > 0, maxLongSide > 0 else { return nil }
        self.windowFrame = windowFrame
        self.scale = scale
        self.maxLongSide = maxLongSide
    }

    /// Output over native pixels; at most 1 (never upscales).
    private var ratio: CGFloat {
        let longSide = max(windowFrame.width, windowFrame.height) * scale
        return min(1, CGFloat(maxLongSide) / longSide)
    }

    /// Size of the delivered image in pixels, whole numbers.
    public var outputSize: CGSize {
        CGSize(width: max(1, (windowFrame.width * scale * ratio).rounded()),
               height: max(1, (windowFrame.height * scale * ratio).rounded()))
    }

    public var ringRadius: CGFloat {
        max(4, (Self.referenceRingRadius * max(outputSize.width, outputSize.height) / CGFloat(Self.referenceLongSide)).rounded())
    }

    /// Cursor position in image pixels from the top-left, nil when the cursor is outside
    /// the window. The window's edges count as inside.
    public func cursorInImage(_ cursor: CGPoint) -> CGPoint? {
        guard cursor.x >= windowFrame.minX, cursor.x <= windowFrame.maxX,
              cursor.y >= windowFrame.minY, cursor.y <= windowFrame.maxY else { return nil }
        let size = outputSize
        return CGPoint(x: (cursor.x - windowFrame.minX) / windowFrame.width * size.width,
                       y: (cursor.y - windowFrame.minY) / windowFrame.height * size.height)
    }

    /// Where the model's 0-1000 point (x across, y down, over the image it saw) sits in the delivered image's pixels.
    /// nil outside the grid.
    public func imagePoint(x: Int, y: Int) -> CGPoint? {
        guard (0...Self.clickGrid).contains(x), (0...Self.clickGrid).contains(y) else { return nil }
        let size = outputSize
        return CGPoint(x: CGFloat(x) / CGFloat(Self.clickGrid) * size.width, y: CGFloat(y) / CGFloat(Self.clickGrid) * size.height)
    }

    /// An image pixel in the same global point space as `windowFrame`: the inverse of `cursorInImage`.
    public func globalPoint(inImage p: CGPoint) -> CGPoint {
        let size = outputSize
        return CGPoint(x: windowFrame.minX + p.x / size.width * windowFrame.width,
                       y: windowFrame.minY + p.y / size.height * windowFrame.height)
    }

    /// The side of the normalised grid `click X,Y` is written on.
    public static let clickGrid = 1000
}

/// What a `click X,Y` needs from the run's last look: its geometry and which window it showed, never its pixels.
public struct LookAnchor: Equatable {
    /// How far the window may drift from the look before the screenshot no longer describes it (points).
    static let frameTolerance: CGFloat = 1

    public let frame: LookFrame
    public let pid: Int32
    public let windowID: UInt32

    public init(frame: LookFrame, pid: Int32, windowID: UInt32) {
        self.frame = frame; self.pid = pid; self.windowID = windowID
    }

    /// The global point for the 0-1000 point, or nil when the look is stale: the frontmost app is not the one that was
    /// looked at, the window is gone (`windowNow` nil: off screen), or it moved or resized since.
    public func point(x: Int, y: Int, windowNow: CGRect?, frontPID: Int32?) -> CGPoint? {
        guard frontPID == pid, let windowNow, let image = frame.imagePoint(x: x, y: y) else { return nil }
        let was = frame.windowFrame
        let tolerance = Self.frameTolerance
        guard abs(windowNow.minX - was.minX) <= tolerance, abs(windowNow.minY - was.minY) <= tolerance,
              abs(windowNow.width - was.width) <= tolerance, abs(windowNow.height - was.height) <= tolerance
        else { return nil }
        return frame.globalPoint(inImage: image)
    }
}

extension LookAnchor {
    /// True when the element the system hit-tests at the point belongs to another process than the looked-at app.
    /// An unknown owner (`nil`: nothing there) is not a cover.
    public func isCovered(hitPID: Int32?) -> Bool { hitPID.map { $0 != pid } ?? false }
}

public enum LookRender {
    /// Downscales `image` to the frame's output size and rings the cursor in red when it is
    /// over the window. nil only when no bitmap context can be made.
    public static func render(_ image: CGImage, frame: LookFrame, cursor: CGPoint?) -> CGImage? {
        let size = frame.outputSize
        let w = Int(size.width), h = Int(size.height)
        guard let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0,
                                  space: CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB(),
                                  bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue) else { return nil }
        ctx.interpolationQuality = .high
        ctx.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
        if let cursor, let p = frame.cursorInImage(cursor) {
            let r = frame.ringRadius
            ctx.setStrokeColor(CGColor(red: 1, green: 0, blue: 0, alpha: 1))
            ctx.setLineWidth(max(2, (r / 5).rounded()))
            // CGContext is bottom-left; the geometry is top-left.
            ctx.strokeEllipse(in: CGRect(x: p.x - r, y: CGFloat(h) - p.y - r, width: 2 * r, height: 2 * r))
        }
        return ctx.makeImage()
    }
}

public enum LookJPEG {
    public static let defaultQuality = 0.88
    /// JPEG bytes in memory; nothing touches the disk. nil when encoding fails.
    public static func encode(_ image: CGImage, quality: Double = LookJPEG.defaultQuality) -> Data? {
        let data = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(data, "public.jpeg" as CFString, 1, nil) else { return nil }
        CGImageDestinationAddImage(dest, image, [kCGImageDestinationLossyCompressionQuality: quality] as CFDictionary)
        return CGImageDestinationFinalize(dest) ? data as Data : nil
    }
}

/// A window as the capture layer lists it, reduced to what the choice needs.
public struct LookWindowCandidate: Equatable {
    public let id: UInt32
    public let pid: Int32?
    public let layer: Int
    public let width: CGFloat
    public let height: CGFloat

    public init(id: UInt32, pid: Int32?, layer: Int, width: CGFloat, height: CGFloat) {
        self.id = id; self.pid = pid; self.layer = layer; self.width = width; self.height = height
    }
}

public enum LookWindowPick {
    /// `candidates` MUST be in z-order, front to back (CGWindowListCopyWindowInfo order; the
    /// ScreenCaptureKit window list has no order). The frontmost app's topmost normal window; when OxSay
    /// itself is frontmost (or the app has none), the topmost window of any other app.
    /// Our own windows, menu-bar-level layers and slivers are never chosen.
    public static func pick(_ candidates: [LookWindowCandidate], frontPID: Int32?, ownPID: Int32) -> UInt32? {
        ranked(candidates, frontPID: frontPID, ownPID: ownPID).first
    }

    /// Every usable window in the order to try them: the frontmost app's first (front to
    /// back), then the rest. A caller whose first choice vanished moves to the next.
    public static func ranked(_ candidates: [LookWindowCandidate], frontPID: Int32?, ownPID: Int32) -> [UInt32] {
        let usable = candidates.filter { $0.layer == 0 && $0.pid != ownPID && $0.width >= 50 && $0.height >= 50 }
        guard let frontPID, frontPID != ownPID else { return usable.map(\.id) }
        return usable.filter { $0.pid == frontPID }.map(\.id) + usable.filter { $0.pid != frontPID }.map(\.id)
    }
}
