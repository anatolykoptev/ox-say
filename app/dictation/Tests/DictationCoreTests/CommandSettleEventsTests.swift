import XCTest
@testable import DictationCore

/// `CommandSession.waitCalm` with a fake event source and a fake clock: notifications end the wait one quiet gap after
/// the last one; no notification at all falls back to the probe poll; the source is always torn down.
final class CommandSettleEventsTests: XCTestCase {
    private final class Lock<T> {
        private var value: T
        private let lock = NSLock()
        init(_ v: T) { value = v }
        func with<R>(_ f: (inout T) -> R) -> R { lock.lock(); defer { lock.unlock() }; return f(&value) }
    }

    /// Fires `events` (clock times) from inside the fake sleep, at exactly their time; `every` fires forever.
    private final class World: ScreenEventSource, @unchecked Sendable {
        let state = Lock((now: 0.0, begins: 0, ends: 0, probes: 0, pending: [TimeInterval](), nextEvery: 0.0))
        var onEvent: (@Sendable () -> Void)?
        let available: Bool
        let every: TimeInterval?
        let probeChanges: Bool
        init(events: [TimeInterval] = [], every: TimeInterval? = nil, available: Bool = true, probeChanges: Bool = false) {
            self.available = available; self.every = every; self.probeChanges = probeChanges
            state.with { $0.pending = events; $0.nextEvery = every ?? .infinity }
        }
        var now: TimeInterval { state.with { $0.now } }
        var begins: Int { state.with { $0.begins } }
        var ends: Int { state.with { $0.ends } }
        var probes: Int { state.with { $0.probes } }
        func begin(onEvent: @escaping @Sendable () -> Void) -> (@Sendable () -> Void)? {
            guard available else { return nil }
            state.with { $0.begins += 1 }
            self.onEvent = onEvent
            return { [self] in state.with { $0.ends += 1 } }
        }
        func sleep(_ d: TimeInterval) async {
            let target = now + d
            while true {
                let next: TimeInterval? = state.with { s in
                    var c = s.pending.first
                    return min(c ?? .infinity, s.nextEvery)
                }
                guard let t = next, t <= target + 1e-12 else { break }
                state.with { s in s.now = max(s.now, t); if s.pending.first == t { s.pending.removeFirst() } else if let e = every { s.nextEvery = t + e } }
                onEvent?()
            }
            state.with { $0.now = target }
        }
        func probe() async -> Int { state.with { $0.probes += 1; return probeChanges ? $0.probes : 7 } }
    }

    private func session(_ w: World, source: Bool = true) -> CommandSession {
        CommandSession(client: NoClient(), runner: NoRunner(), observe: { CommandObserved(text: "", hash: 0) },
                       probe: { await w.probe() }, clock: { w.now }, sleep: { await w.sleep($0) },
                       events: source ? w : nil)
    }

    private struct NoClient: CommandTurning {
        func turn(_ request: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error> { AsyncThrowingStream { $0.finish() } }
    }
    private struct NoRunner: CommandRunner {
        func run(lines: AsyncStream<String>) async -> RunOutcome { .finished([]) }
    }

    func testSettlesAQuietGapAfterTheLastNotificationWithoutProbing() async {
        let w = World(events: [0.05, 0.12])
        await session(w).waitCalm()
        XCTAssertEqual(w.now, 0.27, accuracy: 1e-9, "was a flat 0.75 s of polling")
        XCTAssertEqual(w.probes, 3, "the probe is read all along; it is the safety net")
        XCTAssertEqual(w.begins, 1)
        XCTAssertEqual(w.ends, 1)
    }

    /// Mutation: starting the poll only after a silence window (the 1.05 s behaviour) -> RED.
    func testNoNotificationIsNeverSlowerThanThePollAlone() async {
        let w = World()
        await session(w).waitCalm()
        XCTAssertEqual(w.now, 0.75, accuracy: 1e-9, "same as without a source")
        XCTAssertEqual(w.probes, 6, "same probe count as without a source")
        XCTAssertEqual(w.ends, 1)
    }

    func testASourceThatCannotStartPollsAtOnce() async {
        let w = World(available: false)
        await session(w).waitCalm()
        XCTAssertEqual(w.now, 0.75, accuracy: 1e-9)
        XCTAssertEqual(w.probes, 6)
    }

    /// A flood of notifications (a clock, a progress bar) never reaches a quiet gap; the stable probe settles it at the
    /// old 0.75 s. Mutation: not polling the probe once a notification has arrived (the 5 s cap) -> RED.
    func testAFloodWithAStableProbeSettlesAsTheOldPollDid() async {
        let w = World(every: 0.1)
        await session(w).waitCalm()
        XCTAssertEqual(w.now, 0.75, accuracy: 1e-6)
        XCTAssertLessThanOrEqual(w.probes, 8, "the sleeps shorten to the quiet gap's edge, so a probe or two more than the poll alone")
        XCTAssertEqual(w.ends, 1)
    }

    func testTheCapHoldsAndTearsDownWhileNotificationsAndTheProbeNeverStop() async {
        let w = World(every: 0.1, probeChanges: true)
        await session(w).waitCalm()
        XCTAssertEqual(w.now, 5, accuracy: 1e-6)
        XCTAssertEqual(w.ends, 1)
    }

    /// Mutation: not passing the task's cancellation to the gate -> the wait runs on (now > 0) -> RED.
    func testACancelledWaitEndsAtOnceAndTearsDown() async {
        let w = World()
        let s = session(w)
        let t = Task { await s.waitCalm() }
        t.cancel()
        await t.value
        XCTAssertEqual(w.now, 0, accuracy: 1e-9)
        XCTAssertLessThanOrEqual(w.probes, 1)
        XCTAssertEqual(w.begins, w.ends)
    }
}
