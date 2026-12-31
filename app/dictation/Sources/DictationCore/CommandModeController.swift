import Combine
import Foundation

/// The part of `CommandSession` the driver uses; the actor conforms below, a test supplies its own.
public protocol CommandSessionBackend: AnyObject {
    var states: AsyncStream<SessionState> { get }
    /// Every call but `stop` carries the run generation it was issued for; the session drops one that is not current.
    func run(request: String, generation: Int) async -> SessionState
    func answer(_ text: String, generation: Int) async -> Bool
    func answerConfirm(_ yes: Bool, generation: Int) async
    func correct(_ text: String, replacing: Bool, generation: Int) async -> Bool
    func stop(_ reason: StopReason) async
    /// "Continue now" on a paused run.
    func resume(generation: Int) async
    /// A typed line during a run; false when no run is going.
    func correct(_ text: String, generation: Int) async -> Bool
}

extension CommandSession: CommandSessionBackend {}

/// What the pill says of the session, read straight from its states: the last state that is not a `say`, and the last
/// `say` line. A task starts a run; a typed line during a run is a correction the session takes as it is (no restart).
@MainActor
public final class CommandSessionDriver {
    /// The last state other than `said`.
    public private(set) var state = SessionState.idle
    /// The last `say` line of the run on screen.
    public private(set) var say: String?
    /// Something above changed.
    public var onChange: (() -> Void)?

    private let backend: CommandSessionBackend
    private var running = false
    /// Which run `running` belongs to: a run that ended late must not clear a newer one's flag.
    private var runID = 0
    /// The run generation: new on every run start and every stop, stamped on each call when it is made (so a call
    /// queued behind a slow one still carries the run it was meant for).
    private var generation = 0
    private var listener: Task<Void, Never>?
    /// Every ordered call to the session (answer, confirm, correction) goes through here, in the order made, one at a time.
    /// Stop is not here: it never waits behind a slow call.
    private enum Call { case confirm(Bool, Int), reply(String, Int), correct(String, replacing: Bool, Int) }
    private let calls: AsyncStream<Call>.Continuation

    public init(backend: CommandSessionBackend) {
        self.backend = backend
        let states = backend.states
        let (stream, calls) = AsyncStream.makeStream(of: Call.self)
        self.calls = calls
        listener = Task { [weak self] in
            for await state in states { self?.received(state) }
        }
        Task {
            for await call in stream {
                switch call {
                case .confirm(let yes, let gen): await backend.answerConfirm(yes, generation: gen)
                case .reply(let text, let gen): _ = await backend.answer(text, generation: gen)
                case .correct(let text, let replacing, let gen):
                    _ = await backend.correct(text, replacing: replacing, generation: gen)
                }
            }
        }
    }

    /// Ends the listening; call before letting go of the driver.
    public func close() {
        listener?.cancel()
        listener = nil
        calls.finish()
        onChange = nil
    }

    public var isRunning: Bool { state.isRunning }

    /// A task, or a correction when a run is going. A run that ended just before the correction arrived makes it a task.
    public func submit(_ text: String) {
        guard running else { return start(text) }
        let gen = generation
        Task { [weak self, backend] in
            // Not taken: no run is going, so it is a task, unless a stop or a newer run has superseded this call.
            if await !backend.correct(text, generation: gen), self?.generation == gen { self?.start(text, replacing: true) }
        }
    }

    public func answer(_ answer: CommandAnswer) {
        switch answer {
        case .confirm(let yes): calls.yield(.confirm(yes, generation))
        case .reply(let text): calls.yield(.reply(text, generation))
        }
    }

    /// A spoken correction of the run that goes: the session drops the lines not yet run (see `CommandSession.correct`).
    func correct(_ text: String, replacing: Bool) {
        calls.yield(.correct(text, replacing: replacing, generation))
    }

    public func stop() { stopNow() }

    /// The safety path: straight to the session at once, never queued behind a correction or an answer.
    private func stopNow() {
        generation += 1
        Task { [backend] in await backend.stop(.userStopped) }
    }

    public func resume() {
        let gen = generation
        Task { [backend] in await backend.resume(generation: gen) }
    }

    /// `replacing`: the session said no run is going, so the flag of one that is still winding down is stale.
    private func start(_ request: String, replacing: Bool = false) {
        guard !running || replacing else { return }
        running = true
        runID += 1
        generation += 1
        let id = runID, gen = generation
        Task { [weak self, backend] in
            _ = await backend.run(request: request, generation: gen)
            if self?.runID == id { self?.running = false }
        }
    }

    private func received(_ new: SessionState) {
        if case .observing = new, state.isFinished { say = nil }
        if case .said(let text) = new {
            say = text
        } else {
            state = new
            if case .done(let result) = new, let result, !result.isEmpty { say = result }
        }
        onChange?()
    }
}

public enum CommandAnswer: Equatable {
    case confirm(Bool)
    case reply(String)
}

extension SessionState {
    /// A turn is going: the pill offers Stop.
    var isRunning: Bool {
        switch self {
        case .observing, .thinking, .running, .busy, .said, .asking, .confirming, .paused: return true
        default: return false
        }
    }

    var isConfirming: Bool {
        if case .confirming = self { return true }
        return false
    }

    /// The run is over, for whatever reason.
    var isFinished: Bool {
        switch self {
        case .done, .stopped, .failed, .modelUnavailable, .disabled, .limit: return true
        default: return false
        }
    }
}

public struct CommandPillContent: Equatable {
    public enum Kind: Equatable { case entry, status, confirm, ask }
    public var kind: Kind
    /// The state line, the question, or the field's placeholder.
    public var title: String
    /// The last `say` line.
    public var detail: String?
    public var showsStop: Bool
    /// "Continue now": only on a paused run.
    public var showsResume = false
    /// The run is over: the pill goes away by itself.
    public var finished: Bool

    /// The pill holds the keyboard (a field is up). Only then is it the key window: the run's posted keys must reach the
    /// target app, so any other content gives the key back.
    public var takesTyping: Bool { kind == .entry || kind == .ask }

    public enum KeyAction: Equatable {
        /// Make the panel key so the field takes typing.
        case takeKey
        /// The panel is key but nothing takes typing: resign before it is shown or taken down, so the app behind is key again.
        case giveUpKey
        case none
    }

    public static func keyAction(for content: CommandPillContent?, panelIsKey: Bool) -> KeyAction {
        if content?.takesTyping == true { return .takeKey }
        return panelIsKey ? .giveUpKey : .none
    }

    static func of(state: SessionState, say: String?, entryOpen: Bool, dismissed: Bool, hint: String? = nil,
                   text: (L10nKey) -> String) -> CommandPillContent? {
        let say = say.flatMap { $0.isEmpty ? nil : $0 }
        switch state {
        case .asking(let question):
            return CommandPillContent(kind: .ask, title: question, detail: say, showsStop: true, finished: false)
        case .confirming(let question):
            return CommandPillContent(kind: .confirm, title: question, detail: hint ?? say, showsStop: true, finished: false)
        default: break
        }
        if entryOpen {
            let key: L10nKey = state.isRunning ? .commandCorrectionPlaceholder : .commandEntryPlaceholder
            return CommandPillContent(kind: .entry, title: text(key), detail: nil, showsStop: false, finished: false)
        }
        if state.isFinished, dismissed { return nil }
        guard let title = title(state, text: text) else { return nil }
        var content = CommandPillContent(kind: .status, title: title, detail: say, showsStop: state.isRunning, finished: state.isFinished)
        content.showsResume = state == .paused
        return content
    }

    private static func title(_ state: SessionState, text: (L10nKey) -> String) -> String? {
        switch state {
        case .idle: return nil
        case .paused: return text(.commandPaused)
        case .observing, .thinking, .said: return text(.commandThinking)
        case .running: return text(.commandActing)
        case .busy, .asking, .confirming: return text(.commandWaiting)
        case .done: return text(.commandDone)
        case .stopped(let reason):
            switch reason {
            case .focusLost: return text(.commandStoppedFocusLost)
            case .pauseTimeout: return text(.commandStoppedPauseTimeout)
            case .userStopped: return text(.commandStopped)
            }
        case .failed(let code):
            switch code {
            case "model_busy", "notes", "command": return text(.commandHeldBusy)
            case "dictation": return text(.commandHeldDictation)
            case "accessibility_off": return text(.commandNeedsAccessibility)
            case "unreachable": return text(.commandUnreachable)
            default: return text(.commandStopped)
            }
        case .modelUnavailable(let reason):
            if reason == text(.commandModelLowMemory) { return text(.commandHeldMemory) }
            if reason == text(.commandModelNotInstalled) { return text(.commandHeldNotInstalled) }
            return text(.commandHeldOther)
        case .disabled: return text(.commandStoppedOff)
        case .limit: return text(.commandStopped)
        }
    }
}

/// The microphone hold command mode borrows from dictation: the same recorder and recognizer, one session at a time.
/// `DictationController` is the one real implementation.
public protocol CommandVoiceCapture: AnyObject {
    /// Starts the hold; false when the microphone is busy or the start was refused. `end` is called once.
    func beginCapture(_ end: @escaping (CaptureEnd) -> Void) -> Bool
    /// The key came up: finish the recording.
    func endCapture()
    /// Drop the hold: the microphone is released, nothing is transcribed for it.
    func cancelCapture()
}

extension DictationController: CommandVoiceCapture {}

/// Command mode as the app sees it, alive only while the daemon's flag is on: the command key is registered with it and
/// let go with it. The key opens the typed-entry field, the field's text goes to the driver, and the pill's view reads
/// `content` from here.
@MainActor
public final class CommandModeController: ObservableObject {
    /// Registers the command key and returns what keeps it registered (nil when refused); the handler is the press.
    public typealias KeyRegistrar = (@escaping () -> Void) -> AnyObject?

    private let driver: CommandSessionDriver
    private let text: (L10nKey) -> String
    private let voice: CommandVoiceCapture?
    /// The command key is down and the microphone is held for it.
    private var holding = false
    private var key: AnyObject?
    private var dismissed = false
    /// Said on a pending confirm after a spoken answer that was neither yes nor no.
    private var hint: String?
    /// Splits the dictated utterance on the way in (one per utterance).
    private var utterance = CommandUtteranceSplitter()

    /// The typed-entry field is open.
    public private(set) var entryOpen = false
    /// What the pill shows now (nil: no pill). Not stored: it follows the driver's state.
    public var content: CommandPillContent? {
        CommandPillContent.of(state: driver.state, say: driver.say, entryOpen: entryOpen, dismissed: dismissed, hint: hint, text: text)
    }

    /// The pill must be put up, redrawn or taken down.
    public var onChange: (() -> Void)?

    public init(driver: CommandSessionDriver, registerKey: KeyRegistrar, voice: CommandVoiceCapture? = nil,
                text: @escaping (L10nKey) -> String = { $0.text }) {
        self.driver = driver
        self.voice = voice
        self.text = text
        driver.onChange = { [weak self] in
            self?.dismissed = false
            self?.hint = nil   // any state change, a new confirm included, ends the old hint
            self?.changed()
        }
        key = registerKey { [weak self] in self?.keyPressed() }
    }

    /// The flag went off: the key is let go, a run that is going is stopped, the driver stops listening.
    public func close() {
        key = nil
        onChange = nil
        holding = false
        voice?.cancelCapture()
        if driver.isRunning { driver.stop() }
        driver.close()
    }

    /// The command key goes down. With a microphone, it starts the hold (the release decides: a tap opens the field,
    /// speech goes to the voice layer); without one, or when the microphone is busy, the field opens at once. While a
    /// question waits, its own buttons or field are the way in.
    public func keyPressed() {
        if case .asking = driver.state { return }
        if !entryOpen, !holding, let voice, voice.beginCapture({ [weak self] end in self?.captured(end) }) {
            holding = true
            return
        }
        openEntry()
    }

    /// The command key comes up: the hold ends and its words are transcribed.
    public func keyReleased() {
        guard holding else { return }
        holding = false
        voice?.endCapture()
    }

    private func openEntry() {
        if case .confirming = driver.state { return }
        guard !entryOpen else { return }
        entryOpen = true
        changed()
    }

    private func captured(_ end: CaptureEnd) {
        holding = false
        switch end {
        case .text(let transcript): voiceFinal(transcript)
        case .tap: openEntry()
        case .dropped: break
        }
    }

    public func closeEntry() {
        guard entryOpen else { return }
        entryOpen = false
        changed()
    }

    /// Enter in the field. The pill is taken down first, so the run's first look at the screen does not find it.
    public func submit(_ typed: String) {
        let task = typed.trimmingCharacters(in: .whitespacesAndNewlines)
        guard entryOpen, !task.isEmpty else { return }
        entryOpen = false
        dismissed = false
        changed()
        driver.submit(task)
    }

    /// Yes or No on a confirm, the reply to an ask; an answer of the other kind, or an empty reply, goes nowhere.
    public func answer(_ answer: CommandAnswer) {
        switch (driver.state, answer) {
        case (.confirming, .confirm):
            driver.answer(answer)
        case (.asking, .reply(let reply)):
            let trimmed = reply.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty { driver.answer(.reply(trimmed)) }
        default:
            break
        }
    }

    public func stop() { driver.stop() }

    public func resume() { driver.resume() }

    // MARK: Voice (a dictation held on the command key)

    /// The recognizer's text so far. Whole sentences go to the run as they complete (`CommandUtteranceSplitter`); a
    /// pending confirm is never answered from here, and an utterance that is only a stop word waits for its final.
    public func voicePartial(_ snapshot: String) {
        guard driver.state.isRunning, !driver.state.isConfirming else { return }
        // Only a short snapshot can be a stop word: skip the folding on long ones.
        if snapshot.utf8.count <= 48, CommandVoiceWords.isStop(snapshot) { return }
        dispatch(utterance.update(snapshot))
    }

    /// The recognizer's text while the key is held; a late one, after the release, is ignored (the final carries it all).
    public func holdPartial(_ snapshot: String) {
        if holding { voicePartial(snapshot) }
    }

    /// The final transcript. With no run going it is a task. A pending confirm takes yes or no (anything else stays
    /// pending with a hint); otherwise an utterance that is only a stop word ends the run, and the rest is flushed as the last sentence.
    public func voiceFinal(_ transcript: String) {
        defer { utterance = CommandUtteranceSplitter() }
        if driver.state.isConfirming {
            if let yes = CommandVoiceWords.answer(transcript) {
                driver.answer(.confirm(yes))
            } else {
                hint = text(.commandVoiceConfirmHint)
                changed()
            }
            return
        }
        guard driver.state.isRunning else {
            // No run going: the words are a task, as if typed. A lone stop word is nothing to stop.
            let task = transcript.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !task.isEmpty, !CommandVoiceWords.isStop(task) else { return }
            dismissed = false
            changed()
            driver.submit(task)
            return
        }
        if CommandVoiceWords.isStop(transcript) { driver.stop(); return }
        dispatch(utterance.update(transcript, isFinal: true))
    }

    private func dispatch(_ events: [CommandUtteranceSplitter.Event]) {
        for event in events {
            switch event {
            case .sentence(let sentence): driver.correct(sentence, replacing: false)
            case .correction(let rest): driver.correct(rest, replacing: true)
            }
        }
    }

    /// A finished run's pill has been up long enough.
    public func dismissFinished() {
        guard driver.state.isFinished, !dismissed else { return }
        dismissed = true
        changed()
    }

    private func changed() {
        if entryOpen, driver.state.isAsking { entryOpen = false }
        objectWillChange.send()
        onChange?()
    }
}

extension SessionState {
    fileprivate var isAsking: Bool {
        switch self {
        case .asking, .confirming: return true
        default: return false
        }
    }
}
