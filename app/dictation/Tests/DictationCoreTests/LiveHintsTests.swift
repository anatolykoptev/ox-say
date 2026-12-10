import XCTest
@testable import DictationCore

/// The app side of live hints: the `hints` key of `/live` is decoded forgivingly, held per session, asked for only while
/// somebody wants it and the app records, and carried on the captions' one poll. The daemon is a fake that follows the S1
/// contract. Each test names the mutation that must make it RED. Nothing touches a screen or the installed app.
@MainActor
final class LiveHintsTests: XCTestCase {
    // MARK: wire

    private func answer(_ hints: String, captions: String = "[]", next: Int = 0) -> Data {
        Data(#"{"id":"m1","segments":\#(captions),"next":\#(next),"state":{"recording":true},"hints":\#(hints)}"#.utf8)
    }

    /// An item of an unknown kind is skipped but its number is counted; unknown fields and unknown values are ignored.
    /// Mutation: LiveHintsAnswer.decode, return nil when one item's kind is unknown -> RED.
    func testAnUnknownKindIsSkippedAndCounted() throws {
        let json = """
        {"session":"h-1","next":3,"needs_context":false,"future":{"x":1},
         "items":[{"seq":1,"kind":"answer","text":"Net 30","src":"notes","at":4,"t":9.5,"extra":true},
                  {"seq":2,"kind":"poem","text":"roses"},
                  {"seq":3,"kind":"ask","text":"Which quarter?","src":"telepathy"}],
         "state":{"status":"daydreaming","reason":"","provider":"local","cloud":false,"dropped":2,"calls":1}}
        """
        let a = try XCTUnwrap(LiveAnswer.decode(answer(json)))
        let h = try XCTUnwrap(a.hints)
        XCTAssertEqual(h.items.map(\.seq), [1, 3])
        XCTAssertEqual(h.items[0], LiveHint(seq: 1, kind: .answer, text: "Net 30", src: .notes, at: 4, t: 9.5))
        XCTAssertNil(h.items[1].src, "an unknown source is no source, not a dropped hint")
        XCTAssertEqual(h.next, 3, "the skipped hint still moved the daemon's cursor")
        XCTAssertEqual(h.state?.status, .off, "an unknown status says nothing rather than something false")
        XCTAssertEqual(h.state?.dropped, 2)

        var feed = LiveFeed()
        feed.apply(a)
        XCTAssertEqual(feed.hintsCursor, 3, "the feed follows next, or the unreadable hint would come back on every poll")
    }

    /// A `hints` value that is not the daemon's shape costs the captions nothing.
    /// Mutation: LiveAnswer.decode, `guard ... let hints = ... else { return nil }` -> RED.
    func testAMalformedHintsKeyLeavesTheCaptions() throws {
        let caption = #"[{"seq":1,"channel":"them","start":0,"end":1,"text":"hello"}]"#
        let a = try XCTUnwrap(LiveAnswer.decode(answer(#""soon""#, captions: caption, next: 1)))
        XCTAssertEqual(a.captions.count, 1)
        XCTAssertNil(a.hints)
        let none = try XCTUnwrap(LiveAnswer.decode(Data(#"{"segments":[],"next":0,"state":{}}"#.utf8)))
        XCTAssertNil(none.hints, "an answer to a poll that did not ask for hints has none")
    }

    // MARK: feed

    private func hints(_ session: String, _ seqs: [Int], next: Int? = nil, needs: Bool = false) -> LiveAnswer {
        LiveAnswer(captions: [], next: 0, state: LiveCaptionState(),
                   hints: LiveHintsAnswer(session: session, items: seqs.map { LiveHint(seq: $0, kind: .note, text: "h\($0)") },
                                          next: next ?? seqs.last ?? 0, needsContext: needs))
    }

    /// A different session forgets everything and starts at 0 before the new items are added.
    /// Mutation: LiveFeed.applyHints, delete the `h.session != hintsSession` reset -> RED.
    func testHintsOfAnotherSessionAreDropped() {
        var feed = LiveFeed()
        feed.apply(hints("h-a", [1, 2, 3, 4, 5]))
        XCTAssertEqual(feed.hints.count, 5)
        feed.apply(hints("h-b", []))
        XCTAssertEqual(feed.hints, [])
        XCTAssertEqual(feed.hintsCursor, 0)
        XCTAssertEqual(feed.hintsSession, "h-b")
        feed.apply(hints("h-b", [1]))
        XCTAssertEqual(feed.hints.map(\.seq), [1], "the new session's first hint is shown, not skipped as old")
    }

    /// A reply that arrives twice or late repeats nothing and moves nothing back.
    /// Mutation: LiveFeed.applyHints, `hint.seq > hintsCursor` -> `>= 0` -> RED.
    func testAStaleHintsReplyIsDropped() {
        var feed = LiveFeed()
        feed.apply(hints("h-a", [1, 2, 3]))
        feed.apply(hints("h-a", [2, 3]))
        feed.apply(hints("h-a", [], next: 1))
        XCTAssertEqual(feed.hints.map(\.seq), [1, 2, 3])
        XCTAssertEqual(feed.hintsCursor, 3, "the cursor never goes back")
    }

    /// At most 50 are kept, the newest.
    /// Mutation: LiveFeed.applyHints, delete the `removeFirst` -> RED.
    func testOnlyTheNewestFiftyAreKept() {
        var feed = LiveFeed()
        feed.apply(hints("h-a", Array(1...60)))
        XCTAssertEqual(feed.hints.count, 50)
        XCTAssertEqual(feed.hints.first?.seq, 11)
        XCTAssertEqual(feed.hintsCursor, 60)
    }

    // MARK: client

    private func client(_ seen: @escaping (URLRequest) -> Void, status: Int = 200, body: String = #"{"session":"h-1"}"#) -> StudioClient {
        StudioClient(baseURL: URL(string: "http://127.0.0.1:8094")!) { request in
            seen(request)
            return (Data(body.utf8), HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!)
        }
    }

    /// `hints_after` is on the wire only when asked for: a plain poll asks nothing of the hint worker.
    /// Mutation: StudioClient.liveCaptions, always append `hints_after` -> RED.
    func testHintsAfterIsSentOnlyWhenAsked() async throws {
        var urls: [URL] = []
        let c = client({ urls.append($0.url!) }, body: #"{"segments":[],"next":0,"state":{}}"#)
        _ = try await c.liveCaptions(id: "m1", after: 4)
        _ = try await c.liveCaptions(id: "m1", after: 4, hintsAfter: 0)
        _ = try await c.liveCaptions(id: "m1", after: 4, hintsAfter: 9)
        let queries = urls.map { URLComponents(url: $0, resolvingAgainstBaseURL: false)?.queryItems ?? [] }
        XCTAssertEqual(queries[0], [URLQueryItem(name: "after", value: "4")])
        XCTAssertEqual(queries[1], [URLQueryItem(name: "after", value: "4"), URLQueryItem(name: "hints_after", value: "0")])
        XCTAssertEqual(queries[2].last, URLQueryItem(name: "hints_after", value: "9"))
    }

    /// The session calls: method, path, body with the notes capped, the session id back; 409 is an error.
    /// Mutation: StudioClient.putHints, `request.httpMethod = "PUT"` removed -> RED.
    func testTheSessionCalls() async throws {
        var requests: [URLRequest] = []
        let c = client({ requests.append($0) })
        let session = try await c.putHints(id: "m1", notes: String(repeating: "n", count: 20_050), language: "ru", demand: "d-1")
        XCTAssertEqual(session, "h-1")
        let put = requests[0]
        XCTAssertEqual(put.httpMethod, "PUT")
        XCTAssertEqual(put.url?.path, "/v1/meetings/m1/hints")
        let body = try XCTUnwrap(try JSONSerialization.jsonObject(with: XCTUnwrap(put.httpBody)) as? [String: String])
        XCTAssertEqual(body["notes"]?.count, 20_000)
        XCTAssertEqual(body["language"], "ru")
        XCTAssertEqual(body["demand"], "d-1")
        try await c.deleteHints(id: "m1")
        XCTAssertEqual(requests[1].httpMethod, "DELETE")
        XCTAssertEqual(requests[1].url?.path, "/v1/meetings/m1/hints")
        do {
            _ = try await client({ _ in }, status: 409, body: #"{"error":{"message":"not recording"}}"#).putHints(id: "m1", notes: "", language: "", demand: "d")
            XCTFail("a meeting that is not recording refuses")
        } catch StudioError.refused(let status, _) {
            XCTAssertEqual(status, 409)
        }
        do {
            _ = try await c.putHints(id: "../x", notes: "", language: "", demand: "d")
            XCTFail("an id that is not one plain segment must not be sent")
        } catch {
            XCTAssertEqual(error as? StudioError, .badResponse)
        }
    }

    // MARK: source and demand

    /// A daemon that follows the contract for the parts the app sees, and records every request.
    @MainActor private final class Daemon {
        var recording = true
        var session = "h-1"
        var needsContext = false
        var items: [LiveHint] = []
        /// One caption served to the first poll, so a poll that says "recording over" still moves and the loop goes on.
        var caption: LiveCaption?
        var status: LiveHintsState.Status = .idle
        var reason: String?
        private(set) var reads: [(id: String, after: Int, hintsAfter: Int?)] = []
        private(set) var puts: [(id: String, notes: String, language: String, demand: String)] = []
        private(set) var deletes: [String] = []
        /// Holds a read until released, to put a demand change inside a request.
        var gate: CheckedContinuation<Void, Never>?
        var holdNext = false
        /// The order PUTs and DELETEs reached the daemon, as "put"/"delete".
        private(set) var log: [String] = []
        /// Holds the next PUT until released, to put a DELETE or a second PUT behind it.
        var holdNextPut = false
        var putGate: CheckedContinuation<Void, Never>?

        func read(_ id: String, _ after: Int, _ hintsAfter: Int?) async throws -> LiveAnswer {
            reads.append((id, after, hintsAfter))
            if holdNext {
                holdNext = false
                await withCheckedContinuation { gate = $0 }
            }
            var hints: LiveHintsAnswer?
            if let h = hintsAfter {
                let page = items.filter { $0.seq > h }
                hints = LiveHintsAnswer(session: session, items: page, next: page.last?.seq ?? h, needsContext: needsContext,
                                        state: LiveHintsState(status: status, reason: reason, dropped: reads.count))
            }
            let captions = caption.map { $0.seq > after ? [$0] : [] } ?? []
            return LiveAnswer(captions: captions, next: captions.last?.seq ?? after, state: LiveCaptionState(recording: recording), hints: hints)
        }

        func put(_ id: String, _ notes: String, _ language: String, _ demand: String) async throws -> String {
            puts.append((id, notes, language, demand))
            log.append("put")
            if holdNextPut {
                holdNextPut = false
                await withCheckedContinuation { putGate = $0 }
            }
            return session
        }

        func delete(_ id: String) async throws {
            deletes.append(id)
            log.append("delete")
        }
    }

    private final class Ticker {
        private var waiters: [CheckedContinuation<Void, Never>] = []
        func sleep(_ seconds: TimeInterval) async { await withCheckedContinuation { waiters.append($0) } }
        func release() {
            let all = waiters
            waiters = []
            all.forEach { $0.resume() }
        }
    }

    private func settle() async { for _ in 0..<40 { await Task.yield() } }

    private func until(_ what: String, _ condition: () -> Bool) async {
        let end = Date().addingTimeInterval(5)
        while !condition() {
            if Date() > end { return XCTFail("timed out waiting for \(what)") }
            try? await Task.sleep(nanoseconds: 2_000_000)
        }
    }

    private func makeSource(_ d: Daemon, _ ticker: Ticker) -> LiveCaptionsSource {
        LiveCaptionsSource(read: { try await d.read($0, $1, $2) }, pause: { await ticker.sleep($0) })
    }

    /// Hints on, the card in Notes mode (not polling captions): the meeting is still read, with the hints cursor 0 and
    /// then the answer's `next`.
    /// Mutation: LiveCaptionsSource.reconcile, delete `if let id = hintsTarget { wanted.insert(id) }` -> RED.
    func testHintsOnPollsInNotesModeWithTheHintsCursor() async {
        let d = Daemon()
        d.items = [LiveHint(seq: 1, kind: .answer, text: "a"), LiveHint(seq: 2, kind: .ask, text: "b")]
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setCard(.init(meeting: "m1", polling: false, recording: true))
        XCTAssertEqual(source.polling, [])
        source.setHints(.init(meeting: "m1", recording: true))
        await until("first read") { d.reads.count == 1 }
        XCTAssertEqual(d.reads.first?.hintsAfter, 0)
        await until("hints held") { source.feeds["m1"]?.hints.count == 2 }
        ticker.release()
        await until("second read") { d.reads.count == 2 }
        XCTAssertEqual(d.reads.dropFirst().first?.hintsAfter, 2)
        source.setHints(nil)
        source.setCard(nil)
        ticker.release()
    }

    /// No request asks for hints, and none is made on their account, while the app is not recording.
    /// Mutation: LiveCaptionsSource.hintsTarget, drop `hints.recording` from the guard -> RED.
    func testNoHintRequestWhileNotRecording() async {
        let d = Daemon()
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setHints(.init(meeting: "m1", recording: false))
        await settle()
        XCTAssertEqual(d.reads.count, 0, "a hints demand without a recording starts no poll")
        // A meeting polled for its captions while a stale hints demand names it: the request carries no hints_after.
        source.setCard(.init(meeting: "m1", polling: true, recording: false))
        await until("a read") { d.reads.count == 1 }
        XCTAssertNil(d.reads.first?.hintsAfter)
        source.setCard(nil)
        source.setHints(nil)
        ticker.release()
    }

    /// Once `/live` says the recording is over, the next request carries no hints_after (the lease is not renewed).
    /// Mutation: LiveCaptionsSource.hintsAfter, drop `feeds[id]?.state?.recording ?? true` -> RED.
    func testNoHintsAfterTheDaemonSaysTheRecordingEnded() async {
        let d = Daemon()
        d.recording = false
        d.caption = LiveCaption(seq: 1, channel: .them, start: 0, end: 1, text: "last words")
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setCard(.init(meeting: "m1", polling: true, recording: true))
        source.setHints(.init(meeting: "m1", recording: true))
        await until("first read") { d.reads.count == 1 }
        XCTAssertEqual(d.reads.first?.hintsAfter, 0)
        await until("answer held") { source.feeds["m1"]?.state?.recording == false }
        ticker.release()
        await until("drain read") { d.reads.count == 2 }
        XCTAssertNil(d.reads.dropFirst().first?.hintsAfter, "the daemon said the recording is over: the lease is not renewed")
        source.setHints(nil)
        source.setCard(nil)
        ticker.release()
    }

    /// The window, the card and the hints are one reader of one meeting: one task, one request per tick.
    /// Mutation: LiveCaptionsSource.hintsTarget gets its own task (a second loop) -> RED.
    func testHintsRideTheCaptionsPollOnce() async {
        let d = Daemon()
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setCard(.init(meeting: "m1", polling: true, recording: true))
        source.setWindow(.init(visible: true, selected: MeetingInfo(id: "m1", status: .recording), meetings: [MeetingInfo(id: "m1", status: .recording)], recordingID: "m1"))
        source.setHints(.init(meeting: "m1", recording: true))
        await until("first read") { d.reads.count == 1 }
        await settle()
        XCTAssertEqual(source.polling, ["m1"])
        XCTAssertEqual(d.reads.count, 1)
        ticker.release()
        await until("second read") { d.reads.count == 2 }
        await settle()
        XCTAssertEqual(d.reads.count, 2, "one request per tick, hints or not")
        XCTAssertNotNil(d.reads.dropFirst().first?.hintsAfter)
        source.setHints(nil)
        source.setCard(nil)
        source.setWindow(nil)
        ticker.release()
    }

    /// The hints stop being wanted while a request is out: its hints are not shown and not kept.
    /// Mutation: LiveCaptionsSource.poll, delete `if asked != nil, hintsAfter(id) == nil { answer.hints = nil }` -> RED.
    func testHintsOfARequestThatOutlivedTheDemandAreDropped() async {
        let d = Daemon()
        d.items = [LiveHint(seq: 1, kind: .answer, text: "late")]
        d.holdNext = true
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setCard(.init(meeting: "m1", polling: true, recording: true))
        source.setHints(.init(meeting: "m1", recording: true))
        await until("request out") { d.gate != nil }
        source.setHints(nil)
        d.gate?.resume()
        await until("answer applied") { source.feeds["m1"]?.state != nil }
        XCTAssertEqual(source.feeds["m1"]?.hints, [])
        XCTAssertEqual(source.feeds["m1"]?.hintsSession, "")
        source.setCard(nil)
        ticker.release()
    }

    // MARK: LiveHints

    private struct Rig {
        let d: Daemon
        let ticker: Ticker
        let source: LiveCaptionsSource
        let hints: LiveHints
        let notesPause: Ticker
        var recording: Box
    }

    @MainActor private final class Box { var id: String?; var notes = "price 40"; init(_ id: String?) { self.id = id } }

    private func rig(recording: String? = "m1", on: Bool = true) -> Rig {
        let d = Daemon()
        let ticker = Ticker()
        let notesPause = Ticker()
        let source = makeSource(d, ticker)
        let box = Box(recording)
        let defaults = UserDefaults(suiteName: "live-hints-\(UUID().uuidString)")!
        let hints = LiveHints(defaults: defaults, source: source, put: { try await d.put($0, $1, $2, $3) }, delete: { try await d.delete($0) },
                              notes: { box.notes }, language: { "" }, recordingID: { box.id }, pause: { await notesPause.sleep($0) })
        hints.setOn(on)
        return Rig(d: d, ticker: ticker, source: source, hints: hints, notesPause: notesPause, recording: box)
    }

    private func stop(_ r: Rig) {
        r.hints.setOn(false)
        r.source.setCard(nil)
        r.ticker.release()
    }

    /// Hints on and a card up, but nothing is recording: no session, no request, no lease.
    /// Mutation: LiveHints.demand, drop `recordingID()` (return the meeting of the card) -> RED.
    func testNoSessionIsSentWhileNotRecording() async {
        let r = rig(recording: nil)
        r.hints.setConsumer(.card, wants: true)
        r.hints.recordingChanged()
        await settle()
        XCTAssertEqual(r.d.puts.count, 0)
        XCTAssertEqual(r.d.reads.count, 0)
        XCTAssertEqual(r.d.deletes.count, 0)
        stop(r)
    }

    /// Hints on but nobody shows them: nothing is asked for either.
    /// Mutation: LiveHints.demand, drop `!consumers.isEmpty` -> RED.
    func testNoSessionWithoutAConsumer() async {
        let r = rig()
        r.hints.recordingChanged()
        await settle()
        XCTAssertEqual(r.d.puts.count, 0)
        XCTAssertEqual(r.d.reads.count, 0)
        stop(r)
    }

    /// The demand begins: one PUT with the notes, and the poll starts carrying the hints cursor.
    /// Mutation: LiveHints.reconcile, delete `if let wanted { send(wanted) }` -> RED.
    func testTheSessionIsOpenedWhenTheDemandBegins() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("put") { r.d.puts.count == 1 }
        XCTAssertEqual(r.d.puts.first?.id, "m1")
        XCTAssertEqual(r.d.puts.first?.notes, "price 40")
        await until("read") { r.d.reads.count == 1 }
        XCTAssertEqual(r.d.reads.first?.hintsAfter, 0)
        r.hints.recordingChanged()
        await settle()
        XCTAssertEqual(r.d.puts.count, 1, "nothing changed: no second PUT")
        stop(r)
    }

    /// Hiding the card, and turning hints off, each end the session once and stop the polling of that meeting.
    /// Mutation: LiveHints.reconcile, delete `if let previous { end(previous) }` -> RED.
    func testHidingTheCardEndsTheSession() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("read") { r.d.reads.count == 1 }
        r.hints.setConsumer(.card, wants: false)
        await until("delete") { r.d.deletes == ["m1"] }
        r.ticker.release()
        await settle()
        XCTAssertEqual(r.source.polling, [], "notes mode + no hints: nothing is read")
        XCTAssertEqual(r.d.reads.count, 1)
        stop(r)
    }

    /// Owner 12-10: hints are ON until the user turns them off (the local model only; nothing leaves the Mac). An
    /// explicit off survives a restart; the Settings model starts from the same default.
    /// Mutation: `LiveHints.preference`, default `?? true` -> `?? false` -> RED.
    func testHintsAreOnByDefaultAndAnExplicitOffSticks() {
        let defaults = UserDefaults(suiteName: "live-hints-default-\(UUID().uuidString)")!
        let source = makeSource(Daemon(), Ticker())
        func make() -> LiveHints {
            LiveHints(defaults: defaults, source: source, put: { _, _, _, _ in "" }, delete: { _ in },
                      notes: { "" }, language: { "" }, recordingID: { nil })
        }
        let fresh = make()
        XCTAssertTrue(fresh.isOn, "no stored value: on")
        XCTAssertTrue(fresh.enabled, "the observable value starts from the same default")
        fresh.setOn(false)
        let later = make()
        XCTAssertFalse(later.isOn, "an explicit off sticks")
        XCTAssertFalse(later.enabled)
    }

    func testTurningHintsOffEndsTheSession() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("read") { r.d.reads.count == 1 }
        r.hints.setOn(false)
        await until("delete") { r.d.deletes == ["m1"] }
        XCTAssertEqual(r.source.polling, [])
        XCTAssertFalse(r.hints.isOn)
        stop(r)
    }

    /// The recording ends under a card that stays up: the session ends, nothing is asked afterwards.
    func testTheEndOfTheRecordingEndsTheSession() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("read") { r.d.reads.count == 1 }
        r.recording.id = nil
        r.hints.recordingChanged()
        await until("delete") { r.d.deletes == ["m1"] }
        stop(r)
    }

    /// A daemon that lost the session asks for the context: exactly one PUT, however many polls say so.
    /// Mutation: LiveHints.feedChanged, delete the `contextAnswered` guard -> RED.
    func testADaemonRestartResendsTheContext() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("first put") { r.d.puts.count == 1 }
        await until("read") { r.d.reads.count == 1 }
        r.d.needsContext = true
        r.ticker.release()
        await until("restart noticed") { r.d.puts.count == 2 }
        r.ticker.release()
        await until("another poll") { r.d.reads.count >= 3 }
        await settle()
        XCTAssertEqual(r.d.puts.count, 2, "the second poll still says so: still one resend")
        stop(r)
    }

    /// Three edits inside the debounce: one PUT with the last text.
    /// Mutation: LiveHints.notesChanged, delete `debounce?.cancel()` -> RED.
    func testAnEditedNoteIsSentOnce() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("first put") { r.d.puts.count == 1 }
        for text in ["a", "ab", "abc"] {
            r.recording.notes = text
            r.hints.notesChanged()
            await settle()
        }
        r.notesPause.release()
        await until("edit put") { r.d.puts.count == 2 }
        await settle()
        XCTAssertEqual(r.d.puts.count, 2)
        XCTAssertEqual(r.d.puts.dropFirst().first?.notes, "abc")
        stop(r)
    }

    /// The demand token names one demand: a notes edit and a resend keep it (the daemon keeps its session and hints), a
    /// new demand (the card hidden and shown again, or another recording) gets a new one.
    /// Mutation: LiveHints.reconcile, delete the `demandToken = ...` line (a constant token) -> RED on the second half;
    /// regenerate it in `send` -> RED on the first.
    func testTheDemandTokenSurvivesEditsAndChangesWithTheDemand() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("first put") { r.d.puts.count == 1 }
        let first = r.d.puts[0].demand
        XCTAssertFalse(first.isEmpty)
        r.recording.notes = "edited"
        r.hints.notesChanged()
        await settle()
        r.notesPause.release()
        await until("edit put") { r.d.puts.count == 2 }
        XCTAssertEqual(r.d.puts[1].demand, first, "a notes edit is the same demand")
        r.hints.setConsumer(.card, wants: false)
        await until("delete") { r.d.deletes == ["m1"] }
        r.hints.setConsumer(.card, wants: true)
        await until("third put") { r.d.puts.count == 3 }
        XCTAssertNotEqual(r.d.puts[2].demand, first, "off to on is a new demand")
        stop(r)
    }

    /// The empty strip's line: pending until a reply, listening only after a good idle/thinking reply with no failed poll.
    /// Mutation: `confirmation` returns listening for a nil state -> RED; drop the `failures == 0` guard -> RED.
    func testConfirmationPendingListeningOrNothing() {
        let idle = LiveHintsState(status: .idle), thinking = LiveHintsState(status: .thinking)
        XCTAssertEqual(LiveHints.confirmation(nil, failures: 0, empty: true), .hintsPending)
        XCTAssertEqual(LiveHints.confirmation(idle, failures: 0, empty: true), .hintsListening)
        XCTAssertEqual(LiveHints.confirmation(thinking, failures: 0, empty: true), .hintsListening)
        XCTAssertNil(LiveHints.confirmation(nil, failures: 1, empty: true), "daemon not answering: no claim")
        XCTAssertNil(LiveHints.confirmation(idle, failures: 2, empty: true))
        XCTAssertNil(LiveHints.confirmation(idle, failures: 0, empty: false), "hints on screen: no line")
        XCTAssertNil(LiveHints.confirmation(LiveHintsState(status: .held), failures: 0, empty: true))
    }

    /// What the card renders: the newest three, newest first, the quiet line for a held worker, the provider for a cloud one.
    /// Mutation: LiveHints.shown, `suffix(shownMax)` -> `prefix(shownMax)` -> RED.
    func testTheViewShowsTheNewestThreeAndTheQuietLine() async {
        let r = rig()
        r.d.items = (1...5).map { LiveHint(seq: $0, kind: .note, text: "h\($0)") }
        r.d.status = .held
        r.d.reason = "dictation"
        r.hints.setConsumer(.card, wants: true)
        await until("hints held") { r.source.feeds["m1"]?.hints.count == 5 }
        let view = r.hints.shown()
        XCTAssertEqual(view.lines.map(\.seq), [5, 4, 3])
        XCTAssertEqual(view.quiet, .hintsHeld)
        XCTAssertNil(view.cloud)
        XCTAssertEqual(LiveHints.quiet(LiveHintsState(status: .failed, reason: "timeout")), .hintsFailed)
        XCTAssertEqual(LiveHints.quiet(LiveHintsState(status: .off, reason: "captions_off")), .hintsNeedCaptions)
        XCTAssertNil(LiveHints.quiet(LiveHintsState(status: .thinking)))
        XCTAssertNil(LiveHints.quiet(LiveHintsState(status: .off, reason: "no_session")))
        stop(r)
        XCTAssertEqual(r.hints.shown(), .empty, "no demand: nothing is shown")
    }

    // MARK: review fixes (PR #795)

    /// A PUT queued by a demand that ended before the task ran is never sent.
    /// Mutation: LiveHints.end, delete `queue.removeAll { $0 == .put(id) }` AND the `active == id` check in drain -> RED
    /// (either guard alone is enough, so they are deliberately redundant).
    func testAQueuedPutIsNotSentAfterTheDemandEnded() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        r.hints.setConsumer(.card, wants: false)
        await settle()
        XCTAssertEqual(r.d.puts.count, 0, "the demand ended before the PUT left: the notes stay home")
        stop(r)
    }

    /// PUT and DELETE reach the daemon one at a time, in the order they were asked.
    /// Mutation: LiveHints.drain, run each operation in its own Task (no queue) -> RED.
    func testPutAndDeleteAreSerialized() async {
        let r = rig()
        r.d.holdNextPut = true
        r.hints.setConsumer(.card, wants: true)
        await until("put out") { r.d.putGate != nil }
        r.hints.setConsumer(.card, wants: false)
        await settle()
        XCTAssertEqual(r.d.log, ["put"], "the DELETE waits for the PUT in flight")
        r.d.putGate?.resume()
        await until("delete") { r.d.log == ["put", "delete"] }
        r.hints.setConsumer(.card, wants: true)
        await until("reopened") { r.d.log == ["put", "delete", "put"] }
        stop(r)
    }

    /// Notes edited while a PUT is out: one more PUT, with the last text.
    /// Mutation: LiveHints.send, drop the `queue.contains` coalescing -> RED (a PUT per edit).
    func testQueuedNoteUpdatesCoalesceToTheLatest() async {
        let r = rig()
        r.d.holdNextPut = true
        r.hints.setConsumer(.card, wants: true)
        await until("put out") { r.d.putGate != nil }
        for text in ["a", "b"] {
            r.recording.notes = text
            r.hints.notesChanged()
            await settle()
            r.notesPause.release()
            await settle()
        }
        r.d.putGate?.resume()
        await until("second put") { r.d.puts.count == 2 }
        await settle()
        XCTAssertEqual(r.d.puts.map(\.notes), ["price 40", "b"])
        stop(r)
    }

    /// A reply asked for before an off -> on is not applied, even though hints are wanted again when it lands.
    /// Mutation: LiveCaptionsSource.poll, replace the generation compare with `hintsAfter(id) == nil` -> RED.
    func testAStaleHintsReplyAfterOffOnIsDropped() async {
        let d = Daemon()
        d.items = [LiveHint(seq: 1, kind: .answer, text: "stale")]
        d.holdNext = true
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        source.setCard(.init(meeting: "m1", polling: true, recording: true))
        source.setHints(.init(meeting: "m1", recording: true))
        await until("request out") { d.gate != nil }
        source.setHints(nil)
        source.setHints(.init(meeting: "m1", recording: true))
        d.gate?.resume()
        await until("answer applied") { source.feeds["m1"]?.state != nil }
        XCTAssertEqual(source.feeds["m1"]?.hints, [])
        XCTAssertEqual(source.feeds["m1"]?.hintsCursor, 0)
        source.setHints(nil)
        source.setCard(nil)
        ticker.release()
    }

    /// Once the daemon says the recording is over, a pending debounce and a later edit send nothing.
    /// Mutation: LiveHints.demand, drop the `eligible` check (and the feed observer's reconcile) -> RED.
    func testNoPutAfterTheDaemonSaysTheRecordingEnded() async {
        let r = rig()
        r.hints.setConsumer(.card, wants: true)
        await until("first put") { r.d.puts.count == 1 }
        await until("first read") { r.d.reads.count == 1 }
        r.recording.notes = "late edit"
        r.hints.notesChanged()
        r.d.recording = false
        r.d.caption = LiveCaption(seq: 1, channel: .them, start: 0, end: 1, text: "bye")
        await settle()
        r.ticker.release()
        await until("recording over") { r.d.reads.count == 2 }
        await settle()
        r.notesPause.release()
        await settle()
        r.recording.notes = "later still"
        r.hints.notesChanged()
        await settle()
        r.notesPause.release()
        await settle()
        XCTAssertEqual(r.d.puts.count, 1, "no notes after the recording ended")
        stop(r)
    }

    /// A feed evicted after the daemon said "not recording" must not make the meeting eligible again (card hidden with the
    /// window closed, then reopened for the same ended recording). #799 item 1.
    /// Mutation: LiveCaptionsSource.hintsEligible, back to `feeds[id]?.state?.recording ?? true` -> RED (the
    /// `endedRecordings` insert in `store` is the guard this test isolates; the drained `targeting.stopped` case below
    /// is covered by both guards, so reverting only one of those two stays green there).
    func testAnEndedRecordingStaysIneligibleAfterItsFeedIsEvicted() async {
        let d = Daemon()
        d.recording = false
        d.caption = LiveCaption(seq: 1, channel: .them, start: 0, end: 1, text: "bye")
        let ticker = Ticker()
        let source = makeSource(d, ticker)
        XCTAssertTrue(source.hintsEligible("m1"), "a recording never seen is eligible: a fresh one has no feed yet")
        source.setCard(.init(meeting: "m1", polling: true, recording: true))
        await until("first poll") { source.feeds["m1"]?.state?.recording == false }
        XCTAssertFalse(source.hintsEligible("m1"))
        source.setCard(nil)
        XCTAssertNil(source.feeds["m1"], "the feed is evicted")
        XCTAssertFalse(source.hintsEligible("m1"), "the daemon's word outlives the feed")
        source.setHints(.init(meeting: "m1", recording: true))
        await settle()
        XCTAssertEqual(d.reads.count, 1, "no hints read for a recording the daemon ended")
        source.setHints(nil)
        ticker.release()
    }

    /// Off then on again while the DELETE and the replacement PUT wait behind a PUT in flight: no hints are read until
    /// they are done (a read could renew the old session); captions keep polling. #799 item 2.
    /// Mutation: LiveHints.publishDemand, `recording: settled` -> `recording: true` -> RED.
    func testHintsAreNotReadWhileTheTeardownAndReplacementPutAreQueued() async {
        let r = rig()
        r.source.setCard(.init(meeting: "m1", polling: true, recording: true))
        r.d.holdNextPut = true
        r.hints.setConsumer(.card, wants: true)
        await until("put out") { r.d.putGate != nil }
        await until("captions read") { r.d.reads.count == 1 }
        r.hints.setOn(false)
        r.hints.setOn(true)
        await settle()
        r.ticker.release()
        await until("captions keep polling") { r.d.reads.count == 2 }
        XCTAssertEqual(r.d.reads.map(\.hintsAfter), [nil, nil], "no hints cursor while the session is not settled")
        r.d.putGate?.resume()
        await until("replacement put") { r.d.log == ["put", "delete", "put"] }
        r.ticker.release()
        await until("hints read") { r.d.reads.contains { $0.hintsAfter != nil } }
        stop(r)
    }
}
