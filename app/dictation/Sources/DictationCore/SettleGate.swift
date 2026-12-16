import Foundation

/// What the settle wait needs of the screen: a notification whenever it changes. The real one watches the frontmost
/// app's accessibility notifications; a notification is only a signal, nothing is read from it.
public protocol ScreenEventSource: Sendable {
    /// Starts watching and calls `onEvent` on every notification (from any thread; keep it to a timestamp store).
    /// Returns the teardown, or nil when nothing could be watched (the caller then polls at once). One watch per
    /// settle: the caller always runs the teardown.
    func begin(onEvent: @escaping @Sendable () -> Void) -> (@Sendable () -> Void)?
}

/// When the screen counts as settled, from notifications alone. Pure: every time is an argument.
public struct SettleGate: Equatable, Sendable {
    public static let quiet: TimeInterval = 0.15
    public static let firstEvent: TimeInterval = 0.3
    public static let cap: TimeInterval = 5

    public enum Step: Equatable, Sendable {
        /// Sleep this long, then ask again.
        case wait(TimeInterval)
        /// A quiet gap passed after the last notification, or the cap did.
        case settled
        /// No notification came in the first 300 ms: the app may post none, so poll the probe instead.
        case fallback
        case cancelled
    }

    public let start: TimeInterval
    public init(start: TimeInterval) { self.start = start }

    /// `lastEvent` is the time of the latest notification, nil when none has come yet.
    public func step(now: TimeInterval, lastEvent: TimeInterval?, cancelled: Bool) -> Step {
        if cancelled { return .cancelled }
        let capLeft = Self.cap - (now - start)
        if capLeft <= 1e-9 { return .settled }
        if let last = lastEvent {
            let left = Self.quiet - (now - last)
            return left <= 1e-9 ? .settled : .wait(min(left, capLeft))
        }
        let left = Self.firstEvent - (now - start)
        if left <= 1e-9 { return .fallback }
        // In slices of the quiet gap, so a notification inside the first window is not noticed later than that.
        return .wait(min(left, Self.quiet, capLeft))
    }
}

/// The latest notification time, written from the AX thread and read by the waiter. One lock, one double.
final class SettleSignal: @unchecked Sendable {
    private let lock = NSLock()
    private var last: TimeInterval?
    func mark(_ t: TimeInterval) { lock.lock(); last = t; lock.unlock() }
    var latest: TimeInterval? { lock.lock(); defer { lock.unlock() }; return last }
}
