import AppKit
import XCTest
@testable import DictationCore

/// The one surface (plate + cue card): the pure state reducer, the geometry, and the `cuecard.sizes` store.
/// Each test names the production line whose revert turns it RED. No window is built.
final class PlateSurfaceTests: XCTestCase {
    private func suite() -> UserDefaults { UserDefaults(suiteName: "surface-\(UUID().uuidString)")! }

    private func surface(_ row: PlateSurface.RowKind?, card: Bool = false, mini: Bool = false) -> PlateSurface {
        var s = PlateSurface()
        s.setRow(row)
        if card { s.show() }
        if mini { s.setMini(true) }
        return s
    }

    // MARK: reducer

    /// Spec S1/S2/S9, D8: a recording or its reminder is never `hidden`, whatever the user does.
    /// Mutation 1: `toggle()` becomes a no-op -> the card -> plate assertion is RED.
    /// Mutation 2: `presentation` returns `.hidden` for a closed card with an active recording -> the loop is RED.
    func testARecordingNeverHides() {
        for row in [PlateSurface.RowKind.recording, .reminder] {
            for card in [false, true] {
                for mini in [false, true] {
                    var s = surface(row, card: card, mini: mini)
                    XCTAssertNotEqual(s.presentation, .hidden, "\(row) card=\(card) mini=\(mini)")
                    for step in 0..<3 {
                        s.toggle()
                        XCTAssertNotEqual(s.presentation, .hidden, "\(row) after toggle \(step)")
                    }
                    s.hide()
                    XCTAssertNotEqual(s.presentation, .hidden, "\(row) after hide")
                }
            }
        }
        var s = surface(.recording, card: true)
        s.toggle()
        XCTAssertEqual(s.presentation, .plate)
        s.toggle()
        XCTAssertEqual(s.presentation, .card)
    }

    /// S7: the recording ends while the card is up: the card stays, with the close button.
    /// Mutation: `setRow`, reset `cardOpen` when the row goes nil -> RED.
    func testRecordingStopWhileUnfoldedKeepsTheCard() {
        var s = surface(.recording, card: true)
        s.setRow(nil)
        XCTAssertEqual(s.presentation, .card)
        XCTAssertTrue(s.controls.close)
        XCTAssertEqual(s.controls.toggle, .none)
    }

    /// S8: the recording ends while the plate or the mini is up: hidden.
    /// Mutation: `presentation`, return `.plate` for a nil row -> RED.
    func testRecordingStopWhileFoldedHides() {
        for mini in [false, true] {
            var s = surface(.recording, mini: mini)
            s.setRow(nil)
            XCTAssertEqual(s.presentation, .hidden, "mini=\(mini)")
        }
    }

    /// S5: a question over an open card keeps the card (the body stays), and no close button while it is asked.
    /// Mutation: `presentation`, a question row returns `.plate` even when `cardOpen` -> RED.
    func testAQuestionOverAnOpenCardKeepsTheBody() {
        var s = surface(nil, card: true)
        s.setRow(.question)
        XCTAssertEqual(s.presentation, .card)
        XCTAssertFalse(s.controls.close)
        s.setRow(nil)
        XCTAssertEqual(s.presentation, .card)
        XCTAssertTrue(s.controls.close, "answered: the card row returns")
    }

    /// S4: a question or a failure alone is a plate with no chevron, no shrink, no close.
    /// Mutation: `controls`, give a question the expand chevron -> RED.
    func testAQuestionAloneIsAPlateWithNoChevron() {
        for row in [PlateSurface.RowKind.question, .failed] {
            let s = surface(row)
            XCTAssertEqual(s.presentation, .plate)
            XCTAssertEqual(s.controls, PlateSurface.Controls(toggle: .none, shrink: false, close: false), "\(row)")
        }
    }

    /// Only a plain recording shrinks to mini; `setMini` on anything else is ignored.
    /// Mutation: `setMini`, drop the `row == .recording` guard -> RED (the `mini` flag itself is asserted false).
    func testOnlyAPlainRecordingShrinksToMini() {
        XCTAssertEqual(surface(.recording, mini: true).presentation, .mini)
        for row in [PlateSurface.RowKind.reminder, .question, .failed] {
            let s = surface(row, mini: true)
            XCTAssertNotEqual(s.presentation, .mini, "\(row)")
            XCTAssertFalse(s.mini, "\(row): the flag stays false")
        }
        let none = surface(nil, mini: true)
        XCTAssertNotEqual(none.presentation, .mini)
        XCTAssertFalse(none.mini)
    }

    /// One predicate decides shrinking: the plate's control, the card's control and the action guard agree with it for
    /// every row kind.
    /// Mutation: `canShrink` returns true for every row -> RED; any of the three stops reading it -> RED.
    func testOneRuleDecidesShrinkEverywhere() {
        let kinds: [PlateSurface.RowKind?] = [.recording, .reminder, .question, .failed, nil]
        for row in kinds {
            let expected = surface(row).canShrink
            XCTAssertEqual(expected, row == .recording, "\(String(describing: row))")
            XCTAssertEqual(surface(row).presentation == .plate ? surface(row).controls.shrink : expected, expected)
            XCTAssertEqual(surface(row, card: true).controls.shrink, expected, "card \(String(describing: row))")
            var s = surface(row, card: row == nil)
            s.setMini(true)
            XCTAssertEqual(s.mini, expected, "action \(String(describing: row))")
        }
    }

    /// Owner 12-09: the mini plate can be hidden completely while the recording runs; ⌃⌥K (toggle) brings back the
    /// plate, `show` the card.
    /// Mutation: `toggle`, drop the `concealed = false` -> RED; `presentation`, ignore `concealed` -> RED.
    func testAMiniPlateCanBeHiddenAndToggleRestoresThePlate() {
        var s = surface(.recording, mini: true)
        XCTAssertTrue(s.controls.hide, "the mini plate offers the hide")
        XCTAssertTrue(surface(.recording).controls.hide, "the plain recording plate offers the hide too")
        XCTAssertFalse(surface(.reminder).controls.hide)
        XCTAssertFalse(surface(.question).controls.hide)
        s.conceal()
        XCTAssertEqual(s.presentation, .hidden)
        XCTAssertEqual(s.controls, .init(toggle: .none, shrink: false, close: false))
        s.toggle()
        XCTAssertEqual(s.presentation, .plate, "toggle restores the plate, not the card")
        var c = surface(.recording, mini: true)
        c.conceal()
        c.show()
        XCTAssertEqual(c.presentation, .card)
    }

    /// A question, an error or the reminder shows its row again; so does a new recording.
    /// Mutation: `setRow`, keep `concealed` across a new row kind -> RED.
    func testAQuestionWhileHiddenShowsItsRow() {
        for row in [PlateSurface.RowKind.question, .failed, .reminder] {
            var s = surface(.recording, mini: true)
            s.conceal()
            s.setRow(row)
            XCTAssertEqual(s.presentation, .plate, "\(row)")
        }
        var s = surface(.recording, mini: true)
        s.conceal()
        s.setRow(nil)
        s.setRow(.recording)
        XCTAssertEqual(s.presentation, .plate, "a new recording starts as the plate")
        var stays = surface(.recording, mini: true)
        stays.conceal()
        stays.setRow(.recording)
        XCTAssertEqual(stays.presentation, .hidden, "the same recording's updates do not bring it back")
    }

    /// Only a plain recording can be hidden; the recording ending clears it.
    /// Mutation: `conceal`, drop the `canShrink` guard -> RED.
    func testOnlyAPlainRecordingConceals() {
        for row in [PlateSurface.RowKind.reminder, .question, .failed] {
            var s = surface(row)
            s.conceal()
            XCTAssertNotEqual(s.presentation, .hidden, "\(row)")
        }
        var none = surface(nil, card: true)
        none.conceal()
        XCTAssertEqual(none.presentation, .card)
        var s = surface(.recording, mini: true)
        s.conceal()
        s.setRow(nil)
        s.setRow(.question)
        XCTAssertEqual(s.presentation, .plate)
    }

    /// The card's recording row keeps its shrink; pressing it goes straight to mini (card closed, mini set).
    /// Mutation: `setMini`, drop `cardOpen = false` -> RED; `controls`, `.card` shrink false -> RED.
    func testShrinkInTheCardGoesStraightToMini() {
        var s = surface(.recording, card: true)
        XCTAssertTrue(s.controls.shrink)
        s.setMini(true)
        XCTAssertEqual(s.presentation, .mini)
        XCTAssertFalse(s.cardOpen)
        var r = surface(.reminder, card: true)
        XCTAssertFalse(r.controls.shrink)
        r.setMini(true)
        XCTAssertEqual(r.presentation, .card)
    }

    /// Spec rules: a recording starts folded to the plate (mini resets), and a card opened before the call survives it.
    /// Mutation: `setRow`, keep `mini` across a new recording -> RED (and `cardOpen = false` there -> second half RED).
    func testARecordingStartsAsThePlateAndKeepsAnOpenCard() {
        var s = surface(.recording, mini: true)
        s.setRow(nil)
        s.setRow(.recording)
        XCTAssertEqual(s.presentation, .plate)
        var open = surface(nil, card: true)
        open.setRow(.recording)
        XCTAssertEqual(open.presentation, .card)
        XCTAssertEqual(open.controls.toggle, .fold)
        XCTAssertFalse(open.controls.close, "no × while recording (D8)")
    }

    /// The row renders as mini exactly when the one shrink rule allows it (Codex #807: presentation read its own copy).
    /// Mutation: `PlateSurface.canShrink` widened to `row != nil` -> a mini question renders as `.mini` -> RED.
    func testOnlyARowThatCanShrinkRendersAsMini() {
        for row in [PlateSurface.RowKind.reminder, .question, .failed] {
            var s = surface(row)
            s.setMini(true)
            XCTAssertEqual(s.presentation, .plate, "\(row)")
        }
        XCTAssertEqual(surface(.recording, mini: true).presentation, .mini)
    }

    /// Only the plain folded plate of a recording may peek: not mini, not the card, not hidden, not a question.
    /// Mutation: `PlateSurface.peeks`, `presentation != .hidden` -> RED.
    func testOnlyTheFoldedPlateOfARecordingPeeks() {
        XCTAssertTrue(surface(.recording).peeks)
        XCTAssertFalse(surface(.recording, mini: true).peeks)
        XCTAssertFalse(surface(.recording, card: true).peeks)
        var hidden = surface(.recording)
        hidden.conceal()
        XCTAssertFalse(hidden.peeks)
        for row in [PlateSurface.RowKind.reminder, .question, .failed] { XCTAssertFalse(surface(row).peeks, "\(row)") }
        XCTAssertFalse(surface(nil).peeks)
    }

    /// Controls per presentation (§2, §3, D7).
    /// Mutation: `controls`, swap `.expand` and `.fold` -> RED.
    func testControlsPerPresentation() {
        XCTAssertEqual(surface(.recording).controls, .init(toggle: .expand, shrink: true, close: false, hide: true))
        XCTAssertEqual(surface(.recording, card: true).controls, .init(toggle: .fold, shrink: true, close: false))
        XCTAssertEqual(surface(.recording, mini: true).controls, .init(toggle: .none, shrink: false, close: false, hide: true))
        XCTAssertEqual(surface(.reminder).controls, .init(toggle: .expand, shrink: false, close: false))
        XCTAssertEqual(surface(nil, card: true).controls, .init(toggle: .none, shrink: false, close: true))
        XCTAssertEqual(surface(nil).controls, .init(toggle: .none, shrink: false, close: false))
    }

    /// Without a recording the toggle and `hide` really hide; `show` opens from mini.
    /// Mutation: `hide`, never clear `cardOpen` -> RED.
    func testWithoutARecordingToggleAndHideCloseTheCard() {
        var s = PlateSurface()
        s.toggle()
        XCTAssertEqual(s.presentation, .card)
        s.toggle()
        XCTAssertEqual(s.presentation, .hidden)
        s.show()
        s.hide()
        XCTAssertEqual(s.presentation, .hidden)
        var m = surface(.recording, mini: true)
        m.toggle()
        XCTAssertEqual(m.presentation, .card, "unfold from mini")
    }

    // MARK: geometry

    private let visible = NSRect(x: 0, y: 0, width: 1512, height: 945)

    /// The anchor is the row's top-left; the card grows right and down from it.
    /// Mutation: `SurfaceGeometry.card`, anchor on the card's centre or bottom-left -> RED.
    func testUnfoldingKeepsTheTopLeftCorner() {
        let card = SurfaceGeometry.card(anchor: .init(dx: 100, topInset: 8), storedSize: nil,
                                        rowSize: NSSize(width: 300, height: 36), visible: visible)
        XCTAssertEqual(card.minX, 100)
        XCTAssertEqual(card.maxY, visible.maxY - 8)
        XCTAssertEqual(card.size, CueCardPlacement.defaultSize)
    }

    /// Display origin offsets count (a second display left of the first has negative x).
    /// Mutation: `SurfaceGeometry.card`, drop `visible.minX` from x -> RED.
    func testTheAnchorIsRelativeToTheDisplay() {
        let v = NSRect(x: -1920, y: 100, width: 1920, height: 1055)
        let card = SurfaceGeometry.card(anchor: .init(dx: 50, topInset: 8), storedSize: nil,
                                        rowSize: NSSize(width: 300, height: 36), visible: v)
        XCTAssertEqual(card.minX, -1870)
        XCTAssertEqual(card.maxY, v.maxY - 8)
    }

    /// Near the right/bottom edge the card shifts in; collapsing returns to the anchor, not the shifted frame.
    /// Mutation: `SurfaceGeometry.card`, skip the right clamp -> RED; `row`, take the card's origin -> RED.
    func testNearTheRightEdgeTheCardShiftsLeftAndCollapsesBackToTheAnchor() {
        let anchor = BadgePlacement.Saved(dx: 1300, topInset: 8)
        let row = NSSize(width: 300, height: 36)
        let card = SurfaceGeometry.card(anchor: anchor, storedSize: NSSize(width: 400, height: 300), rowSize: row, visible: visible)
        XCTAssertEqual(card.maxX, visible.maxX, "shifted left just enough")
        XCTAssertEqual(card.width, 400)
        XCTAssertEqual(card.maxY, visible.maxY - 8)
        let back = SurfaceGeometry.row(anchor: anchor, rowSize: row, visible: visible)
        XCTAssertEqual(back, NSRect(x: 1300, y: 945 - 8 - 36, width: 300, height: 36))
    }

    /// Near the bottom the card shifts up, keeping the top margin; a tall card is held to the display's max height.
    /// Mutation: `SurfaceGeometry.card`, skip the bottom clamp -> RED.
    func testNearTheBottomTheCardShiftsUp() {
        let card = SurfaceGeometry.card(anchor: .init(dx: 100, topInset: 800), storedSize: NSSize(width: 380, height: 400),
                                        rowSize: NSSize(width: 300, height: 36), visible: visible)
        XCTAssertEqual(card.minY, visible.minY)
        XCTAssertEqual(card.height, 400)
        let tall = SurfaceGeometry.card(anchor: .init(dx: 100, topInset: 8), storedSize: NSSize(width: 380, height: 5000),
                                        rowSize: NSSize(width: 300, height: 36), visible: visible)
        XCTAssertEqual(tall.height, CueCardPlacement.maxSize(on: visible).height)
        XCTAssertEqual(tall.maxY, visible.maxY - 8, "never above the top margin")
        let flush = SurfaceGeometry.card(anchor: .init(dx: 100, topInset: 0), storedSize: nil,
                                         rowSize: NSSize(width: 300, height: 36), visible: visible)
        XCTAssertEqual(flush.maxY, visible.maxY - BadgePlacement.topMargin, "an anchor above the margin is held to it")
    }

    /// The card is never narrower than the row; capped at the max width.
    /// Mutation: `expandedWidth`, return the stored width only -> RED.
    func testTheCardIsNeverNarrowerThanTheRow() {
        let anchor = BadgePlacement.Saved(dx: 10, topInset: 8)
        let wide = SurfaceGeometry.card(anchor: anchor, storedSize: NSSize(width: 380, height: 260),
                                        rowSize: NSSize(width: 470, height: 36), visible: visible)
        XCTAssertEqual(wide.width, 470)
        let huge = SurfaceGeometry.card(anchor: anchor, storedSize: nil, rowSize: NSSize(width: 900, height: 36), visible: visible)
        XCTAssertEqual(huge.width, CueCardPlacement.maxWidth)
        let narrowStored = SurfaceGeometry.card(anchor: anchor, storedSize: NSSize(width: 100, height: 50),
                                                rowSize: NSSize(width: 200, height: 36), visible: visible)
        XCTAssertEqual(narrowStored.size, CueCardPlacement.minSize, "stored size is held to the minimum")
    }

    /// A row that shrinks mid-expansion never resizes the card: 470 -> 470 across both updates. A fresh expansion or
    /// an explicit resize passes no current width and starts from the stored size again.
    /// Mutation: `expandedWidth`, drop `currentWidth ?? 0` from the max -> RED.
    func testARowThatShrinksNeverResizesTheCard() {
        let anchor = BadgePlacement.Saved(dx: 10, topInset: 8)
        let stored = NSSize(width: 380, height: 260)
        func width(_ row: CGFloat, current: CGFloat?) -> CGFloat {
            SurfaceGeometry.card(anchor: anchor, storedSize: stored, rowSize: NSSize(width: row, height: 36),
                                 currentWidth: current, visible: visible).width
        }
        let opened = width(470, current: nil)
        XCTAssertEqual(opened, 470)
        XCTAssertEqual(width(300, current: opened), 470, "the row narrowed: the open card keeps 470")
        XCTAssertEqual(width(200, current: opened), 470)
        XCTAssertEqual(width(300, current: nil), 380, "a fresh expansion starts from the stored size")
        XCTAssertEqual(width(300, current: 100), 380, "a stale narrow baseline never goes below the stored size")
    }

    // MARK: settings

    /// §8: `cuecard.frames` is read once into `cuecard.sizes` (`[w, h]`), malformed entries skipped, the old key gone;
    /// a second load changes nothing.
    /// Mutation: `CueCardSizes.load`, drop the migration (or the `removeObject`) -> RED.
    func testCardSizesMigrateOnceFromFrames() {
        let d = suite()
        d.set(["a": [10.0, 20.0, 300.0, 200.0], "b": [1.0, 2.0, 560.0, 400.0], "bad": [1.0, 2.0], "text": "x"],
              forKey: CueCardFrames.key)
        XCTAssertEqual(CueCardSizes.load(d), ["a": NSSize(width: 300, height: 200), "b": NSSize(width: 560, height: 400)])
        XCTAssertNil(d.object(forKey: CueCardFrames.key))
        XCTAssertEqual(d.dictionary(forKey: CueCardSizes.key) as? [String: [Double]],
                       ["a": [300, 200], "b": [560, 400]])
        let before = d.dictionary(forKey: CueCardSizes.key) as? [String: [Double]]
        d.set(["a": [0.0, 0.0, 999.0, 999.0]], forKey: CueCardFrames.key)  // a stray late write of the old key
        _ = CueCardSizes.load(d)
        XCTAssertNil(d.object(forKey: CueCardFrames.key), "the old key is cleaned again")
        XCTAssertEqual(d.dictionary(forKey: CueCardSizes.key) as? [String: [Double]], before, "an existing size wins")
    }

    /// Sizes round-trip per display and a bad entry does not wipe the others.
    /// Mutation: `CueCardSizes.save`, overwrite the whole dictionary -> RED.
    func testSizesRoundTripPerDisplayAndSkipBadEntries() {
        let d = suite()
        d.set(["good": [320.0, 220.0], "short": [1.0], "text": "x"], forKey: CueCardSizes.key)
        CueCardSizes.save(NSSize(width: 400, height: 300), for: "other", d)
        XCTAssertEqual(CueCardSizes.size(for: "good", d), NSSize(width: 320, height: 220))
        XCTAssertEqual(CueCardSizes.size(for: "other", d), NSSize(width: 400, height: 300))
        XCTAssertNil(CueCardSizes.size(for: "short", d))
    }

    /// The plate's spot key and format are the surface's anchor: no migration.
    /// Mutation: `SurfaceGeometry.anchor`, read another key -> RED.
    func testThePlateSpotKeyIsUnchanged() {
        let d = suite()
        BadgePositions.save(key: "display-1", dx: 120, topInset: 14, d)
        XCTAssertEqual(SurfaceGeometry.anchor(for: "display-1", d), BadgePlacement.Saved(dx: 120, topInset: 14))
        XCTAssertNil(SurfaceGeometry.anchor(for: "display-2", d))
        XCTAssertEqual(d.dictionary(forKey: "meeting.badge.positions") as? [String: [Double]], ["display-1": [120, 14]])
    }
}
