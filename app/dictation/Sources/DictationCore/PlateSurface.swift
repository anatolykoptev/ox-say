import AppKit

/// The recording plate and the cue card are one surface (plan 2026-12-09-plate-card-merge). This is its state as a pure
/// reducer: the AppKit glue only carries out what `presentation` and `controls` say.
public struct PlateSurface: Equatable {
    /// What the row on top of the surface is about. `nil` = no meeting content.
    public enum RowKind: Equatable {
        case recording
        /// A recording with the consent reminder text.
        case reminder
        /// The call watcher's questions: prompt, checking, confirm, browser consent.
        case question
        case failed
    }

    public enum Presentation: Equatable { case hidden, mini, plate, card }

    /// What the leading glyph of the row does: unfold the card, fold it to the plate, or is absent.
    public enum Toggle: Equatable { case none, expand, fold }

    public struct Controls: Equatable {
        public var toggle: Toggle
        /// The plate's shrink to dot + clock.
        public var shrink: Bool
        /// The card row's × (hides the card): only while no meeting content is on the row.
        public var close: Bool
        /// The mini plate's hide: nothing on screen while the recording runs.
        public var hide: Bool
        public init(toggle: Toggle, shrink: Bool, close: Bool, hide: Bool = false) {
            self.toggle = toggle; self.shrink = shrink; self.close = close; self.hide = hide
        }
    }

    public private(set) var row: RowKind?
    public private(set) var cardOpen = false
    public private(set) var mini = false
    /// The user hid the mini plate: nothing is on screen while the recording runs. Any new row content, ⌃⌥K or the menu
    /// brings the surface back.
    public private(set) var concealed = false

    public init() {}

    /// A recording or its reminder is on the row: the surface must never be invisible (#517/#518).
    private var isRecording: Bool { row == .recording || row == .reminder }

    /// The one rule for shrinking to mini: only a plain recording. The plate's and the card's controls and the action
    /// guard all read this.
    public var canShrink: Bool { row == .recording }

    public var presentation: Presentation {
        if concealed { return .hidden }
        if cardOpen { return .card }
        guard let row else { return .hidden }
        return canShrink && mini ? .mini : .plate
    }

    /// The folded plate during a recording: the one presentation that may show a hint under its row (never mini, never
    /// the card, which has the whole strip).
    public var peeks: Bool { presentation == .plate && row == .recording }

    public var controls: Controls {
        switch presentation {
        case .hidden:
            return Controls(toggle: .none, shrink: false, close: false)
        case .mini:
            return Controls(toggle: .none, shrink: false, close: false, hide: true)
        case .plate:
            return Controls(toggle: isRecording ? .expand : .none, shrink: canShrink, close: false, hide: canShrink)
        case .card:
            return Controls(toggle: isRecording ? .fold : .none, shrink: canShrink, close: row == nil)
        }
    }

    /// The row's content changed. A recording starts as the plate (mini resets); the card's openness survives every row
    /// change, so a card opened before a call becomes the unfolded recording and a card open at the call's end stays.
    public mutating func setRow(_ new: RowKind?) {
        if !(new == .recording && row == .recording) {
            mini = false
            concealed = false
        }
        row = new
    }

    /// The plate's own fold. Only a plain recording shrinks; a prompt, a question, an error or the reminder is shown whole.
    /// Shrinking from the unfolded card goes straight to mini: the card closes in the same step.
    public mutating func setMini(_ on: Bool) {
        guard canShrink else { return }
        mini = on
        if on { cardOpen = false }
    }

    /// ⌃⌥K and the status-menu row. Folds and unfolds; with no recording it also opens and hides.
    public mutating func toggle() {
        if concealed {
            // Back from hidden: the plate, never the card and never mini.
            concealed = false
            mini = false
            return
        }
        cardOpen.toggle()
    }

    /// Settings' «Показать шпаргалку»: unfolds during a recording, opens the card otherwise.
    public mutating func show() {
        concealed = false
        cardOpen = true
    }

    /// The mini plate's hide (owner 12-09): only a plain recording, and the recording keeps running.
    public mutating func conceal() {
        guard canShrink else { return }
        cardOpen = false
        concealed = true
    }

    /// The card's ×. During a recording there is no × and this only folds to the plate (D8).
    public mutating func hide() { cardOpen = false }
}

/// Where the surface's frames are. Pure. The anchor is the row's top-left corner, from the display's usable area:
/// the plate's remembered spot (`BadgePositions`), unchanged. The card grows right and down from it.
public enum SurfaceGeometry {
    /// The plate's remembered spot on one display (the same key and format the plate always used).
    public static func anchor(for displayKey: String, _ d: UserDefaults) -> BadgePlacement.Saved? {
        BadgePositions.load(d)[displayKey]
    }

    /// The row's frame at the anchor: what folding returns to. `extra` is the height that hangs under the row (the
    /// peek's line): the top-left corner stays and a frame that would leave the display at the bottom is moved up just
    /// enough. The frame is derived from the anchor and never written back to it.
    public static func row(anchor: BadgePlacement.Saved, rowSize: NSSize, extra: CGFloat = 0, visible: NSRect) -> NSRect {
        let height = rowSize.height + extra
        return NSRect(x: visible.minX + anchor.dx, y: max(visible.maxY - anchor.topInset - height, visible.minY),
                      width: rowSize.width, height: height)
    }

    /// The widest any surface may be on this display: the one cap the expansion and the live minimum both read.
    static func widthCap(visible: NSRect) -> CGFloat { min(CueCardPlacement.maxWidth, visible.width) }

    /// The card's width: the stored one, never narrower than the row, held to the display's limits. `currentWidth` is
    /// the width the open card has now: a row that gets narrower again must not shrink the card in the middle of an
    /// expansion, so it is a floor. The caller passes nil for a fresh expansion and after an explicit resize (the
    /// baseline reset); then the stored size is the base.
    static func expandedWidth(stored: CGFloat?, rowWidth: CGFloat, currentWidth: CGFloat? = nil, visible: NSRect) -> CGFloat {
        let base = max(stored ?? CueCardPlacement.defaultSize.width, CueCardPlacement.minSize.width)
        return min(max(base, widthFloor(rowWidth: rowWidth, visible: visible), currentWidth ?? 0), widthCap(visible: visible))
    }

    /// The narrowest an open card may be: the card's own minimum or the row, whichever is wider, held to the display.
    /// The expansion and the live resize limit both read this one value.
    static func widthFloor(rowWidth: CGFloat, visible: NSRect) -> CGFloat {
        min(max(CueCardPlacement.minSize.width, rowWidth), widthCap(visible: visible))
    }

    static func expandedHeight(stored: CGFloat?, visible: NSRect) -> CGFloat {
        let limit = CueCardPlacement.maxSize(on: visible).height
        return min(max(stored ?? CueCardPlacement.defaultSize.height, CueCardPlacement.minSize.height), limit)
    }

    /// The card's frame for an anchor: the top-left corner stays; a frame that would cross the right or bottom edge is
    /// moved in just enough (never resized); the top never rises above the plate's top margin.
    public static func card(anchor: BadgePlacement.Saved, storedSize: NSSize?, rowSize: NSSize,
                            currentWidth: CGFloat? = nil, visible: NSRect) -> NSRect {
        let width = expandedWidth(stored: storedSize?.width, rowWidth: rowSize.width, currentWidth: currentWidth, visible: visible)
        let height = expandedHeight(stored: storedSize?.height, visible: visible)
        let left = max(min(visible.minX + anchor.dx, visible.maxX - width), visible.minX)
        var top = visible.maxY - anchor.topInset
        top = max(top, visible.minY + height)
        top = min(top, visible.maxY - BadgePlacement.topMargin)
        return NSRect(x: left, y: top - height, width: width, height: height)
    }
}
