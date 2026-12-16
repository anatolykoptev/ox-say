import XCTest
@testable import DictationCore

final class CommandExclusiveWindowTests: XCTestCase {
    /// A scheduler the test drives: `sleep` suspends until `advance` passes its deadline.
    private actor Scheduler {
        private var now: TimeInterval = 0
        private var waiters: [(deadline: TimeInterval, continuation: CheckedContinuation<Void, Never>)] = []
        func sleep(_ d: TimeInterval) async {
            let deadline = now + d
            await withCheckedContinuation { waiters.append((deadline, $0)) }
        }
        func advance(by d: TimeInterval) async {
            // A sleeper started by the last turn registers on its own task: let it, so its deadline counts from now.
            try? await Task.sleep(nanoseconds: 30_000_000)
            now += d
            let due = waiters.filter { $0.deadline <= now }
            waiters.removeAll { $0.deadline <= now }
            due.forEach { $0.continuation.resume() }
            // Let the woken tasks and the hook they queue run.
            for _ in 0..<20 { await Task.yield() }
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
    }

    private final class Hooks: HookRunner, @unchecked Sendable {
        private let lock = NSLock()
        private var _ran: [(String, TimeInterval)] = []
        var result = HookResult.exited(0)
        var ran: [String] { lock.lock(); defer { lock.unlock() }; return _ran.map(\.0) }
        var timeouts: [TimeInterval] { lock.lock(); defer { lock.unlock() }; return _ran.map(\.1) }
        func run(_ command: String, timeout: TimeInterval) async -> HookResult {
            lock.lock(); _ran.append((command, timeout)); lock.unlock()
            return result
        }
    }

    private final class Log: @unchecked Sendable {
        private let lock = NSLock()
        private var _lines: [String] = []
        var lines: [String] { lock.lock(); defer { lock.unlock() }; return _lines }
        func add(_ l: String) { lock.lock(); _lines.append(l); lock.unlock() }
    }

    private func make(start: String = "PAUSE-IT", end: String = "RESUME-IT") -> (CommandExclusiveWindow, Hooks, Scheduler, Log) {
        let hooks = Hooks(), scheduler = Scheduler(), log = Log()
        let window = CommandExclusiveWindow(hooks: { (start, end) }, runner: hooks,
                                            sleep: { await scheduler.sleep($0) }, log: { log.add($0) })
        return (window, hooks, scheduler, log)
    }

    func testTheStartHookRunsOnceAtTheFirstTurnOfTheWindow() async {
        let (window, hooks, _, _) = make()
        await window.turn().value
        await window.turn().value
        await window.turn().value
        XCTAssertEqual(hooks.ran, ["PAUSE-IT"])
        XCTAssertEqual(hooks.timeouts, [10])
    }

    /// Mutation: hold 600 -> 60 turns the 599 s check red; ending at the first turn instead of the last turns the
    /// extension test red.
    func testTheEndHookRunsTenMinutesAfterTheLastTurn() async {
        let (window, hooks, scheduler, _) = make()
        await window.turn().value
        await scheduler.advance(by: 599)
        XCTAssertEqual(hooks.ran, ["PAUSE-IT"], "not yet")
        await scheduler.advance(by: 1)
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT"])
    }

    func testANewTurnExtendsTheWindowAndNeverRestartsIt() async {
        let (window, hooks, scheduler, _) = make()
        await window.turn().value
        await scheduler.advance(by: 400)
        await window.turn().value
        await scheduler.advance(by: 400) // 800 s from the first turn, 400 from the last
        XCTAssertEqual(hooks.ran, ["PAUSE-IT"])
        await scheduler.advance(by: 200)
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT"], "ten minutes after the LAST turn, and once")
        await scheduler.advance(by: 5_000)
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT"])
    }

    func testATurnAfterTheEndOpensAFreshWindow() async {
        let (window, hooks, scheduler, _) = make()
        await window.turn().value
        await scheduler.advance(by: 600)
        await window.turn().value
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT", "PAUSE-IT"])
    }

    func testATimedOutHookDoesNotStopTheWindowAndOnlyTheStatusIsLogged() async {
        let (window, hooks, scheduler, log) = make(start: "SECRET-START-CMD", end: "SECRET-END-CMD")
        hooks.result = .timedOut
        await window.turn().value
        await scheduler.advance(by: 600)
        XCTAssertEqual(hooks.ran, ["SECRET-START-CMD", "SECRET-END-CMD"])
        XCTAssertEqual(log.lines, ["command hook start: timed out", "command hook end: timed out"])
    }

    /// Quitting inside the window runs the end hook once; without `closeNow` it would never run.
    func testCloseNowRunsTheEndHookOnceAndNothingWhenClosed() async {
        let (window, hooks, scheduler, _) = make()
        await window.closeNow()
        XCTAssertTrue(hooks.ran.isEmpty, "a closed window has no end hook to run")
        await window.turn().value
        await window.closeNow()
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT"])
        await scheduler.advance(by: 5_000)
        XCTAssertEqual(hooks.ran, ["PAUSE-IT", "RESUME-IT"], "the expiry does not run it a second time")
    }

    func testNoHooksNothingRuns() async {
        let (window, hooks, scheduler, log) = make(start: "", end: "")
        await window.turn().value
        await scheduler.advance(by: 600)
        XCTAssertTrue(hooks.ran.isEmpty)
        XCTAssertTrue(log.lines.isEmpty)
    }

    // MARK: the real runner and the settings

    func testTheShellRunnerReportsTheExitStatusAndKillsAHungHook() async {
        let runner = ShellHookRunner()
        let exited = await runner.run("exit 3", timeout: 5)
        XCTAssertEqual(exited, .exited(3))
        let started = Date()
        let hung = await runner.run("sleep 30", timeout: 0.3)
        XCTAssertEqual(hung, .timedOut)
        XCTAssertLessThan(Date().timeIntervalSince(started), 5)
    }

    /// A hook's children die with it. Mutation: killing only the shell (kill(pid)) leaves the sleeper -> RED.
    func testATimedOutHooksChildrenAreKilledToo() async throws {
        let marker = NSTemporaryDirectory() + "hook-child-\(UUID().uuidString)"
        _ = await ShellHookRunner().run("(sleep 2; touch \(marker)) & wait", timeout: 0.3)
        try await Task.sleep(nanoseconds: 2_600_000_000)
        XCTAssertFalse(FileManager.default.fileExists(atPath: marker), "the background child outlived the hook")
    }

    func testTheSettingsAreEmptyByDefaultAndRoundTrip() {
        let d = UserDefaults(suiteName: "CommandExclusiveWindowTests-\(UUID().uuidString)")!
        XCTAssertEqual(CommandModeSettings.startHook(d), "")
        XCTAssertEqual(CommandModeSettings.endHook(d), "")
        CommandModeSettings.setStartHook("a", d)
        CommandModeSettings.setEndHook("b", d)
        XCTAssertEqual(CommandModeSettings.startHook(d), "a")
        XCTAssertEqual(CommandModeSettings.endHook(d), "b")
        XCTAssertEqual(CommandModeSettings.startHookKey, "commandModeStartHook")
        XCTAssertEqual(CommandModeSettings.endHookKey, "commandModeEndHook")
    }
}
