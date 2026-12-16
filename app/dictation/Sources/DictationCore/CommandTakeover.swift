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

/// Decides that the person has taken the mouse or keyboard from a command run.
/// A bumped trackpad must not stop the run; deliberate movement must. So mouse
/// activity counts only as a streak: it has to last `streak` seconds, and a pause
/// longer than `gap` starts the count again. A key press is never accidental
/// in the same way, so it stops the run at once. Events the run posted itself
/// (marked) never count.
public struct TakeoverDetector {
    public var streak: TimeInterval
    public var gap: TimeInterval
    /// A chord the session's own hotkey handler owns: it never counts as takeover.
    public var exempt: CommandChord?
    private var streakStart: TimeInterval?
    private var lastMouse: TimeInterval?

    public init(streak: TimeInterval = 1.0, gap: TimeInterval = 0.25, exempt: CommandChord? = nil) {
        self.streak = streak
        self.gap = gap
        self.exempt = exempt
    }

    /// Forget mouse history so a reused detector starts clean.
    public mutating func reset() {
        streakStart = nil
        lastMouse = nil
    }

    /// True when this event means the person took control.
    public mutating func feed(_ event: CommandEvent) -> Bool {
        guard !event.isOurs else { return false }
        switch event.kind {
        case .keyDown:
            return !(exempt?.matches(event) ?? false)
        case .mouse:
            if lastMouse == nil || event.time - lastMouse! > gap { streakStart = event.time }
            lastMouse = event.time
            return event.time - streakStart! >= streak
        }
    }
}
