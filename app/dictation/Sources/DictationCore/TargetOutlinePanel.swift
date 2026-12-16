import AppKit

/// The outline around the element a command is about to act on: one borderless, click-through, non-activating panel,
/// reused for every action of a session. Built through `PlateWindowSpec.apply`, so it stays out of screen shares, and
/// OxSay's own windows are skipped by the command looks, so it never lands in a screenshot the model sees.
public final class TargetOutlinePanel: NSPanel {
    public init() {
        super.init(contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        PlateWindowSpec.apply(to: self)
        isReleasedWhenClosed = false
        backgroundColor = .clear
        isOpaque = false
        hasShadow = false
        ignoresMouseEvents = true
        let view = NSView()
        view.wantsLayer = true
        view.layer?.borderWidth = TargetOutline.lineWidth
        view.layer?.cornerRadius = TargetOutline.cornerRadius
        view.layer?.borderColor = NSColor.controlAccentColor.cgColor
        contentView = view
    }

    public override var canBecomeKey: Bool { false }
    public override var canBecomeMain: Bool { false }
}
