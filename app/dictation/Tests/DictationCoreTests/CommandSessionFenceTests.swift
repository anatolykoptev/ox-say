import XCTest
@testable import DictationCore

/// The run generation: every input aimed at a run carries the generation it was issued for, and the session drops what
/// is not current. Mutation for all: `CommandSession.admits`, `return true` first -> the stale-input tests go RED.
final class CommandSessionFenceTests: XCTestCase {
    private final class Locked<T> {
        private let lock = NSLock()
        private var value: T
        init(_ value: T) { self.value = value }
        func with<R>(_ body: (inout T) -> R) -> R { lock.lock(); defer { lock.unlock() }; return body(&value) }
    }

    /// Streams `lines`, then (after `late`'s delay, ignoring any cancel) its lines, then ends. `late` nil: ends at once;
    /// `hang`: never ends by itself (a 6 s cap keeps a missing cancel from hanging the suite).
    private struct Script {
        var lines: [String] = []
        var late: [String] = []
        var hang = false
    }

    private final class Client: CommandTurning {
        let scripts: Locked<[Script]>
        let requests = Locked<[CommandTurnRequest]>([])
        init(_ scripts: [Script]) { self.scripts = Locked(scripts) }
        func turn(_ request: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error> {
            requests.with { $0.append(request) }
            let script = scripts.with { $0.isEmpty ? Script() : $0.removeFirst() }
            return AsyncThrowingStream { c in
                script.lines.forEach { c.yield(.line($0)) }
                if script.hang {
                    Task { try? await Task.sleep(nanoseconds: 6_000_000_000); c.finish() }
                } else if !script.late.isEmpty {
                    Task {
                        try? await Task.sleep(nanoseconds: 300_000_000)
                        script.late.forEach { c.yield(.line($0)) }
                        c.yield(.done(lines: script.lines.count + script.late.count))
                        c.finish()
                    }
                } else {
                    c.yield(.done(lines: script.lines.count))
                    c.finish()
                }
            }
        }
        var count: Int { requests.with { $0.count } }
    }

    /// Collects each turn's lines; the run ends on the first `.done` outcome it is given.
    private final class Runner: CommandRunner {
        let received = Locked<[[String]]>([])
        let outcomes: Locked<[RunOutcome]>
        init(_ outcomes: [RunOutcome] = []) { self.outcomes = Locked(outcomes) }
        func run(lines: AsyncStream<String>) async -> RunOutcome {
            var got: [String] = []
            for await line in lines { got.append(line) }
            received.with { $0.append(got) }
            return outcomes.with { $0.isEmpty ? .finished([.done(nil)]) : $0.removeFirst() }
        }
    }

    private func session(_ scripts: [Script], _ runner: Runner = Runner()) -> (CommandSession, Client) {
        let client = Client(scripts)
        // The pause timer sleeps until cancelled and time stands still, so a paused run stays paused until resumed.
        let session = CommandSession(client: client, runner: runner, observe: { CommandObserved(text: "OBS", hash: 1) },
                                     probe: { 0 }, clock: { 0 }, sleep: { _ in
            while !Task.isCancelled { try? await Task.sleep(nanoseconds: 2_000_000) }
        })
        return (session, client)
    }

    private func until(_ what: String, file: StaticString = #filePath, line: UInt = #line, _ condition: () -> Bool) async {
        for _ in 0..<400 where !condition() { try? await Task.sleep(nanoseconds: 5_000_000) }
        XCTAssertTrue(condition(), what, file: file, line: line)
    }

    private func states(_ session: CommandSession) -> Locked<[SessionState]> {
        let seen = Locked<[SessionState]>([])
        Task { for await s in session.states { seen.with { $0.append(s) } } }
        return seen
    }

    // MARK: a stale spoken correction

    /// A backend that holds its first `correct` back, as a slow serial channel would, then forwards it with the stamp
    /// the driver gave it.
    private final class SlowCorrectBackend: CommandSessionBackend {
        let inner: CommandSession
        let held = Locked(true)
        init(_ inner: CommandSession) { self.inner = inner }
        var states: AsyncStream<SessionState> { inner.states }
        func run(request: String, generation: Int) async -> SessionState { await inner.run(request: request, generation: generation) }
        func answer(_ text: String, generation: Int) async -> Bool { await inner.answer(text, generation: generation) }
        func answerConfirm(_ yes: Bool, generation: Int) async { await inner.answerConfirm(yes, generation: generation) }
        func stop(_ reason: StopReason) async { await inner.stop(reason) }
        func resume(generation: Int) async { await inner.resume(generation: generation) }
        func correct(_ text: String, generation: Int) async -> Bool { await inner.correct(text, generation: generation) }
        func correct(_ text: String, replacing: Bool, generation: Int) async -> Bool {
            while held.with({ $0 }) { try? await Task.sleep(nanoseconds: 5_000_000) }
            return await inner.correct(text, replacing: replacing, generation: generation)
        }
    }

    /// The #846 class: a spoken correction queued behind a slow call, then a stop and a new task; when the correction
    /// finally arrives it must not touch the new run. Mutation: `admits` -> true: the new run's turn is cancelled and a
    /// second request carries the correction -> RED. Mutation: driver `generation += 1` in `stopNow`/`start` dropped
    /// -> the stamp equals the new run's -> RED.
    @MainActor
    func testAStaleQueuedSpokenCorrectionNeverReachesTheNextRun() async {
        let (inner, client) = session([Script(lines: ["press e1"], hang: true), Script(lines: ["press e2"], hang: true)])
        let backend = SlowCorrectBackend(inner)
        let driver = CommandSessionDriver(backend: backend)
        driver.submit("first")
        await until("run 1 is on") { client.count == 1 }
        driver.correct("wrong app", replacing: false)   // queued behind nothing yet, but held in the backend
        driver.stop()
        try? await Task.sleep(nanoseconds: 150_000_000)
        driver.submit("second")
        await until("run 2 is on") { client.count == 2 }
        backend.held.with { $0 = false }   // the old correction arrives now
        try? await Task.sleep(nanoseconds: 300_000_000)
        XCTAssertEqual(client.count, 2, "the stale correction cancelled nothing and started no turn")
        XCTAssertFalse(client.requests.with { $0 }.contains { $0.request.contains("wrong app") })
        let dropped = await inner.staleDropped
        XCTAssertEqual(dropped, 1)
        await inner.stop(.userStopped)
        driver.close()
    }

    // MARK: a late answer

    /// A confirm or ask answer from run 1 arrives while run 2 waits on its own question. Mutation: `admits` -> true ->
    /// run 2's question is answered by run 1's answer -> RED.
    func testALateAnswerFromTheEarlierRunIsIgnoredByTheNextOne() async {
        let (session, _) = session([Script(lines: ["press e1"], hang: true), Script(lines: ["press e2"], hang: true)])
        let seen = states(session)
        let first = Task { await session.run(request: "one", generation: 1) }
        await until("run 1") { seen.with { $0.contains(.running(0)) } }
        await session.stop(.userStopped)
        _ = await first.value
        let second = Task { await session.run(request: "two", generation: 2) }
        await until("run 2") { seen.with { $0.filter { $0 == .running(0) }.count == 2 } }
        let resolved = Locked<Bool?>(nil)
        Task { let yes = await session.confirm("send it?"); resolved.with { $0 = yes } }
        await until("confirm is up") { seen.with { $0.contains(.confirming("send it?")) } }
        await session.answerConfirm(true, generation: 1)
        try? await Task.sleep(nanoseconds: 150_000_000)
        XCTAssertNil(resolved.with { $0 }, "run 1's yes did not answer run 2's question")
        await session.answerConfirm(true, generation: 2)
        await until("the current answer lands") { resolved.with { $0 } == true }
        let taken = await session.correct("late words", generation: 1)
        XCTAssertFalse(taken)
        await session.stop(.userStopped)
        _ = await second.value
    }

    // MARK: lines of a cancelled turn

    /// A turn cancelled by a correction whose stream goes on writing: the late line is not run. Mutation: drop the
    /// `!Task.isCancelled` / generation guard in `stream` -> the runner gets both lines -> RED.
    func testLinesStreamedByACancelledTurnAreNotRun() async {
        let runner = Runner([.finished([]), .finished([.done(nil)])])
        let (session, client) = session([Script(lines: ["press e1"], late: ["press LATE"]), Script()], runner)
        let seen = states(session)
        let run = Task { await session.run(request: "go", generation: 1) }
        await until("first line") { seen.with { $0.contains(.running(0)) } }
        let taken = await session.correct("not that", generation: 1)
        XCTAssertTrue(taken)
        _ = await run.value
        XCTAssertEqual(runner.received.with { $0 }.first, ["press e1"], "the cancelled turn's late line never reached the runner")
        XCTAssertEqual(client.count, 2)
        let dropped = await session.staleDropped
        XCTAssertEqual(dropped, 1)
    }

    // MARK: resume

    /// "Continue now" of run 1 does not release run 2's pause. Mutation: `admits` -> true -> run 2 resumes -> RED.
    func testAResumeFromTheEarlierRunDoesNotResumeTheNextOne() async {
        let (session, client) = session([Script(lines: ["press e1"], hang: true), Script(lines: ["press e2"], hang: true), Script()])
        let seen = states(session)
        let first = Task { await session.run(request: "one", generation: 1) }
        await until("run 1") { seen.with { $0.contains(.running(0)) } }
        await session.stop(.userStopped)
        _ = await first.value
        let second = Task { await session.run(request: "two", generation: 2) }
        await until("run 2") { client.count == 2 }
        await session.pause()
        await until("paused") { seen.with { $0.contains(.paused) } }
        await session.resume(generation: 1)
        try? await Task.sleep(nanoseconds: 200_000_000)
        XCTAssertEqual(client.count, 2, "run 2 is still paused")
        await session.resume(generation: 2)
        await until("the current resume goes on") { client.count == 3 }
        _ = await second.value
    }

    // MARK: one retire path

    /// A stop resolves every waiter at once: the question, the confirm and the run itself. Bounded: a continuation left
    /// pending fails by assertion. Mutation: `retire`, drop the confirmWaiter or answerWaiter resume -> RED.
    func testAStopLeavesNoContinuationPending() async {
        let (session, _) = session([Script(lines: ["ask : q"])], Runner([.finished([.ask("q")])]))
        let seen = states(session)
        let run = Task { await session.run(request: "go", generation: 1) }
        await until("asking") { seen.with { $0.contains(.asking("q")) } }
        let confirmed = Locked<Bool?>(nil)
        Task { let yes = await session.confirm("ok?"); confirmed.with { $0 = yes } }
        await until("confirm is up") { seen.with { $0.contains(.confirming("ok?")) } }
        await session.stop(.userStopped)
        await until("confirm resolved") { confirmed.with { $0 } == false }
        let ended = Locked<SessionState?>(nil)
        Task { let s = await run.value; ended.with { $0 = s } }
        await until("run ended") { ended.with { $0 } == .stopped(.userStopped) }
        let late = await session.answer("x", generation: 1)
        XCTAssertFalse(late, "nothing is left to answer")
    }
}
