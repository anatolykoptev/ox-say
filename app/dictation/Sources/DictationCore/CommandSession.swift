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

/// What a `look` got: the image, no permission (nothing was captured, nothing prompted), or a reason code.
public enum CommandLookResult: Equatable {
    case image(CommandImage)
    case denied
    case failed(String)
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
    /// The person has the mouse or keyboard; the run continues after a quiet moment (or `resume()`).
    case paused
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
    /// Say-only turns in a row on an unchanged screen that end the run (or one repeating the same say).
    public static let idleTurnLimit = 2
    /// Reason codes carried by `.failed`.
    enum FailureCode {
        static let unreachable = "unreachable"
    }
    static let busyRetries = 3, busyWait: TimeInterval = 2
    static let waitRetries = 10, waitWait: TimeInterval = 1
    /// How long the person must leave the mouse and keyboard alone before the run takes over again.
    public static let pauseQuiet: TimeInterval = 1.5
    /// A pause longer than this ends the run (`StopReason.pauseTimeout`).
    public static let pauseLimit: TimeInterval = 120
    /// The state lines of a `look` that produced no image: the permission is off (never prompted), or why it failed.
    public static let lookDeniedStateLine = "look: screen recording not allowed"
    static func lookFailedStateLine(_ reason: String) -> String { "look: \(reason)" }
    /// The state line the model gets with the first turn after a pause.
    public static let pausedStateLine =
        "paused: the user acted; earlier actions may have changed the screen — verify before repeating anything"
    /// With a pause that cut a turn short: what the model queued but did not get to run.
    public static let droppedStateLine = "paused: lines still queued were dropped"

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
    private let frontApp: () -> String?
    private let clock: () -> TimeInterval
    private let sleep: (TimeInterval) async -> Void
    private let events: ScreenEventSource?
    private let look: (@Sendable () async -> CommandLookResult)?

    private var running = false
    /// The run generation inputs must carry (see `admits`); `Self.closed` between runs and after a stop.
    private var generation = CommandSession.closed
    /// The highest generation a run has been given, for the unstamped `run(request:)`.
    private var issued = 0
    /// Inputs and streamed lines dropped for a stale generation. A count only, never their content.
    public private(set) var staleDropped = 0
    static let closed = -1
    private var stopReason: StopReason?
    private var correction: String?
    private var prepWaiter: CheckedContinuation<Void, Never>?
    private var turnTask: Task<Attempt, Never>?
    private var runnerTask: Task<RunOutcome, Never>?
    private var lookTask: Task<CommandLookResult, Never>?
    private var answerWaiter: CheckedContinuation<String?, Never>?
    private var confirmWaiter: CheckedContinuation<Bool, Never>?

    /// How a pause ended.
    private enum PauseEnd { case resumed, timedOut, stopped }
    private var paused = false
    private var pausedAt: TimeInterval = 0
    private var pausedApp: String?
    private var pauseEnd: PauseEnd?
    private var pauseWaiter: CheckedContinuation<PauseEnd, Never>?
    /// The one quiet-period timer; it lives only while paused.
    private var quietTask: Task<Void, Never>?

    /// - Parameters:
    ///   - observe: one full read of the screen. Must not be main-actor bound: it can take a second, and the pill and
    ///     the stop button live on the main thread.
    ///   - frontApp: the frontmost app's name; a pause that ends in a different app asks before going on.
    ///   - look: one screenshot of the frontmost window, taken after the model wrote `look`. Never called while paused or
    ///     stopped; a stop or a pause cancels it and drops its result. Nil: `look` answers as not allowed.
    ///   - probe: a cheap read (no tree walk) whose value changes when the screen does; only the settle wait polls it.
    public init(client: CommandTurning, runner: CommandRunner, observe: @escaping @Sendable () async -> CommandObserved,
                probe: @escaping @Sendable () async -> Int,
                trusted: @escaping () -> Bool = { true }, stop: CommandStopControl? = nil,
                window: CommandExclusiveWindow? = nil, frontApp: @escaping () -> String? = { nil },
                clock: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1e9)) },
                events: ScreenEventSource? = nil, look: (@Sendable () async -> CommandLookResult)? = nil) {
        (states, emit) = AsyncStream.makeStream(of: SessionState.self, bufferingPolicy: .bufferingNewest(16))
        self.client = client
        self.runner = runner
        self.observe = observe
        self.probe = probe
        self.trusted = trusted
        self.stopControl = stop
        self.window = window
        self.frontApp = frontApp
        self.clock = clock
        self.sleep = sleep
        self.events = events
        self.look = look
        emit.yield(.idle)
    }

    /// The executor's `Settler`: `wait settle` in a line settles through the session.
    public nonisolated var settler: Settler { SessionSettler(session: self) }

    // MARK: the UI's and the stop layer's entry points

    /// Whether an input issued for run `generation` still belongs to the run that goes. A stale one is counted, not applied.
    private func admits(_ stamp: Int) -> Bool {
        if stamp == generation { return true }
        if generation != Self.closed { staleDropped += 1 } // another run is live; between runs there is simply nothing to drop
        return false
    }

    /// The stamped entry points: what the driver sends, each tagged with the generation it was issued for.
    @discardableResult
    public func answer(_ text: String, generation stamp: Int) -> Bool { admits(stamp) && answer(text) }
    public func answerConfirm(_ yes: Bool, generation stamp: Int) { if admits(stamp) { answerConfirm(yes) } }
    @discardableResult
    public func correct(_ text: String, replacing: Bool, generation stamp: Int) -> Bool {
        admits(stamp) && correct(text, replacing: replacing)
    }
    @discardableResult
    public func correct(_ text: String, generation stamp: Int) -> Bool { correct(text, replacing: false, generation: stamp) }
    public func resume(generation stamp: Int) { if admits(stamp) { resume() } }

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
        guard stopReason == nil, !paused else { return false }
        return await askYesNo(question)
    }

    /// Yes/No buttons. Unlike `confirm`, usable while a pause is being resolved (the question is part of it).
    private func askYesNo(_ question: String) async -> Bool {
        guard stopReason == nil else { return false }
        stopControl?.waiting(true)
        defer { stopControl?.waiting(false) }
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
    /// `replacing` (a spoken "no, I mean ...") drops the correction still waiting for its turn instead of adding to it;
    /// empty text then only clears it and cancels nothing.
    @discardableResult
    public func correct(_ text: String, replacing: Bool) -> Bool {
        guard running, stopReason == nil else { return false }
        // A lone spoken marker ("scratch that."): clear what is queued, cancel nothing.
        if replacing, text.isEmpty { correction = nil; return true }
        if answer(text) { return true }
        correction = replacing ? text : (correction.map { $0 + "\n" } ?? "") + text
        turnTask?.cancel()
        runnerTask?.cancel()
        confirmWaiter?.resume(returning: false)
        confirmWaiter = nil
        return true
    }

    /// A typed correction (adds to the queued one).
    @discardableResult
    public func correct(_ text: String) -> Bool { correct(text, replacing: false) }

    /// Ends the run with `reason` (wire it to the stop layer's `onStop`). Ignored when nothing runs.
    public func stop(_ reason: StopReason) {
        guard running, stopReason == nil else { return }
        stopReason = reason
        retire()
    }

    /// The one retire path (a stop, and the end of every run): closes the generation so nothing issued for this run
    /// lands anywhere else, cancels what is in flight and resolves every pending continuation.
    private func retire() {
        generation = Self.closed
        turnTask?.cancel()
        runnerTask?.cancel()
        lookTask?.cancel()
        finishPrep()
        answerWaiter?.resume(returning: nil)
        answerWaiter = nil
        confirmWaiter?.resume(returning: false)
        confirmWaiter = nil
        endPause(.stopped)
    }

    /// The person took the mouse or keyboard (wire it to the stop layer's `onPause`): nothing more is posted, the lines
    /// still queued are dropped, the model call of the turn is cancelled, and the run waits for the person to let go.
    /// Ignored while a question waits for its answer (reaching for its button is not a pause) and when nothing runs.
    public func pause() async {
        guard !paused else { return }
        // Rejected: the stop layer must not stay paused (its halted flag would keep the executor from posting).
        guard running, stopReason == nil, answerWaiter == nil, confirmWaiter == nil else {
            stopControl?.resume()
            return
        }
        paused = true
        pauseEnd = nil
        pausedAt = clock()
        pausedApp = frontApp()
        turnTask?.cancel()
        runnerTask?.cancel()
        lookTask?.cancel()
        quietTask = Task { await self.watchQuiet() }
        emit.yield(.paused)
        finishPrep() // a pause must not wait for the start hook
        _ = await window?.turn()
    }

    /// "Continue now": ends a pause without waiting for the quiet.
    public func resume() {
        endPause(.resumed)
    }

    /// The single timer of a pause: sleeps until the person has been quiet for `pauseQuiet` (judged from the stop
    /// layer's last input, so input restarts it without a new task) or the pause has lasted `pauseLimit`.
    private func watchQuiet() async {
        while !Task.isCancelled {
            let now = clock()
            let left = Self.pauseLimit - (now - pausedAt)
            if left <= 1e-9 { endPause(.timedOut); return }
            let quiet = Self.pauseQuiet - (now - max(pausedAt, stopControl?.lastInput ?? -.infinity))
            if quiet <= 1e-9 { endPause(.resumed); return }
            await sleep(min(quiet, left))
        }
    }

    private func endPause(_ end: PauseEnd) {
        guard paused, pauseEnd == nil else { return }
        pauseEnd = end
        quietTask?.cancel()
        quietTask = nil
        pauseWaiter?.resume(returning: end)
        pauseWaiter = nil
    }

    private func clearPause() {
        paused = false
        pauseEnd = nil
        pausedApp = nil
        quietTask?.cancel()
        quietTask = nil
    }

    private enum PauseResult {
        case none, resumed
        case ended(SessionState)
    }

    /// Waits out a pause, if one is on. `resumed`: the stop layer is let go and the run goes on (the caller observes
    /// afresh and tells the model). A different frontmost app than at the pause asks first and goes on only on yes.
    private func resolvePause() async -> PauseResult {
        guard paused else { return .none }
        let end: PauseEnd
        if let done = pauseEnd { end = done } else { end = await withCheckedContinuation { pauseWaiter = $0 } }
        switch end {
        case .stopped:
            clearPause()
            return .ended(.stopped(stopReason ?? .userStopped))
        case .timedOut:
            clearPause()
            return .ended(.stopped(.pauseTimeout))
        case .resumed:
            if let was = pausedApp, let now = frontApp(), now != was {
                guard await askYesNo(L10nKey.commandPauseAskApp.text(now)) else {
                    clearPause()
                    return .ended(.stopped(stopReason ?? .userStopped))
                }
                stopControl?.adoptFrontmost()
            }
            clearPause()
            stopControl?.resume()
            _ = await window?.turn()
            return .resumed
        }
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
            switch gate.step(now: clock(), lastEvent: signal.latest, cancelled: stopReason != nil || Task.isCancelled || paused) {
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
    /// turn that is still running. A pause during the wait skips the read (the run observes after the quiet).
    public func settle() async -> CommandObserved {
        await waitCalm()
        if paused { return CommandObserved(text: "", hash: 0, cut: true) }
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

    /// Runs `request` to its end under the next generation.
    public func run(request: String) async -> SessionState { await run(request: request, generation: issued + 1) }

    /// Runs `request` to its end and returns the final state. Only inputs stamped `generation` reach this run.
    public func run(request: String, generation stamp: Int) async -> SessionState {
        guard !running else { return .failed("busy") }
        guard trusted() else {
            emit.yield(.failed("accessibility_off"))
            return .failed("accessibility_off")
        }
        running = true
        stopReason = nil
        generation = stamp
        issued = max(issued, stamp)
        var requestText = request
        var stateLines: [String] = []
        var history: [CommandMessage] = []
        var pending: CommandObserved?
        var unchanged = 0
        var idleTurns = 0 // consecutive say-only turns on an unchanged screen
        var idleSay: String?
        var lastFailure: (key: String, count: Int)?
        var recentActions: [[String]] = []
        var wantLook = false
        var final = SessionState.limit
        clearPause()
        stopControl?.start()

        turns: for _ in 0..<Self.maxTurns {
            if let reason = stopReason { final = .stopped(reason); break }
            switch await resolvePause() {
            case .ended(let state): final = state; break turns
            case .resumed: stateLines.append(Self.pausedStateLine); pending = nil; unchanged = 0; idleTurns = 0; idleSay = nil; recentActions = []
            case .none: break
            }
            // The start hook runs while the screen is read; a stop or a pause does not wait for it.
            let ready = await window?.turn()
            if !paused { emit.yield(.observing) } // a pause that came during the turn call keeps its line
            let before: CommandObserved
            if let pending { before = pending } else { before = await observe() }
            pending = nil
            if let ready { await prepared(ready) }
            if let reason = stopReason { final = .stopped(reason); break }
            if paused { continue turns } // the look is stale: the pause is resolved, and the next turn looks again

            // A correction that came between turns (during the settle) joins this turn's request.
            if let text = correction { correction = nil; requestText += "\ncorrection: " + text; recentActions = [] }
            var image: CommandImage?
            if wantLook {
                switch await capture() {
                case .none: break // stopped or paused meanwhile: the image is dropped, the next turn looks again
                case .some(.image(let shot)): image = shot
                case .some(.denied): stateLines.append(Self.lookDeniedStateLine); wantLook = false
                case .some(.failed(let reason)): stateLines.append(Self.lookFailedStateLine(reason)); wantLook = false
                }
                if let reason = stopReason { final = .stopped(reason); break }
                if paused { continue turns }
                wantLook = false
            }
            let body = CommandTurnRequest(request: requestText, observation: before.text, history: history, state: stateLines,
                                          image: image)
            let end = await turn(body)
            let lines: [String], outcome: RunOutcome
            switch end {
            case .end(let state): final = state; break turns
            case .ran(let l, let o): (lines, outcome) = (l, o)
            }
            if let reason = stopReason { final = .stopped(reason); break }

            let wasPaused: Bool
            switch await resolvePause() {
            case .ended(let state): final = state; break turns
            case .resumed: wasPaused = true
            case .none: wasPaused = false
            }
            if wasPaused || correction != nil {
                // The unrun lines are gone; the model hears the person (or that the screen may have moved) next turn,
                // with what already ran in its history.
                history.append(CommandMessage(role: "user", content: Self.historyText(state: stateLines, shot: image != nil, request: requestText)))
                history.append(CommandMessage(role: "assistant", content: lines.joined(separator: "\n")))
                var next: [String] = []
                if wasPaused {
                    next.append(Self.pausedStateLine)
                    if correction == nil { next.append(Self.droppedStateLine) }
                }
                if let text = correction {
                    correction = nil
                    requestText += "\ncorrection: " + text
                    next.append("corrected: lines still queued were dropped")
                }
                stateLines = next
                pending = nil
                unchanged = 0; idleTurns = 0; idleSay = nil
                recentActions = []
                continue turns
            }

            history.append(CommandMessage(role: "user", content: Self.historyText(state: stateLines, shot: image != nil, request: requestText)))
            history.append(CommandMessage(role: "assistant", content: lines.joined(separator: "\n")))
            stateLines = []

            var acted = lines.count
            var repeated = false
            var sayOnly: String? // set when this turn was only `say` lines: the last one
            var actionRuns = 0
            switch outcome {
            case .stopped(let reason):
                final = .stopped(reason)
                break turns
            case .failed(let line, let error, let notRun):
                stateLines = ["failed: \(line): \(error)", "not run: \(notRun.count) lines"]
                // A failed line is an attempt even when it was the first: it counts toward the stuck check.
                acted = max(1, lines.count - notRun.count - 1)
                repeated = noteFailure(line: line, error: error, into: &lastFailure, state: &stateLines)
                recentActions = []
            case .invalid(let line, let error, let notRun):
                stateLines = ["invalid: \(line): \(error)", "not run: \(notRun.count) lines"]
                acted = 0
                repeated = noteFailure(line: line, error: error, into: &lastFailure, state: &stateLines)
                recentActions = []
            case .finished(var events):
                lastFailure = nil
                actionRuns = noteActions(lines, into: &recentActions)
                acted = max(0, lines.count - events.count)
                if acted == 0, !events.isEmpty, events.allSatisfy({ if case .say = $0 { return true } else { return false } }),
                   case .say(let text)? = events.last { sayOnly = text }
                if let index = events.firstIndex(where: { if case .done = $0 { return true } else { return false } }),
                   Self.changesState(before: lines) {
                    // `done` stands alone: it is not accepted in the reply that acted. Observe again and say so.
                    events.remove(at: index)
                    stateLines = [Self.doneIgnored]
                }
                if actionRuns == 2 { stateLines.append(Self.repeatedActions) }
                var asked: String?
                for event in events {
                    switch event {
                    case .say(let text): emit.yield(.said(text))
                    case .done(let result):
                        final = .done(result)
                        break turns
                    case .look: wantLook = true
                    case .ask(let question):
                        asked = question
                    }
                    if asked != nil { break }
                }
                if let asked {
                    guard let answer = await ask(asked) else { final = .stopped(stopReason ?? .focusLost); break turns }
                    requestText = answer
                    unchanged = 0; idleTurns = 0; idleSay = nil
                    continue turns
                }
            }

            let after = await settle()
            if let reason = stopReason { final = .stopped(reason); break }
            switch await resolvePause() {
            case .ended(let state): final = state; break turns
            case .resumed:
                stateLines.append(Self.pausedStateLine)
                pending = nil
                unchanged = 0; idleTurns = 0; idleSay = nil
                recentActions = []
                continue turns
            case .none: break
            }
            pending = after
            let comparable = after.cut == before.cut && after.stuckHash != nil && after.stuckHash == before.stuckHash
            unchanged = (acted >= 1 && comparable) ? unchanged + 1 : 0
            // A say-only turn on an unchanged screen makes no progress: the model repeating its answer ends the run with it.
            if let said = sayOnly, comparable {
                let text = said.trimmingCharacters(in: .whitespacesAndNewlines)
                idleTurns += 1
                if idleTurns >= Self.idleTurnLimit || text == idleSay { final = .done(said); break turns }
                idleSay = text
            } else {
                idleTurns = 0
                idleSay = nil
            }
            if repeated || actionRuns >= 3 || unchanged >= Self.stuckTurns {
                let question = repeated ? L10nKey.commandRepeated.text : L10nKey.commandStuck.text
                guard let answer = await ask(question) else { final = .stopped(stopReason ?? .focusLost); break }
                requestText = answer
                stateLines = []
                pending = nil
                unchanged = 0; idleTurns = 0; idleSay = nil
                lastFailure = nil
                recentActions = []
            }
        }

        await window?.turn()
        retire()
        clearPause()
        stopControl?.finish()
        emit.yield(final)
        running = false
        return final
    }

    /// Waits for the start hook, but never past a stop or a pause (a pause that came first is not waited out either).
    private func prepared(_ ready: Task<Void, Never>) async {
        guard stopReason == nil, !paused else { return }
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

    /// One screenshot, or nil when the run was stopped or paused (or cancelled) before it came back.
    private func capture() async -> CommandLookResult? {
        guard stopReason == nil, !paused else { return nil }
        guard let look else { return .denied }
        let task = Task { await look() }
        lookTask = task
        let result = await task.value
        lookTask = nil
        return stopReason == nil && !paused ? result : nil
    }

    /// The history entry of a turn: the bytes of an image never go in, its marker does.
    private static func historyText(state: [String], shot: Bool, request: String) -> String {
        (state + (shot ? [CommandTurnRequest.screenshotMarker] : []) + [request]).joined(separator: "\n")
    }

    static let doneIgnored = "done ignored: you already acted; do not repeat those actions. If the screen now shows the result, reply with done alone"
    /// Turns of action history kept for the repeat guard (bounded).
    static let actionWindow = 4
    static let repeatedActions = "repeated: you ran the same actions twice; they are not getting closer to the goal; do something else or say done/ask"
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

    /// How many recent turns (the last `actionWindow`, this one included) ran the same action lines (everything but
    /// `say` and `wait`), as trimmed whole lines in order. Catches short cycles (A B A B A B) as well as plain repeats.
    /// A say/wait-only turn leaves the window alone (returns 0). The 2nd occurrence nudges, the 3rd asks.
    private func noteActions(_ lines: [String], into recent: inout [[String]]) -> Int {
        let actions = lines.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { line in
            guard case .success(let command) = CommandParser.parse(line) else { return !line.isEmpty }
            switch command {
            case .say, .wait: return false
            default: return true
            }
        }
        guard !actions.isEmpty else { return 0 }
        // Walking a list or a wizard repeats the same key or scroll on a changing screen: not a loop, and it breaks a streak.
        if actions.allSatisfy(Self.isNavigation) { recent = []; return 0 }
        let runs = recent.filter { $0 == actions }.count + 1
        recent = Array((recent + [actions]).suffix(Self.actionWindow))
        return runs
    }

    private static let navigationKeys: Set<UInt16> = [123, 124, 125, 126, 48, 116, 121] // left right down up tab pageup pagedown

    private static func isNavigation(_ line: String) -> Bool {
        guard case .success(let command) = CommandParser.parse(line) else { return false }
        switch command {
        case .scroll: return true
        case .key(let combo): return navigationKeys.contains(combo.keyCode)
        default: return false
        }
    }

    /// Whether a line before the first `done` changes the screen: anything but `say`, `ask` and `wait`.
    static func changesState(before lines: [String]) -> Bool {
        for line in lines {
            guard case .success(let command) = CommandParser.parse(line.trimmingCharacters(in: .whitespacesAndNewlines)) else { continue }
            switch command {
            case .done: return false
            case .say, .ask, .wait, .look: continue
            default: return true
            }
        }
        return false
    }

    private func ask(_ question: String) async -> String? {
        guard stopReason == nil else { return nil }
        stopControl?.waiting(true)
        defer { stopControl?.waiting(false) }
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
                if paused { return .ran(lines: [], outcome: .finished([])) }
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
        let issuedFor = generation
        do {
            for try await event in client.turn(body) {
                switch event {
                case .line(let line):
                    if paused { continue } // the pause dropped the queue: late lines are not run
                    // A cancelled turn or a retired run still streaming: its lines belong to nobody.
                    guard issuedFor == generation, !Task.isCancelled else { staleDropped += 1; continue }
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
            let outcome = await runnerTask?.value
            if paused, stopReason == nil { return .ran(lines: sent, outcome: outcome ?? .finished([])) }
            return (stopReason != nil || (Task.isCancelled && correction == nil)) ? .cancelled : .unreachable
        }
        lineSink.finish()
        let outcome = await runnerTask?.value
        if stopReason != nil { return .cancelled }
        if correction != nil || paused { return .ran(lines: sent, outcome: outcome ?? .finished([])) }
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
