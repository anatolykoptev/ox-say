/// An element the element map found: the id the model uses and what the policy needs to judge it.
public struct ResolvedElement: Equatable {
    public let id: String
    public let label: String?
    /// AX role (`AXSecureTextField`...); nil when unknown.
    public let role: String?
    public init(id: String, label: String?, role: String? = nil) {
        self.id = id
        self.label = label
        self.role = role
    }
}

public enum ElementLookup: Equatable {
    case found(ResolvedElement)
    case ambiguous(Int)
    case missing
}

public protocol ElementResolver {
    func element(forID id: String) -> ElementLookup
    func element(forLabel label: String) -> ElementLookup
}

/// Accessibility actions. Each returns false when the action failed. `press` picks the
/// action by role (AXPress, AXConfirm, AXPick or AXShowMenu); `scroll` scrolls the element
/// to visible when `dy` is 0, otherwise by `dy`.
public protocol AXActions {
    func press(_ element: ResolvedElement) -> Bool
    func focus(_ element: ResolvedElement) -> Bool
    func setValue(_ element: ResolvedElement, to text: String) -> Bool
    func scroll(_ element: ResolvedElement, dy: Int) -> Bool
}

public protocol AppLauncher {
    /// Opens the app by name or bundle id and brings it to the front. False: no such app.
    func open(_ nameOrBundleID: String) async -> Bool
}

/// Posts input events. `post` uses physical key codes. `type` posts Unicode key events;
/// `paste` takes the clipboard-borrowing paste path of dictation output.
public protocol KeyPoster {
    func post(_ combo: KeyCombo)
    func type(_ text: String)
    func paste(_ text: String)
}

public protocol Settler {
    /// Returns when the screen has stopped changing (or the settler's own cap passed).
    func settle() async
}

public protocol CommandClock {
    func sleep(milliseconds: Int) async
}

/// The live state a command depends on, read at the moment it runs.
public protocol CommandEnvironment {
    var frontmostBundleID: String? { get }
    var focusedIsMessageComposer: Bool { get }
    var isSecureInputOn: Bool { get }
    /// The focused window and element, read at the moment an action runs.
    var focus: FocusSnapshot { get }
    var language: CommandLanguage { get }
}

public enum CommandRunEvent: Equatable {
    case say(String)
    case ask(String)
    case done(String?)
}

/// The line that held the run, why, and the lines after it that never ran.
public struct CommandFailure: Equatable {
    public let line: String
    public let error: String
    public let notRun: [String]
}

public struct CommandRunResult: Equatable {
    public var events: [CommandRunEvent] = []
    public var failure: CommandFailure?
    /// Lines left unrun because `ask` or `done` ended the run (empty on a failure; see `failure.notRun`).
    public var pending: [String] = []
}

/// Runs command lines in order through injected seams. A failed line holds the run: nothing
/// is retried, and the session sends the failure back to the model. The executor logs nothing
/// and renders no UI; typed text, labels and questions only pass through to the seams.
public final class CommandExecutor {
    /// `wait <ms>` is capped here.
    public static let maxWaitMilliseconds = 5_000
    /// Longer text goes through the paste path instead of key events.
    public static let pasteThreshold = 200
    /// How much typed text is kept for a terminal Enter's question.
    static let typedMemory = 200

    private let resolver: ElementResolver
    private let ax: AXActions
    private let launcher: AppLauncher
    private let keys: KeyPoster
    private let hotkeys: HotkeyTable
    private let environment: CommandEnvironment
    private let settler: Settler
    private let clock: CommandClock
    private let confirmGate: (String) async -> Bool
    private let stopped: () -> Bool
    /// The text last typed or set, capped: what a terminal Enter is about to run.
    private var lastTyped: String?

    public init(resolver: ElementResolver, ax: AXActions, launcher: AppLauncher, keys: KeyPoster,
                hotkeys: HotkeyTable, environment: CommandEnvironment, settler: Settler, clock: CommandClock,
                stopped: @escaping () -> Bool = { false }, confirmGate: @escaping (String) async -> Bool) {
        self.resolver = resolver
        self.ax = ax
        self.launcher = launcher
        self.keys = keys
        self.hotkeys = hotkeys
        self.environment = environment
        self.settler = settler
        self.clock = clock
        self.confirmGate = confirmGate
        self.stopped = stopped
    }

    /// What one command did.
    public enum Outcome: Equatable {
        case ok
        case event(CommandRunEvent, ends: Bool)
        case error(String)
    }

    /// Runs one already-parsed command. The runner owns the sequencing around it (what follows a failure, an ask or a
    /// done); `run(lines:)` is the same loop over a whole reply.
    public func run(_ command: Command) async -> Outcome { await execute(command, modelQuestion: nil) }

    public func run(lines: [String]) async -> CommandRunResult {
        var result = CommandRunResult()
        for (index, line) in lines.enumerated() {
            // The stop layer has spoken: nothing more is posted, whatever is left of the reply.
            if stopped() { return result }
            let rest = Array(lines[(index + 1)...])
            switch CommandParser.parse(line) {
            case .failure(let error):
                result.failure = CommandFailure(line: line, error: error.message, notRun: rest)
                return result
            case .success(let command):
                switch await execute(command, modelQuestion: nil) {
                case .ok: continue
                case .event(let event, let ends):
                    result.events.append(event)
                    if ends {
                        result.pending = rest
                        return result
                    }
                case .error(let message):
                    result.failure = CommandFailure(line: line, error: message, notRun: rest)
                    return result
                }
            }
        }
        return result
    }

    /// `modelQuestion` is the model's own `confirm` text for this command. It is asked only when the policy has no
    /// question of its own for the action: the model's wording comes from the screen and may not describe what runs.
    private func execute(_ command: Command, modelQuestion: String?) async -> Outcome {
        if stopped() { return .error("stopped by the user") }
        if let refusal = refusal(for: command, elementRole: nil) { return .error(refusal.message) }
        switch command {
        case .open(let name):
            if let refusal = await gate(command, label: name, modelQuestion: modelQuestion) { return refusal }
            return await launcher.open(name) ? .ok : .error("open \(name): no such app")
        case .hotkey(let name):
            switch hotkeys.resolve(name) {
            case .failure(let error): return .error(error.message)
            case .success(let combo):
                if let refusal = await gate(.key(combo), label: nil, modelQuestion: modelQuestion) { return refusal }
                keys.post(combo)
                return .ok
            }
        case .press(let ref):
            return await press(ref, modelQuestion: modelQuestion)
        case .focus(let id):
            return withElement(id: id, verb: "focus") { ax.focus($0) ? .ok : .error("focus \(id): action failed") }
        case .set(let id, let text):
            guard case .found(let element) = resolver.element(forID: id) else { return .error("set \(id): no such element") }
            if environment.isSecureInputOn { return .error("set \(id): secure input is on") }
            if let refusal = refusal(for: command, elementRole: element.role) { return .error(refusal.message) }
            if let refusal = await gate(command, label: nil, modelQuestion: modelQuestion) { return refusal }
            guard ax.setValue(element, to: text) else { return .error("set \(id): action failed") }
            lastTyped = String(text.prefix(Self.typedMemory))
            return .ok
        case .text(let text):
            if environment.isSecureInputOn { return .error("text: secure input is on") }
            if let refusal = await gate(command, label: text, modelQuestion: modelQuestion) { return refusal }
            if text.count > Self.pasteThreshold { keys.paste(text) } else { keys.type(text) }
            lastTyped = String(text.prefix(Self.typedMemory))
            return .ok
        case .key(let combo):
            if environment.isSecureInputOn { return .error("key: secure input is on") }
            if let refusal = await gate(command, label: lastTyped, modelQuestion: modelQuestion) { return refusal }
            keys.post(combo)
            lastTyped = nil
            return .ok
        case .scroll(let id, let dy):
            return withElement(id: id, verb: "scroll") { ax.scroll($0, dy: dy) ? .ok : .error("scroll \(id): action failed") }
        case .wait(.settle):
            await settler.settle()
            return .ok
        case .wait(.milliseconds(let ms)):
            await clock.sleep(milliseconds: min(ms, Self.maxWaitMilliseconds))
            return .ok
        case .confirm(let question, let inner):
            switch inner {
            case .press, .set, .text, .key, .open, .hotkey:
                return await execute(inner, modelQuestion: question)
            default:
                guard await confirmGate(question) else { return .error("confirm declined by the user") }
                if stopped() { return .error("stopped by the user") }
                return await execute(inner, modelQuestion: nil)
            }
        case .say(let text): return .event(.say(text), ends: false)
        case .ask(let text): return .event(.ask(text), ends: true)
        case .done(let text): return .event(.done(text), ends: true)
        }
    }

    private func press(_ ref: ElementRef, modelQuestion: String?) async -> Outcome {
        let lookup: ElementLookup
        let shown: String
        switch ref {
        case .id(let id): lookup = resolver.element(forID: id); shown = id
        case .label(let label): lookup = resolver.element(forLabel: label); shown = "\"\(label)\""
        }
        let element: ResolvedElement
        switch lookup {
        case .missing: return .error("press \(shown): no such element")
        case .ambiguous(let count): return .error("press \(shown): \(count) elements have this label, use an id")
        case .found(let found): element = found
        }
        if let refusal = await gate(.press(ref), label: element.label, modelQuestion: modelQuestion) { return refusal }
        return ax.press(element) ? .ok : .error("press \(shown): action failed")
    }

    /// A refusal for the command, looking through a model `confirm`: a withheld window is never asked about.
    private func refusal(for command: Command, elementRole: String?) -> ActionRefusal? {
        var inner = command
        if case .confirm(_, let then) = command { inner = then }
        return ConfirmPolicy.refusal(for: inner, elementRole: elementRole, frontmostBundleID: environment.frontmostBundleID,
                                     focus: environment.focus)
    }

    private func withElement(id: String, verb: String, _ action: (ResolvedElement) -> Outcome) -> Outcome {
        switch resolver.element(forID: id) {
        case .found(let element): return action(element)
        case .ambiguous: return .error("\(verb) \(id): ambiguous element")
        case .missing: return .error("\(verb) \(id): no such element")
        }
    }

    /// The confirm an action needs: the policy's own question when it has one, else the model's `confirm` text.
    /// Nil: go ahead.
    private func gate(_ command: Command, label: String?, modelQuestion: String?) async -> Outcome? {
        let question: String
        if let reason = ConfirmPolicy.reason(for: command, elementLabel: label,
                                             frontmostBundleID: environment.frontmostBundleID,
                                             focusedIsComposer: environment.focusedIsMessageComposer,
                                             focus: environment.focus) {
            question = ConfirmPolicy.question(for: reason, label: label, language: environment.language)
        } else if let modelQuestion {
            question = modelQuestion
        } else {
            return nil
        }
        guard await confirmGate(question) else { return .error("confirm declined by the user") }
        return stopped() ? .error("stopped by the user") : nil
    }
}
