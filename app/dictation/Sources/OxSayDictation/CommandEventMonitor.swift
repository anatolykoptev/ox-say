import AppKit
import DictationCore
import Foundation

/// Feeds the person's input to a command run's StopController through a global NSEvent
/// monitor. Key and mouse events need only the Accessibility permission the app already
/// holds, no Input Monitoring. It exists only while a run is active. There is no local
/// monitor on purpose: what is typed into OxSay's own windows (the command pill's entry
/// and reply fields) is not the person taking the target app's keyboard, and the global
/// monitor never sees our own app's events.
final class CommandEventMonitor {
    private var global: Any?

    private static let mask: NSEvent.EventTypeMask = [
        .keyDown, .mouseMoved, .leftMouseDown, .rightMouseDown, .otherMouseDown,
        .leftMouseDragged, .rightMouseDragged, .otherMouseDragged, .scrollWheel,
    ]

    func start(_ handler: @escaping (CommandEvent) -> Void) -> Bool {
        guard global == nil else { return true }
        global = NSEvent.addGlobalMonitorForEvents(matching: Self.mask) { event in
            guard let item = Self.map(event) else { return }
            handler(item)
        }
        return global != nil
    }

    func stop() {
        if let global { NSEvent.removeMonitor(global) }
        global = nil
    }

    deinit { stop() }

    private static func map(_ event: NSEvent) -> CommandEvent? {
        let ours = event.cgEvent.map(CommandEventMarker.isOurs) ?? false
        switch event.type {
        case .keyDown:
            return CommandEvent(kind: .keyDown, keyCode: Int64(event.keyCode),
                                flags: UInt64(event.modifierFlags.rawValue), isOurs: ours, time: event.timestamp,
                                isRepeat: event.isARepeat)
        case .mouseMoved, .leftMouseDragged, .rightMouseDragged, .otherMouseDragged:
            return CommandEvent(kind: .mouseMove, isOurs: ours, time: event.timestamp,
                                dx: Double(event.deltaX), dy: Double(event.deltaY))
        case .leftMouseDown, .rightMouseDown, .otherMouseDown, .scrollWheel:
            return CommandEvent(kind: .mouse, isOurs: ours, time: event.timestamp)
        default:
            return nil
        }
    }
}
