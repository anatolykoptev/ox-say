import AppKit
import XCTest
@testable import DictationCore

/// The live hints inside the cue card (S1 Task 4b): the strip under the header (newest three hints and the quiet line,
/// in both modes), the header's switch, and the card as the consumer that opens and ends the hints session. The daemon
/// is a fake that follows the S1 contract; the card is handed recorders instead of `orderFrontRegardless`, so nothing is
/// put on a screen. Each test names the mutation that must make it RED.
@MainActor
final class CueCardHintsTests: XCTestCase {
    // MARK: fakes

    @MainActor private final class Daemon {
        var items: [LiveHint] = []
        var status: LiveHintsState.Status = .idle
        var reason: String?
        private(set) var reads: [(id: String, after: Int, hintsAfter: Int?)] = []
        private(set) var puts: [(id: String, notes: String, language: String, demand: String)] = []
        private(set) var deletes: [String] = []

        func read(_ id: String, _ after: Int, _ hintsAfter: Int?) async throws -> LiveAnswer {
            reads.append((id, after, hintsAfter))
            var hints: LiveHintsAnswer?
            if let h = hintsAfter {
                let page = items.filter { $0.seq > h }
                hints = LiveHintsAnswer(session: "h-1", items: page, next: page.last?.seq ?? h,
                                        state: LiveHintsState(status: status, reason: reason))
            }
            return LiveAnswer(captions: [], next: after, state: LiveCaptionState(recording: true), hints: hints)
        }

        func put(_ id: String, _ notes: String, _ language: String, _ demand: String) async throws -> String {
            puts.append((id, notes, language, demand))
            return "h-1"
        }

        func delete(_ id: String) async throws { deletes.append(id) }
    }

    /// Parks every sleep until the test lets it go.
    private final class Ticker {
        private var waiters: [CheckedContinuation<Void, Never>] = []
        func sleep(_ seconds: TimeInterval) async { await withCheckedContinuation { waiters.append($0) } }
        func release() {
            let all = waiters
            waiters = []
            all.forEach { $0.resume() }
        }
    }

    @MainActor private final class RecordingBox { var id: String? = "m1" }

    @MainActor private final class Rig {
        let daemon = Daemon()
        let poll = Ticker()
        let notesPause = Ticker()
        let defaults = UserDefaults(suiteName: "cuecard-hints-\(UUID().uuidString)")!
        let source: LiveCaptionsSource
        let hints: LiveHints
        let box = RecordingBox()
        var recording: String? {
            get { box.id }
            set { box.id = newValue }
        }
        private(set) var card: CueCard!

        init(hintsOn: Bool) {
            let daemon = daemon
            let box = box
            let poll = poll
            let notesPause = notesPause
            source = LiveCaptionsSource(read: { try await daemon.read($0, $1, $2) }, pause: { await poll.sleep($0) })
            hints = LiveHints(defaults: defaults, source: source, put: { try await daemon.put($0, $1, $2, $3) },
                              delete: { try await daemon.delete($0) }, notes: { [defaults] in CueCardStore.text(defaults) },
                              language: { "en" }, recordingID: { [box] in box.id },
                              pause: { await notesPause.sleep($0) })
            if hintsOn { hints.setOn(true) }
            card = CueCard(defaults: defaults, present: { _ in }, dismiss: { _ in }, displayKey: { _ in "test-display" },
                           captions: source, recordingID: { [box] in box.id }, hints: hints)
        }

        var strip: String { card.panel?.card.hintsStrip.string ?? "" }
        var stripHidden: Bool { card.panel?.card.hintsScroll.isHidden ?? true }

        func stop() {
            hints.setOn(false)
            card.hide()
            source.setCard(nil)
            poll.release()
        }
    }

    private func until(_ what: String, timeout: TimeInterval = 5, _ condition: () -> Bool) async {
        let end = Date().addingTimeInterval(timeout)
        while !condition() {
            if Date() > end { return XCTFail("timed out waiting for \(what)") }
            try? await Task.sleep(nanoseconds: 2_000_000)
        }
    }

    private func settle() async { for _ in 0..<30 { await Task.yield() } }

    private func note(_ seq: Int, _ text: String, label: String? = nil) -> LiveHint {
        LiveHint(seq: seq, kind: .note, text: text, src: .notes, labelText: label)
    }

    // MARK: wire

    /// The redesigned hint wire shape: kinds `missing` and `general`, and `id`, `label`, `label_text`.
    /// Mutation: LiveHintsAnswer.decode, drop `label_text` / `missing` / `general` from the decode -> RED.
    func testTheRedesignedWireShapeDecodes() throws {
        let body = """
        {"id":"m1","segments":[],"next":0,"state":{"recording":true},"hints":{"session":"h-1","next":3,"items":[
          {"seq":1,"kind":"answer","text":"Net 30","src":"notes","id":"N3","label":"from_notes","label_text":"from notes","at":4,"t":9.5},
          {"seq":2,"kind":"missing","text":"What is your rate?","src":"transcript","id":"T7","label":"not_in_notes","label_text":"not in your notes"},
          {"seq":3,"kind":"general","text":"Kubernetes schedules containers","src":"general"}]}}
        """
        let a = try XCTUnwrap(LiveAnswer.decode(Data(body.utf8)))
        let items = try XCTUnwrap(a.hints).items
        XCTAssertEqual(items.map(\.kind), [.answer, .missing, .general])
        XCTAssertEqual(items[0].labelText, "from notes")
        XCTAssertEqual(items[0].unit, "N3")
        XCTAssertEqual(items[1].labelText, "not in your notes")
        XCTAssertNil(items[2].labelText)
        XCTAssertEqual(items[2].src, .general)
    }

    // MARK: strip

    /// Five hints in the feed: the strip shows the newest three, newest first; the older two are not on it.
    /// Mutation: LiveHints.shown, `suffix(Self.shownMax)` -> `suffix(5)`, or CueCard.refresh, drop `setHints` -> RED.
    func testTheStripShowsTheNewestThreeAndTheQuietLine() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = (1...5).map { note($0, "hint number \($0)") }
        r.card.show()
        await until("hints in the feed") { r.source.feeds["m1"]?.hints.count == 5 }
        XCTAssertFalse(r.stripHidden)
        let strip = r.strip
        XCTAssertTrue(strip.contains("hint number 5") && strip.contains("hint number 4") && strip.contains("hint number 3"), strip)
        XCTAssertFalse(strip.contains("hint number 2") || strip.contains("hint number 1"), strip)
        let five = strip.range(of: "hint number 5")!.lowerBound
        let three = strip.range(of: "hint number 3")!.lowerBound
        XCTAssertLessThan(five, three, "newest first")
        XCTAssertFalse(strip.contains(L10nKey.hintsHeld.text), "no quiet line while the worker is fine")

        // The worker is held: the quiet line joins the strip.
        r.daemon.status = .held
        r.poll.release()
        await until("quiet line") { r.strip.contains(L10nKey.hintsHeld.text) }
        XCTAssertTrue(r.strip.contains("hint number 5"), "the hints stay under the quiet line")
        r.stop()
    }

    /// Nothing to say: the strip is hidden and takes no room.
    /// Mutation: CueCardView.setHints, never hide the strip -> RED.
    func testTheStripIsHiddenWhenThereIsNothingToSay() async {
        let r = Rig(hintsOn: true)
        r.card.show()
        await until("poll") { !r.daemon.reads.isEmpty }
        XCTAssertTrue(r.stripHidden)
        r.stop()
    }

    /// The strip lives in Transcript mode too, not only in Notes.
    /// Mutation: CueCard.captionsChanged, restore the `currentMode == .transcript` guard -> RED (Notes mode).
    /// A narrow, short card with long hints: the strip never takes the body's minimum height; the rest scrolls inside.
    /// Mutation: CueCardView.layout, set the strip's height to its content -> RED.
    func testALongStripLeavesTheBodyItsMinimumHeight() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = (1...3).map { note($0, String(repeating: "a very long hint that wraps over many lines ", count: 8)) }
        r.card.show()
        await until("hints") { r.source.feeds["m1"]?.hints.count == 3 }
        let card = r.card.panel!.card
        // In the panel, as in the app: the window pins the card's size (a bare view would let its constraints grow it).
        r.card.panel!.setContentSize(NSSize(width: 280, height: 160))
        card.layoutSubtreeIfNeeded()
        XCTAssertFalse(card.hintsScroll.isHidden)
        XCTAssertLessThanOrEqual(card.hintsScroll.frame.height, 160 - CueCardPlacement.headerHeight - CueCardPlacement.minBodyHeight - CueCardPlacement.stripGap)
        XCTAssertGreaterThanOrEqual(card.scroll.frame.height, CueCardPlacement.minBodyHeight)
        // The preview footer sits under the body: its height, inset and gap come out of the strip too, never the body.
        card.setFooter(["The call is still being processed.", "Preview text, the final one replaces it."])
        r.card.panel!.setContentSize(NSSize(width: 280, height: CueCardPlacement.minSize.height + 60))
        card.layoutSubtreeIfNeeded()
        XCTAssertGreaterThanOrEqual(card.scroll.frame.height, CueCardPlacement.minBodyHeight, "the footer must not eat the body")
        r.stop()
    }

    func testTheHintsHeightIsBoundedByTheCardAndTheFooter() {
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 30, card: 260), 30)
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 260), 260 - 28 - 2 - 60)
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 260, footer: 40), 260 - 28 - 2 - 60 - 40)
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 50), 0)
    }

    /// A folded card hides the strip, so it stops asking for hints; unfolding asks again.
    /// Mutation: CueCard.syncFollow, `wants: isShown` (without `!isCollapsed`) -> RED.
    func testAFoldedCardAsksForNoHints() async {
        let r = Rig(hintsOn: true)
        r.card.show()
        await until("put") { r.daemon.puts.count == 1 }
        r.card.setCollapsed(true)
        await until("delete") { r.daemon.deletes == ["m1"] }
        r.card.setCollapsed(false)
        await until("put again") { r.daemon.puts.count == 2 }
        r.stop()
    }

    func testTheStripShowsInBothModes() async {
        for mode in CueCardMode.allCases {
            let r = Rig(hintsOn: true)
            CueCardStore.setMode(mode, r.defaults)
            r.daemon.items = [note(1, "price 40")]
            r.card.show()
            await until("the hint in \(mode)") { r.strip.contains("price 40") }
            r.stop()
        }
    }

    /// `label_text` is what the strip puts in front of the text.
    /// Mutation: LiveHintsStrip.lines, drop the label -> RED.
    func testLabelTextIsRenderedBeforeTheText() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = [LiveHint(seq: 1, kind: .missing, text: "What is your rate?", src: .transcript, labelText: "not in your notes"),
                          note(2, "Net 30", label: "from notes")]
        r.card.show()
        await until("hints") { r.source.feeds["m1"]?.hints.count == 2 }
        let strip = r.strip
        let label = strip.range(of: "from notes")
        let text = strip.range(of: "Net 30")
        XCTAssertNotNil(label)
        XCTAssertNotNil(text)
        XCTAssertLessThan(label!.lowerBound, text!.lowerBound)
        XCTAssertTrue(strip.contains("not in your notes"), strip)
        XCTAssertTrue(strip.contains("What is your rate?"), strip)
        r.stop()
    }

    /// `general` is the model's own knowledge: its line carries the unverified mark, a grounded one does not.
    /// Mutation: LiveHintsStrip.lines, `unverified: false` for every line -> RED.
    func testGeneralShowsTheUnverifiedMark() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = [note(1, "Net 30", label: "from notes"),
                          LiveHint(seq: 2, kind: .general, text: "Kubernetes schedules containers", src: .general)]
        r.card.show()
        await until("hints") { r.source.feeds["m1"]?.hints.count == 2 }
        let lines = LiveHintsStrip.lines(r.hints.shown())
        XCTAssertEqual(lines.map(\.unverified), [true, false], "newest first: general, then the grounded note")
        XCTAssertTrue(r.strip.contains(L10nKey.hintsUnverified.text), r.strip)
        XCTAssertEqual(r.strip.components(separatedBy: L10nKey.hintsUnverified.text).count - 1, 1, "only the general line is marked")
        r.stop()
    }

    /// One glyph per kind and source (cue-card design: system symbols only).
    /// Mutation: LiveHintsStrip.symbol, return one glyph for all -> RED.
    func testEachLineHasItsGlyph() {
        func symbol(_ kind: LiveHintKind, _ src: LiveHintSource?) -> String {
            LiveHintsStrip.symbol(for: LiveHint(seq: 1, kind: kind, text: "x", src: src))
        }
        XCTAssertEqual(symbol(.answer, .notes), "text.quote")
        XCTAssertEqual(symbol(.answer, .transcript), "captions.bubble")
        XCTAssertEqual(symbol(.missing, .transcript), "captions.bubble")
        XCTAssertEqual(symbol(.general, .general), "questionmark.circle")
        XCTAssertEqual(symbol(.ask, nil), "arrow.turn.down.right")
    }

    // MARK: switch and demand

    /// Hints off (the default): no session, no `hints_after` on any poll, no strip — in Notes and in Transcript mode.
    /// Mutation: LiveHints.isOn, default `true` -> RED; or CueCard.syncFollow, ask for hints regardless of `isOn` -> RED.
    func testHintsOffMeansNoDemandNoPutNoHintsAfter() async {
        let r = Rig(hintsOn: false)
        XCTAssertFalse(r.hints.isOn, "off until the user turns it on")
        r.card.show()
        await settle()
        XCTAssertEqual(r.daemon.puts.count, 0)
        XCTAssertEqual(r.daemon.reads.count, 0, "Notes mode with hints off reads nothing")
        r.card.setMode(.transcript)
        await until("transcript poll") { !r.daemon.reads.isEmpty }
        XCTAssertTrue(r.daemon.reads.allSatisfy { $0.hintsAfter == nil }, "no poll carries hints_after while hints are off")
        XCTAssertEqual(r.daemon.puts.count, 0)
        XCTAssertTrue(r.stripHidden)
        r.stop()
    }

    /// Showing the card is what makes it a consumer: the session opens, and hiding the card ends it.
    /// Mutation: CueCard.syncFollow, delete `hints?.setConsumer(.card, wants: isShown)` -> RED (no PUT).
    func testShowingTheCardOpensTheSessionAndHidingItEndsIt() async {
        let r = Rig(hintsOn: true)
        await settle()
        XCTAssertEqual(r.daemon.puts.count, 0, "a card that is not up asks for nothing")
        r.card.show()
        await until("put") { r.daemon.puts.count == 1 }
        await until("hints poll") { r.daemon.reads.first?.hintsAfter == 0 }
        r.card.hide()
        await until("delete") { r.daemon.deletes == ["m1"] }
        r.stop()
    }

    /// The header's lightbulb flips the same preference Settings shows.
    /// Mutation: CueCard.makePanel, delete `card.onHints = ...` -> RED.
    func testTheHeaderSwitchTurnsHintsOnAndOff() async {
        let r = Rig(hintsOn: false)
        r.card.show()
        let button = r.card.panel!.card.hintsToggle!
        button.performClick(nil)
        XCTAssertTrue(r.hints.isOn)
        await until("put") { r.daemon.puts.count == 1 }
        button.performClick(nil)
        XCTAssertFalse(r.hints.isOn)
        await until("delete") { r.daemon.deletes == ["m1"] }
        r.stop()
    }

    /// An edit of the notes while the card is up is sent once, after the typing pauses.
    /// Mutation: CueCard.refresh, delete the `hints?.notesChanged()` call -> RED.
    func testAnEditedNoteReachesTheDaemon() async {
        let r = Rig(hintsOn: true)
        CueCardStore.setText("price 40", r.defaults)
        r.card.show()
        await until("first put") { r.daemon.puts.count == 1 }
        CueCardStore.setText("price 50", r.defaults)
        r.card.refresh()
        r.card.refresh()
        await settle()
        r.notesPause.release()
        await until("second put") { r.daemon.puts.count == 2 }
        XCTAssertEqual(r.daemon.puts.last?.notes, "price 50")
        await settle()
        XCTAssertEqual(r.daemon.puts.count, 2, "an unchanged card refresh sends nothing more")
        r.stop()
    }
}
