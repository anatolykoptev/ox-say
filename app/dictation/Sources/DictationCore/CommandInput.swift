import CoreGraphics
import Foundation

/// The one funnel every key and mouse-up a command run posts goes through. Each event is marked with
/// `CommandEventMarker`, or the stop layer would read the run's own input as the person taking over. Keys are
/// registered with `ReleaseAll` around their posting, so a stop in between lets go of them.
public struct CommandInput: KeyPoster {
    private let sink: (CGEvent) -> Void
    private let release: ReleaseAll
    private let stopped: () -> Bool

    /// `sink` posts one event; the app's is `{ $0.post(tap: .cghidEventTap) }`. `stopped` is checked before each chunk
    /// of typed text, so a stop in the middle of a long text ends it.
    public init(release: ReleaseAll, stopped: @escaping () -> Bool = { false }, sink: @escaping (CGEvent) -> Void) {
        self.release = release
        self.stopped = stopped
        self.sink = sink
    }

    static func flags(_ modifiers: KeyCombo.Modifiers) -> CGEventFlags {
        var flags: CGEventFlags = []
        if modifiers.contains(.shift) { flags.insert(.maskShift) }
        if modifiers.contains(.control) { flags.insert(.maskControl) }
        if modifiers.contains(.option) { flags.insert(.maskAlternate) }
        if modifiers.contains(.command) { flags.insert(.maskCommand) }
        if modifiers.contains(.fn) { flags.insert(.maskSecondaryFn) }
        return flags
    }

    /// A marked key event; nil only when the system cannot make one.
    static func keyEvent(keyCode: UInt16, down: Bool, flags: CGEventFlags) -> CGEvent? {
        let event = CGEvent(keyboardEventSource: CGEventSource(stateID: .combinedSessionState),
                            virtualKey: CGKeyCode(keyCode), keyDown: down)
        event?.flags = flags
        event.map(CommandEventMarker.mark)
        return event
    }

    public func post(_ combo: KeyCombo) {
        let flags = Self.flags(combo.modifiers)
        let code = Int64(combo.keyCode)
        release.keyDown(code)
        Self.keyEvent(keyCode: combo.keyCode, down: true, flags: flags).map(sink)
        Self.keyEvent(keyCode: combo.keyCode, down: false, flags: flags).map(sink)
        release.keyUp(code)
    }

    /// Unicode key events, at most 20 UTF-16 units each, no modifiers; the clipboard is never touched.
    public func type(_ text: String) {
        for chunk in TypingChunks.split(text) {
            if stopped() { return }
            let units = Array(chunk.utf16)
            for down in [true, false] {
                guard let event = Self.keyEvent(keyCode: 0, down: down, flags: []) else { continue }
                event.keyboardSetUnicodeString(stringLength: units.count, unicodeString: units)
                sink(event)
            }
        }
    }

    /// Long text goes the same way: typing leaves the user's clipboard alone, and 20 units per event is fast enough.
    public func paste(_ text: String) { type(text) }
}

/// The releases of a stop, marked like every other event the run posts.
public struct CommandReleasePoster: ReleasePoster {
    private let sink: (CGEvent) -> Void
    public init(sink: @escaping (CGEvent) -> Void) { self.sink = sink }

    public func postKeyUp(keyCode: Int64) -> Bool {
        guard let event = CommandInput.keyEvent(keyCode: UInt16(truncatingIfNeeded: keyCode), down: false, flags: []) else { return false }
        sink(event)
        return true
    }

    public func postMouseUp(button: Int, x: Double, y: Double) -> Bool {
        let types: [CGEventType] = [.leftMouseUp, .rightMouseUp, .otherMouseUp]
        let type = types[min(max(button, 0), 2)]
        let event = CGEvent(mouseEventSource: CGEventSource(stateID: .combinedSessionState), mouseType: type,
                            mouseCursorPosition: CGPoint(x: x, y: y), mouseButton: CGMouseButton(rawValue: UInt32(min(max(button, 0), 31))) ?? .left)
        guard let event else { return false }
        CommandEventMarker.mark(event)
        sink(event)
        return true
    }
}
