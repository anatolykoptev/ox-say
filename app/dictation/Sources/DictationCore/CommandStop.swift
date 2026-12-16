import Foundation

public enum StopReason: String, Equatable {
    case userTookControl, focusLost
    /// The pill's Stop button (or the stop key): the person ended the run on purpose.
    case userStopped
}

/// Posts the releases. The real poster (the session's) must mark every event it
/// posts with `CommandEventMarker`, or the stop layer will read the release as
/// the person's input.
public protocol ReleasePoster {
    func postKeyUp(keyCode: Int64)
    func postMouseUp(button: Int, x: Double, y: Double)
}

/// Tracks the keys and buttons a run holds down, so a stop can let go of all of them.
/// Called from the executor's thread and from the stop path; state is locked.
public final class ReleaseAll {
    private let lock = NSLock()
    private var keys: [Int64] = []
    private var buttons: [Int: (x: Double, y: Double)] = [:]
    private let poster: ReleasePoster

    public init(poster: ReleasePoster) { self.poster = poster }

    public func keyDown(_ keyCode: Int64) {
        lock.lock(); defer { lock.unlock() }
        if !keys.contains(keyCode) { keys.append(keyCode) }
    }
    public func keyUp(_ keyCode: Int64) {
        lock.lock(); defer { lock.unlock() }
        keys.removeAll { $0 == keyCode }
    }
    public func mouseDown(button: Int, x: Double, y: Double) {
        lock.lock(); defer { lock.unlock() }
        buttons[button] = (x, y)
    }
    public func mouseUp(button: Int) {
        lock.lock(); defer { lock.unlock() }
        buttons[button] = nil
    }

    /// Idempotent: a second call finds nothing held.
    public func releaseAll() {
        lock.lock()
        let heldKeys = keys.reversed() as [Int64]
        let heldButtons = buttons
        keys = []
        buttons = [:]
        lock.unlock()
        for key in heldKeys { poster.postKeyUp(keyCode: key) }
        for (button, at) in heldButtons.sorted(by: { $0.key < $1.key }) {
            poster.postMouseUp(button: button, x: at.x, y: at.y)
        }
    }
}

/// Ties the detector to one run: emits one `StopReason`, then releases.
/// `feed` comes from the event monitor (main thread), `finish`/`focusLost` from
/// the executor; state is locked and `onStop` runs outside the lock.
public final class StopController {
    /// Handed to the model after a stop.
    public static let modelMessage =
        "user took control; earlier actions may already have taken effect — check the screen before repeating anything"

    private let lock = NSLock()
    private var takeover: TakeoverDetector
    private let release: ReleaseAll
    private let onStop: (StopReason) -> Void
    private var active = false
    private var stopReason: StopReason?
    public var reason: StopReason? { lock.lock(); defer { lock.unlock() }; return stopReason }

    public init(takeover: TakeoverDetector = TakeoverDetector(), release: ReleaseAll,
                onStop: @escaping (StopReason) -> Void) {
        self.takeover = takeover
        self.release = release
        self.onStop = onStop
    }

    public func start() {
        lock.lock(); defer { lock.unlock() }
        takeover.reset()
        active = true
        stopReason = nil
    }

    public func feed(_ event: CommandEvent) {
        lock.lock()
        let took = active && takeover.feed(event)
        lock.unlock()
        if took { stop(.userTookControl) }
    }

    /// The focus could not be returned before posting keys.
    public func focusLost() { stop(.focusLost) }

    /// Normal end of a run: no reason, nothing emitted, still lets go of everything.
    public func finish() {
        lock.lock(); active = false; lock.unlock()
        release.releaseAll()
    }

    private func stop(_ why: StopReason) {
        lock.lock()
        guard active else { lock.unlock(); return }
        active = false
        stopReason = why
        lock.unlock()
        release.releaseAll()
        onStop(why)
    }
}
