import Foundation

public enum StopReason: String, Equatable {
    case userTookControl, escapePair, focusLost
}

/// Posts the releases; the real one marks its events with `CommandEventMarker`.
public protocol ReleasePoster {
    func postKeyUp(keyCode: Int64)
    func postMouseUp(button: Int, x: Double, y: Double)
}

/// Tracks the keys and buttons a run holds down, so a stop can let go of all of them.
public final class ReleaseAll {
    private var keys: [Int64] = []
    private var buttons: [Int: (x: Double, y: Double)] = [:]
    private let poster: ReleasePoster

    public init(poster: ReleasePoster) { self.poster = poster }

    public func keyDown(_ keyCode: Int64) { if !keys.contains(keyCode) { keys.append(keyCode) } }
    public func keyUp(_ keyCode: Int64) { keys.removeAll { $0 == keyCode } }
    public func mouseDown(button: Int, x: Double, y: Double) { buttons[button] = (x, y) }
    public func mouseUp(button: Int) { buttons[button] = nil }

    /// Idempotent: a second call finds nothing held.
    public func releaseAll() {
        let heldKeys = keys.reversed()
        let heldButtons = buttons
        keys = []
        buttons = [:]
        for key in heldKeys { poster.postKeyUp(keyCode: key) }
        for (button, at) in heldButtons.sorted(by: { $0.key < $1.key }) {
            poster.postMouseUp(button: button, x: at.x, y: at.y)
        }
    }
}

/// Ties the detectors together for one run: emits one `StopReason`, then releases.
/// Feed it from one thread (the tap's run loop).
public final class StopController {
    /// Handed to the model after a stop.
    public static let modelMessage =
        "user took control; earlier actions may already have taken effect — check the screen before repeating anything"

    private var takeover: TakeoverDetector
    private var escape: EscapePair
    private let hold: KeyboardHold
    private let release: ReleaseAll
    private let onStop: (StopReason) -> Void
    private var active = false
    public private(set) var reason: StopReason?

    public init(takeover: TakeoverDetector = TakeoverDetector(), escape: EscapePair = EscapePair(),
                hold: KeyboardHold, release: ReleaseAll, onStop: @escaping (StopReason) -> Void) {
        self.takeover = takeover
        self.escape = escape
        self.hold = hold
        self.release = release
        self.onStop = onStop
    }

    public func start() {
        active = true
        reason = nil
    }

    public func feed(_ event: CommandEvent) {
        guard active else { return }
        hold.feed(event)
        // The pair is checked first so a second Esc reports itself as the pair.
        if escape.feed(event) { stop(.escapePair) } else if takeover.feed(event) { stop(.userTookControl) }
    }

    /// The focus could not be returned before posting keys.
    public func focusLost() { if active { stop(.focusLost) } }

    /// Normal end of a run: no reason, nothing emitted, still lets go of everything.
    public func finish() {
        active = false
        release.releaseAll()
    }

    private func stop(_ why: StopReason) {
        active = false
        reason = why
        release.releaseAll()
        onStop(why)
    }
}
