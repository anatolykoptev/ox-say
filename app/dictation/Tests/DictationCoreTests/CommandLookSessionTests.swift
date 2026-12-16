import XCTest
@testable import DictationCore

/// `look` in the command session: the screenshot rides the next turn only, a missing permission or a failed capture is a
/// state line, and nothing is captured while paused or stopped. Fakes only: no screen, no network.
final class CommandLookSessionTests: XCTestCase {
    private final class Locked<T> {
        private let lock = NSLock()
        private var value: T
        init(_ value: T) { self.value = value }
        func with<R>(_ body: (inout T) -> R) -> R { lock.lock(); defer { lock.unlock() }; return body(&value) }
    }

    private final class Client: CommandTurning {
        let scripts: Locked<[[String]]>
        let requests = Locked<[CommandTurnRequest]>([])
        init(_ scripts: [[String]]) { self.scripts = Locked(scripts) }
        func turn(_ request: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error> {
            requests.with { $0.append(request) }
            let lines = scripts.with { $0.isEmpty ? ["done"] : $0.removeFirst() }
            return AsyncThrowingStream { c in
                lines.forEach { c.yield(.line($0)) }
                c.yield(.done(lines: lines.count))
                c.finish()
            }
        }
        var all: [CommandTurnRequest] { requests.with { $0 } }
    }

    /// Runs nothing: the outcome of each turn is scripted.
    private final class Runner: CommandRunner {
        let outcomes: Locked<[RunOutcome]>
        init(_ outcomes: [RunOutcome]) { self.outcomes = Locked(outcomes) }
        func run(lines: AsyncStream<String>) async -> RunOutcome {
            for await _ in lines {}
            return outcomes.with { $0.isEmpty ? .finished([.done(nil)]) : $0.removeFirst() }
        }
    }

    private final class Stop: CommandStopControl {
        let resumes = Locked(0)
        let input = Locked(-TimeInterval.infinity)
        func start() {}
        func finish() {}
        func resume() { resumes.with { $0 += 1 } }
        var lastInput: TimeInterval { input.with { $0 } }
    }

    private let shot = CommandImage(mime: "image/jpeg", data: Data([0xFF, 0xD8, 0xFF, 0xD9]))

    private struct Rig {
        let session: CommandSession
        let client: Client
        let captures: Locked<Int>
        let stop: Stop
    }

    /// `look` gets its result per call from `results` (the last one repeats). `onObserve(n)` runs at the n-th full read.
    private func rig(_ scripts: [[String]], _ outcomes: [RunOutcome], results: [CommandLookResult],
                     look: (@Sendable () async -> CommandLookResult)? = nil,
                     onObserve: @escaping @Sendable (Int) async -> Void = { _ in }) -> Rig {
        let client = Client(scripts), runner = Runner(outcomes), stop = Stop()
        let captures = Locked(0), reads = Locked(0), queue = Locked(results)
        let fake: @Sendable () async -> CommandLookResult = {
            captures.with { $0 += 1 }
            return queue.with { $0.count > 1 ? $0.removeFirst() : $0[0] }
        }
        let clock = Locked(0.0)
        let session = CommandSession(
            client: client, runner: runner,
            observe: {
                let n = reads.with { $0 += 1; return $0 }
                await onObserve(n)
                return CommandObserved(text: "OBS\(n)", hash: n)
            },
            probe: { 0 }, stop: stop,
            clock: { clock.with { $0 } }, sleep: { d in clock.with { $0 += d } },
            look: look ?? fake)
        return Rig(session: session, client: client, captures: captures, stop: stop)
    }

    private let lookTurn: RunOutcome = .finished([.look])

    /// Mutation: session, drop `case .look: wantLook = true` -> no capture, no image -> RED; pass `image: nil` to the
    /// request -> RED.
    func testLookCapturesOnceAndTheNextTurnCarriesTheImageOnly() async {
        let r = rig([["look"], ["press e1"], ["done"]], [lookTurn, .finished([]), .finished([.done(nil)])], results: [.image(shot)])
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .done(nil))
        XCTAssertEqual(r.captures.with { $0 }, 1, "one capture for one look")
        let all = r.client.all
        XCTAssertEqual(all.count, 3)
        XCTAssertNil(all[0].image)
        XCTAssertEqual(all[1].image, shot)
        XCTAssertNil(all[2].image, "an image is sent once, never again")
        XCTAssertEqual(all[1].state, [])
        XCTAssertEqual(all[2].history.first { $0.content.contains(CommandTurnRequest.screenshotMarker) }?.role, "user",
                       "history keeps the marker of the screenshot turn, not its bytes")
        XCTAssertEqual(all[2].history.filter { $0.content.contains(CommandTurnRequest.screenshotMarker) }.count, 1)
    }

    /// Mutation: the `.denied` case, drop the state line -> RED; capture anyway -> captures == 1 -> RED.
    func testDeniedPermissionIsAStateLineAndNoImage() async {
        let r = rig([["look"], ["done"]], [lookTurn, .finished([.done(nil)])], results: [.denied])
        _ = await r.session.run(request: "x")
        XCTAssertEqual(r.client.all[1].state, ["look: screen recording not allowed"])
        XCTAssertNil(r.client.all[1].image)
        XCTAssertEqual(r.client.all.count, 2)
    }

    func testAFailedCaptureIsAStateLineWithTheReason() async {
        let r = rig([["look"], ["done"]], [lookTurn, .finished([.done(nil)])], results: [.failed("no_window")])
        _ = await r.session.run(request: "x")
        XCTAssertEqual(r.client.all[1].state, ["look: no_window"])
        XCTAssertNil(r.client.all[1].image)
    }

    /// The person acts while the next turn is being prepared: nothing is captured until the pause is over. The fake
    /// records how many times the stop layer had been let go when it was called. Mutation: drop both paused guards (the
    /// one before the capture and `capture()`'s own) -> the capture happens at 0 resumes -> RED.
    func testNothingIsCapturedWhilePaused() async {
        let seen = Locked<[Int]>([])
        let box = Locked<(CommandSession, Stop)?>(nil)
        let r = rig([["look"], ["done"]], [lookTurn, .finished([.done(nil)])], results: [],
                    look: { seen.with { $0.append(box.with { $0!.1.resumes.with { $0 } }) }; return .image(self.shot) },
                    onObserve: { n in
                        guard n == 2, let (session, stop) = box.with({ $0 }) else { return }
                        stop.input.with { $0 = 0 }
                        await session.pause()
                    })
        box.with { $0 = (r.session, r.stop) }
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .done(nil))
        XCTAssertEqual(seen.with { $0 }, [1], "captured once, after the pause ended")
        XCTAssertEqual(r.client.all.count, 2)
        XCTAssertEqual(r.client.all[1].image, shot)
        XCTAssertEqual(r.client.all[1].state, [CommandSession.pausedStateLine])
    }

    /// The person acts while the capture is in flight: its result is dropped, and the look is taken again after the pause.
    /// Mutation: session, drop the paused checks after the capture (`capture()`'s and the run loop's) -> the stale image
    /// goes out -> RED.
    func testAPauseDuringTheCaptureDropsItAndLooksAgain() async {
        let calls = Locked(0)
        let box = Locked<(CommandSession, Stop)?>(nil)
        let stale = CommandImage(mime: "image/jpeg", data: Data([0xFF, 0xD8, 1, 0xFF, 0xD9]))
        let r = rig([["look"], ["done"]], [lookTurn, .finished([.done(nil)])], results: [],
                    look: {
                        let n = calls.with { $0 += 1; return $0 }
                        guard n == 1, let (session, stop) = box.with({ $0 }) else { return .image(self.shot) }
                        stop.input.with { $0 = 0 }
                        await session.pause()
                        return .image(stale)
                    })
        box.with { $0 = (r.session, r.stop) }
        let final = await r.session.run(request: "x")
        XCTAssertEqual(final, .done(nil))
        XCTAssertEqual(calls.with { $0 }, 2)
        XCTAssertEqual(r.client.all.count, 2, "the stale image never went out")
        XCTAssertEqual(r.client.all[1].image, shot)
    }

    /// A stop while the capture is in flight cancels it and sends nothing. Mutation: stop(), drop `lookTask?.cancel()`
    /// -> the fake sleeps until its own 6 s limit -> the run ends late -> RED.
    func testStopCancelsACaptureInFlight() async {
        let cancelled = Locked(false), started = Locked(false)
        let r = rig([["look"], ["done"]], [lookTurn], results: [],
                    look: {
                        started.with { $0 = true }
                        let give = Date().addingTimeInterval(6)
                        while !Task.isCancelled, Date() < give { try? await Task.sleep(nanoseconds: 5_000_000) }
                        cancelled.with { $0 = Task.isCancelled }
                        return .image(self.shot)
                    })
        let session = r.session
        let run = Task { await session.run(request: "x") }
        for _ in 0..<600 where !started.with({ $0 }) { try? await Task.sleep(nanoseconds: 5_000_000) }
        let t0 = Date()
        await session.stop(.userStopped)
        let final = await run.value
        XCTAssertEqual(final, .stopped(.userStopped))
        XCTAssertLessThan(Date().timeIntervalSince(t0), 2)
        XCTAssertTrue(cancelled.with { $0 })
        XCTAssertEqual(r.client.all.count, 1, "no turn went out with the dropped image")
    }

    func testTheRequestBodyCarriesTheImageAsBase64() throws {
        let request = CommandTurnRequest(request: "r", observation: "o", state: ["s"], image: shot)
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: request.body) as? [String: Any])
        let image = try XCTUnwrap(object["image"] as? [String: String])
        XCTAssertEqual(image["mime"], "image/jpeg")
        XCTAssertEqual(Data(base64Encoded: image["data"] ?? ""), shot.data)
        XCTAssertEqual(object["request"] as? String, "r")
        let plain = try XCTUnwrap(JSONSerialization.jsonObject(with: CommandTurnRequest(request: "r", observation: "o").body) as? [String: Any])
        XCTAssertNil(plain["image"])
    }

    func testLookParsesAndTakesNoArguments() {
        XCTAssertEqual(try? CommandParser.parse("look").get(), .look)
        XCTAssertEqual(try? CommandParser.parse("- look").get(), .look)
        if case .success = CommandParser.parse("look e1") { XCTFail("look takes no arguments") }
    }
}
