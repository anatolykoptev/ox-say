import AppKit
import DictationCore
import Foundation

/// Feeds the person's input to a command run's StopController through NSEvent
/// monitors: global for other apps, local for our own windows. Key and mouse
/// events need only the Accessibility permission the app already holds, no
/// Input Monitoring. It exists only while a run is active.
final class CommandEventMonitor {
    private var global: Any?
    private var local: Any?

    private static let mask: NSEvent.EventTypeMask = [
        .keyDown, .mouseMoved, .leftMouseDown, .rightMouseDown, .otherMouseDown,
        .leftMouseDragged, .rightMouseDragged, .otherMouseDragged, .scrollWheel,
    ]

    func start(_ handler: @escaping (CommandEvent) -> Void) -> Bool {
        guard global == nil else { return true }
        let deliver: (NSEvent) -> Void = { event in
            guard let item = Self.map(event) else { return }
            handler(item)
        }
        global = NSEvent.addGlobalMonitorForEvents(matching: Self.mask, handler: deliver)
        local = NSEvent.addLocalMonitorForEvents(matching: Self.mask) { event in
            deliver(event)
            return event
        }
        guard global != nil, local != nil else {
            stop()
            return false
        }
        return true
    }

    func stop() {
        if let global { NSEvent.removeMonitor(global) }
        if let local { NSEvent.removeMonitor(local) }
        global = nil
        local = nil
    }

    deinit { stop() }

    private static func map(_ event: NSEvent) -> CommandEvent? {
        let ours = event.cgEvent.map(CommandEventMarker.isOurs) ?? false
        switch event.type {
        case .keyDown:
            return CommandEvent(kind: .keyDown, keyCode: Int64(event.keyCode),
                                flags: UInt64(event.modifierFlags.rawValue), isOurs: ours, time: event.timestamp)
        case .mouseMoved, .leftMouseDown, .rightMouseDown, .otherMouseDown,
             .leftMouseDragged, .rightMouseDragged, .otherMouseDragged, .scrollWheel:
            return CommandEvent(kind: .mouse, isOurs: ours, time: event.timestamp)
        default:
            return nil
        }
    }
}
