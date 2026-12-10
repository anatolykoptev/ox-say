import AppKit

/// The controls of OxSay's overlay panels (the meeting plate, the cue card): AppKit buttons whose action is a closure.
/// One implementation, so every panel draws and wires a button the same way. On a borderless non-activating panel that
/// never becomes key these fire on the first click while another app stays frontmost.
@MainActor
public enum PlateControls {
    /// Holds a control's closure. A control keeps its target weakly, so `attach` ties it to the control's lifetime.
    public final class Action: NSObject {
        let run: () -> Void
        init(_ run: @escaping () -> Void) { self.run = run }
        @objc public func fire() { run() }
    }

    private static var actionKey = 0

    /// Binds `action` to `owner` for as long as the owner lives; point a control or a gesture recognizer at the result.
    @discardableResult
    public static func attach(_ action: @escaping () -> Void, to owner: NSObject) -> Action {
        let target = Action(action)
        objc_setAssociatedObject(owner, &actionKey, target, .OBJC_ASSOCIATION_RETAIN)
        return target
    }

    /// A small push button.
    public static func button(_ title: String, _ action: @escaping () -> Void) -> NSButton {
        let b = NSButton(title: title, target: nil, action: nil)
        b.bezelStyle = .rounded
        b.controlSize = .small
        b.target = attach(action, to: b)
        b.action = #selector(Action.fire)
        return b
    }

    /// A panel's least loud action, drawn smaller than the real buttons.
    public static func quietButton(_ title: String, _ action: @escaping () -> Void) -> NSButton {
        let b = button(title, action)
        b.bezelStyle = .inline
        return b
    }

    /// A segmented control that acts on the first click (the panels never become key) and is never a drag handle.
    final class Segmented: NSSegmentedControl {
        override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
        override var mouseDownCanMoveWindow: Bool { false }
    }

    /// A compact segmented control of symbol-only segments, each named for VoiceOver and the tooltip; `action` gets the
    /// index of the segment clicked.
    public static func segmented(_ items: [(symbol: String, label: String)], selected: Int,
                                 _ action: @escaping (Int) -> Void) -> NSSegmentedControl {
        let images = items.map { NSImage(systemSymbolName: $0.symbol, accessibilityDescription: $0.label) ?? NSImage() }
        let control = Segmented(images: images, trackingMode: .selectOne, target: nil, action: nil)
        control.controlSize = .small
        control.segmentStyle = .rounded
        for (index, item) in items.enumerated() { control.setToolTip(item.label, forSegment: index) }
        control.selectedSegment = selected
        control.setAccessibilityLabel(items.map(\.label).joined(separator: " / "))
        // The control is the target of its own closure through a holder it keeps alive.
        control.target = attach({ [unowned control] in action(control.selectedSegment) }, to: control)
        control.action = #selector(Action.fire)
        return control
    }

    /// An on/off button with words (the card's «Подсказки»): symbol and title, pushed in while on. `render` draws the state;
    /// the caller flips it from the one key the switch lives in.
    public static func toggleButton(symbolOff: String, symbolOn: String, title: String, label: String,
                                    _ action: @escaping () -> Void) -> NSButton {
        let b = ToggleButton(title: title, target: nil, action: nil)
        b.symbolOff = symbolOff
        b.symbolOn = symbolOn
        b.controlSize = .small
        b.bezelStyle = .inline
        b.setButtonType(.pushOnPushOff)
        b.imagePosition = .imageLeading
        b.toolTip = label
        b.setAccessibilityLabel(label)
        b.target = attach(action, to: b)
        b.action = #selector(Action.fire)
        render(b, on: false, title: title, label: label)
        return b
    }

    public final class ToggleButton: NSButton {
        var symbolOff = ""
        var symbolOn = ""
    }

    /// The toggle's two looks: on is the filled symbol in yellow with the title in the primary colour, off is the outline
    /// symbol and the title in the secondary colour.
    public static func render(_ b: NSButton, on: Bool, title: String, label: String) {
        let symbol = (b as? ToggleButton).map { on ? $0.symbolOn : $0.symbolOff } ?? ""
        b.image = NSImage(systemSymbolName: symbol, accessibilityDescription: label)
        b.contentTintColor = on ? .systemYellow : nil
        b.state = on ? .on : .off
        b.attributedTitle = NSAttributedString(string: title, attributes: [
            .font: NSFont.systemFont(ofSize: 11, weight: .medium),
            .foregroundColor: on ? NSColor.labelColor : NSColor.secondaryLabelColor,
        ])
    }

    /// A small symbol-only button, named for VoiceOver and the tooltip.
    public static func iconButton(_ symbol: String, _ label: String, _ action: @escaping () -> Void) -> NSButton {
        let b = button("", action)
        b.bezelStyle = .inline
        b.image = NSImage(systemSymbolName: symbol, accessibilityDescription: label)
        b.imagePosition = .imageOnly
        b.toolTip = label
        b.setAccessibilityLabel(label)
        return b
    }
}

/// Which display a panel is on, in the two forms the panels file their remembered places under.
public enum PlateDisplay {
    public static func id(_ screen: NSScreen) -> UInt32? {
        (screen.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber)?.uint32Value
    }

    /// The display's UUID: what a remembered spot is filed under. The numeric id changes when a monitor reconnects.
    public static func key(_ screen: NSScreen) -> String? {
        guard let id = id(screen), let uuid = CGDisplayCreateUUIDFromDisplayID(id)?.takeRetainedValue(),
              let text = CFUUIDCreateString(nil, uuid) else { return nil }
        return text as String
    }
}
