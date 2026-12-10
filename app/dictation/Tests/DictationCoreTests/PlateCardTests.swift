import AppKit
import XCTest
@testable import DictationCore

/// The one surface (plan 2026-12-09-plate-card-merge, S1b): the recording plate, its questions and the cue card are ONE
/// panel. Every test builds the panel without showing it (the `present` / `dismiss` / `animateFrame` / `probe` seams)
/// and names the production line whose revert turns it RED.
@MainActor
final class PlateCardTests: XCTestCase {
    private func suite() -> UserDefaults { UserDefaults(suiteName: "plate-card-\(UUID().uuidString)")! }

    @MainActor private struct Rig {
        let card: CueCard
        let spy: PlateCardRig.Spy
        let plate: PlateRow
        let defaults: UserDefaults
        var panel: CueCardPanel { card.panel! }
    }

    private func rig(screens: @escaping () -> [BadgePlacement.Screen] = { [PlateCardRig.display] },
                     probe: @escaping (NSPanel) -> PlateProbeState = { _ in (true, 1, true) },
                     captions: LiveCaptionsSource? = nil, recordingID: @escaping () -> String? = { nil }) -> Rig {
        let d = suite()
        let spy = PlateCardRig.Spy()
        let plate = PlateRow()
        let card = PlateCardRig.card(defaults: d, spy: spy, plate: plate, screens: screens, probe: probe,
                                     captions: captions, recordingID: recordingID)
        return Rig(card: card, spy: spy, plate: plate, defaults: d)
    }

    /// `.none` alone is `Optional.none` inside a generic XCTAssertEqual: spell the type.
    private let hidden = NSWindow.SharingType.none

    // MARK: one window

    /// The recording plate is the card's window: one panel for the row and for the card.
    /// Mutation: `CueCard.update`, build the row into a second private panel -> two panels, RED.
    func testTheRecordingPlateIsTheCardsWindow() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        XCTAssertEqual(r.spy.distinctPresented, 1, "one distinct panel is presented")
        XCTAssertTrue(r.spy.presented.first === r.card.panel, "and it is the card's panel")
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertTrue(r.plate.view.window === r.panel, "the row lives in the card's window")
    }

    /// Unfold and fold return to the same top-left corner and the same frame.
    /// Mutation: `CueCard.frame(for:)`, anchor the card on `panel.frame.origin` instead of the row's top-left -> RED.
    func testUnfoldAndFoldReturnToTheSameFrame() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        let plate = r.panel.frame
        XCTAssertGreaterThan(plate.width, 200)
        r.card.toggle()
        let card = r.panel.frame
        XCTAssertEqual(card.minX, plate.minX)
        XCTAssertEqual(card.maxY, plate.maxY, "the top-left corner stays")
        XCTAssertGreaterThan(card.height, plate.height)
        r.card.toggle()
        XCTAssertEqual(r.panel.frame, plate)
        XCTAssertEqual(r.spy.animated.count, 2, "both changes went through the animation seam")
    }

    /// While a recording runs the key and the menu never hide the surface.
    /// Mutation: `PlateSurface.toggle`, a recording's toggle calls `hide()` + `conceal` -> RED; `CueCard.toggle`, call `hide()` -> RED.
    func testDuringARecordingTheKeyAndTheMenuNeverHide() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        var seen: [PlateSurface.Presentation] = []
        for _ in 0..<3 {
            r.card.toggle()
            seen.append(r.card.presentation)
        }
        XCTAssertEqual(seen, [.card, .plate, .card])
        XCTAssertEqual(r.spy.dismissed, 0, "nothing took the panel off the screen")
    }

    /// The × exists only on the card's own row, with no recording.
    /// Mutation: `PlateSurface.controls`, `close: true` for a recording card -> RED.
    func testTheCardCloseButtonIsAbsentWhileRecording() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        XCTAssertNil(r.plate.closeButton)
        r.plate.hide()
        XCTAssertEqual(r.card.presentation, .card, "the card stays when the recording ends")
        XCTAssertNotNil(r.plate.closeButton, "and its × appears")
        PlateCardRig.fire(r.plate.closeButton!)
        XCTAssertEqual(r.card.presentation, .hidden)
        XCTAssertEqual(r.spy.dismissed, 1)
    }

    /// The recording stops under an unfolded card in Transcript mode: the card stays with the call's transcript.
    /// Mutation: `PlateSurface.setRow`, reset `cardOpen` for a nil row -> RED; `CueCard.update`, reset `follow` there -> RED.
    func testStoppingWhileUnfoldedLeavesTheCardWithItsTranscript() async {
        let source = LiveCaptionsSource(read: { _, after, _ in LiveAnswer(captions: [], next: after, state: LiveCaptionState(recording: true)) },
                                        pause: { _ in try? await Task.sleep(nanoseconds: 50_000_000) })
        var recording: String? = "m1"
        let r = rig(captions: source, recordingID: { recording })
        CueCardStore.setMode(.transcript, r.defaults)
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        XCTAssertEqual(r.card.transcript().meeting, "m1")
        recording = nil
        r.plate.hide()
        r.card.recordingChanged()
        XCTAssertEqual(r.spy.dismissed, 0)
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertEqual(r.card.transcript().meeting, "m1", "the card keeps following the call that just ended")
        XCTAssertNotNil(r.plate.closeButton)
        r.card.hide()
    }

    // MARK: visibility

    /// A surface that is not on screen is ordered front once, then the owner tells the user; unfolded as well as folded.
    /// Mutation: `CueCard.verifyOnScreen`, probe a private panel / drop the `.reorder` present / drop `PlateWindowSpec.apply` from `.reorder` -> RED.
    func testAPlateThatIsNotOnScreenIsReorderedWhileUnfolded() {
        let r = rig(probe: { _ in (false, 0, true) })
        var told = 0
        r.plate.onNotVisible = { told += 1 }
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        let before = r.spy.presented.count
        // The window server lost the spec (a Space change): the reorder must put it back before ordering in.
        r.panel.level = .normal
        r.panel.collectionBehavior = []
        r.plate.verifyOnScreen()
        XCTAssertEqual(r.spy.presented.count, before + 1, "ordered front again once")
        XCTAssertTrue(r.spy.presented.last === r.panel)
        XCTAssertTrue(r.spy.probed.last === r.panel, "the probe asks about the one panel")
        XCTAssertEqual(r.spy.presentedLevels.last, PlateWindowSpec.level, "the spec is applied before the reorder")
        XCTAssertEqual(r.spy.presentedBehaviors.last, PlateWindowSpec.collectionBehavior)
        XCTAssertEqual(told, 0)
        r.plate.verifyOnScreen()
        XCTAssertEqual(told, 1, "then the user is told another way")
        XCTAssertEqual(r.spy.presented.count, before + 1)
    }

    /// While the user has hidden the surface nothing is probed: a miss would order it back and tell the user.
    /// Mutation: `CueCard.verifyOnScreen`, drop the `panelUp` guard -> RED.
    func testNothingIsProbedWhileTheUserHasHiddenTheSurface() {
        let r = rig(probe: { _ in (false, 0, true) })
        var told = 0
        r.plate.onNotVisible = { told += 1 }
        r.plate.showRecording(auto: false, elapsed: 0)
        PlateCardRig.fire(r.plate.shrinkButton!)
        PlateCardRig.fire(r.plate.concealButton!)
        let before = r.spy.presented.count
        for _ in 0..<3 { r.plate.verifyOnScreen() }
        XCTAssertEqual(r.spy.presented.count, before)
        XCTAssertTrue(r.spy.probes.isEmpty)
        XCTAssertEqual(told, 0)
    }

    // MARK: hidden while recording (owner 12-09)

    /// The mini plate hides completely; the recording runs; the toggle brings back the plate.
    /// Mutation: `CueCard.conceal`, no-op -> RED; `PlateSurface.toggle`, keep `concealed` -> RED.
    func testHidingTheMiniPlateRemovesItAndToggleRestoresThePlate() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        let plateFrame = r.panel.frame
        PlateCardRig.fire(r.plate.shrinkButton!)
        XCTAssertEqual(r.card.presentation, .mini)
        let mini = r.panel.frame
        XCTAssertLessThan(mini.width, plateFrame.width)
        PlateCardRig.fire(r.plate.concealButton!)
        XCTAssertEqual(r.card.presentation, .hidden)
        XCTAssertEqual(r.spy.dismissed, 1, "nothing on screen")
        XCTAssertEqual(r.plate.mode, .recording(auto: false), "the recording runs on")
        r.plate.update(elapsed: 5, me: 0, them: 0)
        XCTAssertEqual(r.spy.dismissed, 1)
        let shown = r.spy.presented.count
        r.card.toggle()
        XCTAssertEqual(r.card.presentation, .plate, "the toggle restores the plate, not the card")
        XCTAssertEqual(r.spy.presented.count, shown + 1, "ordered front again")
        XCTAssertEqual(r.spy.dismissed, 1)
        XCTAssertEqual(r.panel.frame.width, plateFrame.width, accuracy: 0.5)
    }

    /// A question, an error or a reminder shows its row again on its own.
    /// Mutation: `PlateSurface.setRow`, keep `concealed` across a new row -> RED.
    func testAQuestionAnErrorOrAReminderShowsTheRowAgain() {
        let reasons: [(String, (PlateRow) -> Void)] = [
            ("reminder", { _ = $0.showReminder("Tell them", onOK: {}) }),
            ("error", { $0.showError("could not start") }),
            ("question", { $0.showPrompt(source: "zoom") }),
        ]
        for (name, bring) in reasons {
            let r = rig()
            r.plate.showRecording(auto: false, elapsed: 0)
            PlateCardRig.fire(r.plate.shrinkButton!)
            PlateCardRig.fire(r.plate.concealButton!)
            let shown = r.spy.presented.count
            bring(r.plate)
            XCTAssertEqual(r.card.presentation, .plate, name)
            XCTAssertEqual(r.spy.presented.count, shown + 1, "\(name): the panel is ordered front again")
        }
    }

    /// The plain recording plate has the hide too, not only mini (owner 12-09: hidden from the plate and from mini).
    /// Mutation: `PlateSurface.controls`, `.plate` without `hide: canShrink` -> RED.
    func testThePlainPlateCanBeHiddenAndToggleBringsItBack() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        XCTAssertEqual(r.card.presentation, .plate)
        XCTAssertNotNil(r.plate.concealButton, "the plate offers the hide")
        r.plate.concealButton.map(PlateCardRig.fire)
        XCTAssertEqual(r.card.presentation, .hidden)
        XCTAssertEqual(r.spy.dismissed, 1)
        r.card.toggle()
        XCTAssertEqual(r.card.presentation, .plate)
    }

    /// A layout pass snaps a window to its content's constraints: the folded surface stays as tall as its row, the card
    /// is as tall as it was placed, and folding returns to the row.
    /// Mutation: `CueCardView.setBodyVisible`, the toolbar's height always `toolbarHeight` -> RED.
    func testALaidOutPlateStaysTheHeightOfItsRow() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        r.panel.layoutIfNeeded()
        XCTAssertEqual(r.panel.frame.height, r.plate.rowSize.height, "plate")
        PlateCardRig.fire(r.plate.shrinkButton!)
        r.panel.layoutIfNeeded()
        XCTAssertEqual(r.panel.frame.height, r.plate.rowSize.height, "mini")
        r.card.toggle()
        let card = r.panel.frame.height
        r.panel.layoutIfNeeded()
        XCTAssertEqual(r.panel.frame.height, card, "card")
        r.card.toggle()
        r.panel.layoutIfNeeded()
        XCTAssertEqual(r.panel.frame.height, r.plate.rowSize.height, "folded again")
    }

    // MARK: window rules

    /// The one window honours «Hide overlays from screen sharing»: at build, after a flip with the card unfolded, and
    /// after unfolding and folding again.
    /// Mutation: remove `PlateWindowSpec.apply` from `CueCardPanel.init` and from `CueCard.update` -> RED.
    func testHideFromShareReachesTheOneWindow() {
        let d = suite()
        DictationSettings.setHideFromShare(true, d)
        let saved = PlateWindowSpec.defaults
        PlateWindowSpec.defaults = d
        defer { PlateWindowSpec.defaults = saved }
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        XCTAssertEqual(r.panel.sharingType, hidden)
        r.card.toggle()
        DictationSettings.setHideFromShare(false, d)
        PlateWindowSpec.hideFromShareChanged()
        XCTAssertEqual(r.panel.sharingType, .readOnly, "a flip while unfolded reaches the window without a re-show")
        DictationSettings.setHideFromShare(true, d)
        r.card.toggle()
        r.card.toggle()
        XCTAssertEqual(r.panel.sharingType, hidden, "after unfold and fold the value still follows the switch")
    }

    /// The surface never becomes key: the call app keeps the typing focus through every transition.
    /// Mutation: `CueCardPanel.canBecomeKey` -> true -> RED.
    func testTheSurfaceNeverBecomesKey() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        for _ in 0..<2 { r.card.toggle() }
        XCTAssertFalse(r.panel.canBecomeKey)
        XCTAssertFalse(r.panel.canBecomeMain)
        XCTAssertFalse(r.panel.isKeyWindow)
        XCTAssertTrue(r.panel.styleMask.contains(.nonactivatingPanel))
    }

    /// Every control of the row and the toolbar acts on the first click.
    /// Mutation: `PlateRowView.acceptsFirstMouse` -> false, or an `NSButton` subclass refusing it -> RED.
    func testEveryRowAndToolbarControlActsOnTheFirstClick() throws {
        let r = rig()
        r.plate.showRecording(auto: true, elapsed: 0)
        r.card.toggle()
        XCTAssertTrue(r.plate.view.acceptsFirstMouse(for: nil), "the row container takes the first click")
        XCTAssertTrue(r.panel.card.acceptsFirstMouse(for: nil))
        let row = [r.plate.toggleButton, r.plate.shrinkButton].compactMap { $0 }
        XCTAssertEqual(row.count, 2)
        let toolbar = [r.panel.card.hintsToggle, r.panel.card.smaller, r.panel.card.larger, r.panel.card.openLive] as [NSButton]
        for b in row + toolbar + r.plate.view.allButtons {
            XCTAssertTrue(b.acceptsFirstMouse(for: nil), b.toolTip ?? b.title)
            XCTAssertFalse(b.mouseDownCanMoveWindow, "a drag from a button does not move the surface")
            XCTAssertNotNil(b.target)
        }
        XCTAssertTrue(r.panel.card.modeControl.acceptsFirstMouse(for: nil))
    }

    /// Reduce Motion: the frame is set at once, and the seam is told.
    /// Mutation: `CueCard.update`, pass `false` to `animateFrame` -> RED.
    func testReduceMotionSetsTheFrameAtOnce() {
        let r = rig()
        r.spy.reduceMotion = true
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        let last = try? XCTUnwrap(r.spy.animated.last)
        XCTAssertEqual(last?.reduceMotion, true)
        let end = try? XCTUnwrap(last?.frame)
        XCTAssertEqual(end?.size, r.panel.frame.size, "the end frame is the frame")
        XCTAssertEqual(end?.maxY ?? 0, r.panel.frame.maxY, accuracy: 1)
        r.spy.reduceMotion = false
        r.card.toggle()
        XCTAssertEqual(r.spy.animated.last?.reduceMotion, false)
    }

    /// A folded surface is not resizable: its content size is pinned to its frame; the card is resizable.
    /// Mutation: `CueCard.finishPlacing`, skip the pin for the plate -> RED.
    func testAFoldedSurfaceIsNotResizable() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        XCTAssertEqual(r.panel.contentMinSize, r.panel.frame.size)
        XCTAssertEqual(r.panel.contentMaxSize, r.panel.frame.size)
        PlateCardRig.fire(r.plate.shrinkButton!)
        XCTAssertEqual(r.panel.contentMinSize, r.panel.frame.size, "mini too")
        XCTAssertEqual(r.panel.contentMaxSize, r.panel.frame.size)
        r.card.toggle()
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertLessThan(r.panel.contentMinSize.width, r.panel.contentMaxSize.width)
        XCTAssertTrue(r.panel.styleMask.contains(.resizable), "the mask never flips")
    }

    // MARK: memory

    private let second = BadgePlacement.Screen(id: 2, minX: 1512, maxX: 3024, maxY: 945, minY: 0, key: "second-display")

    /// A drag in the plate saves the anchor; a resize in the card saves [w, h]; neither under another display's key.
    /// Mutation: `CueCard.userMoved`, file under `PlateCardRig.key` always / drop the size save -> RED.
    func testDragAndResizeAreFiledPerDisplay() {
        let r = rig(screens: { [PlateCardRig.display, self.second] })
        r.plate.showRecording(auto: false, elapsed: 0)
        let size = r.panel.frame.size
        // A drag of the plate to the second display.
        r.panel.setFrame(NSRect(x: 1700, y: 945 - 20 - size.height, width: size.width, height: size.height), display: false)
        XCTAssertEqual(BadgePositions.load(r.defaults)["second-display"], BadgePlacement.Saved(dx: 188, topInset: 20))
        XCTAssertNil(BadgePositions.load(r.defaults)[PlateCardRig.key], "the first display is not touched")
        XCTAssertTrue(CueCardSizes.load(r.defaults).isEmpty, "a plate drag saves no card size")
        // A resize of the card there.
        r.card.toggle()
        let card = r.panel.frame
        // Never narrower than the row (about 480 pt with the consent button hidden or not).
        r.panel.setFrame(NSRect(x: card.minX, y: card.maxY - 330, width: 520, height: 330), display: false)
        XCTAssertEqual(CueCardSizes.size(for: "second-display", r.defaults), NSSize(width: 520, height: 330))
        XCTAssertNil(CueCardSizes.size(for: PlateCardRig.key, r.defaults))
        // Folded and unfolded again, it comes back at that size.
        r.card.toggle()
        r.card.toggle()
        XCTAssertEqual(r.panel.frame.size, NSSize(width: 520, height: 330))
    }

    /// An edge resize never takes the card below the row's width: the live minimum is the expansion's floor, and what is
    /// saved never goes below it.
    /// Mutation: `CueCard.finishPlacing`, `contentMinSize` from `CueCardPlacement.minSize` -> RED; `CueCard.userMoved`, save the raw width -> RED.
    func testAnEdgeResizeNeverGoesBelowTheRowsWidth() {
        let r = rig()
        r.plate.showRecording(auto: true, elapsed: 0)
        r.card.toggle()
        let floor = SurfaceGeometry.widthFloor(rowWidth: r.plate.rowSize.width, visible: CueCard.rect(PlateCardRig.display))
        XCTAssertGreaterThan(floor, CueCardPlacement.minSize.width, "the consent row is wider than the card's own minimum")
        XCTAssertEqual(r.panel.contentMinSize.width, floor, "the live minimum is the row's floor")
        let card = r.panel.frame
        r.panel.setFrame(NSRect(x: card.minX, y: card.maxY - 300, width: 300, height: 300), display: false)
        XCTAssertGreaterThanOrEqual(CueCardSizes.size(for: PlateCardRig.key, r.defaults)?.width ?? 0, floor, "the saved width keeps the floor")
    }

    /// A display that goes away re-places the surface on one that remains; the card is held to that display.
    /// Mutation: `CueCard.makePanel`, drop the `didChangeScreenParametersNotification` observer -> RED.
    func testADisplayChangeReplacesTheSurface() {
        var screens = [PlateCardRig.display, second]
        let r = rig(screens: { screens })
        r.plate.showRecording(auto: false, elapsed: 0)
        let size = r.panel.frame.size
        r.panel.setFrame(NSRect(x: 1700, y: 945 - 20 - size.height, width: size.width, height: size.height), display: false)
        screens = [PlateCardRig.display]
        NotificationCenter.default.post(name: NSApplication.didChangeScreenParametersNotification, object: nil)
        XCTAssertTrue(Self.rect(PlateCardRig.display).contains(r.panel.frame), "back inside the display that is left")
    }

    private static func rect(_ s: BadgePlacement.Screen) -> NSRect { CueCard.rect(s) }

    // MARK: the row's own changes

    /// #251: when the row's width changes on its own (the consent button hides), the plate keeps its left edge.
    /// Mutation: `CueCard.update`, ignore `keepingPlace` (`keep = false`) -> RED.
    func testThePlateKeepsItsLeftEdgeWhenTheConsentButtonHides() {
        let r = rig()
        r.plate.showRecording(auto: true, elapsed: 0)
        let before = r.panel.frame
        XCTAssertFalse(r.plate.view.button(titled: L10nKey.badgeCopyConsent.text)!.isHidden)
        r.plate.update(elapsed: 3600, me: 0, them: 0)
        let after = r.panel.frame
        XCTAssertLessThan(after.width, before.width, "the row got narrower")
        XCTAssertEqual(after.minX, before.minX, "the left edge stays, the buttons stay under the pointer")
        XCTAssertEqual(after.maxY, before.maxY)
    }

    /// The Codex finding of S1a at the panel: a row that narrows during an expansion never shrinks the open card.
    /// Mutation: `CueCard.update`, pass `nil` instead of the panel's width as `currentWidth` -> RED.
    func testARowThatNarrowsNeverShrinksTheOpenCard() {
        let r = rig()
        CueCardSizes.save(NSSize(width: 300, height: 260), for: PlateCardRig.key, r.defaults)
        r.plate.showRecording(auto: true, elapsed: 0)
        r.card.toggle()
        let opened = r.panel.frame.width
        XCTAssertGreaterThan(opened, 300, "the wide row made the card wider than its stored size")
        r.plate.update(elapsed: 3600, me: 0, them: 0)
        XCTAssertEqual(r.panel.frame.width, opened, "470 stays 470")
        // An explicit resize is the new baseline; a fold and a fresh expansion return to it.
        let card = r.panel.frame
        r.panel.setFrame(NSRect(x: card.minX, y: card.maxY - 260, width: 540, height: 260), display: false)
        r.card.toggle()
        r.card.toggle()
        XCTAssertEqual(r.panel.frame.width, 540, "a fresh expansion starts from the stored size")
    }

    /// A completion of an animation that was replaced or dismissed never sets the limits of a later placement.
    /// Mutation: `CueCard.finishPlacing`, drop the `generation == placementGeneration` guard -> RED (all three);
    /// `CueCard.surfaceEnded`, drop the generation bump -> RED (the dismissed half).
    func testAStaleAnimationCompletionNeverTouchesALaterPlacement() {
        // Dismissed in the middle of a fold, reopened, then the old completion arrives.
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        r.spy.holdCompletions = true
        r.card.toggle()
        XCTAssertEqual(r.spy.held.count, 1, "the fold is still running")
        r.plate.hide()
        XCTAssertEqual(r.card.presentation, .hidden)
        r.card.toggle()
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertLessThan(r.panel.contentMinSize.width, r.panel.contentMaxSize.width, "the reopened card is resizable")
        r.spy.held[0]()
        XCTAssertLessThan(r.panel.contentMinSize.width, r.panel.contentMaxSize.width, "the old fold's completion changed nothing")
        XCTAssertGreaterThan(r.panel.contentMaxSize.height, r.panel.frame.height - 1)

        // Dismissed in the middle and nothing placed since: the old completion leaves the dismissed panel alone.
        let d = rig()
        d.plate.showRecording(auto: false, elapsed: 0)
        d.card.toggle()
        d.spy.holdCompletions = true
        d.card.toggle()
        d.plate.hide()
        XCTAssertEqual(d.card.presentation, .hidden)
        let lifted0 = d.panel.contentMinSize
        d.spy.held[0]()
        XCTAssertEqual(d.panel.contentMinSize, lifted0, "a dismissed surface is not pinned by a completion that outlived it")

        // Replaced in the middle: fold then unfold again; the fold's completion must not unlock the surface early.
        let s = rig()
        s.plate.showRecording(auto: false, elapsed: 0)
        s.spy.holdCompletions = true
        s.card.toggle()
        s.card.toggle()
        s.card.toggle()
        XCTAssertEqual(s.spy.held.count, 3)
        let lifted = s.panel.contentMinSize
        s.spy.held[0]()
        s.spy.held[1]()
        XCTAssertEqual(s.panel.contentMinSize, lifted, "only the newest placement's completion sets the limits")
        s.spy.held[2]()
        XCTAssertLessThan(s.panel.contentMinSize.width, s.panel.contentMaxSize.width)
    }

    /// Folding and unfolding the same content keeps the reading place; a fresh open starts at the top.
    /// Mutation: `CueCard.update`, scroll to the start when `previous != .card` -> RED.
    func testFoldAndUnfoldKeepTheScrollPositionAFreshOpenResetsIt() {
        let r = rig()
        CueCardStore.setText(String(repeating: "A long line of the notes the speaker reads from.\n", count: 120), r.defaults)
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        let clip = r.panel.card.scroll.contentView
        r.panel.card.layoutSubtreeIfNeeded()
        clip.scroll(to: NSPoint(x: 0, y: 100))
        XCTAssertEqual(clip.bounds.origin.y, 100, accuracy: 0.5, "the notes are long enough to scroll")
        r.card.toggle()
        r.card.toggle()
        XCTAssertEqual(clip.bounds.origin.y, 100, accuracy: 0.5, "the same content keeps its place across fold and unfold")
        // No recording: a card that was closed and opened again is a fresh open.
        let f = rig()
        CueCardStore.setText(String(repeating: "A long line of the notes the speaker reads from.\n", count: 120), f.defaults)
        f.card.toggle()
        let fclip = f.panel.card.scroll.contentView
        f.panel.card.layoutSubtreeIfNeeded()
        fclip.scroll(to: NSPoint(x: 0, y: 100))
        f.card.hide()
        f.card.toggle()
        XCTAssertEqual(fclip.bounds.origin.y, 0, accuracy: 0.5, "a fresh open starts at the top")
    }

    /// The surface ending (the recording stops while the plate is folded) is what makes the next card open at the top, even
    /// when a plate comes first.
    /// Mutation: `CueCard.update`, scroll to the start when `previous == .hidden` instead of the `scrollPending` flag -> RED;
    /// `CueCard.surfaceEnded`, drop `scrollPending = true` -> RED.
    func testAfterTheSurfaceEndsTheNextCardOpensAtTheTop() {
        let r = rig()
        CueCardStore.setText(String(repeating: "A long line of the notes the speaker reads from.\n", count: 120), r.defaults)
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        let clip = r.panel.card.scroll.contentView
        r.panel.card.layoutSubtreeIfNeeded()
        clip.scroll(to: NSPoint(x: 0, y: 100))
        r.card.toggle()
        r.plate.hide()
        XCTAssertEqual(r.card.presentation, .hidden)
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertEqual(clip.bounds.origin.y, 0, accuracy: 0.5, "a new recording's card starts at the top")
    }

    /// The width cap is one value: whatever the display, the expansion is never narrower than the live minimum and neither
    /// goes past the display.
    /// Mutation: `SurfaceGeometry.widthCap`, return `CueCardPlacement.maxWidth` -> RED (a narrow display).
    func testTheExpansionAndTheLiveMinimumShareOneWidthCap() {
        for displayWidth: CGFloat in [200, 300, 480, 1512] {
            let visible = NSRect(x: 0, y: 0, width: displayWidth, height: 800)
            for row: CGFloat in [150, 509, 700] {
                let floor = SurfaceGeometry.widthFloor(rowWidth: row, visible: visible)
                let width = SurfaceGeometry.expandedWidth(stored: nil, rowWidth: row, visible: visible)
                XCTAssertGreaterThanOrEqual(width, floor, "display \(displayWidth) row \(row)")
                XCTAssertLessThanOrEqual(floor, displayWidth)
                XCTAssertLessThanOrEqual(width, displayWidth)
            }
        }
    }

    /// Folding and unfolding by key or menu never writes the user's saved place or size.
    /// Mutation: `CueCard.userMoved`, drop the `!isPlacing` guard -> RED.
    func testProgrammaticFoldAndUnfoldNeverWriteSavedGeometry() {
        let r = rig()
        r.plate.showRecording(auto: true, elapsed: 0)
        r.card.toggle()
        r.card.toggle()
        PlateCardRig.fire(r.plate.shrinkButton!)
        r.plate.concealButton.map(PlateCardRig.fire)
        r.card.toggle()
        r.card.toggle()
        r.card.toggle()
        XCTAssertTrue(BadgePositions.load(r.defaults).isEmpty, "no anchor was saved")
        XCTAssertTrue(CueCardSizes.load(r.defaults).isEmpty, "no card size was saved")
    }

    /// A question over an open card keeps the card; when answered, the card's own row comes back.
    /// Mutation: `PlateSurface.presentation`, a question returns `.plate` for an open card -> RED.
    func testAQuestionOverAnOpenCardKeepsTheBody() {
        let r = rig()
        r.card.toggle()
        XCTAssertNotNil(r.plate.closeButton)
        r.plate.showPrompt(source: "zoom")
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertNil(r.plate.closeButton, "the question replaces the card row")
        XCTAssertNotNil(r.plate.view.button(titled: L10nKey.badgeRecord.text))
        r.plate.hide()
        XCTAssertEqual(r.card.presentation, .card)
        XCTAssertNotNil(r.plate.closeButton)
    }

    /// The toolbar's window button opens OxSay on the recording's page.
    /// Mutation: `CueCard.makePanel`, drop `card.onOpenLive` -> RED.
    func testTheLiveButtonOpensTheRecordingsPage() {
        let r = rig()
        var routed: MainRoute?
        r.plate.onOpenLive = { routed = PlateClick.route(recordingID: "m1") }
        r.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        PlateCardRig.fire(r.panel.card.openLive)
        XCTAssertEqual(routed, MainRoute(section: .meetings, meetingID: "m1"))
    }

    /// The menu's check mark is the card presentation, not "the panel is up".
    /// Mutation: `CueCard.isShown` -> `presentation != .hidden` -> RED.
    func testTheMenuCheckMarkFollowsTheCardPresentation() {
        let r = rig()
        r.plate.showRecording(auto: false, elapsed: 0)
        XCTAssertFalse(r.card.isShown, "the plate alone is not the card")
        r.card.toggle()
        XCTAssertTrue(r.card.isShown)
    }

    /// The row survives the card's own row text: the toolbar's mode names the row of a card with no recording.
    func testTheCardRowNamesTheMode() {
        let r = rig()
        r.card.toggle()
        XCTAssertEqual(r.plate.cardTitle, L10nKey.cueCardModeNotes.text)
    }
}
