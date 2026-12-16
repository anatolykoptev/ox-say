import Foundation

/// What the screen looked like when it was read: the text the model sees and a hash of the accessibility tree, which
/// the session compares to tell whether anything changed.
public struct CommandObserved: Equatable {
    public var text: String
    public var hash: Int
    /// A limit stopped the walk: the hash covers a different prefix of the tree each time, so it proves nothing.
    public var cut: Bool
    /// What survives a cut walk (window title, focused element, top-level count); the stuck check uses it in place of
    /// `hash` when `cut`. Nil: no fallback, a cut read proves nothing.
    public var skeleton: Int?
    public init(text: String, hash: Int, cut: Bool = false, skeleton: Int? = nil) {
        self.text = text
        self.hash = hash
        self.cut = cut
        self.skeleton = skeleton
    }

    /// The hash the stuck check compares: the full one, or the skeleton of a cut read; nil when neither is reliable.
    fileprivate var stuckHash: Int? { cut ? skeleton : hash }
}

/// Where a command session is, for the UI. `failed` carries a reason code, not a sentence: `model_busy`, `dictation`,
/// `notes`, `command`, `superseded`, `timeout`, `truncated`, `model_error`, `interrupted`, `unreachable`,
/// `accessibility_off`.
public enum SessionState: Equatable {
    case idle
    case observing
    case thinking
    /// The model's line number (from 0) that has just arrived and is going to the runner.
    case running(Int)
    /// The model is held by another client; the turn is retried.
    case busy
    /// A `say` line, shown once its turn has run.
    case said(String)
    /// The model asked; `answer(_:)` continues the run.
    case asking(String)
    /// A confirm is waiting; `answerConfirm(_:)` settles it.
    case confirming(String)
    case done(String?)
    case stopped(StopReason)
    case failed(String)
    /// The model cannot be used; the text is the localized reason.
    case modelUnavailable(String)
    case disabled
    case limit
}

/// One command run: the turn loop (look, ask the model, run its lines, look again), its history and state lines, the
/// settle wait, the stuck check, the held reasons and the stop. All time goes through `clock` and `sleep`. Requests,
/// observations, lines, questions and answers are never logged here.
public actor CommandSession {
    public static let maxTurns = 25
    public static let settlePoll: TimeInterval = 0.15
    public static let settleQuiet: TimeInterval = 0.7
    public static let settleMax: TimeInterval = 5
    public static let stuckTurns = 3
    /// Reason codes carried by `.failed`.
    enum FailureCode {
        static let unreachable = "unreachable"
    }
    static let busyRetries = 3, busyWait: TimeInterval = 2
    static let waitRetries = 10, waitWait: TimeInterval = 1

    /// Every state the session passes through, for the UI. One consumer.
    public nonisolated let states: AsyncStream<SessionState>
    private let emit: AsyncStream<SessionState>.Continuation

    private let client: CommandTurning
    private let runner: CommandRunner
    private let observe: @Sendable () async -> CommandObserved
    private let probe: @Sendable () async -> Int
    private let trusted: () -> Bool
    private let stopControl: CommandStopControl?
    private let window: CommandExclusiveWindow?
    private let clock: () -> TimeInterval
    private let sleep: (TimeInterval) async -> Void
    private let events: ScreenEventSource?

    private var running = false
    private var stopReason: StopReason?
    private var carriedState: [String] = []
    private var correction: String?
    private var prepWaiter: CheckedContinuation<Void, Never>?
    private var turnTask: Task<Attempt, Never>?
    private var runnerTask: Task<RunOutcome, Never>?
    private var answerWaiter: CheckedContinuation<String?, Never>?
    private var confirmWaiter: CheckedContinuation<Bool, Never>?

    /// - Parameters:
    ///   - observe: one full read of the screen. Must not be main-actor bound: it can take a second, and the pill and
    ///     the stop button live on the main thread.
    ///   - probe: a cheap read (no tree walk) whose value changes when the screen does; only the settle wait polls it.
    public init(client: CommandTurning, runner: CommandRunner, observe: @escaping @Sendable () async -> CommandObserved,
                probe: @escaping @Sendable () async -> Int,
                trusted: @escaping () -> Bool = { true }, stop: CommandStopControl? = nil,
                window: CommandExclusiveWindow? = nil,
                clock: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1e9)) },
                events: ScreenEventSource? = nil) {
        (states, emit) = AsyncStream.makeStream(of: SessionState.self, bufferingPolicy: .bufferingNewest(16))
        self.client = client
        self.runner = runner
        self.observe = observe
        self.probe = probe
        self.trusted = trusted
        self.stopControl = stop
        self.window = window
        self.clock = clock
        self.sleep = sleep
        self.events = events
        emit.yield(.idle)
    }

    /// The executor's `Settler`: `wait settle` in a line settles through the session.
    public nonisolated var settler: Settler { SessionSettler(session: self) }

    // MARK: the UI's and the stop layer's entry points

    /// The user answers a question the model asked (`asking`). False when none is waiting.
    @discardableResult
    public func answer(_ text: String) -> Bool {
        guard let waiter = answerWaiter else { return false }
        answerWaiter = nil
        waiter.resume(returning: text)
        return true
    }

    /// The executor's confirm gate: shows `confirming(question)` and waits for `answerConfirm`. A stop answers no.
    public func confirm(_ question: String) async -> Bool {
        guard stopReason == nil else { return false }
        emit.yield(.confirming(question))
        return await withCheckedContinuation { confirmWaiter = $0 }
    }

    public func answerConfirm(_ yes: Bool) {
        guard let waiter = confirmWaiter else { return }
        confirmWaiter = nil
        waiter.resume(returning: yes)
    }

    /// The person types or says something while the run goes: lines not yet run are dropped (lines already run stay
    /// run), and the text reaches the model in the NEXT turn as a correction of the task. No restart, and no
    /// observation beyond that turn's own. While a question is open it is simply the answer. False when nothing runs.
    @discardableResult
    public func correct(_ text: String) -> Bool {
        guard running, stopReason == nil else { return false }
        if answer(text) { return true }
        correction = (correction.map { $0 + "\n" } ?? "") + text
        turnTask?.cancel()
        runnerTask?.cancel()
        confirmWaiter?.resume(returning: false)
        confirmWaiter = nil
        return true
    }

    /// Ends the run with `reason` (wire it to the stop layer's `onStop`). Ignored when nothing runs.
    public func stop(_ reason: StopReason) {
        guard running, stopReason == nil else { return }
        stopReason = reason
        turnTask?.cancel()
        runnerTask?.cancel()
        finishPrep()
        answerWaiter?.resume(returning: nil)
        answerWaiter = nil
        confirmWaiter?.resume(returning: false)
        confirmWaiter = nil
    }

    /// Waits for the screen to settle, at most 5 s. The cheap probe is polled every 150 ms from the start the whole
    /// time, and the wait ends at whichever comes first: (a) the probe unchanged for 700 ms, the old rule, or (b) with
    /// an event source, a 150 ms quiet gap after the last notification. So it is never slower than polling alone, an
    /// app that posts none or floods them settles as before, and (b) can end the wait while a quiet async load is
    /// still pending: that is the intended trade, (a) stays the safety net. No tree walk, and the element map of the
    /// running turn is untouched: this is what `wait settle` inside a turn calls.
    public func waitCalm() async {
        let start = clock()
        let signal = SettleSignal()
        let clock = self.clock
        let end = events?.begin(onEvent: { signal.mark(clock()) })
        defer { end?() }
        let gate = SettleGate(start: start)
        var seen = await probe()
        var changed = clock()
        while true {
            if clock() - changed >= Self.settleQuiet - 1e-9 { return }
            switch gate.step(now: clock(), lastEvent: signal.latest, cancelled: stopReason != nil || Task.isCancelled) {
            case .settled, .cancelled: return
            case .wait(let d):
                await sleep(d)
                let next = await probe()
                if next != seen { changed = clock() }
                seen = next
            }
        }
    }

    /// After a turn: wait for calm, then ONE full read. Its result is the next turn's observation, never the map of a
    /// turn that is still running.
    public func settle() async -> CommandObserved {
        await waitCalm()
        return await observe()
    }

    // MARK: the run

    private enum Attempt {
        case ran(lines: [String], outcome: RunOutcome)
        case held(String)
        case error(String)
        case disabled
        case unreachable
        case cancelled
    }

    private enum TurnEnd {
        case ran(lines: [String], outcome: RunOutcome)
        case end(SessionState)
    }

    /// Runs `request` to its end and returns the final state.
    public func run(request: String) async -> SessionState {
        guard !running else { return .failed("busy") }
        guard trusted() else {
            emit.yield(.failed("accessibility_off"))
            return .failed("accessibility_off")
        }
        running = true
        stopReason = nil
        var requestText = request
        var stateLines = carriedState
        carriedState = []
        var history: [CommandMessage] = []
        var pending: CommandObserved?
        var unchanged = 0
        var lastFailure: (key: String, count: Int)?
        var final = SessionState.limit
        stopControl?.start()

        turns: for _ in 0..<Self.maxTurns {
            if let reason = stopReason { final = .stopped(reason); break }
            // The start hook runs while the screen is read; a stop does not wait for it.
            let ready = await window?.turn()
            emit.yield(.observing)
            let before: CommandObserved
            if let pending { before = pending } else { before = await observe() }
            pending = nil
            if let ready { await prepared(ready) }
            if let reason = stopReason { final = .stopped(reason); break }

            // A correction that came between turns (during the settle) joins this turn's request.
            if let text = correction { correction = nil; requestText += "\ncorrection: " + text }
            let body = CommandTurnRequest(request: requestText, observation: before.text, history: history, state: stateLines)
            let end = await turn(body)
            let lines: [String], outcome: RunOutcome
            switch end {
            case .end(let state): final = state; break turns
            case .ran(let l, let o): (lines, outcome) = (l, o)
            }
            if let reason = stopReason { final = .stopped(reason); break }

            if let text = correction {
                // The unrun lines are gone; the model hears the person next turn, with what already ran in its history.
                correction = nil
                history.append(CommandMessage(role: "user", content: (stateLines + [requestText]).joined(separator: "\n")))
                history.append(CommandMessage(role: "assistant", content: lines.joined(separator: "\n")))
                requestText += "\ncorrection: " + text
                stateLines = ["corrected: lines still queued were dropped"]
                pending = nil
                unchanged = 0
                continue turns
            }

            history.append(CommandMessage(role: "user", content: (stateLines + [requestText]).joined(separator: "\n")))
            history.append(CommandMessage(role: "assistant", content: lines.joined(separator: "\n")))
            stateLines = []

            var acted = lines.count
            var repeated = false
            switch outcome {
            case .stopped(let reason):
                final = .stopped(reason)
                break turns
            case .failed(let line, let error, let notRun):
                stateLines = ["failed: \(line): \(error)", "not run: \(notRun.count) lines"]
                // A failed line is an attempt even when it was the first: it counts toward the stuck check.
                acted = max(1, lines.count - notRun.count - 1)
                repeated = noteFailure(line: line, error: error, into: &lastFailure, state: &stateLines)
            case .invalid(let line, let error, let notRun):
                stateLines = ["invalid: \(line): \(error)", "not run: \(notRun.count) lines"]
                acted = 0
                repeated = noteFailure(line: line, error: error, into: &lastFailure, state: &stateLines)
            case .finished(var events):
                lastFailure = nil
                acted = max(0, lines.count - events.count)
                if let index = events.firstIndex(where: { if case .done = $0 { return true } else { return false } }),
                   Self.changesState(before: lines) {
                    // `done` stands alone: it is not accepted in the reply that acted. Observe again and say so.
                    events.remove(at: index)
                    stateLines = [Self.doneIgnored]
                }
                var asked: String?
                for event in events {
                    switch event {
                    case .say(let text): emit.yield(.said(text))
                    case .done(let result):
                        final = .done(result)
                        break turns
                    case .ask(let question):
                        asked = question
                    }
                    if asked != nil { break }
                }
                if let asked {
                    guard let answer = await ask(asked) else { final = .stopped(stopReason ?? .focusLost); break turns }
                    requestText = answer
                    unchanged = 0
                    continue turns
                }
            }

            let after = await settle()
            if let reason = stopReason { final = .stopped(reason); break }
            pending = after
            let comparable = after.cut == before.cut && after.stuckHash != nil && after.stuckHash == before.stuckHash
            unchanged = (acted >= 1 && comparable) ? unchanged + 1 : 0
            if repeated || unchanged >= Self.stuckTurns {
                let question = repeated ? L10nKey.commandRepeated.text : L10nKey.commandStuck.text
                guard let answer = await ask(question) else { final = .stopped(stopReason ?? .focusLost); break }
                requestText = answer
                stateLines = []
                pending = nil
                unchanged = 0
                lastFailure = nil
            }
        }

        await window?.turn()
        if case .stopped(.userTookControl) = final { carriedState = [StopController.modelMessage] }
        stopControl?.finish()
        emit.yield(final)
        running = false
        return final
    }

    /// Waits for the start hook, but never past a stop.
    private func prepared(_ ready: Task<Void, Never>) async {
        guard stopReason == nil else { return }
        await withCheckedContinuation { (waiter: CheckedContinuation<Void, Never>) in
            prepWaiter = waiter
            Task { await ready.value; self.finishPrep() }
        }
    }

    private func finishPrep() {
        prepWaiter?.resume()
        prepWaiter = nil
    }

    /// Ends the exclusive-model window now (the app quits, or command mode is turned off).
    public func endWindow() async { await window?.closeNow() }

    static let doneIgnored = "done ignored: verify after acting"
    static let repeatedFailure = "repeated: this failed twice; use a different approach or ask"

    /// Counts consecutive identical failures (same line and error, case and spacing folded). The second adds a state
    /// line; true on the third, when the session asks the person instead of burning turns.
    private func noteFailure(line: String, error: String, into last: inout (key: String, count: Int)?,
                             state: inout [String]) -> Bool {
        let key = [line, error].map { $0.lowercased().split(whereSeparator: \.isWhitespace).joined(separator: " ") }
            .joined(separator: "\u{1}")
        let count = last?.key == key ? last!.count + 1 : 1
        last = (key, count)
        if count == 2 { state.append(Self.repeatedFailure) }
        return count >= 3
    }

    /// Whether a line before the first `done` changes the screen: anything but `say`, `ask` and `wait`.
    static func changesState(before lines: [String]) -> Bool {
        for line in lines {
            guard case .success(let command) = CommandParser.parse(line.trimmingCharacters(in: .whitespacesAndNewlines)) else { continue }
            switch command {
            case .done: return false
            case .say, .ask, .wait: continue
            default: return true
            }
        }
        return false
    }

    private func ask(_ question: String) async -> String? {
        guard stopReason == nil else { return nil }
        emit.yield(.asking(question))
        return await withCheckedContinuation { answerWaiter = $0 }
    }

    /// One turn: the model call, with its held reasons retried or ended as the user-facing states say.
    private func turn(_ body: CommandTurnRequest) async -> TurnEnd {
        var busy = 0, waited = 0
        while true {
            emit.yield(.thinking)
            switch await attempt(body) {
            case .ran(let lines, let outcome): return .ran(lines: lines, outcome: outcome)
            case .disabled: return .end(.disabled)
            case .unreachable: return .end(.failed(FailureCode.unreachable))
            case .error(let code): return .end(.failed(code))
            case .cancelled: return .end(.stopped(stopReason ?? .focusLost))
            case .held(let reason):
                switch reason {
                case "model_busy":
                    busy += 1
                    if busy > Self.busyRetries { return .end(.failed(reason)) }
                    emit.yield(.busy)
                    await sleep(Self.busyWait)
                case "memory": return .end(.modelUnavailable(L10nKey.commandModelLowMemory.text))
                case "not_installed": return .end(.modelUnavailable(L10nKey.commandModelNotInstalled.text))
                case "dictation", "notes", "command":
                    waited += 1
                    if waited > Self.waitRetries { return .end(.failed(reason)) }
                    await sleep(Self.waitWait)
                default: return .end(.failed(reason))
                }
                if let stopReason { return .end(.stopped(stopReason)) }
            }
        }
    }

    /// One call to the model; its lines go to the runner as they arrive.
    private func attempt(_ body: CommandTurnRequest) async -> Attempt {
        let task = Task { await self.stream(body) }
        turnTask = task
        let result = await task.value
        turnTask = nil
        runnerTask = nil
        return result
    }

    private func stream(_ body: CommandTurnRequest) async -> Attempt {
        let (lineStream, lineSink) = AsyncStream.makeStream(of: String.self)
        var sent: [String] = []
        var closing: CommandTurnEvent?
        do {
            for try await event in client.turn(body) {
                switch event {
                case .line(let line):
                    if runnerTask == nil {
                        let runner = self.runner
                        runnerTask = Task { await runner.run(lines: lineStream) }
                    }
                    emit.yield(.running(sent.count))
                    sent.append(line)
                    lineSink.yield(line)
                default:
                    closing = event
                }
            }
        } catch let error as CommandClientError {
            lineSink.finish()
            _ = await runnerTask?.value
            return error == .disabled ? .disabled : .unreachable
        } catch {
            lineSink.finish()
            _ = await runnerTask?.value
            return (stopReason != nil || (Task.isCancelled && correction == nil)) ? .cancelled : .unreachable
        }
        lineSink.finish()
        let outcome = await runnerTask?.value
        if stopReason != nil { return .cancelled }
        if correction != nil { return .ran(lines: sent, outcome: outcome ?? .finished([])) }
        if Task.isCancelled { return .cancelled }
        switch closing {
        case .held(let reason) where sent.isEmpty: return .held(reason)
        case .error(let code): return .error(code)
        default: return .ran(lines: sent, outcome: outcome ?? .finished([]))
        }
    }
}

/// `Settler` over a session.
public struct SessionSettler: Settler {
    let session: CommandSession
    public func settle() async { await session.waitCalm() }
}
