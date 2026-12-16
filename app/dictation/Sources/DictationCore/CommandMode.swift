import CoreGraphics
import Foundation

/// The command-mode key: ⌃⇧Space. Carbon registers it (`HotKey`); the stop layer exempts the same chord from
/// "the person took control", since pressing it during a run only opens the correction field. The two APIs spell
/// the modifiers differently, so both forms live here, side by side.
public enum CommandShortcut {
    public static let keyCode: UInt32 = 49 // kVK_Space
    /// Carbon's `controlKey | shiftKey`.
    public static let carbonModifiers: UInt32 = 0x1000 | 0x0200
    /// CGEventFlags raw: `maskControl | maskShift`.
    public static let chord = CommandChord(keyCode: Int64(keyCode),
                                           modifiers: CGEventFlags.maskControl.rawValue | CGEventFlags.maskShift.rawValue)
    /// The key caps the Settings section shows.
    public static let title = "⌃⇧Space"
}

/// Which of the session's two shell hooks a Settings field edits (`CommandModeSettings` keeps them).
public enum CommandHook: Equatable {
    /// Runs when a command session starts.
    case start
    /// Runs 10 minutes after the last turn of a session.
    case end
}

public enum CommandSettings {
    /// The app's last copy of the daemon's `command_mode_enabled`, so the key works at launch before the daemon answers.
    public static let enabledCopyKey = "commandModeEnabledCopy"

    public static func hook(_ hook: CommandHook, _ d: UserDefaults) -> String {
        hook == .start ? CommandModeSettings.startHook(d) : CommandModeSettings.endHook(d)
    }

    public static func setHook(_ hook: CommandHook, _ text: String, _ d: UserDefaults) {
        if hook == .start { CommandModeSettings.setStartHook(text, d) } else { CommandModeSettings.setEndHook(text, d) }
    }

    public static func enabledCopy(_ d: UserDefaults) -> Bool { d.bool(forKey: enabledCopyKey) }

    public static func setEnabledCopy(_ on: Bool, _ d: UserDefaults) { d.set(on, forKey: enabledCopyKey) }

    /// Saves the daemon's flag. nil when saved; else the sentence for the user (nothing changed).
    public static func setEnabled(_ on: Bool, client: StudioClient, ownerToken: () -> String?,
                                  text: (L10nKey) -> String = { $0.text }) async -> String? {
        do {
            try await client.setCommandMode(on: on, ownerToken: ownerToken())
        } catch {
            return MeetingErrorText.sentence(error, action: .settings, text: text)
        }
        return nil
    }
}

/// What the Command mode section of Settings shows. The switch is the daemon's: until it has answered, it is unverified
/// and stays disabled.
public struct CommandSettingsValues: Equatable {
    public var enabled: Bool
    public var verified: Bool
    public var startHook: String
    public var endHook: String

    public init(enabled: Bool = false, verified: Bool = false, startHook: String = "", endHook: String = "") {
        self.enabled = enabled
        self.verified = verified
        self.startHook = startHook
        self.endHook = endHook
    }

    public static func load(defaults d: UserDefaults, daemon: MeetingDaemonSettings?) -> CommandSettingsValues {
        CommandSettingsValues(enabled: daemon?.commandModeEnabled ?? false, verified: daemon?.commandModeEnabled != nil,
                              startHook: CommandSettings.hook(.start, d), endHook: CommandSettings.hook(.end, d))
    }
}

// MARK: the session seam

public enum CommandRunState: Equatable {
    case idle
    case thinking
    case acting
    /// The run waits (for the screen to settle, or for an answer).
    case waiting
    case done
    /// `StopReason.rawValue`, or `disabled`; any other code reads as a plain stop.
    case stopped(String)
    /// The daemon's `held` reason: `dictation`, `notes`, `memory`, `not_installed`, `model_busy`.
    case held(String)

    var isRunning: Bool {
        switch self {
        case .thinking, .acting, .waiting: return true
        case .idle, .done, .stopped, .held: return false
        }
    }

    var isFinished: Bool {
        switch self {
        case .done, .stopped, .held: return true
        case .idle, .thinking, .acting, .waiting: return false
        }
    }
}

/// A question the run waits on: a risky action to confirm, or the model's own `ask`.
public struct CommandQuestion: Equatable {
    public enum Kind: Equatable { case confirm, ask }
    public var kind: Kind
    public var text: String
    public init(kind: Kind, text: String) {
        self.kind = kind
        self.text = text
    }
}

public enum CommandAnswer: Equatable {
    case confirm(Bool)
    case reply(String)
}

/// Everything the pill needs of a session, at one moment.
public struct CommandSnapshot: Equatable {
    public var state: CommandRunState
    /// The last `say` line.
    public var say: String?
    public var question: CommandQuestion?
    public init(state: CommandRunState = .idle, say: String? = nil, question: CommandQuestion? = nil) {
        self.state = state
        self.say = say
        self.question = question
    }
}

/// What the UI needs of the command session (T5a): a task or a correction goes in, an answer goes back, a stop is
/// requested, and every change is reported as a snapshot. The session decides whether a `submit` starts a run or
/// corrects the one in flight.
@MainActor
public protocol CommandSessionDriving: AnyObject {
    var onChange: ((CommandSnapshot) -> Void)? { get set }
    func submit(_ text: String)
    func answer(_ answer: CommandAnswer)
    func stop()
}

// MARK: the pill

public struct CommandPillContent: Equatable {
    public enum Kind: Equatable { case entry, status, confirm, ask }
    public var kind: Kind
    /// The state line, the question, or the field's placeholder.
    public var title: String
    /// The last `say` line.
    public var detail: String?
    public var showsStop: Bool
    /// The run is over: the pill goes away by itself.
    public var finished: Bool

    public static func of(_ snapshot: CommandSnapshot, entryOpen: Bool, dismissed: Bool,
                          text: (L10nKey) -> String) -> CommandPillContent? {
        let say = snapshot.say.flatMap { $0.isEmpty ? nil : $0 }
        if let question = snapshot.question {
            return CommandPillContent(kind: question.kind == .confirm ? .confirm : .ask, title: question.text, detail: say,
                                      showsStop: true, finished: false)
        }
        if entryOpen {
            let key: L10nKey = snapshot.state.isRunning ? .commandCorrectionPlaceholder : .commandEntryPlaceholder
            return CommandPillContent(kind: .entry, title: text(key), detail: nil, showsStop: false, finished: false)
        }
        if snapshot.state.isFinished, dismissed { return nil }
        guard let title = statusTitle(snapshot.state, text: text) else { return nil }
        return CommandPillContent(kind: .status, title: title, detail: say, showsStop: snapshot.state.isRunning,
                                  finished: snapshot.state.isFinished)
    }

    private static func statusTitle(_ state: CommandRunState, text: (L10nKey) -> String) -> String? {
        switch state {
        case .idle: return nil
        case .thinking: return text(.commandThinking)
        case .acting: return text(.commandActing)
        case .waiting: return text(.commandWaiting)
        case .done: return text(.commandDone)
        case .stopped(let reason):
            switch reason {
            case "userTookControl": return text(.commandStoppedTookControl)
            case "focusLost": return text(.commandStoppedFocusLost)
            case "disabled": return text(.commandStoppedOff)
            default: return text(.commandStopped)
            }
        case .held(let reason):
            switch reason {
            case "model_busy", "notes": return text(.commandHeldBusy)
            case "memory": return text(.commandHeldMemory)
            case "dictation": return text(.commandHeldDictation)
            case "not_installed": return text(.commandHeldNotInstalled)
            default: return text(.commandHeldOther)
            }
        }
    }
}

// MARK: the controller

/// Command mode as the app sees it: while the daemon's flag is on there is a session and a registered key; off, neither.
/// The key opens the typed-entry field, the field's text goes to the session, the session's snapshots become the pill.
@MainActor
public final class CommandModeController {
    /// Registers the command key and returns what keeps it registered (nil when it was refused); the handler is the press.
    public typealias KeyRegistrar = (@escaping () -> Void) -> AnyObject?

    private let makeSession: () -> CommandSessionDriving?
    private let registerKey: KeyRegistrar
    private let text: (L10nKey) -> String
    private var session: CommandSessionDriving?
    private var key: AnyObject?
    private var snapshot = CommandSnapshot()
    private var dismissed = false

    public private(set) var enabled = false
    /// The typed-entry field is open. The stop layer must not read keys typed into it as the person taking control.
    public private(set) var entryOpen = false
    public private(set) var content: CommandPillContent?
    /// The pill changed; nil takes it down.
    public var onChange: ((CommandPillContent?) -> Void)?

    public init(makeSession: @escaping () -> CommandSessionDriving?, registerKey: @escaping KeyRegistrar,
                text: @escaping (L10nKey) -> String = { $0.text }) {
        self.makeSession = makeSession
        self.registerKey = registerKey
        self.text = text
    }

    /// Follows the daemon's flag. Idempotent. With no session to drive there is nothing to open, so the key stays off.
    public func setEnabled(_ on: Bool) {
        if on, !enabled {
            guard let made = makeSession() else { return }
            session = made
            made.onChange = { [weak self] in self?.received($0) }
            key = registerKey { [weak self] in self?.keyPressed() }
            enabled = true
        } else if !on, enabled {
            session?.onChange = nil
            if snapshot.state.isRunning { session?.stop() }
            session = nil
            key = nil
            enabled = false
            entryOpen = false
            dismissed = false
            snapshot = CommandSnapshot()
            refresh()
        }
    }

    /// The command key. While a question waits, its own buttons or field are the way in.
    public func keyPressed() {
        guard enabled, snapshot.question == nil, !entryOpen else { return }
        entryOpen = true
        refresh()
    }

    public func closeEntry() {
        guard entryOpen else { return }
        entryOpen = false
        refresh()
    }

    /// Enter in the field. The pill is taken down first, so the run's first look at the screen does not find it.
    public func submit(_ typed: String) {
        let task = typed.trimmingCharacters(in: .whitespacesAndNewlines)
        guard entryOpen, !task.isEmpty else { return }
        entryOpen = false
        dismissed = false
        refresh()
        session?.submit(task)
    }

    /// Yes or No on a confirm, the reply to an ask; an answer of the other kind, or an empty reply, goes nowhere.
    public func answer(_ answer: CommandAnswer) {
        guard let question = snapshot.question else { return }
        switch (question.kind, answer) {
        case (.confirm, .confirm):
            session?.answer(answer)
        case (.ask, .reply(let reply)):
            let trimmed = reply.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty { session?.answer(.reply(trimmed)) }
        default:
            break
        }
    }

    public func stop() { session?.stop() }

    /// A finished run's pill has been up long enough.
    public func dismissFinished() {
        guard snapshot.state.isFinished, !dismissed else { return }
        dismissed = true
        refresh()
    }

    private func received(_ new: CommandSnapshot) {
        snapshot = new
        dismissed = false
        if new.question != nil { entryOpen = false }
        refresh()
    }

    private func refresh() {
        let next = CommandPillContent.of(snapshot, entryOpen: entryOpen, dismissed: dismissed, text: text)
        guard next != content else { return }
        content = next
        onChange?(next)
    }
}

// MARK: the session driver

/// The part of `CommandSession` the driver uses; the actor conforms below, a test supplies its own.
public protocol CommandSessionBackend: AnyObject {
    var states: AsyncStream<SessionState> { get }
    func run(request: String) async -> SessionState
    func answer(_ text: String) async -> Bool
    func answerConfirm(_ yes: Bool) async
    func stop(_ reason: StopReason) async
}

extension CommandSession: CommandSessionBackend {}

/// Turns a session's states into the pill's snapshots (`CommandSnapshot`) and the pill's calls into session calls. A
/// task starts a run; a typed line during a run is a correction: the run is stopped and a new one starts at once with
/// the task and the correction together (the session keeps no run open for a second request). The Stop button's stop
/// reads as the user's own, not as a takeover.
@MainActor
public final class CommandSessionDriver: CommandSessionDriving {
    public var onChange: ((CommandSnapshot) -> Void)?

    private let backend: CommandSessionBackend
    private var snapshot = CommandSnapshot()
    private var running = false
    private var task = ""
    /// A correction waits here for the stopped run to end.
    private var nextRequest: String?
    private var userStopped = false
    private var listener: Task<Void, Never>?

    public init(backend: CommandSessionBackend) {
        self.backend = backend
        let states = backend.states
        listener = Task { [weak self] in
            for await state in states { self?.received(state) }
        }
    }

    deinit { listener?.cancel() }

    public func submit(_ text: String) {
        if running {
            nextRequest = task + "\n" + text
            task = nextRequest ?? task
            Task { await backend.stop(.userTookControl) }
        } else {
            task = text
            start(text)
        }
    }

    public func answer(_ answer: CommandAnswer) {
        Task {
            switch answer {
            case .confirm(let yes): await backend.answerConfirm(yes)
            case .reply(let text): _ = await backend.answer(text)
            }
        }
    }

    public func stop() {
        userStopped = true
        nextRequest = nil
        Task { await backend.stop(.userTookControl) }
    }

    private func start(_ request: String) {
        running = true
        userStopped = false
        Task { [weak self, backend] in
            _ = await backend.run(request: request)
            self?.runEnded()
        }
    }

    private func runEnded() {
        running = false
        if let next = nextRequest {
            nextRequest = nil
            start(next)
        }
    }

    private func received(_ state: SessionState) {
        // A stop that only makes room for a correction is not shown.
        if case .stopped = state, nextRequest != nil { return }
        let next = Self.snapshot(after: snapshot, state: state, userStopped: userStopped)
        guard next != snapshot else { return }
        snapshot = next
        onChange?(next)
    }

    /// One state's effect on what the pill shows. A `say` line stays up until the next one; a question is cleared by
    /// any later state.
    static func snapshot(after old: CommandSnapshot, state: SessionState, userStopped: Bool) -> CommandSnapshot {
        var out = CommandSnapshot(state: old.state, say: old.say, question: nil)
        switch state {
        case .idle: out = CommandSnapshot()
        case .observing, .thinking: out.state = .thinking
        case .running: out.state = .acting
        case .busy: out.state = .waiting
        case .said(let text): out.say = text
        case .asking(let text):
            out.state = .waiting
            out.question = CommandQuestion(kind: .ask, text: text)
        case .confirming(let text):
            out.state = .waiting
            out.question = CommandQuestion(kind: .confirm, text: text)
        case .done(let result):
            out.state = .done
            if let result, !result.isEmpty { out.say = result }
        case .stopped(let reason): out.state = .stopped(userStopped ? "user" : reason.rawValue)
        case .failed(let code):
            switch code {
            case "model_busy", "dictation", "notes", "command": out.state = .held(code)
            default: out.state = .stopped(code)
            }
        case .modelUnavailable(let text):
            out.state = .held(text == L10nKey.commandModelLowMemory.text ? "memory"
                                : text == L10nKey.commandModelNotInstalled.text ? "not_installed" : "other")
        case .disabled: out.state = .stopped("disabled")
        case .limit: out.state = .stopped("limit")
        }
        // A new run starts clean: the last run's line is not this run's.
        if case .observing = state, old.state.isFinished { out.say = nil }
        return out
    }
}
