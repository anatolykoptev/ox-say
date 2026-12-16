import Foundation

/// A key plus the modifiers it needs (CGEventFlags raw, modifiers only).
public struct CommandChord: Equatable {
    public var keyCode: Int64
    public var modifiers: UInt64
    public init(keyCode: Int64, modifiers: UInt64) {
        self.keyCode = keyCode
        self.modifiers = modifiers & CommandEvent.modifierMask
    }

    func matches(_ event: CommandEvent) -> Bool {
        event.keyCode == keyCode && event.flags & modifiers == modifiers
    }
}

/// What one input event means for a command run.
public enum TakeoverVerdict: Equatable {
    /// Not the person's (our own post, or the session's own chord).
    case none
    /// The person acts: the run waits and takes over again when they let go.
    case pause
    /// Esc: the person ends the run.
    case stop
    /// A key held down repeating: not a new takeover, but the person is still there.
    case held
}

/// Decides what the person's input means for a command run: any key press or mouse action pauses it at once (a pause is
/// cheap, the run resumes by itself), Esc stops it. Events the run posted itself (marked) never count, a key's
/// autorepeat is `held` rather than a fresh press, and pointer motion counts only once it adds up past `deadband`
/// (a trackpad brush is not a takeover). Holds the motion total, so it is a class; the event monitor feeds it from one
/// thread.
public final class TakeoverDetector {
    /// kVK_Escape.
    static let escapeKeyCode: Int64 = 53
    /// Points of pointer travel that count as a person's hand; a pause in the motion longer than `motionGap` starts the
    /// count over.
    public static let deadband = 6.0
    static let motionGap: TimeInterval = 0.4

    /// A chord the session's own hotkey handler owns: it counts as nothing.
    public var exempt: CommandChord?
    private let lock = NSLock()
    private var travel = 0.0
    private var lastMotion = -TimeInterval.infinity

    public init(exempt: CommandChord? = nil) { self.exempt = exempt }

    public func reset() {
        lock.lock(); travel = 0; lastMotion = -.infinity; lock.unlock()
    }

    public func feed(_ event: CommandEvent) -> TakeoverVerdict {
        guard !event.isOurs else { return .none }
        switch event.kind {
        case .keyDown:
            if exempt?.matches(event) ?? false { return .none }
            if event.isRepeat { return .held }
            return event.keyCode == Self.escapeKeyCode ? .stop : .pause
        case .mouse:
            return .pause
        case .mouseMove:
            lock.lock(); defer { lock.unlock() }
            if event.time - lastMotion > Self.motionGap { travel = 0 }
            lastMotion = event.time
            travel += (event.dx * event.dx + event.dy * event.dy).squareRoot()
            return travel > Self.deadband ? .pause : .none
        }
    }
}
