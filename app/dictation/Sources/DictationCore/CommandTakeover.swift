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
}

/// Decides what the person's input means for a command run: any key or mouse action pauses it at once (a pause is
/// cheap, the run resumes by itself), Esc stops it. Events the run posted itself (marked) never count.
public struct TakeoverDetector {
    /// kVK_Escape.
    static let escapeKeyCode: Int64 = 53

    /// A chord the session's own hotkey handler owns: it counts as nothing.
    public var exempt: CommandChord?

    public init(exempt: CommandChord? = nil) { self.exempt = exempt }

    public func feed(_ event: CommandEvent) -> TakeoverVerdict {
        guard !event.isOurs else { return .none }
        switch event.kind {
        case .keyDown:
            if exempt?.matches(event) ?? false { return .none }
            return event.keyCode == Self.escapeKeyCode ? .stop : .pause
        case .mouse:
            return .pause
        }
    }
}
