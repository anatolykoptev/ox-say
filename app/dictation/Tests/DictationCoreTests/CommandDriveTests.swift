import XCTest
@testable import DictationCore

final class CommandDriveTests: XCTestCase {
    private func ok(_ args: [String], file: StaticString = #filePath, line: UInt = #line) -> CommandDriveArgs? {
        switch CommandDriveArgs.parse(args) {
        case .success(let parsed): return parsed
        case .failure(let error): XCTFail("unexpected \(error)", file: file, line: line); return nil
        }
    }

    private func fail(_ args: [String]) -> CommandDriveArgs.UsageError? {
        if case .failure(let error) = CommandDriveArgs.parse(args) { return error }
        XCTFail("expected a usage error for \(args)")
        return nil
    }

    func testDefaults() {
        let parsed = ok(["--command-drive", "open", "Terminal"])
        XCTAssertEqual(parsed?.request, "open Terminal")
        XCTAssertNil(parsed?.daemon)
        XCTAssertEqual(parsed?.timeout, 120)
        XCTAssertEqual(parsed?.confirm, false)
    }

    func testOptionsAnywhereAndJoinedRequest() {
        let parsed = ok(["open", "--command-drive", "--daemon", "http://127.0.0.1:8195", "--timeout", "30.5",
                         "--confirm", "yes", "Terminal"])
        XCTAssertEqual(parsed?.request, "open Terminal")
        XCTAssertEqual(parsed?.daemon, URL(string: "http://127.0.0.1:8195"))
        XCTAssertEqual(parsed?.timeout, 30.5)
        XCTAssertEqual(parsed?.confirm, true)
    }

    func testTraceFlagIsOptIn() {
        XCTAssertEqual(ok(["--command-drive", "x"])?.trace, false)
        let parsed = ok(["--command-drive", "--trace", "open", "Notes"])
        XCTAssertEqual(parsed?.trace, true)
        XCTAssertEqual(parsed?.request, "open Notes")
    }

    func testDoubleDashEndsOptions() {
        XCTAssertEqual(ok(["--command-drive", "--", "--confirm", "x"])?.request, "--confirm x")
    }

    func testUsageErrors() {
        XCTAssertEqual(fail(["--command-drive"]), .missingRequest)
        XCTAssertEqual(fail(["--command-drive", "  "]), .missingRequest)
        XCTAssertEqual(fail(["--command-drive", "x", "--daemon"]), .missingValue("--daemon"))
        XCTAssertEqual(fail(["--command-drive", "x", "--timeout"]), .missingValue("--timeout"))
        XCTAssertEqual(fail(["--command-drive", "--bogus", "x"]), .unknownOption("--bogus"))
        XCTAssertEqual(fail(["--command-drive", "--daemon", "127.0.0.1:8195", "x"]), .badDaemon("127.0.0.1:8195"))
        XCTAssertEqual(fail(["--command-drive", "--daemon", "ftp://h", "x"]), .badDaemon("ftp://h"))
        XCTAssertEqual(fail(["--command-drive", "--timeout", "0", "x"]), .badTimeout("0"))
        XCTAssertEqual(fail(["--command-drive", "--timeout", "soon", "x"]), .badTimeout("soon"))
        XCTAssertEqual(fail(["--command-drive", "--timeout", "nan", "x"]), .badTimeout("nan"))
        XCTAssertEqual(fail(["--command-drive", "--confirm", "maybe", "x"]), .badConfirm("maybe"))
    }

    func testConfirmMatchParsesAndConflictsWithYes() {
        XCTAssertNil(ok(["--command-drive", "x"])?.confirmMatch)
        XCTAssertEqual(ok(["--command-drive", "--confirm-match", "Test Room", "x"])?.confirmMatch, "Test Room")
        XCTAssertEqual(fail(["--command-drive", "--confirm-match"]), .missingValue("--confirm-match"))
        XCTAssertEqual(fail(["--command-drive", "--confirm-match", "  ", "x"]), .badConfirmMatch)
        XCTAssertEqual(fail(["--command-drive", "--confirm", "yes", "--confirm-match", "a", "x"]), .confirmConflict)
        XCTAssertEqual(fail(["--command-drive", "--confirm-match", "a", "--confirm", "yes", "x"]), .confirmConflict)
        XCTAssertNotNil(ok(["--command-drive", "--confirm", "no", "--confirm-match", "a", "x"]))
    }

    func testAnswerApprovesOnlyMatchingQuestion() {
        let match = ok(["--command-drive", "--confirm-match", "Test  room", "x"])!
        XCTAssertTrue(match.answers(confirm: "Send this to the \"TEST\n ROOM\" chat?"))
        XCTAssertFalse(match.answers(confirm: "Send this to the \"Other\" chat?"))
        XCTAssertTrue(ok(["--command-drive", "--confirm", "yes", "x"])!.answers(confirm: "anything"))
        XCTAssertFalse(ok(["--command-drive", "x"])!.answers(confirm: "anything"))
    }

    func testConfirmDecisionEvent() {
        XCTAssertEqual(CommandDriveTrace.confirmDecision(question: "Send?", approved: false, tMs: 4),
                       #"{"approved":false,"question":"Send?","state":"confirm_decision","t_ms":4}"#)
    }

    func testTraceLinesCarryPayloadNotScreen() {
        XCTAssertEqual(CommandDriveTrace.line(.running(2), tMs: 5), #"{"line":2,"state":"running","t_ms":5}"#)
        XCTAssertEqual(CommandDriveTrace.line(.said("a/b"), tMs: 1), #"{"state":"said","t_ms":1,"text":"a/b"}"#)
        XCTAssertEqual(CommandDriveTrace.line(.done(nil), tMs: 1), #"{"state":"done","t_ms":1}"#)
        XCTAssertEqual(CommandDriveTrace.line(.stopped(.focusLost), tMs: 1), #"{"reason":"focusLost","state":"stopped","t_ms":1}"#)
        XCTAssertEqual(CommandDriveTrace.line(.failed("unreachable"), tMs: 1), #"{"reason":"unreachable","state":"failed","t_ms":1}"#)
        XCTAssertEqual(CommandDriveTrace.line(.confirming("Delete?"), tMs: 1), #"{"question":"Delete?","state":"confirming","t_ms":1}"#)
        XCTAssertEqual(CommandDriveTrace.event("ask_unanswered", tMs: 3, ["question": "q"]),
                       #"{"question":"q","state":"ask_unanswered","t_ms":3}"#)
    }

    func testExitCodes() {
        XCTAssertEqual(CommandDriveTrace.exitCode(for: .done("x")), 0)
        XCTAssertEqual(CommandDriveTrace.exitCode(for: .done(nil)), 0)
        for state: SessionState in [.stopped(.userStopped), .failed("x"), .disabled, .limit, .modelUnavailable("m")] {
            XCTAssertEqual(CommandDriveTrace.exitCode(for: state), 1)
        }
    }
}
