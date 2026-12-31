import AppKit
import CoreGraphics
import DictationCore
import OSLog
import ScreenCaptureKit

private let lookLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "look")

/// Screenshot of the frontmost window for command mode's "look" («посмотри, вот здесь»).
/// The cursor is ringed in red, the image is downscaled and returned as JPEG bytes in
/// memory; nothing is written to disk and the pixels are never logged (only sizes,
/// durations and reason codes).
enum CommandLookCapture {
    enum Reason: String, Equatable {
        case permissionDenied = "permission_denied"
        case noWindow = "no_window"
        case captureFailed = "capture_failed"
        case encodeFailed = "encode_failed"
    }

    struct Frame {
        let jpeg: Data
        /// Pixel size of the delivered image.
        let size: CGSize
        /// False when the cursor was outside the window, so no ring was drawn.
        let cursorMarked: Bool
        /// Geometry of the window it shows (no pixels), for `click X,Y`; nil when the window's app is unknown.
        let anchor: LookAnchor?
    }

    enum Outcome {
        case frame(Frame)
        case unavailable(Reason)
    }

    static var hasPermission: Bool { CGPreflightScreenCaptureAccess() }

    /// For the Settings UI only: the capture itself never prompts. Returns whether access
    /// is granted right now (a first grant usually needs an app restart to take effect).
    @discardableResult
    static func requestPermission() -> Bool { CGRequestScreenCaptureAccess() }

    /// The frontmost app's frontmost on-screen window (see `LookWindowPick`); OxSay's own
    /// windows are skipped by pid, not hidden. No state is kept between looks.
    static func capture(maxLongSide: Int = LookFrame.defaultMaxLongSide) async throws -> Outcome {
        let started = Date()
        func fail(_ reason: Reason) -> Outcome {
            lookLog.info("look unavailable reason=\(reason.rawValue, privacy: .public) ms=\(Int(Date().timeIntervalSince(started) * 1000), privacy: .public)")
            return .unavailable(reason)
        }
        guard hasPermission else { return fail(.permissionDenied) }

        let ownPID = ProcessInfo.processInfo.processIdentifier
        let frontPID = NSWorkspace.shared.frontmostApplication?.processIdentifier
        let content: SCShareableContent
        do {
            content = try await SCShareableContent.excludingDesktopWindows(true, onScreenWindowsOnly: true)
        } catch {
            try Task.checkCancellation()
            return fail(.captureFailed)
        }
        try Task.checkCancellation()
        let candidates = frontToBackWindows()
        // A window can close between the two lists: fall through to the next one in z-order.
        guard let window = LookWindowPick.ranked(candidates, frontPID: frontPID, ownPID: ownPID)
            .lazy.compactMap({ id in content.windows.first { $0.windowID == id } }).first
        else { return fail(.noWindow) }

        let filter = SCContentFilter(desktopIndependentWindow: window)
        guard let frame = LookFrame(windowFrame: window.frame, scale: CGFloat(filter.pointPixelScale),
                                    maxLongSide: maxLongSide) else { return fail(.noWindow) }
        // ScreenCaptureKit scales to the target size itself: no full-resolution copy is made.
        let config = SCStreamConfiguration()
        config.width = Int(frame.outputSize.width)
        config.height = Int(frame.outputSize.height)
        config.showsCursor = false
        // Exactly window.frame: with the shadow the content is squeezed and the ring misses the cursor.
        config.ignoreShadowsSingleWindow = true
        config.shouldBeOpaque = true
        config.capturesAudio = false
        let cursor = topLeftCursorLocation()

        let captured: CGImage
        do {
            captured = try await SCScreenshotManager.captureImage(contentFilter: filter, configuration: config)
        } catch {
            try Task.checkCancellation()
            return fail(.captureFailed)
        }
        try Task.checkCancellation()
        // Ring + JPEG inside one pool so the bitmaps are released before we return.
        let encoded: (Data, Int, Int)? = autoreleasepool {
            guard let ringed = LookRender.render(captured, frame: frame, cursor: cursor),
                  let jpeg = LookJPEG.encode(ringed, quality: LookJPEG.defaultQuality) else { return nil }
            return (jpeg, ringed.width, ringed.height)
        }
        guard let (jpeg, w, h) = encoded else { return fail(.encodeFailed) }
        let marked = frame.cursorInImage(cursor) != nil
        lookLog.info("look captured w=\(w, privacy: .public) h=\(h, privacy: .public) bytes=\(jpeg.count, privacy: .public) marked=\(marked, privacy: .public) ms=\(Int(Date().timeIntervalSince(started) * 1000), privacy: .public)")
        let anchor = window.owningApplication.map {
            LookAnchor(frame: frame, pid: $0.processID, windowID: window.windowID)
        }
        return .frame(Frame(jpeg: jpeg, size: CGSize(width: w, height: h), cursorMarked: marked, anchor: anchor))
    }

    /// On-screen windows front to back. SCShareableContent does not promise any order, so the
    /// z-order comes from the window server; the SCWindow is then looked up by id.
    private static func frontToBackWindows() -> [LookWindowCandidate] {
        let info = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID)
            as? [[String: Any]] ?? []
        return info.compactMap { w in
            guard let id = w[kCGWindowNumber as String] as? UInt32,
                  let layer = w[kCGWindowLayer as String] as? Int,
                  let boundsDict = w[kCGWindowBounds as String] as? NSDictionary,
                  let bounds = CGRect(dictionaryRepresentation: boundsDict as CFDictionary) else { return nil }
            return LookWindowCandidate(id: id, pid: (w[kCGWindowOwnerPID as String] as? Int32),
                                       layer: layer, width: bounds.width, height: bounds.height)
        }
    }

    /// `NSEvent.mouseLocation` is bottom-left of the primary display; the geometry is top-left.
    private static func topLeftCursorLocation() -> CGPoint {
        let p = NSEvent.mouseLocation
        let primaryHeight = NSScreen.screens.first?.frame.height ?? 0
        return CGPoint(x: p.x, y: primaryHeight - p.y)
    }
}
