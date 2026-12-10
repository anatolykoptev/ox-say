import Foundation
import XCTest
@testable import DictationCore

/// The external notes model server's reachability: the route's JSON, the client call, and what Settings says about it.
final class NotesReachabilityTests: XCTestCase {
    private func client(_ answer: String, status: Int = 200, record: ((URLRequest) -> Void)? = nil) -> StudioClient {
        StudioClient(baseURL: URL(string: "http://127.0.0.1:8094")!) { request in
            record?(request)
            let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
            return (Data(answer.utf8), response)
        }
    }

    private func decode(_ json: String) -> NotesReachability { NotesReachability.decode(Data(json.utf8)) }

    /// Mutation: `decode`, `if reachable { return .reachable }` -> `.unknown` -> RED; any reason token mapped to another case -> RED.
    func testTheRoutesJSONBecomesOneCasePerCause() {
        XCTAssertEqual(decode(#"{"engine":"external","reachable":true,"model":"m","reason":""}"#), .reachable)
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"m","reason":"unreachable"}"#), .notAnswering)
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"m","reason":"http_503"}"#), .notAnswering)
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"qwen","reason":"model_not_served"}"#), .modelNotServed(model: "qwen"))
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"m","reason":"key_unreadable"}"#), .keyUnreadable)
    }

    /// A local engine, a reason this app does not know and a body that is not the route's say nothing.
    /// Mutation: drop the `engine == "external"` guard -> RED.
    func testAnswersThatProveNothingAreUnknown() {
        XCTAssertEqual(decode(#"{"engine":"local","reachable":false,"model":"","reason":"local_engine"}"#), .unknown)
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"m","reason":"something_new"}"#), .unknown)
        XCTAssertEqual(decode(#"{"engine":"local","reachable":true,"model":"m","reason":""}"#), .unknown, "a local engine is never judged")
        XCTAssertEqual(decode("not json"), .unknown)
        XCTAssertEqual(decode(#"{"engine":"external"}"#), .unknown)
    }

    /// Mutation: `notesModelReachability`, another path -> RED.
    func testTheClientAsksTheReachableRoute() async throws {
        var seen: URLRequest?
        let r = try await client(#"{"engine":"external","reachable":true,"model":"m","reason":""}"#) { seen = $0 }.notesModelReachability()
        XCTAssertEqual(r, .reachable)
        XCTAssertEqual(seen?.httpMethod, "GET")
        XCTAssertEqual(seen?.url?.path, "/v1/meetings/notes-model/reachable")
    }

    /// An older daemon has no such route: neutral, not an error. Mutation: drop the 404 line (it then throws) or answer
    /// `.notAnswering` -> RED. Another failure still throws, so the caller keeps its last answer.
    func testAMissingRouteIsNeutralAndOtherFailuresThrow() async {
        let old = try? await client(#"{"error":{"message":"not found"}}"#, status: 404).notesModelReachability()
        XCTAssertEqual(old, .unknown)
        do { _ = try await client("{}", status: 500).notesModelReachability(); XCTFail("a 500 must throw") }
        catch { XCTAssertEqual((error as? StudioError).map { if case .refused(let s, _) = $0 { return s } else { return 0 } }, 500) }
    }

    private func resolve(external: Bool = true, reach: NotesReachability, writer: NotesWriterState = .ready) -> HintsReadiness {
        HintsReadiness.resolve(on: true, meetingsEnabled: true, captionsOn: true, captionsVerified: true,
                               notesWriter: writer, notesExternal: external, notesReach: reach)
    }

    /// Mutation: `resolve`, `.reachable: return .ready` -> `.modelUnconfirmed` -> RED; `.unknown` -> `.ready` -> RED.
    func testReachableIsReadyAndUnknownStaysNeutral() {
        XCTAssertEqual(resolve(reach: .reachable), .ready)
        XCTAssertEqual(resolve(reach: .reachable).tone, .green)
        XCTAssertEqual(resolve(reach: .unknown), .modelUnconfirmed)
        XCTAssertEqual(resolve(reach: .unknown).tone, .secondary)
    }

    /// Each cause is an orange warning with its own sentence, the model's id in the not-served one.
    /// Mutation: swap two cases' targets, or `tone` of any of them to secondary -> RED.
    func testEachCauseIsAnOrangeWarningNamingIt() {
        let cases: [(NotesReachability, HintsReadiness, L10nKey)] = [
            (.notAnswering, .modelNotAnswering, .hintsStatusModelNotAnswering),
            (.modelNotServed(model: "qwen-9"), .modelNotServed(model: "qwen-9"), .hintsStatusModelNotServed),
            (.keyUnreadable, .modelKeyUnreadable, .hintsStatusModelKeyUnreadable),
        ]
        for (reach, expected, key) in cases {
            let r = resolve(reach: reach)
            XCTAssertEqual(r, expected)
            XCTAssertEqual(r.tone, .orange)
            XCTAssertEqual(r.symbol, "exclamationmark.triangle.fill")
            XCTAssertEqual(r.message, key)
            XCTAssertNil(r.action)
        }
        let saved = L10nBundle.bundle
        defer { L10nBundle.bundle = saved }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        L10nBundle.bundle = Bundle(path: root.appendingPathComponent("Resources/en.lproj").path) ?? saved
        XCTAssertTrue(resolve(reach: .modelNotServed(model: "qwen-9")).messageText?.contains("qwen-9") == true)
        XCTAssertEqual(resolve(reach: .notAnswering).messageText, L10nKey.hintsStatusModelNotAnswering.text)
    }

    /// A local engine is never probed, so a stale answer must not colour it; a missing model is still said first.
    /// Mutation: `guard notesExternal else { return .ready }` removed -> RED.
    func testOnlyAnExternalEngineIsJudgedByTheProbe() {
        XCTAssertEqual(resolve(external: false, reach: .notAnswering), .ready)
        XCTAssertEqual(resolve(reach: .notAnswering, writer: .missing), .modelMissing)
    }

    /// All three sentences exist in both languages. Mutation: delete one line from either strings file -> RED.
    func testTheSentencesExistInBothLanguages() {
        for key in [L10nKey.hintsStatusModelNotAnswering, .hintsStatusModelNotServed, .hintsStatusModelKeyUnreadable] {
            for lang in ["en", "ru"] {
                XCTAssertFalse(ShippedStrings.localizer(lang)(key).hasPrefix("MISSING"), "\(lang) \(key.rawValue)")
            }
        }
    }

    // MARK: the projection (the refresh -> settings boundary)

    private func notes(_ engine: String?) -> NotesStatus { NotesStatus(available: true, engine: engine) }

    @MainActor private final class Box {
        var values = MeetingSettingsValues(enabled: true, callMode: .ask, apps: [], folderPath: "/tmp", retention: .month,
                                           liveCaptions: true, yourName: "", yourNameFallback: "", notesWriter: .ready)
        var status: NotesStatus?
        var answer: Result<NotesReachability, Error> = .success(.reachable)
        var asked = 0
        /// When set, `ask` parks until `release` and answers what the test says (deterministic overlap).
        var holdAsks = false
        var heldAsks: [CheckedContinuation<Result<NotesReachability, Error>, Never>] = []
        /// When set, the timer's sleep parks until `wake`.
        var heldSleeps: [CheckedContinuation<Void, Never>] = []
        var delay: TimeInterval? = 30
        lazy var projection = NotesReachProjection(
            get: { self.values }, set: { self.values = $0 }, notes: { self.status },
            ask: {
                self.asked += 1
                if self.holdAsks { return try await withCheckedContinuation { self.heldAsks.append($0) }.get() }
                return try self.answer.get()
            },
            recheckDelay: { self.delay },
            sleep: { _ in await withCheckedContinuation { self.heldSleeps.append($0) } })

        func settle(until done: () -> Bool) async { for _ in 0..<200 where !done() { await Task.yield() } }
    }

    /// The probe's answer reaches the Settings values.
    /// Mutation: `probe`, drop the closing `apply(currentNotes(), reach: reach)` -> RED (the answer is discarded).
    @MainActor func testTheProbeAnswerLandsInTheSettingsValues() async {
        let b = Box()
        b.status = notes("external")
        b.projection.apply(b.status)
        XCTAssertEqual(b.values.notesReach, .unknown)
        await b.projection.probe()
        XCTAssertEqual(b.values.notesReach, .reachable)
        XCTAssertEqual(HintsReadiness.resolve(on: true, b.values), .ready)
        b.answer = .success(.modelNotServed(model: "m"))
        await b.projection.probe()
        XCTAssertEqual(b.values.notesReach, .modelNotServed(model: "m"))
    }

    /// A probe that fails is `unknown`, never the previous green; so is a pass that starts again.
    /// Mutations: `probe`, `?? .unknown` -> keep the old (`?? b.values.notesReach`) -> RED; `beginPass`, drop the reset -> RED.
    @MainActor func testGreenDoesNotOutliveTheServer() async {
        let b = Box()
        b.status = notes("external")
        b.projection.apply(b.status)
        await b.projection.probe()
        XCTAssertEqual(b.values.notesReach, .reachable)
        b.answer = .failure(URLError(.cannotConnectToHost))
        await b.projection.probe()
        XCTAssertEqual(b.values.notesReach, .unknown, "a failed probe clears the green")
        XCTAssertEqual(HintsReadiness.resolve(on: true, b.values), .modelUnconfirmed)
        b.answer = .success(.reachable)
        await b.projection.probe()
        b.projection.beginPass()
        XCTAssertEqual(b.values.notesReach, .unknown, "a new pass starts with nothing confirmed")
        XCTAssertTrue(b.values.notesExternal, "only the answer is cleared")
    }

    /// A settings-only reload re-applies the status without a probe and keeps the answer; a local engine forgets it and is never asked.
    /// Mutations: `apply`, `else if let reach` -> always assign (`values.notesReach = reach ?? .unknown`) -> RED; drop the
    /// `!external` reset -> RED; `probe`, drop the external guard -> RED.
    @MainActor func testApplyKeepsTheAnswerAndALocalEngineIsNeverAsked() async {
        let b = Box()
        b.status = notes("external")
        b.projection.apply(b.status)
        await b.projection.probe()
        b.projection.apply(b.status)
        XCTAssertEqual(b.values.notesReach, .reachable, "a settings-only reload keeps the answer")
        b.status = notes(nil)
        b.projection.apply(b.status)
        XCTAssertEqual(b.values.notesReach, .unknown)
        XCTAssertFalse(b.values.notesExternal)
        let asked = b.asked
        await b.projection.probe()
        XCTAssertEqual(b.asked, asked, "no probe for a local engine")
    }

    /// An older probe that finishes after a newer one (or after a pass began) never overwrites it.
    /// Mutation: `probe`, delete the `guard mine == generation` -> RED (old success restores green over the newer failure);
    /// `beginPass`, drop `generation += 1` -> RED (the pass's clear is overwritten).
    @MainActor func testAnOlderProbeCannotOverwriteANewerOne() async {
        let b = Box()
        b.status = notes("external")
        b.holdAsks = true
        b.projection.apply(b.status)
        let old = Task { @MainActor in await b.projection.probe() }
        await b.settle { b.heldAsks.count == 1 }
        let newer = Task { @MainActor in await b.projection.probe() }
        await b.settle { b.heldAsks.count == 2 }
        b.heldAsks[1].resume(returning: .failure(URLError(.cannotConnectToHost)))
        await newer.value
        XCTAssertEqual(b.values.notesReach, .unknown)
        b.heldAsks[0].resume(returning: .success(.reachable))
        await old.value
        XCTAssertEqual(b.values.notesReach, .unknown, "the older success is superseded")
        XCTAssertEqual(HintsReadiness.resolve(on: true, b.values), .modelUnconfirmed)
        // A pass that begins while a probe is in flight clears for good.
        b.heldAsks = []
        let inFlight = Task { @MainActor in await b.projection.probe() }
        await b.settle { b.heldAsks.count == 1 }
        b.projection.beginPass()
        b.heldAsks[0].resume(returning: .success(.reachable))
        await inFlight.value
        XCTAssertEqual(b.values.notesReach, .unknown, "a probe begun before the pass cannot restore green")
    }

    /// The timer's tick is the same probe, and it re-arms.
    /// Mutation: delete the timer's `await self.probe()` -> RED; the re-arm after it -> RED.
    @MainActor func testTheRecheckTimerProbesAndRearms() async {
        let b = Box()
        b.status = notes("external")
        b.projection.apply(b.status)
        b.projection.armRecheck()
        await b.settle { b.heldSleeps.count == 1 }
        XCTAssertEqual(b.asked, 0, "nothing is asked before the tick")
        b.heldSleeps.removeFirst().resume()
        await b.settle { b.values.notesReach == .reachable }
        XCTAssertEqual(b.asked, 1, "the tick probed")
        XCTAssertEqual(b.values.notesReach, .reachable)
        await b.settle { b.heldSleeps.count == 1 }
        XCTAssertEqual(b.heldSleeps.count, 1, "and armed the next tick")
        b.projection.stopRecheck()
    }

    /// A timer that was replaced or stopped exits before it probes or re-arms anything.
    /// Mutation: delete the timer's generation guard before `probe()` -> RED; `stopRecheck`, drop the `cancel()` -> RED.
    @MainActor func testASupersededTimerExitsQuietly() async {
        let b = Box()
        b.status = notes("external")
        b.projection.apply(b.status)
        b.projection.armRecheck()
        await b.settle { b.heldSleeps.count == 1 }
        b.projection.armRecheck()
        await b.settle { b.heldSleeps.count == 2 }
        b.heldSleeps.removeFirst().resume()
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(b.asked, 0, "the replaced timer does not probe")
        XCTAssertEqual(b.heldSleeps.count, 1, "and did not arm another")
        b.projection.stopRecheck()
        b.heldSleeps.removeFirst().resume()
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(b.asked, 0, "a stopped timer does not probe either")
        XCTAssertTrue(b.heldSleeps.isEmpty)
        b.delay = nil
        b.projection.armRecheck()
        for _ in 0..<20 { await Task.yield() }
        XCTAssertTrue(b.heldSleeps.isEmpty, "no delay, no timer")
    }

    /// The page asks again only while it is on screen with an external engine.
    /// Mutation: drop any of the three conditions -> RED.
    func testRecheckOnlyWhileSettingsShowsAnExternalServer() {
        let ext = notes("external")
        XCTAssertEqual(NotesReachProjection.recheckDelay(visible: true, section: .settings, notes: ext), 30)
        XCTAssertNil(NotesReachProjection.recheckDelay(visible: false, section: .settings, notes: ext))
        XCTAssertNil(NotesReachProjection.recheckDelay(visible: true, section: .meetings, notes: ext))
        XCTAssertNil(NotesReachProjection.recheckDelay(visible: true, section: .settings, notes: notes(nil)))
    }

    /// A reason this app does not know ("not_discovered_yet" included) is never green.
    /// Mutation: `decode`, default -> `.reachable` -> RED.
    func testUnknownReasonsStayNeutral() {
        XCTAssertEqual(decode(#"{"engine":"external","reachable":false,"model":"","reason":"not_discovered_yet"}"#), .unknown)
        XCTAssertEqual(HintsReadiness.resolve(on: true, MeetingSettingsValues(enabled: true, callMode: .ask, apps: [], folderPath: "/", retention: .month, liveCaptions: true, yourName: "", yourNameFallback: "", notesWriter: .ready, notesExternal: true, notesReach: .unknown)), .modelUnconfirmed)
    }

    private func windowSource() throws -> String {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return MeetingWiringTests.stripComments(try String(contentsOf: root.appendingPathComponent("Sources/OxSayDictation/MainWindowSource.swift"), encoding: .utf8))
    }

    /// The window calls the projection at the right moments (what the projection does is tested above, the timer included).
    /// Mutations: drop `beginPass()` from the pass, `notesReach.probe()` after the status, the `keptReach` carry-over, the
    /// re-arm in `schedulePolling` or the stop when the window hides -> RED.
    func testTheWindowDrivesTheProjection() throws {
        let source = try windowSource()
        XCTAssertTrue(source.contains("repeat {\n                notesReach.beginPass()"))
        XCTAssertTrue(source.contains("applyNotesStatus(host.daemonStatus()?.notes)\n                await notesReach.probe()"))
        XCTAssertTrue(source.contains("let keptReach = model.data.meetingSettings.notesReach"))
        XCTAssertTrue(source.contains("pollTask = nil\n        scheduleReachRecheck()"), "every pass and section change re-arms")
        XCTAssertTrue(source.contains("visible = false\n        notesReach.stopRecheck()"), "hiding stops it")
        XCTAssertEqual(source.components(separatedBy: "meetingSettings.notesReach = ").count - 1, 0, "only the projection writes notesReach")
    }
}
