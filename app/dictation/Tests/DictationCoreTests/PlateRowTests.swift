import AppKit
import XCTest
@testable import DictationCore

/// The row of the surface builds without a window: what it shows and what its buttons do.
@MainActor
final class PlateRowTests: XCTestCase {
    private func suite() -> UserDefaults { UserDefaults(suiteName: "plate-row-\(UUID().uuidString)")! }

    /// Folding the plate to the mini dot and clock never takes the panel off the screen.
    /// Mutation: `CueCard.update`, dismiss the panel for `.mini` -> RED.
    func testCollapseToMiniNeverOrdersOut() {
        let spy = PlateCardRig.Spy()
        let plate = PlateRow()
        let card = PlateCardRig.card(defaults: suite(), spy: spy, plate: plate)
        plate.showRecording(auto: false, elapsed: 0)
        let full = card.panel!.frame.width
        PlateCardRig.fire(plate.shrinkButton!)
        XCTAssertEqual(card.presentation, .mini)
        XCTAssertEqual(spy.dismissed, 0, "folding makes it smaller, never absent")
        XCTAssertLessThan(card.panel!.frame.width, full)
        XCTAssertNotNil(plate.concealButton)
        plate.onRestore?()
        XCTAssertEqual(card.presentation, .plate, "a click on the dot brings the plate back")
        XCTAssertEqual(spy.dismissed, 0)
    }

    /// The reminder shows its text, Stop and OK; OK reports once; a row with no recording refuses it.
    /// Mutation: `PlateRow.showReminder`, drop the `guard case .recording?` -> RED; `acknowledgeReminder`, call `ok` twice -> RED.
    func testTheReminderShowsTextStopAndOKAndOKReportsOnce() {
        let plate = PlateRow()
        XCTAssertFalse(plate.showReminder("Tell them", onOK: {}), "nothing recording: nothing surfaced")
        plate.showRecording(auto: true, elapsed: 0)
        var stops = 0, oks = 0
        plate.onStop = { stops += 1 }
        XCTAssertTrue(plate.showReminder("Tell them you are recording") { oks += 1 })
        _ = plate.rowSize
        XCTAssertEqual(plate.kind, .reminder)
        let texts = plate.view.allLabels.map(\.stringValue)
        XCTAssertTrue(texts.contains("Tell them you are recording"), "the whole text is on the row")
        let ok = plate.view.button(titled: L10nKey.commonOk.text)!
        PlateCardRig.fire(plate.view.button(titled: L10nKey.badgeStop.text)!)
        XCTAssertEqual(stops, 1)
        PlateCardRig.fire(ok)
        XCTAssertEqual(oks, 1)
        XCTAssertEqual(plate.kind, .recording, "the row returns to the recording")
        XCTAssertNil(plate.view.button(titled: L10nKey.commonOk.text))
        PlateCardRig.fire(ok)
        XCTAssertEqual(oks, 1, "a second press reports nothing")
    }

    /// A row taken down unanswered drops its acknowledgement.
    /// Mutation: `PlateRow.hide`, keep `reminderOK` -> RED (the old answer would fire on the next reminder's OK).
    func testARowTakenDownUnansweredDropsItsAcknowledgement() {
        let plate = PlateRow()
        plate.showRecording(auto: false, elapsed: 0)
        var oks = 0
        _ = plate.showReminder("x") { oks += 1 }
        let ok = plate.view.button(titled: L10nKey.commonOk.text)!
        plate.hide()
        PlateCardRig.fire(ok)
        XCTAssertEqual(oks, 0, "the old OK reports nothing once the row is down")
        plate.showRecording(auto: false, elapsed: 0)
        XCTAssertNil(plate.view.button(titled: L10nKey.commonOk.text), "the old reminder is gone")
    }

    /// #251: hiding the consent button leaves Stop where it was.
    /// Mutation: `PlateRow.render`, put the consent button before Stop -> RED.
    func testTheConsentButtonHidesAfterItsSecondsWithoutMovingStop() {
        let plate = PlateRow()
        plate.showRecording(auto: true, elapsed: 0)
        let size = plate.rowSize
        plate.view.frame = NSRect(origin: .zero, size: size)
        plate.view.layoutSubtreeIfNeeded()
        let stop = plate.view.button(titled: L10nKey.badgeStop.text)!
        let consent = plate.view.button(titled: L10nKey.badgeCopyConsent.text)!
        XCTAssertFalse(consent.isHidden)
        let before = stop.convert(stop.bounds, to: plate.view).minX
        plate.update(elapsed: 3600, me: 0, them: 0)
        XCTAssertTrue(consent.isHidden, "the reminder is for the first seconds only")
        plate.view.frame = NSRect(origin: .zero, size: plate.rowSize)
        plate.view.layoutSubtreeIfNeeded()
        XCTAssertEqual(stop.convert(stop.bounds, to: plate.view).minX, before, accuracy: 0.5)
    }

    /// The row's own change reports its kind to the surface.
    /// Mutation: `PlateRow.stateChanged`, never call `onChange` -> RED.
    func testTheRowReportsItsKind() {
        let plate = PlateRow()
        var kinds: [PlateSurface.RowKind?] = []
        plate.onChange = { kinds.append($0) }
        plate.showPrompt(source: "zoom")
        plate.showRecording(auto: false, elapsed: 0)
        _ = plate.showReminder("x") {}
        plate.showError("no")
        plate.hide()
        XCTAssertEqual(kinds, [.question, .recording, .reminder, .failed, nil])
    }
}

extension NSView {
    var allLabels: [NSTextField] {
        var found: [NSTextField] = []
        for sub in subviews {
            if let t = sub as? NSTextField { found.append(t) }
            found += sub.allLabels
        }
        return found
    }
}
