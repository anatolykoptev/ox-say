import AppKit

/// The command pill's panel. Borderless and non-activating, so OxSay never becomes the frontmost app, but it can be the
/// key window while a field is up: the pill's typing must not reach the app the run is working in. Built through
/// `PlateWindowSpec.apply`, so it stays out of screen shares like every overlay.
public final class CommandPillPanel: NSPanel {
    public init(size: NSSize) {
        super.init(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless, .nonactivatingPanel],
                   backing: .buffered, defer: true)
        PlateWindowSpec.apply(to: self)
        isReleasedWhenClosed = false
        backgroundColor = .clear
        isOpaque = false
        hasShadow = true
        appearance = NSAppearance(named: .vibrantDark)
    }

    public override var canBecomeKey: Bool { true }
    public override var canBecomeMain: Bool { false }
}
