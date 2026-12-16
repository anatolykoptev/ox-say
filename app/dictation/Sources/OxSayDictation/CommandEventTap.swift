import CoreGraphics
import DictationCore
import Foundation

/// A listen-only tap that feeds the person's input to a command run's StopController.
/// It exists only while a run is active. Listen-only taps need the Input Monitoring
/// permission; `start` returns false without it, and the run must then not begin
/// (it could not be stopped by the person's input).
final class CommandEventTap {
    private var tap: CFMachPort?
    private var source: CFRunLoopSource?
    private var handler: ((CommandEvent) -> Void)?

    private static let types: [CGEventType] = [
        .mouseMoved, .leftMouseDown, .rightMouseDown, .otherMouseDown,
        .leftMouseDragged, .rightMouseDragged, .otherMouseDragged, .scrollWheel, .keyDown,
    ]

    func start(_ handler: @escaping (CommandEvent) -> Void) -> Bool {
        guard tap == nil else { return true }
        self.handler = handler
        let mask = Self.types.reduce(CGEventMask(0)) { $0 | (1 << $1.rawValue) }
        let callback: CGEventTapCallBack = { _, type, event, info in
            guard let info else { return Unmanaged.passUnretained(event) }
            let me = Unmanaged<CommandEventTap>.fromOpaque(info).takeUnretainedValue()
            if type == .tapDisabledByTimeout || type == .tapDisabledByUserInput {
                if let port = me.tap { CGEvent.tapEnable(tap: port, enable: true) }
            } else if let item = CommandEvent(type: type, event: event, time: ProcessInfo.processInfo.systemUptime) {
                me.handler?(item)
            }
            return Unmanaged.passUnretained(event)
        }
        guard let port = CGEvent.tapCreate(tap: .cgSessionEventTap, place: .tailAppendEventTap, options: .listenOnly,
                                           eventsOfInterest: mask, callback: callback,
                                           userInfo: Unmanaged.passUnretained(self).toOpaque()) else {
            self.handler = nil
            return false
        }
        tap = port
        source = CFMachPortCreateRunLoopSource(nil, port, 0)
        CFRunLoopAddSource(CFRunLoopGetMain(), source, .commonModes)
        return true
    }

    func stop() {
        if let source { CFRunLoopRemoveSource(CFRunLoopGetMain(), source, .commonModes) }
        if let tap { CGEvent.tapEnable(tap: tap, enable: false); CFMachPortInvalidate(tap) }
        tap = nil
        source = nil
        handler = nil
    }

    deinit { stop() }
}
