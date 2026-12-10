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
        /// The daemon's hint session; a new one numbers its hints from 1 again and serves its items from the start.
        var session = "h-1"
        /// The daemon does not answer: every read throws.
        var failing = false
        private var served = "h-1"
        private(set) var reads: [(id: String, after: Int, hintsAfter: Int?)] = []
        private(set) var puts: [(id: String, notes: String, language: String, demand: String)] = []
        private(set) var deletes: [String] = []

        func read(_ id: String, _ after: Int, _ hintsAfter: Int?) async throws -> LiveAnswer {
            reads.append((id, after, hintsAfter))
            if failing { throw URLError(.cannotConnectToHost) }
            var hints: LiveHintsAnswer?
            if let h = hintsAfter {
                let from = session == served ? h : 0
                served = session
                let page = items.filter { $0.seq > from }
                hints = LiveHintsAnswer(session: session, items: page, next: page.last?.seq ?? from,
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
        let spy = PlateCardRig.Spy()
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
            hints.setOn(hintsOn)
            card = PlateCardRig.card(defaults: defaults, spy: spy, captions: source, recordingID: { [box] in box.id }, hints: hints)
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

    /// Hints off: the strip is hidden and takes no room (the button's off state is the signal).
    /// Mutation: CueCardView.setHints, never hide the strip -> RED.
    func testTheStripIsHiddenWhenHintsAreOff() async {
        let r = Rig(hintsOn: false)
        r.card.show()
        await settle()
        XCTAssertTrue(r.stripHidden)
        r.stop()
    }

    /// Hints on, a recording, nothing has arrived: the strip says it is listening, before and after the first poll.
    /// Mutation: `LiveHints.confirmation`, never return `.hintsListening` -> RED; return it without a reply -> RED.
    func testListeningLineWhileActiveWithNoHints() async {
        let r = Rig(hintsOn: true)
        r.card.show()
        XCTAssertTrue(r.strip.contains(L10nKey.hintsPending.text), "before the daemon has answered: \(r.strip)")
        XCTAssertFalse(r.strip.contains(L10nKey.hintsListening.text))
        await until("poll") { !r.daemon.reads.isEmpty }
        await until("confirmed") { r.strip.contains(L10nKey.hintsListening.text) }
        XCTAssertFalse(r.stripHidden)
        r.daemon.items = [note(1, "price is 40")]
        r.poll.release()
        await until("a hint") { r.strip.contains("price is 40") }
        XCTAssertFalse(r.strip.contains(L10nKey.hintsListening.text), "a hint replaces the line")
        r.stop()
    }

    /// The daemon stops answering: the strip stops claiming it listens, before the first good reply and after an idle one.
    /// Mutation: `LiveHints.confirmation`, drop the `failures == 0` guard -> RED (both halves).
    func testListeningIsNotClaimedWhileTheDaemonDoesNotAnswer() async {
        // Before the first good poll.
        let a = Rig(hintsOn: true)
        a.daemon.failing = true
        a.card.show()
        await until("a failed poll") { (a.source.feeds["m1"]?.failures ?? 0) > 0 }
        XCTAssertFalse(a.strip.contains(L10nKey.hintsListening.text), a.strip)
        XCTAssertFalse(a.strip.contains(L10nKey.hintsPending.text), "no line at all while the daemon does not answer")
        a.stop()
        // After an idle reply: the connection is lost; then it comes back.
        let r = Rig(hintsOn: true)
        r.card.show()
        await until("confirmed") { r.strip.contains(L10nKey.hintsListening.text) }
        r.daemon.failing = true
        r.poll.release()
        await until("the line goes") { !r.strip.contains(L10nKey.hintsListening.text) }
        r.daemon.failing = false
        r.poll.release()
        await until("listening again") { r.strip.contains(L10nKey.hintsListening.text) }
        r.stop()
    }

    /// No recording behind the card: nothing is listening, so the strip says nothing.
    /// Mutation: `LiveHints.shown`, return the listening line without an active demand -> RED.
    func testNoListeningLineWithoutARecording() async {
        let r = Rig(hintsOn: true)
        r.recording = nil
        r.card.show()
        await settle()
        XCTAssertEqual(r.hints.shown(), .empty)
        XCTAssertTrue(r.stripHidden)
        r.stop()
    }

    /// The card's Settings buttons open the page at the part each is about.
    /// Mutation: `CueCardView.init`, add `stripSettings` before `hintsScroll` -> RED (the hit); `layout`, drop
    /// `settingsButton.isHidden = showStripButton` -> RED. Also: `CueCard.openEditor` anchor `.cueCard` -> `.hints` -> RED; the transcript button's `.captions` or the
    /// strip button's `.hints` changed -> RED.
    func testCardButtonsOpenSettingsAtTheirAnchor() async {
        let r = Rig(hintsOn: true)
        var anchors: [SettingsAnchor?] = []
        r.card.onOpenSettings = { anchors.append($0) }
        r.card.show()
        let view = r.card.panel!.card
        PlateCardRig.fire(view.settingsButton)
        XCTAssertEqual(anchors, [.captions], "the transcript's «captions are off» button")
        // A quiet line only the user can cure: the strip offers the way, under it.
        r.daemon.status = .off
        r.daemon.reason = "captions_off"
        r.poll.release()
        await until("the blocked line") { r.strip.contains(L10nKey.hintsNeedCaptions.text) }
        view.layoutSubtreeIfNeeded()
        XCTAssertFalse(view.stripSettings.isHidden, "the strip's Settings button")
        XCTAssertTrue(view.settingsButton.isHidden, "one Open Settings at a time: the strip's wins")
        // A real click reaches the button, not the strip's scroll view under it.
        let centre = view.convert(NSPoint(x: view.stripSettings.frame.midX, y: view.stripSettings.frame.midY), to: view.superview)
        XCTAssertTrue(view.superview?.hitTest(centre) === view.stripSettings, "the hit lands on \(String(describing: view.superview?.hitTest(centre)))")
        PlateCardRig.fire(view.stripSettings)
        XCTAssertEqual(anchors.last, .hints)
        // The listening line is not a blocked one: no button.
        r.daemon.status = .idle
        r.daemon.reason = nil
        r.poll.release()
        await until("the blocked line is gone") { !r.strip.contains(L10nKey.hintsNeedCaptions.text) }
        view.showTranscript(CueCardTranscript(kind: .off, meeting: nil, captions: [], notice: nil, ended: false),
                            size: 13, me: "Me", them: "Them", canShrink: true, canGrow: true)
        view.layoutSubtreeIfNeeded()
        XCTAssertTrue(view.stripSettings.isHidden)
        XCTAssertFalse(view.settingsButton.isHidden, "captions off and the strip has no action: the transcript's action shows")
        // The empty card hides and opens the cue card section.
        CueCardStore.setText("", r.defaults)
        r.card.refresh()
        PlateCardRig.fire(view.emptyButton)
        XCTAssertEqual(anchors.last, .cueCard)
        r.stop()
    }

    /// The captions Settings button is visible only when captions are off AND the strip has no action of its own.
    /// Mutation: `CueCardView.layout`, `settingsButton.isHidden = showStripButton` (the old rule) -> RED (idle/waiting);
    /// drop the `!showStripButton` term -> RED (off with a blocked strip).
    func testCaptionsSettingsButtonNeedsCaptionsOffAndAFreeStrip() async {
        let r = Rig(hintsOn: true)
        r.card.show()
        let view = r.card.panel!.card
        func show(_ kind: CueCardTranscript.Kind) {
            view.showTranscript(CueCardTranscript(kind: kind, meeting: nil, captions: [], notice: nil, ended: false),
                                size: 13, me: "Me", them: "Them", canShrink: true, canGrow: true)
            view.layoutSubtreeIfNeeded()
        }
        for kind in [CueCardTranscript.Kind.idle, .waiting] {
            show(kind)
            XCTAssertTrue(view.settingsButton.isHidden, "\(kind): captions are not off, so no captions button")
        }
        show(.off)
        XCTAssertFalse(view.settingsButton.isHidden, "captions off, strip free")
        r.daemon.status = .off
        r.daemon.reason = "captions_off"
        r.poll.release()
        await until("the blocked line") { r.strip.contains(L10nKey.hintsNeedCaptions.text) }
        show(.off)
        XCTAssertFalse(view.stripSettings.isHidden)
        XCTAssertTrue(view.settingsButton.isHidden, "captions off but the strip's action wins")
        r.stop()
    }

    /// The strip lives in Transcript mode too, not only in Notes.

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
        XCTAssertLessThanOrEqual(card.hintsScroll.frame.height, 160 - CueCardPlacement.chromeHeight - CueCardPlacement.minBodyHeight - CueCardPlacement.stripGap)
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
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 260), 260 - 64 - 2 - 60)
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 260, footer: 40), 260 - 64 - 2 - 60 - 40)
        XCTAssertEqual(CueCardPlacement.hintsHeight(content: 400, card: 50), 0)
    }

    /// A folded plate asks for hints only for its peek: during a recording, plain (not mini), with the switch on. The
    /// unfolded card asks as the strip's reader; mini and hidden ask for nothing.
    /// Mutation: `CueCard.syncFollow`, `.peek` wants `row == .recording` without `peeks` (mini asks too) -> RED; wants
    /// without `hints.isOn` -> RED; delete the `.peek` line -> RED (no PUT on the plate).
    func testAFoldedPlateAsksForHintsOnlyWithPeek() async {
        let r = Rig(hintsOn: true)
        r.card.plate.showRecording(auto: false, elapsed: 0)
        XCTAssertTrue(r.hints.isWanted(by: .peek))
        XCTAssertFalse(r.hints.isWanted(by: .card))
        await until("put") { r.daemon.puts.count == 1 }
        r.card.toggle()
        XCTAssertTrue(r.hints.isWanted(by: .card))
        XCTAssertFalse(r.hints.isWanted(by: .peek), "the card has the whole strip")
        await settle()
        XCTAssertEqual(r.daemon.deletes, [], "the session stays open across the unfold")
        r.card.toggle()
        XCTAssertTrue(r.hints.isWanted(by: .peek))
        await settle()
        XCTAssertEqual(r.daemon.deletes, [], "a fold hands the demand from the card to the peek without ending the session")
        XCTAssertEqual(r.daemon.puts.count, 1)
        PlateCardRig.fire(r.card.plate.shrinkButton!)
        XCTAssertFalse(r.hints.isWanted(by: .peek), "mini never peeks")
        XCTAssertFalse(r.hints.isWanted(by: .card))
        await settle()
        await until("delete") { r.daemon.deletes == ["m1"] }
        r.card.plate.onRestore?()
        XCTAssertTrue(r.hints.isWanted(by: .peek), "back from mini asks again")
        // The switch is the other half of the rule.
        r.hints.setOn(false)
        await until("peek stops asking") { !r.hints.isWanted(by: .peek) }
        r.hints.setOn(true)
        await until("peek asks again") { r.hints.isWanted(by: .peek) }
        r.stop()
        // Off from the start: the plate asks for nothing.
        let off = Rig(hintsOn: false)
        off.card.plate.showRecording(auto: false, elapsed: 0)
        await settle()
        XCTAssertFalse(off.hints.isWanted(by: .peek))
        XCTAssertEqual(off.daemon.puts.count, 0)
        off.stop()
    }

    /// A new hint shows as one line under the folded row for 12 s, the panel grows by that line keeping its top-left
    /// corner, a newer hint replaces it and restarts the 12 s, and the plate folds back when they are over.
    /// Mutation: `HintPeek.duration` 12 -> 120 -> RED; `CueCard.refreshPeek`, drop the `schedule` -> RED; drop the
    /// `peek` in `frame(for:)` -> RED (the panel does not grow).
    func testAPeekFoldsBackAfter12s() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = [note(1, "price is 40", label: "from notes")]
        r.card.plate.showRecording(auto: false, elapsed: 0)
        let plate = r.card.panel!.frame
        await until("the hint on the plate") { r.card.panel?.card.peek.isHidden == false }
        let peeking = r.card.panel!.frame
        XCTAssertEqual(peeking.height, plate.height + CueCardPlacement.peekHeight)
        XCTAssertEqual(peeking.maxY, plate.maxY, "the top-left corner stays")
        XCTAssertEqual(peeking.minX, plate.minX)
        XCTAssertEqual(peeking.width, plate.width)
        XCTAssertTrue(r.card.panel!.card.peek.stringValue.contains("price is 40"))
        XCTAssertEqual(r.spy.animated.last?.reduceMotion, false, "the growth goes through the animation seam")
        XCTAssertEqual(r.card.panel!.contentMinSize, peeking.size, "still not resizable")
        XCTAssertEqual(r.spy.liveTimers.count, 1)
        XCTAssertEqual((r.spy.liveTimers.last?.due ?? 0) - r.spy.clock, HintPeek.duration, accuracy: 0.01)
        // A newer hint 5 s later replaces the line and starts the 12 s again.
        r.spy.advance(5)
        r.daemon.items.append(note(2, "net 30", label: "from notes"))
        r.poll.release()
        await until("the newer hint") { r.card.panel?.card.peek.stringValue.contains("net 30") == true }
        XCTAssertEqual(r.spy.liveTimers.count, 1, "the newer hint replaced the deadline, it did not add one")
        XCTAssertEqual(r.card.panel!.frame, peeking, "same height: the line is replaced, not added")
        r.spy.advance(8)
        r.spy.fireTimers()
        XCTAssertFalse(r.card.panel!.card.peek.isHidden, "13 s after the first hint, 8 s after the second")
        r.spy.advance(4)
        r.spy.fireTimers()
        XCTAssertTrue(r.card.panel!.card.peek.isHidden)
        XCTAssertEqual(r.card.panel!.frame, plate, "the plate folds back to its row")
        r.stop()
    }

    /// The daemon's hint numbers belong to a session: a new session that starts again at 1 is a new hint.
    /// Mutation: `HintPeek.Key`, compare `seq` only -> RED.
    func testANewSessionWithTheSameNumberPeeksAgain() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = [note(1, "first session hint")]
        r.card.plate.showRecording(auto: false, elapsed: 0)
        await until("the hint") { r.card.panel?.card.peek.isHidden == false }
        r.spy.advance(HintPeek.duration)
        r.spy.fireTimers()
        XCTAssertTrue(r.card.panel!.card.peek.isHidden, "the first hint expired")
        r.daemon.session = "h-2"
        r.daemon.items = [note(1, "second session hint")]
        r.poll.release()
        await until("the second session's hint") { r.card.panel?.card.peek.stringValue.contains("second session hint") == true }
        r.stop()
    }

    /// One cancellable deadline: it is gone the moment the plate stops watching, whatever the reason.
    /// Mutation: `CueCard.refreshPeek`, drop `cancelPeekDeadline()` from the `else` -> RED (unfold, mini, stop, hints off);
    /// `CueCard.surfaceEnded`, drop `cancelPeekDeadline()` -> RED (conceal).
    func testTheDeadlineIsCancelledWhenThePlateStopsWatching() async {
        let reasons: [(String, (Rig) -> Void)] = [
            ("unfold", { $0.card.toggle() }),
            ("mini", { PlateCardRig.fire($0.card.plate.shrinkButton!) }),
            ("hide", { PlateCardRig.fire($0.card.plate.concealButton!) }),
            ("the recording ends", { $0.card.plate.hide() }),
            ("hints off", { $0.hints.setOn(false) }),
        ]
        for (name, stop) in reasons {
            let r = Rig(hintsOn: true)
            r.daemon.items = [note(1, "a hint")]
            r.card.plate.showRecording(auto: false, elapsed: 0)
            await until("\(name): the hint") { r.card.panel?.card.peek.isHidden == false }
            XCTAssertEqual(r.spy.liveTimers.count, 1, name)
            stop(r)
            await settle()
            XCTAssertEqual(r.spy.liveTimers.count, 0, "\(name): no deadline is left pending")
            r.stop()
        }
    }

    /// The peek never moves the plate's saved place: a plate dragged near the bottom edge is lifted for the peek and comes
    /// back to where the user left it.
    /// Mutation: `CueCard.frame(for:)`, place the row with `rowSize.height + peek` and keep the result as the anchor -> RED.
    func testAPeekAtTheBottomEdgeNeverMovesTheAnchor() async {
        let r = Rig(hintsOn: true)
        r.card.plate.showRecording(auto: false, elapsed: 0)
        let panel = r.card.panel!
        let size = panel.frame.size
        // The user drops the plate 10 pt above the bottom of the display: the peek's line does not fit under it.
        panel.setFrame(NSRect(x: 300, y: 10, width: size.width, height: size.height), display: false)
        let dropped = panel.frame
        let saved = BadgePositions.load(r.defaults)
        XCTAssertEqual(saved.count, 1)
        r.daemon.items = [note(1, "a hint")]
        r.poll.release()
        await until("the hint") { r.card.panel?.card.peek.isHidden == false }
        XCTAssertEqual(panel.frame.minY, 0, "lifted to stay on the display")
        XCTAssertEqual(panel.frame.maxY, dropped.maxY + 12, "the peek grew upward by what did not fit")
        XCTAssertEqual(BadgePositions.load(r.defaults), saved, "nothing is saved for the peek")
        r.spy.advance(HintPeek.duration)
        r.spy.fireTimers()
        XCTAssertEqual(panel.frame, dropped, "back exactly where the user left it")
        XCTAssertEqual(BadgePositions.load(r.defaults), saved)
        r.stop()
    }

    /// Hints that were there before the plate began to watch are not new: folding from the card does not peek.
    /// Mutation: `HintPeek.observe`, no baseline (the first look counts as new) -> RED.
    func testOnlyAHintThatArrivesWhileWatchingPeeks() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = (1...2).map { note($0, "old hint \($0)") }
        r.card.plate.showRecording(auto: false, elapsed: 0)
        r.card.toggle()
        await until("hints on the card") { r.source.feeds["m1"]?.hints.count == 2 }
        r.card.toggle()
        await settle()
        r.card.recordingChanged()
        XCTAssertTrue(r.card.panel!.card.peek.isHidden, "the old hints do not peek")
        XCTAssertEqual(r.card.panel!.frame.height, r.card.plate.rowSize.height)
        r.stop()
    }

    /// Reduce Motion: the peek's growth asks for no animation.
    /// Mutation: `CueCard.update`, pass `false` as the animation's reduce flag -> RED.
    func testThePeekHonoursReduceMotion() async {
        let r = Rig(hintsOn: true)
        r.spy.reduceMotion = true
        r.daemon.items = [note(1, "price is 40")]
        r.card.plate.showRecording(auto: false, elapsed: 0)
        await until("the hint on the plate") { r.card.panel?.card.peek.isHidden == false }
        XCTAssertEqual(r.spy.animated.last?.reduceMotion, true)
        r.stop()
    }

    /// Unfolding while a hint peeks gives the card with the whole strip and no peek line; folding again starts clean.
    /// Mutation: `CueCard.update`, drop `if !surface.peeks { peekLine = nil }` -> RED (a second animation).
    func testUnfoldingWhilePeekingShowsTheWholeStrip() async {
        let r = Rig(hintsOn: true)
        r.daemon.items = (1...3).map { note($0, "hint number \($0)") }
        r.card.plate.showRecording(auto: false, elapsed: 0)
        let plate = r.card.panel!.frame
        await until("the hint on the plate") { r.card.panel?.card.peek.isHidden == false }
        let animations = r.spy.animated.count
        r.card.toggle()
        XCTAssertEqual(r.spy.animated.count, animations + 1, "one move to the card, not a second one to drop the peek")
        let card = r.card.panel!.card
        XCTAssertTrue(card.peek.isHidden, "no peek line over the strip")
        XCTAssertEqual(r.card.presentation, .card)
        await until("the strip") { r.strip.contains("hint number 3") }
        XCTAssertTrue(r.strip.contains("hint number 1") && r.strip.contains("hint number 2"))
        XCTAssertGreaterThan(r.card.panel!.frame.height, plate.height + CueCardPlacement.peekHeight)
        r.card.toggle()
        XCTAssertTrue(card.peek.isHidden, "what the card showed is not new again")
        XCTAssertEqual(r.card.panel!.frame, plate)
        r.stop()
    }

    /// A card with no recording behind it opens no hint session, hints on or not.
    /// Mutation: `LiveHints.demand` and `drain`, `recordingID() ?? "x"` without `hintsEligible` -> RED (a PUT for no recording);
    /// either guard alone holds, so a single mutation stays green by design.
    func testNoHintSessionWithoutARecording() async {
        let r = Rig(hintsOn: true)
        r.recording = nil
        r.card.show()
        XCTAssertTrue(r.hints.isWanted(by: .card))
        await settle()
        XCTAssertEqual(r.daemon.puts.count, 0)
        XCTAssertTrue(r.daemon.reads.allSatisfy { $0.hintsAfter == nil })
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
