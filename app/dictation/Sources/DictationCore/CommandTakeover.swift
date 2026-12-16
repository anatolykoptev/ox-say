import Foundation

/// Decides that the person has taken the mouse or keyboard from a command run.
/// A bumped trackpad must not stop the run; deliberate movement must. So mouse
/// activity counts only as a streak: it has to last `streak` seconds, and a pause
/// longer than `gap` starts the count again. A key press is never accidental
/// in the same way, so it stops the run at once. Events the run posted itself
/// (marked) never count.
public struct TakeoverDetector {
    public var streak: TimeInterval
    public var gap: TimeInterval
    private var streakStart: TimeInterval?
    private var lastMouse: TimeInterval?

    public init(streak: TimeInterval = 1.0, gap: TimeInterval = 0.25) {
        self.streak = streak
        self.gap = gap
    }

    /// True when this event means the person took control.
    public mutating func feed(_ event: CommandEvent) -> Bool {
        guard !event.isOurs else { return false }
        switch event.kind {
        case .keyDown:
            return true
        case .mouse:
            if lastMouse == nil || event.time - lastMouse! > gap { streakStart = event.time }
            lastMouse = event.time
            return event.time - streakStart! >= streak
        }
    }
}

/// Two Esc presses in quick succession stop the run. One Esc does nothing here.
public struct EscapePair {
    public var window: TimeInterval
    private var lastEscape: TimeInterval?

    public init(window: TimeInterval = 0.6) { self.window = window }

    public mutating func feed(_ event: CommandEvent) -> Bool {
        guard !event.isOurs, event.kind == .keyDown, event.keyCode == CommandEvent.escapeKeyCode else { return false }
        defer { lastEscape = event.time }
        if let last = lastEscape, event.time - last <= window {
            lastEscape = nil
            return true
        }
        return false
    }
}

/// While the person is typing, the run must not post keys or text into the same app.
public final class KeyboardHold {
    public let quiet: TimeInterval
    private let clock: () -> TimeInterval
    private let sleep: (TimeInterval) async -> Void
    private var lastKey: TimeInterval?

    public init(quiet: TimeInterval = 1.5,
                clock: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1e9)) }) {
        self.quiet = quiet
        self.clock = clock
        self.sleep = sleep
    }

    public func feed(_ event: CommandEvent) {
        if !event.isOurs, event.kind == .keyDown { lastKey = event.time }
    }

    public func canPostKeys(now: TimeInterval) -> Bool {
        guard let last = lastKey else { return true }
        return now - last >= quiet
    }

    /// True once the person has been quiet; false if `timeout` ran out first.
    public func waitUntilQuiet(timeout: TimeInterval) async -> Bool {
        let start = clock()
        while !canPostKeys(now: clock()) {
            if clock() - start >= timeout { return false }
            await sleep(0.05)
        }
        return true
    }
}
