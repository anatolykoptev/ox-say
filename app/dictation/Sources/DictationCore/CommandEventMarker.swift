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
    public enum Kind: Equatable { case mouse, keyDown }
    public static let escapeKeyCode: Int64 = 53

    public var kind: Kind
    public var keyCode: Int64
    public var isOurs: Bool
    public var time: TimeInterval

    public init(kind: Kind, keyCode: Int64 = 0, isOurs: Bool, time: TimeInterval) {
        self.kind = kind
        self.keyCode = keyCode
        self.isOurs = isOurs
        self.time = time
    }

    /// Mouse move, press, drag and scroll, and key down. Anything else (key up,
    /// modifier changes, tap bookkeeping) is nil.
    public init?(type: CGEventType, event: CGEvent, time: TimeInterval) {
        switch type {
        case .mouseMoved, .leftMouseDown, .rightMouseDown, .otherMouseDown,
             .leftMouseDragged, .rightMouseDragged, .otherMouseDragged, .scrollWheel:
            self.init(kind: .mouse, isOurs: CommandEventMarker.isOurs(event), time: time)
        case .keyDown:
            self.init(kind: .keyDown, keyCode: event.getIntegerValueField(.keyboardEventKeycode),
                      isOurs: CommandEventMarker.isOurs(event), time: time)
        default:
            return nil
        }
    }
}
