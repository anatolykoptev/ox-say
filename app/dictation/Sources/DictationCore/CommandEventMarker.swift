import CoreGraphics
import Foundation

/// Marks every synthetic event command mode posts, so the safety layer can tell
/// the run's own input from the person's. Unmarked input is the person's.
public enum CommandEventMarker {
    /// Stored in the event's source user data ("OXSC").
    public static let value: Int64 = 0x4F58_5343

    public static func mark(_ event: CGEvent) {
        event.setIntegerValueField(.eventSourceUserData, value: value)
    }

    public static func isOurs(_ event: CGEvent) -> Bool {
        event.getIntegerValueField(.eventSourceUserData) == value
    }
}

/// What the stop logic needs to know about one input event; no key characters,
/// only the key code.
public struct CommandEvent: Equatable {
    /// `mouseMove`: the pointer only moved or dragged (`dx`, `dy` in points); `mouse`: a click or a scroll.
    public enum Kind: Equatable { case mouse, mouseMove, keyDown }

    /// Shift, control, option, command (CGEventFlags raw); caps lock and fn are not chord modifiers.
    public static let modifierMask: UInt64 = 0x1E_0000

    public var kind: Kind
    public var keyCode: Int64
    public var flags: UInt64
    public var isOurs: Bool
    public var time: TimeInterval
    /// A key held down: the system's autorepeat, not a new press.
    public var isRepeat: Bool
    public var dx: Double
    public var dy: Double

    public init(kind: Kind, keyCode: Int64 = 0, flags: UInt64 = 0, isOurs: Bool, time: TimeInterval,
                isRepeat: Bool = false, dx: Double = 0, dy: Double = 0) {
        self.kind = kind
        self.keyCode = keyCode
        self.flags = flags & Self.modifierMask
        self.isOurs = isOurs
        self.time = time
        self.isRepeat = isRepeat
        self.dx = dx
        self.dy = dy
    }

    /// Mouse move, press, drag and scroll, and key down. Anything else (key up,
    /// modifier changes, tap bookkeeping) is nil.
    public init?(type: CGEventType, event: CGEvent, time: TimeInterval) {
        switch type {
        case .mouseMoved, .leftMouseDragged, .rightMouseDragged, .otherMouseDragged:
            self.init(kind: .mouseMove, isOurs: CommandEventMarker.isOurs(event), time: time,
                      dx: event.getDoubleValueField(.mouseEventDeltaX), dy: event.getDoubleValueField(.mouseEventDeltaY))
        case .leftMouseDown, .rightMouseDown, .otherMouseDown, .scrollWheel:
            self.init(kind: .mouse, isOurs: CommandEventMarker.isOurs(event), time: time)
        case .keyDown:
            self.init(kind: .keyDown, keyCode: event.getIntegerValueField(.keyboardEventKeycode),
                      flags: event.flags.rawValue, isOurs: CommandEventMarker.isOurs(event), time: time,
                      isRepeat: event.getIntegerValueField(.keyboardEventAutorepeat) != 0)
        default:
            return nil
        }
    }
}
