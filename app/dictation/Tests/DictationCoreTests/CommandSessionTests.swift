import XCTest
@testable import DictationCore

/// The command session with a fake client, runner, observer, clock, stop layer and hook runner: no network, no
/// accessibility call, no app.
final class CommandSessionTests: XCTestCase {
    // MARK: fakes

    private final class Locked<T> {
        private let lock = NSLock()
        private var value: T
        init(_ value: T) { self.value = value }
        func with<R>(_ body: (inout T) -> R) -> R { lock.lock(); defer { lock.unlock() }; return body(&value) }
    }

    private enum Script {
        case events([CommandTurnEvent])
        case fail(Error)
        /// Streams the lines, then never ends (until cancelled).
        case hang([String])
    }

    private final class Client: CommandTurning {
        let scripts: Locked<[Script]>
        let requests = Locked<[CommandTurnRequest]>([])
        let onTurn: () -> Void
        init(_ scripts: [Script], onTurn: @escaping () -> Void = {}) { self.scripts = Locked(scripts); self.onTurn = onTurn }

        func turn(_ request: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error> {
            onTurn()
            requests.with { $0.append(request) }
            let script = scripts.with { $0.isEmpty ? Script.events([.done(lines: 0)]) : $0.removeFirst() }
            return AsyncThrowingStream { c in
                switch script {
                case .events(let events): events.forEach { c.yield($0) }; c.finish()
                case .fail(let error): c.finish(throwing: error)
                case .hang(let lines):
                    lines.forEach { c.yield(.line($0)) }
                    // Ends by itself after 6 s so a missing cancel cannot hang the suite; the tests assert a stop ends the run sooner.
                    Task { try? await Task.sleep(nanoseconds: 6_000_000_000); c.finish() }
                }
            }
        }
        var all: [CommandTurnRequest] { requests.with { $0 } }
    }

    private final class Runner: CommandRunner {
        let outcomes: Locked<[RunOutcome]>
        let received = Locked<[[String]]>([])
        let hang: Bool
        init(_ outcomes: [RunOutcome], hang: Bool = false) { self.outcomes = Locked(outcomes); self.hang = hang }

        func run(lines: AsyncStream<String>) async -> RunOutcome {
            var got: [String] = []
            for await line in lines { got.append(line) }
            received.with { $0.append(got) }
            // Only the first run hangs: the test stops it.
            if hang, received.with({ $0.count }) == 1 {
                // Gives up after 6 s so a missing cancel cannot hang the suite; the stop and correction tests assert the run ends
                // in under 2 s, which fails (by assertion) when the runner is not cancelled.
                let give = Date().addingTimeInterval(6)
                while !Task.isCancelled, Date() < give { try? await Task.sleep(nanoseconds: 5_000_000) }
                return .stopped(.focusLost)
            }
            return outcomes.with { $0.isEmpty ? .finished([]) : $0.removeFirst() }
        }
    }

    /// `hash` is the screen's state as a function of how many reads have happened (full reads and probes alike).
    private final class Observer {
        let calls = Locked(0)
        let probes = Locked(0)
        let hash: (Int) -> Int
        let cut: Bool
        let skeleton: ((Int) -> Int)?
        init(hash: @escaping (Int) -> Int = { $0 }, cut: Bool = false, skeleton: ((Int) -> Int)? = nil) {
            self.hash = hash; self.cut = cut; self.skeleton = skeleton
        }
        func observe() async -> CommandObserved {
            let n = calls.with { $0 += 1; return $0 }
            let tick = n + probes.with { $0 }
            return CommandObserved(text: "OBS\(n)", hash: hash(tick), cut: cut, skeleton: skeleton?(tick))
        }
        func probe() async -> Int {
            let p = probes.with { $0 += 1; return $0 }
            return hash(p + calls.with { $0 })
        }
        var count: Int { calls.with { $0 } }
        var probeCount: Int { probes.with { $0 } }
    }

    private final class Clock {
        let state = Locked((now: 0.0, sleeps: [TimeInterval]()))
        var now: TimeInterval { state.with { $0.now } }
        var sleeps: [TimeInterval] { state.with { $0.sleeps } }
        func sleep(_ d: TimeInterval) async { state.with { $0.now += d; $0.sleeps.append(d) } }
    }

    private final class Stop: CommandStopControl {
        let counts = Locked((start: 0, finish: 0))
        func start() { counts.with { $0.start += 1 } }
        func finish() { counts.with { $0.finish += 1 } }
    }

    private final class States {
        let seen = Locked<[SessionState]>([])
        init(_ session: CommandSession) {
            let seen = self.seen
            Task { for await s in session.states { seen.with { $0.append(s) } } }
        }
        var all: [SessionState] { seen.with { $0 } }
        func until(_ condition: @escaping ([SessionState]) -> Bool) async {
            for _ in 0..<600 where !condition(all) { try? await Task.sleep(nanoseconds: 5_000_000) }
        }
    }

    private struct Rig {
        let client: Client, runner: Runner, observer: Observer, clock: Clock, stop: Stop
        let session: CommandSession
        let states: States
    }

    private func rig(_ scripts: [Script], _ outcomes: [RunOutcome] = [], hang: Bool = false,
                     hash: @escaping (Int) -> Int = { $0 }, cut: Bool = false, skeleton: ((Int) -> Int)? = nil, trusted: Bool = true,
                     window: CommandExclusiveWindow? = nil, onTurn: @escaping () -> Void = {}) -> Rig {
        let client = Client(scripts, onTurn: onTurn), runner = Runner(outcomes, hang: hang)
        let observer = Observer(hash: hash, cut: cut, skeleton: skeleton), clock = Clock(), stop = Stop()
        let session = CommandSession(client: client, runner: runner, observe: { await observer.observe() }, probe: { await observer.probe() },
                                     trusted: { trusted }, stop: stop, window: window,
                                     clock: { clock.now }, sleep: { await clock.sleep($0) })
        return Rig(client: client, runner: runner, observer: observer, clock: clock, stop: stop,
                   session: session, states: States(session))
    }

    private func lines(_ l: String..., then end: CommandTurnEvent? = nil) -> Script {
        .events(l.map { .line($0) } + [end ?? .done(lines: l.count)])
    }

    private func user(_ s: String) -> CommandMessage { CommandMessage(role: "user", content: s) }
    private func assistant(_ s: String) -> CommandMessage { CommandMessage(role: "assistant", content: s) }

    // MARK: the loop

    func testAHappyRunStartsStopLayerAndEndsDone() async {
        let r = rig([lines("done : ok")], [.finished([.done("ok")])])
        let final = await r.session.run(request: "do it")
        XCTAssertEqual(final, .done("ok"))
        XCTAssertEqual(r.client.all, [CommandTurnRequest(request: "do it", observation: "OBS1", history: [], state: [])])
        XCTAssertEqual(r.runner.received.with { $0 }, [["done : ok"]])
        XCTAssertEqual(r.stop.counts.with { $0.start }, 1)
        XCTAssertEqual(r.stop.counts.with { $0.finish }, 1)
        await r.states.until { $0.last == .done("ok") }
        XCTAssertEqual(r.states.all, [.idle, .observing, .thinking, .running(0), .done("ok")])
    }

    func testSayLinesAreShownAndTheRunGoesOn() async {
        let r = rig([lines("say : looking"), lines("done")], [.finished([.say("looking")]), .finished([.done(nil)])])
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .done(nil))
        await r.states.until { $0.last == .done(nil) }
        XCTAssertTrue(r.states.all.contains(.said("looking")))
    }

    /// Mutation: putting the observation (or the old one) into the history messages -> RED.
    func testHistoryHoldsOnlyRequestStateAndLinesNeverAnObservation() async {
        let r = rig([lines("press e1"), lines("press e9", "say : x"), lines("press e2"), lines("done")],
                    [.finished([]),
                     .failed(line: "press e9", error: "no such element", notRun: ["say : x"]),
                     .finished([]), .finished([.done(nil)])])
        _ = await r.session.run(request: "do it")
        let requests = r.client.all
        XCTAssertEqual(requests.count, 4)
        XCTAssertEqual(requests[0].history, [])
        XCTAssertEqual(requests[1].history, [user("do it"), assistant("press e1")])
        XCTAssertEqual(requests[2].history, [user("do it"), assistant("press e1"), user("do it"), assistant("press e9\nsay : x")])
        XCTAssertEqual(requests[3].history.suffix(2), [user("failed: press e9: no such element\nnot run: 1 lines\ndo it"),
                                                       assistant("press e2")])
        for request in requests {
            XCTAssertFalse(request.history.contains { $0.content.contains("OBS") }, "an old observation is in the history")
            XCTAssertTrue(request.observation.hasPrefix("OBS"), "the newest observation is in the turn")
        }
        XCTAssertEqual(Set(requests.map(\.observation)).count, 4, "each turn sends its own observation")
    }

    /// Mutation: dropping the `not run` line or the `failed:` prefix -> RED.
    func testAFailureComesBackAsStateLinesInTheNextTurn() async {
        let r = rig([lines("press e9", "press e1", "press e2"), lines("done")],
                    [.failed(line: "press e9", error: "press e9: no such element", notRun: ["press e1", "press e2"]),
                     .finished([.done(nil)])])
        _ = await r.session.run(request: "go")
        XCTAssertEqual(r.client.all[1].state, ["failed: press e9: press e9: no such element", "not run: 2 lines"])
        XCTAssertEqual(r.client.all[1].request, "go")
    }

    func testAnInvalidLineComesBackAsAnInvalidStateLine() async {
        let r = rig([lines("Sure!", "press e1"), lines("done")],
                    [.invalid(line: "Sure!", error: "not a command", notRun: ["press e1"]), .finished([.done(nil)])])
        _ = await r.session.run(request: "go")
        XCTAssertEqual(r.client.all[1].state, ["invalid: Sure!: not a command", "not run: 1 lines"])
    }

    func testAskWaitsForTheAnswerAndResumesWithIt() async {
        let r = rig([lines("ask : which one?"), lines("done")], [.finished([.ask("which one?")]), .finished([.done("fine")])])
        let session = r.session
        let run = Task { await session.run(request: "pick") }
        await r.states.until { $0.contains(.asking("which one?")) }
        XCTAssertTrue(r.states.all.contains(.asking("which one?")))
        XCTAssertEqual(r.client.all.count, 1, "no new turn while the question is open")
        let accepted = await session.answer("the first")
        XCTAssertTrue(accepted)
        let final = await run.value
        XCTAssertEqual(final, .done("fine"))
        XCTAssertEqual(r.client.all[1].request, "the first")
        XCTAssertEqual(r.client.all[1].history, [user("pick"), assistant("ask : which one?")])
        let none = await session.answer("late")
        XCTAssertFalse(none, "nothing is waiting any more")
    }

    func testTheRunEndsAtTheTurnLimit() async {
        let r = rig([], [])
        // Every turn sends a line, finishes without done, and the screen keeps changing.
        r.client.scripts.with { $0 = Array(repeating: lines("press e1"), count: 40) }
        let final = await r.session.run(request: "forever")
        XCTAssertEqual(final, .limit)
        XCTAssertEqual(r.client.all.count, 25)
    }

    // MARK: settle and stuck

    func testSettleWaitsSevenHundredMillisecondsOfCalmPollingEveryHundredFifty() async {
        let r = rig([], hash: { _ in 7 })
        _ = await r.session.settle()
        XCTAssertEqual(r.clock.sleeps.count, 5)
        XCTAssertTrue(r.clock.sleeps.allSatisfy { abs($0 - 0.15) < 1e-9 })
        XCTAssertEqual(r.observer.probeCount, 6)
        XCTAssertEqual(r.observer.count, 1, "polling never walks the tree; one full read ends the settle")
    }

    func testSettleRestartsTheCalmWhenTheScreenChanges() async {
        // The hash changes on the first four readings, then holds: calm starts at the fourth poll (0.45 s).
        let r = rig([], hash: { min($0, 4) })
        _ = await r.session.settle()
        XCTAssertEqual(r.clock.now, 1.2, accuracy: 0.001)
    }

    func testSettleGivesUpAtFiveSeconds() async {
        let r = rig([], hash: { $0 })
        _ = await r.session.settle()
        XCTAssertEqual(r.clock.now, 5.0, accuracy: 0.001)
    }

    /// `wait settle` inside a turn must not read the screen again: the element map of the turn stays fixed.
    /// Mutation: making `SessionSettler.settle` call `settle()` (a full read) -> RED.
    func testWaitSettleInsideATurnDoesNotWalkTheTree() async {
        let r = rig([], hash: { _ in 7 })
        await r.session.settler.settle()
        XCTAssertEqual(r.observer.count, 0)
        XCTAssertEqual(r.observer.probeCount, 6)
    }

    /// An unreliable (cut) hash never counts as "nothing changed".
    func testACutObservationIsNeverStuck() async {
        let r = rig([lines("press e1"), lines("press e1"), lines("press e1"), lines("press e1"), lines("done")],
                    [.finished([]), .finished([]), .finished([]), .finished([]), .finished([.done(nil)])],
                    hash: { _ in 7 }, cut: true)
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done(nil))
        XCTAssertFalse(r.states.all.contains { if case .asking = $0 { return true } else { return false } })
    }

    func testThreeTurnsOfActionsWithAnUnchangedScreenAskTheUser() async {
        let r = rig([lines("press e1"), lines("press e1"), lines("press e1"), lines("done")],
                    [.finished([]), .finished([]), .finished([]), .finished([.done(nil)])], hash: { _ in 7 })
        let session = r.session
        let run = Task { await session.run(request: "go") }
        let stuck = L10nKey.commandStuck.text
        await r.states.until { $0.contains(.asking(stuck)) }
        XCTAssertTrue(r.states.all.contains(.asking(stuck)))
        XCTAssertEqual(r.client.all.count, 3)
        XCTAssertFalse(stuck.isEmpty)
        await session.answer("try the menu")
        _ = await run.value
        XCTAssertEqual(r.client.all[3].request, "try the menu")
    }

    func testAChangeOrAQuietTurnDoesNotCountAsStuck() async {
        // Two unchanged turns, then a changed screen, then turns that ran nothing: never three in a row.
        let r = rig([lines("press e1"), lines("press e1"), lines("press e1"), .events([.done(lines: 0)]), .events([.done(lines: 0)]),
                     .events([.done(lines: 0)]), lines("done")],
                    [.finished([]), .finished([]), .finished([]), .finished([.done(nil)])],
                    hash: { $0 >= 12 ? $0 : 7 })
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done(nil))
        XCTAssertFalse(r.states.all.contains { if case .asking = $0 { return true } else { return false } })
    }

    // MARK: verification and recovery enforced in code

    /// Mutation: ending the run on the first `.done` whatever ran before it (the old behaviour) -> RED.
    func testADoneAfterStateChangingLinesIsDroppedAndTheModelIsToldToVerify() async {
        let r = rig([lines("press e1", "done : ok"), lines("done : ok")],
                    [.finished([.done("ok")]), .finished([.done("ok")])])
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done("ok"))
        XCTAssertEqual(r.client.all.count, 2, "the first done did not end the run")
        XCTAssertEqual(r.client.all[1].state, ["done ignored: verify after acting"])
        XCTAssertEqual(r.client.all[1].observation, "OBS2", "the next turn reads the screen again")
    }

    func testADoneAfterOnlySayLinesOrAloneEndsTheRun() async {
        let r = rig([lines("say : checking", "done : ok")], [.finished([.say("checking"), .done("ok")])])
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done("ok"))
        XCTAssertEqual(r.client.all.count, 1)
    }

    /// A `done` written first, with state-changing lines after it that never ran, still stands alone.
    func testADoneBeforeTheLinesThatNeverRanEndsTheRun() async {
        let r = rig([lines("done : ok", "press e1")], [.finished([.done("ok")])])
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done("ok"))
        XCTAssertEqual(r.client.all.count, 1)
    }

    private func asking(_ r: Rig) -> Bool {
        r.states.all.contains { if case .asking = $0 { return true } else { return false } }
    }

    private let failGo = RunOutcome.failed(line: "press \"Go\"", error: "press \"Go\": no such element", notRun: [])

    /// Mutation: dropping the repeat counter -> the second state line and the question vanish -> RED.
    func testTheSameFailureTwiceEscalatesAndThriceAsksTheUser() async {
        let r = rig([lines("press \"Go\""), lines("press \"Go\""), lines("press \"Go\""), lines("done")],
                    [failGo, failGo, failGo, .finished([.done(nil)])])
        let session = r.session
        let run = Task { await session.run(request: "go") }
        let question = L10nKey.commandRepeated.text
        await r.states.until { $0.contains(.asking(question)) }
        XCTAssertTrue(r.states.all.contains(.asking(question)))
        XCTAssertEqual(r.client.all.count, 3, "no fourth turn is burned before the person answers")
        XCTAssertEqual(r.client.all[1].state.count, 2, "the first failure has only its own lines")
        XCTAssertEqual(r.client.all[2].state.last, "repeated: this failed twice; use a different approach or ask")
        await session.answer("press the other one")
        _ = await run.value
        XCTAssertEqual(r.client.all[3].request, "press the other one")
        XCTAssertEqual(r.client.all[3].state, [])
    }

    /// Mutation: removing `lastFailure = nil` in the `.finished` case -> the second failure is flagged -> RED.
    func testASuccessBetweenTwoIdenticalFailuresRestartsTheCount() async {
        let r = rig([lines("a"), lines("b"), lines("c"), lines("done")],
                    [failGo, .finished([]), failGo, .finished([.done(nil)])])
        _ = await r.session.run(request: "go")
        XCTAssertFalse(r.client.all[3].state.contains { $0.hasPrefix("repeated") })
    }

    func testRepeatsAreMatchedOnNormalizedLinesAndBrokenByADifferentFailure() async {
        let other = RunOutcome.failed(line: "press e2", error: "press e2: action failed", notRun: [])
        let spaced = RunOutcome.failed(line: "PRESS  \"Go\"", error: "press \"Go\": no such element", notRun: [])
        let r = rig([lines("a"), lines("b"), lines("c"), lines("d"), lines("e"), lines("done")],
                    [failGo, spaced, other, failGo, failGo, .finished([.done(nil)])])
        _ = await r.session.run(request: "go")
        XCTAssertEqual(r.client.all[1].state.count, 2)
        XCTAssertEqual(r.client.all[2].state.last, "repeated: this failed twice; use a different approach or ask",
                       "case and spacing do not hide a repeat")
        XCTAssertFalse(r.client.all[3].state.contains { $0.hasPrefix("repeated") }, "a different failure restarts the count")
        XCTAssertFalse(r.client.all[4].state.contains { $0.hasPrefix("repeated") })
        XCTAssertTrue(r.client.all[5].state.contains { $0.hasPrefix("repeated") })
        XCTAssertFalse(asking(r))
    }

    /// A failed first line used to give acted = 0 and so never counted toward stuck.
    /// Mutation: restoring `acted = max(0, ...)` for a failed line -> RED.
    func testFailedFirstLinesOnAnUnchangedScreenCountAsStuckTurns() async {
        func fail(_ n: Int) -> RunOutcome { .failed(line: "press e\(n)", error: "press e\(n): action failed", notRun: []) }
        let r = rig([lines("press e1"), lines("press e2"), lines("press e3"), lines("done")],
                    [fail(1), fail(2), fail(3), .finished([.done(nil)])], hash: { _ in 7 })
        let session = r.session
        let run = Task { await session.run(request: "go") }
        let stuck = L10nKey.commandStuck.text
        await r.states.until { $0.contains(.asking(stuck)) }
        XCTAssertTrue(r.states.all.contains(.asking(stuck)))
        XCTAssertEqual(r.client.all.count, 3)
        await session.answer("again")
        _ = await run.value
    }

    /// Mutation: ignoring `skeleton` (cut disables the check again) -> RED.
    func testACutWalkFallsBackToTheSkeletonForTheStuckCheck() async {
        let r = rig([lines("press e1"), lines("press e1"), lines("press e1"), lines("done")],
                    [.finished([]), .finished([]), .finished([]), .finished([.done(nil)])],
                    hash: { $0 }, cut: true, skeleton: { _ in 5 })
        let session = r.session
        let run = Task { await session.run(request: "go") }
        let stuck = L10nKey.commandStuck.text
        await r.states.until { $0.contains(.asking(stuck)) }
        XCTAssertTrue(r.states.all.contains(.asking(stuck)))
        await session.answer("x")
        _ = await run.value
    }

    func testACutWalkWithAChangingSkeletonIsNotStuck() async {
        let r = rig([lines("press e1"), lines("press e1"), lines("press e1"), lines("press e1"), lines("done")],
                    [.finished([]), .finished([]), .finished([]), .finished([]), .finished([.done(nil)])],
                    hash: { _ in 7 }, cut: true, skeleton: { $0 })
        let final = await r.session.run(request: "go")
        XCTAssertEqual(final, .done(nil))
        XCTAssertFalse(asking(r))
    }

    // MARK: held reasons

    func testModelBusyIsRetriedAfterTwoSecondsUpToThreeTimes() async {
        let busy = Script.events([.held(reason: "model_busy")])
        let r = rig([busy, busy, lines("done")], [.finished([.done(nil)])])
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .done(nil))
        XCTAssertEqual(r.client.all.count, 3)
        XCTAssertEqual(r.clock.sleeps.filter { $0 == 2 }.count, 2)
        await r.states.until { $0.last == .done(nil) }
        XCTAssertEqual(r.states.all.filter { $0 == .busy }.count, 2)
    }

    func testModelBusyGivesUpAfterTheThirdRetry() async {
        let busy = Script.events([.held(reason: "model_busy")])
        let r = rig([busy, busy, busy, busy, busy])
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .failed("model_busy"))
        XCTAssertEqual(r.client.all.count, 4)
        XCTAssertEqual(r.clock.sleeps.filter { $0 == 2 }.count, 3)
    }

    func testMemoryAndNotInstalledEndAtOnceWithoutARetry() async {
        let memory = rig([.events([.held(reason: "memory")])])
        let lowMemory = await memory.session.run(request: "x")
        XCTAssertEqual(lowMemory, .modelUnavailable(L10nKey.commandModelLowMemory.text))
        XCTAssertEqual(memory.client.all.count, 1)
        XCTAssertTrue(memory.clock.sleeps.isEmpty)
        let missing = rig([.events([.held(reason: "not_installed")])])
        let notInstalled = await missing.session.run(request: "x")
        XCTAssertEqual(notInstalled, .modelUnavailable(L10nKey.commandModelNotInstalled.text))
        XCTAssertEqual(missing.client.all.count, 1)
        XCTAssertNotEqual(L10nKey.commandModelLowMemory.text, L10nKey.commandModelNotInstalled.text)
    }

    func testDictationNotesAndCommandWaitOneSecondAndRetryUpToTenTimes() async {
        for reason in ["dictation", "notes", "command"] {
            let held = Script.events([.held(reason: reason)])
            let r = rig([held, held, lines("done")], [.finished([.done(nil)])])
            let final = await r.session.run(request: "x")
            XCTAssertEqual(final, .done(nil), reason)
            XCTAssertEqual(r.clock.sleeps.filter { $0 == 1 }.count, 2, reason)
        }
        let held = Script.events([.held(reason: "dictation")])
        let r = rig(Array(repeating: held, count: 12))
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .failed("dictation"))
        XCTAssertEqual(r.client.all.count, 11)
    }

    func testCommandModeOffIsDisabledAndAnErrorEventFails() async {
        let off = rig([.fail(CommandClientError.disabled)])
        let disabled = await off.session.run(request: "x")
        XCTAssertEqual(disabled, .disabled)
        let timeout = rig([.events([.error("timeout")])])
        let failed = await timeout.session.run(request: "x")
        XCTAssertEqual(failed, .failed("timeout"))
        let down = rig([.fail(CommandClientError.unreachable)])
        let unreachable = await down.session.run(request: "x")
        XCTAssertEqual(unreachable, .failed("unreachable"))
    }

    // MARK: stop and the permission gate

    func testWithoutAccessibilityNothingStarts() async {
        let r = rig([lines("done")], trusted: false)
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .failed("accessibility_off"))
        XCTAssertTrue(r.client.all.isEmpty)
        XCTAssertEqual(r.stop.counts.with { $0.start }, 0)
        XCTAssertEqual(r.observer.count, 0)
    }

    func testAStopMidRunEndsTheSessionAndTheNextOneStartsClean() async {
        let r = rig([.hang(["press e1"]), lines("done")], [.finished([.done(nil)])], hang: true)
        let session = r.session
        let run = Task { await session.run(request: "first") }
        await r.states.until { $0.contains(.running(0)) }
        let stoppedAt = Date()
        await session.stop(.focusLost)
        let final = await run.value
        XCTAssertLessThan(Date().timeIntervalSince(stoppedAt), 2, "the stop must cancel the runner, not wait for its 6 s fallback")
        XCTAssertEqual(final, .stopped(.focusLost))
        XCTAssertEqual(r.stop.counts.with { $0.finish }, 1, "release-all happens through the stop layer's finish")
        let second = await session.run(request: "second")
        XCTAssertEqual(second, .done(nil))
        XCTAssertEqual(r.client.all[1], CommandTurnRequest(request: "second", observation: "OBS2", history: [], state: []))
    }

    func testTakingControlCarriesTheModelMessageIntoTheNextSessionOnly() async {
        let r = rig([lines("press e1"), lines("done"), lines("done")],
                    [.stopped(.userTookControl), .finished([.done(nil)]), .finished([.done(nil)])])
        let first = await r.session.run(request: "first")
        XCTAssertEqual(first, .stopped(.userTookControl))
        _ = await r.session.run(request: "second")
        XCTAssertEqual(r.client.all[1].state, [StopController.modelMessage])
        XCTAssertEqual(r.client.all[1].history, [])
        _ = await r.session.run(request: "third")
        XCTAssertEqual(r.client.all[2].state, [])
    }

    func testAStopWhileAskingEndsTheSession() async {
        let r = rig([lines("ask : q")], [.finished([.ask("q")])])
        let session = r.session
        let run = Task { await session.run(request: "x") }
        await r.states.until { $0.contains(.asking("q")) }
        await session.stop(.userTookControl)
        let final = await run.value
        XCTAssertEqual(final, .stopped(.userTookControl))
    }

    func testAConfirmWaitsForTheUsersAnswerAndAStopAnswersNo() async {
        let r = rig([lines("press e1")], [], hang: true)
        let session = r.session
        let yes = Task { await session.confirm("Press \"Send\"?") }
        await r.states.until { $0.contains(.confirming("Press \"Send\"?")) }
        await session.answerConfirm(true)
        let accepted = await yes.value
        XCTAssertTrue(accepted)
        let run = Task { await session.run(request: "x") }
        await r.states.until { $0.contains(.running(0)) }
        let no = Task { await session.confirm("again?") }
        await r.states.until { $0.contains(.confirming("again?")) }
        await session.stop(.focusLost)
        let refused = await no.value
        XCTAssertFalse(refused)
        _ = await run.value
    }

    // MARK: correction

    /// A correction mid-run drops what was queued, keeps what ran, and reaches the model in the next turn without a
    /// restart. Mutation: not cancelling the runner (lines keep running) or not adding the text to the request -> RED.
    func testACorrectionMidRunReachesTheNextTurnAndKeepsTheHistory() async {
        let r = rig([.hang(["press e1"]), lines("done")], [.finished([.done(nil)])], hang: true)
        let session = r.session
        let run = Task { await session.run(request: "write a mail") }
        await r.states.until { $0.contains(.running(0)) }
        let correctedAt = Date()
        let taken = await session.correct("to Anna, not Bob")
        XCTAssertTrue(taken)
        let final = await run.value
        XCTAssertLessThan(Date().timeIntervalSince(correctedAt), 2, "the correction must cancel the runner, not wait for its 6 s fallback")
        XCTAssertEqual(final, .done(nil))
        XCTAssertEqual(r.client.all.count, 2)
        XCTAssertEqual(r.client.all[1].request, "write a mail\ncorrection: to Anna, not Bob")
        XCTAssertEqual(r.client.all[1].history, [user("write a mail"), assistant("press e1")])
        XCTAssertEqual(r.client.all[1].state, ["corrected: lines still queued were dropped"])
        XCTAssertEqual(r.observer.count, 2, "one observation per turn, none extra for the correction")
        XCTAssertEqual(r.stop.counts.with { $0.start }, 1, "no restart")
    }

    func testACorrectionWhileAskingIsTheAnswerAndOutsideARunItIsRefused() async {
        let r = rig([lines("ask : q"), lines("done")], [.finished([.ask("q")]), .finished([.done(nil)])])
        let none = await r.session.correct("x")
        XCTAssertFalse(none)
        let session = r.session
        let run = Task { await session.run(request: "go") }
        await r.states.until { $0.contains(.asking("q")) }
        let taken = await session.correct("the first")
        XCTAssertTrue(taken)
        _ = await run.value
        XCTAssertEqual(r.client.all[1].request, "the first")
    }

    // MARK: the exclusive window

    private final class HookLog: HookRunner, @unchecked Sendable {
        let events = Locked<[String]>([])
        func run(_ command: String, timeout: TimeInterval) async -> HookResult {
            events.with { $0.append(command) }
            return .exited(0)
        }
    }

    private final class SlowHook: HookRunner, @unchecked Sendable {
        func run(_ command: String, timeout: TimeInterval) async -> HookResult {
            try? await Task.sleep(nanoseconds: 5_000_000_000)
            return .exited(0)
        }
    }

    /// A stop does not wait out the start hook. Mutation: awaiting `ready.value` directly -> the run lasts the 5 s -> RED.
    func testAStopDoesNotWaitForASlowStartHook() async {
        let window = CommandExclusiveWindow(hooks: { ("START", "") }, runner: SlowHook(), sleep: { _ in
            try? await Task.sleep(nanoseconds: 60_000_000_000)
        }, log: { _ in })
        let r = rig([lines("done")], [.finished([.done(nil)])], window: window)
        let session = r.session
        let started = Date()
        let run = Task { await session.run(request: "x") }
        await r.states.until { $0.contains(.observing) }
        await session.stop(.userStopped)
        let final = await run.value
        XCTAssertEqual(final, .stopped(.userStopped))
        XCTAssertLessThan(Date().timeIntervalSince(started), 2)
    }

    func testTheStartHookRunsBeforeTheFirstTurnAndOnlyOncePerWindow() async {
        let hooks = HookLog()
        let window = CommandExclusiveWindow(hooks: { ("START", "END") }, runner: hooks, sleep: { _ in
            try? await Task.sleep(nanoseconds: 60_000_000_000)
        }, log: { _ in })
        let r = rig([lines("press e1"), lines("done")], [.finished([]), .finished([.done(nil)])],
                    window: window, onTurn: { hooks.events.with { $0.append("turn") } })
        _ = await r.session.run(request: "x")
        XCTAssertEqual(hooks.events.with { $0 }, ["START", "turn", "turn"])
    }
}
