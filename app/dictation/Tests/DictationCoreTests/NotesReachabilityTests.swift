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

    private func windowSource() throws -> String {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return MeetingWiringTests.stripComments(try String(contentsOf: root.appendingPathComponent("Sources/OxSayDictation/MainWindowSource.swift"), encoding: .utf8))
    }

    /// The projection is the one writer: a status that is not external forgets the answer, a new answer replaces it, none
    /// keeps it; the probe runs once per pass, after the status, and only for an external engine.
    /// Mutations: drop `notesReach = .unknown`, drop the `engine == "external"` guard of the probe, drop the pass's
    /// `probeNotesReachability()` call, or apply the answer elsewhere than `applyNotesStatus` -> RED.
    func testTheProbeRidesTheNotesStatusProjection() throws {
        let source = try windowSource()
        XCTAssertTrue(source.contains("await status.value"))
        XCTAssertTrue(source.contains("applyNotesStatus(host.daemonStatus()?.notes)\n                await probeNotesReachability()"))
        XCTAssertTrue(source.contains("if !external {\n            model.data.meetingSettings.notesReach = .unknown\n        } else if let reach {\n            model.data.meetingSettings.notesReach = reach\n        }"))
        XCTAssertTrue(source.contains("guard let notes = host.daemonStatus()?.notes, notes.engine == \"external\" else { return }"))
        XCTAssertEqual(source.components(separatedBy: "notesReach = ").count - 1, 2, "one writer: only the projection assigns notesReach")
        XCTAssertEqual(source.components(separatedBy: "notesModelReachability()").count - 1, 1, "one probe call")
    }
}
