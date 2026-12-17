import CoreGraphics

/// An element the element map found: the id the model uses and what the policy needs to judge it.
public struct ResolvedElement: Equatable {
    public let id: String
    public let label: String?
    /// AX role (`AXSecureTextField`...); nil when unknown.
    public let role: String?
    /// AX description, kept apart from `label` so a click can judge an input named only by it; nil when not read.
    public let description: String?
    public init(id: String, label: String?, role: String? = nil, description: String? = nil) {
        self.id = id
        self.label = label
        self.role = role
        self.description = description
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
    /// Up to `limit` labels on screen closest to `label`, for the error of a press that found none.
    func nearLabels(to label: String, limit: Int) -> [String]
}

extension ElementResolver {
    public func nearLabels(to label: String, limit: Int) -> [String] { [] }
}

/// Accessibility actions. Each returns false when the action failed. `press` picks the
/// action by role (AXPress, AXConfirm, AXPick or AXShowMenu); `scroll` scrolls the element
/// to visible when `dy` is 0, otherwise by `dy`.
public protocol AXActions {
    func press(_ element: ResolvedElement) -> Bool
    func focus(_ element: ResolvedElement) -> Bool
    func setValue(_ element: ResolvedElement, to text: String) -> Bool
    func scroll(_ element: ResolvedElement, dy: Int) -> Bool
    /// Presses the menu bar item at the title path of the frontmost app (`MenuPath` rules for matching).
    func pressMenu(path: [String]) -> MenuOutcome
    /// The path starts at the first menu bar item (the Apple menu), by position: its title is not reliable.
    func menuStartsAtAppleMenu(_ path: [String]) -> Bool
    /// Read right before a press: why the element can no longer be pressed (gone, disabled, now something else), nil
    /// when it still is what the model saw. A press on a re-rendered screen must fail, not land elsewhere.
    func revalidate(_ element: ResolvedElement) -> String?
    /// Whether a menu of the frontmost app is open right now (a menu bar item is selected).
    func menuIsOpen() -> Bool
    /// Cancels the open menu through AX (AXCancel). No-op when none is open.
    func closeMenu()
}

extension AXActions {
    public func menuIsOpen() -> Bool { false }
    public func closeMenu() {}
}

public protocol AppLauncher {
    /// Opens the app by name or bundle id and asks for it to come to the front (activation is asynchronous: the app
    /// is not frontmost yet when this returns). The app that was opened; nil: no such app.
    func open(_ nameOrBundleID: String) async -> FocusApp?
    /// Opens a URL or file path (`OpenTarget`), in `app` when given, else in the default handler. The app that took it
    /// (the handler when `app` is nil); nil: could not.
    func openTarget(_ target: String, app: String?) async -> FocusApp?
}

/// How a menu bar press ended.
public enum MenuOutcome: Equatable {
    case pressed
    case noMenuBar
    /// No item at `level` (0 is the menu bar) has the wanted title; `available` are that level's titles.
    case missing(level: Int, available: [String])
    case disabled
    case failed
    /// The final path item opens a submenu instead of acting; `titles` are its children, in order.
    case submenu(titles: [String])
}

/// The screen as text, read the cheap way: `probe` moves when the screen does (no tree walk); `text` is one full read
/// that leaves the element map of the running turn untouched.
public protocol ScreenTextSource {
    func probe() -> Int
    func text() -> String
}

/// Posts input events. `post` uses physical key codes. `type` posts Unicode key events;
/// `paste` takes the clipboard-borrowing paste path of dictation output.
public protocol KeyPoster {
    func post(_ combo: KeyCombo)
    func type(_ text: String)
    func paste(_ text: String)
    /// A left click at a global point; false when it was not posted.
    func click(at point: CGPoint) -> Bool
}

extension KeyPoster {
    public func click(at point: CGPoint) -> Bool { false }
}

/// Where a `click X,Y` lands, read live at the moment it runs.
public enum PointResolution: Equatable {
    /// No look in this run, or the screenshot no longer describes the screen (another app in front, the window moved).
    case staleLook
    /// The global point, and the accessibility elements there: the deepest one first, then its nearest ancestors.
    case point(CGPoint, hits: [ResolvedElement])
    /// Another app's window (a banner, panel or overlay) is above the point: what the model saw is not what a click hits.
    case covered
}

public protocol PointTarget {
    func resolve(x: Int, y: Int) -> PointResolution
    /// Forgets the last look: the screen may have changed under it.
    func invalidate()
}

public protocol Settler {
    /// Returns when the screen has stopped changing (or the settler's own cap passed).
    func settle() async
}

public protocol CommandClock {
    func sleep(milliseconds: Int) async
}

/// Keeps keys going to the app the run started in. `ensure` brings it back before keys are posted and answers false
/// when it will not come (fail closed: nothing is typed into the wrong app); `remember` follows an app the run opened.
public struct CommandFocusGate {
    public var ensure: () async -> Bool
    public var remember: () -> Void
    /// An app the run opened: waits until it is frontmost, then follows it. False when it never comes to the front.
    public var follow: (FocusApp) async -> Bool
    public init(ensure: @escaping () async -> Bool, remember: @escaping () -> Void,
                follow: ((FocusApp) async -> Bool)? = nil) {
        self.ensure = ensure
        self.remember = remember
        self.follow = follow ?? { _ in remember(); return true }
    }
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
    /// The model wants a screenshot with the next turn; the lines after it do not run.
    case look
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
    /// `wait until` looks at the screen this often.
    public static let waitPollMilliseconds = 500
    public static let waitFullReadMilliseconds = 2_000
    /// `text` waits this long for an editable focus, polling at the settle poll interval.
    static let editableFocusMilliseconds = 1_000
    static let editableFocusPollMilliseconds = Int((CommandSession.settlePoll * 1_000).rounded())

    private let resolver: ElementResolver
    private let ax: AXActions
    private let launcher: AppLauncher
    private let keys: KeyPoster
    private let hotkeys: HotkeyTable
    private let environment: CommandEnvironment
    private let settler: Settler
    private let clock: CommandClock
    private let screen: ScreenTextSource?
    private let confirmGate: (String) async -> Bool
    private let stopped: () -> Bool
    private let focus: CommandFocusGate?
    private let pointer: PointTarget?
    /// The text last typed or set, capped: what a terminal Enter is about to run.
    private var lastTyped: String?

    public init(resolver: ElementResolver, ax: AXActions, launcher: AppLauncher, keys: KeyPoster,
                hotkeys: HotkeyTable, environment: CommandEnvironment, settler: Settler, clock: CommandClock,
                screen: ScreenTextSource? = nil, stopped: @escaping () -> Bool = { false }, focus: CommandFocusGate? = nil,
                pointer: PointTarget? = nil, confirmGate: @escaping (String) async -> Bool) {
        self.resolver = resolver
        self.ax = ax
        self.launcher = launcher
        self.keys = keys
        self.hotkeys = hotkeys
        self.environment = environment
        self.settler = settler
        self.clock = clock
        self.screen = screen
        self.confirmGate = confirmGate
        self.stopped = stopped
        self.focus = focus
        self.pointer = pointer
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

    /// The run follows the app it opened only once that app is frontmost: remembering at once would record the app that
    /// was in front before the (asynchronous) activation, and later keys would pull focus back to it.
    private func follow(_ opened: FocusApp, label: String) async -> Outcome {
        guard let focus else { return .ok }
        return await focus.follow(opened) ? .ok : .error("open \(label): did not come to the front")
    }

    /// `modelQuestion` is the model's own `confirm` text for this command. It is asked only when the policy has no
    /// question of its own for the action: the model's wording comes from the screen and may not describe what runs.
    private func execute(_ command: Command, modelQuestion: String?) async -> Outcome {
        let outcome = await executeUnchecked(command, modelQuestion: modelQuestion)
        // Whatever ran may have changed the screen, so the look no longer describes it. `look` makes the next anchor.
        if Self.changesScreen(command) { pointer?.invalidate() }
        return outcome
    }

    private static func changesScreen(_ command: Command) -> Bool {
        switch command {
        case .press, .focus, .set, .text, .key, .hotkey, .scroll, .menu, .open, .openTarget, .click: return true
        case .confirm(_, let inner): return changesScreen(inner)
        default: return false
        }
    }

    private func executeUnchecked(_ command: Command, modelQuestion: String?) async -> Outcome {
        if stopped() { return .error("stopped by the user") }
        // One AX read per command, and only for the verbs that look at the screen. A `confirm` around a verb that runs
        // through here again leaves the read to that inner run.
        var judged = command
        if case .confirm(_, let inner) = command { judged = inner }
        let wrapsRunVerb: Bool
        switch judged {
        case .press, .set, .text, .key, .open, .hotkey, .openTarget, .menu, .click: wrapsRunVerb = judged != command
        default: wrapsRunVerb = false
        }
        let focus = !wrapsRunVerb && Self.looksAtScreen(judged) ? environment.focus : FocusSnapshot()
        if !wrapsRunVerb, let refusal = refusal(for: judged, elementRole: nil, focus: focus) { return .error(refusal.message) }
        switch command {
        case .open(let name):
            if let refusal = await gate(command, label: name, modelQuestion: modelQuestion, focus: focus) { return refusal }
            guard let opened = await launcher.open(name) else { return .error("open \(name): no such app") }
            return await follow(opened, label: name)
        case .openTarget(let target, let app):
            if let refusal = await gate(command, label: OpenTarget.resolvedFilePath(target), modelQuestion: modelQuestion, focus: focus) {
                return refusal
            }
            guard let opened = await launcher.openTarget(target, app: app) else { return .error("open \(target): could not open it") }
            return await follow(opened, label: app ?? target)
        case .menu(let path):
            let shown = path.joined(separator: " > ")
            // Anything under the Apple menu is system-level: it asks whatever the item is called.
            let apple: ConfirmReason? = ax.menuStartsAtAppleMenu(path) ? .riskyLabel : nil
            if let refusal = await gate(command, label: path.last, modelQuestion: modelQuestion, focus: focus, also: apple) { return refusal }
            if let lost = await focusLost() { return lost }
            let outcome = ax.pressMenu(path: path)
            let result = Self.menuResult(outcome, path: path, shown: shown)
            // A missing menu bar opened nothing. Every other ending may have left a menu open on screen: close it.
            if outcome == .noMenuBar { return result }
            let wasOpen = await closeOpenMenu()
            if wasOpen, result == .ok { return .error("menu \"\(shown)\": the item was pressed but the menu stayed open; it was closed, check the screen before repeating") }
            return result
        case .hotkey(let name):
            switch hotkeys.resolve(name) {
            case .failure(let error): return .error(error.message)
            case .success(let combo):
                if let refusal = await gate(.key(combo), label: nil, modelQuestion: modelQuestion, focus: focus) { return refusal }
                if let lost = await focusLost() { return lost }
                keys.post(combo)
                return .ok
            }
        case .press(let ref):
            lastTyped = nil
            return await press(ref, modelQuestion: modelQuestion, focus: focus)
        case .click(let x, let y):
            lastTyped = nil
            return await click(x: x, y: y, modelQuestion: modelQuestion, focus: focus)
        case .focus(let id):
            lastTyped = nil
            return withElement(id: id, verb: "focus") { ax.focus($0) ? .ok : .error("focus \(id): action failed") }
        case .set(let id, let text):
            guard case .found(let element) = resolver.element(forID: id) else { return .error("set \(id): no such element") }
            if environment.isSecureInputOn { return .error("set \(id): secure input is on") }
            if let refusal = refusal(for: command, elementRole: element.role, focus: focus) { return .error(refusal.message) }
            if let refusal = await gate(command, label: nil, modelQuestion: modelQuestion, focus: focus) { return refusal }
            guard ax.setValue(element, to: text) else { return .error("set \(id): action failed") }
            lastTyped = nil
            return .ok
        case .text(let text):
            if environment.isSecureInputOn { return .error("text: secure input is on") }
            let command_ = String(((lastTyped ?? "") + text).prefix(Self.typedMemory))
            if let refusal = await gate(command, label: command_, modelQuestion: modelQuestion, focus: focus) { return refusal }
            if let lost = await focusLost() { return lost }
            if !(await focusIsEditable()) {
                return .error("text: nothing editable has keyboard focus; click or focus the field first")
            }
            if text.count > Self.pasteThreshold { keys.paste(text) } else { keys.type(text) }
            lastTyped = command_
            return .ok
        case .key(let combo):
            if environment.isSecureInputOn { return .error("key: secure input is on") }
            if let refusal = await gate(command, label: lastTyped, modelQuestion: modelQuestion, focus: focus) { return refusal }
            if let lost = await focusLost() { return lost }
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
        case .wait(.until(let text, let gone, let seconds)):
            return await waitUntil(text, gone: gone, seconds: seconds)
        case .confirm(let question, let inner):
            switch inner {
            case .press, .set, .text, .key, .open, .hotkey, .openTarget, .menu, .click:
                return await execute(inner, modelQuestion: question)
            default:
                guard await confirmGate(question) else { return .error("confirm declined by the user") }
                if stopped() { return .error("stopped by the user") }
                return await execute(inner, modelQuestion: nil)
            }
        case .say(let text): return .event(.say(text), ends: false)
        case .ask(let text): return .event(.ask(text), ends: true)
        case .done(let text): return .event(.done(text), ends: true)
        case .look: return .event(.look, ends: true)
        }
    }

    private static let submenuTitlesShown = 12

    private static func menuResult(_ outcome: MenuOutcome, path: [String], shown: String) -> Outcome {
        switch outcome {
        case .pressed: return .ok
        case .noMenuBar: return .error("menu \"\(shown)\": the frontmost app has no menu bar to read")
        case .disabled: return .error("menu \"\(shown)\": menu item disabled")
        case .failed: return .error("menu \"\(shown)\": action failed")
        case .submenu(let titles):
            let names = titles.filter { !$0.isEmpty }
            let list = names.prefix(submenuTitlesShown).joined(separator: ", ") + (names.count > submenuTitlesShown ? ", …" : "")
            return .error("menu \"\(shown)\": \"\(path.last ?? "")\" opens a submenu: \(list) — name one")
        case .missing(let level, let available):
            let place = level == 0 ? "the menu bar" : "\"\(path[level - 1])\""
            return .error("menu \"\(shown)\": no \"\(path[level])\" in \(place); available: \(available.joined(separator: ", "))")
        }
    }

    /// Closes a menu the command left open: AXCancel first, Escape when that did not close it. True when one was open.
    private func closeOpenMenu() async -> Bool {
        guard ax.menuIsOpen() else { return false }
        ax.closeMenu()
        if ax.menuIsOpen() { keys.post(KeyCombo(keyCode: 53)) }
        return true
    }

    /// Polls the screen every `waitPollMilliseconds` with no model turn between: the full read happens at the start and
    /// whenever the cheap probe moved. The limit counts the clock's sleeps, so a slow read can stretch it a little.
    private func waitUntil(_ text: String, gone: Bool, seconds: Int) async -> Outcome {
        guard let screen else { return .error("wait until: this screen cannot be read") }
        let wanted = MenuPath.fold(text)
        let shown = gone ? "wait until \"\(text)\" gone" : "wait until \"\(text)\""
        var probe = screen.probe()
        var sinceRead = 0
        var present = MenuPath.fold(screen.text()).contains(wanted)
        for _ in 0..<(seconds * 1000 / Self.waitPollMilliseconds) {
            if present != gone { return .ok }
            if stopped() || Task.isCancelled { return .error("stopped by the user") }
            await clock.sleep(milliseconds: Self.waitPollMilliseconds)
            let moved = screen.probe()
            sinceRead += 1
            // The probe is the fast path; it cannot see a status label change, so a full read comes at least every
            // `waitFullReadMilliseconds` anyway.
            if moved != probe || sinceRead * Self.waitPollMilliseconds >= Self.waitFullReadMilliseconds {
                probe = moved
                sinceRead = 0
                present = MenuPath.fold(screen.text()).contains(wanted)
            }
        }
        if present != gone { return .ok }
        return .error("\(shown): \(gone ? "still on screen" : "not on screen") after \(seconds) s")
    }

    private func press(_ ref: ElementRef, modelQuestion: String?, focus: FocusSnapshot) async -> Outcome {
        let lookup: ElementLookup
        let shown: String
        switch ref {
        case .id(let id): lookup = resolver.element(forID: id); shown = id
        case .label(let label): lookup = resolver.element(forLabel: label); shown = "\"\(label)\""
        }
        let element: ResolvedElement
        switch lookup {
        case .missing:
            var message = "press \(shown): no such element"
            if case .label(let label) = ref {
                let near = resolver.nearLabels(to: label, limit: 3)
                if !near.isEmpty { message += "; closest labels: " + near.map { "\"\($0)\"" }.joined(separator: ", ") }
            }
            return .error(message)
        case .ambiguous(let count): return .error("press \(shown): \(count) elements have this label, use an id")
        case .found(let found): element = found
        }
        if let refusal = await gate(.press(ref), label: element.label, modelQuestion: modelQuestion, focus: focus) { return refusal }
        if let stale = ax.revalidate(element) { return .error("press \(shown): \(stale)") }
        return ax.press(element) ? .ok : .error("press \(shown): action failed")
    }

    /// The policy sees what is under the point exactly as it would for a `press` on that element, and an agent chat
    /// input or a secure field is refused. The point is read again after a confirm: the screen may have moved meanwhile.
    static let coveredMessage = "click blocked: another window covers that point; look again"

    private func click(x: Int, y: Int, modelQuestion: String?, focus: FocusSnapshot) async -> Outcome {
        let fresh = "click needs a fresh look"
        guard let pointer else { return .error(fresh) }
        let resolved = pointer.resolve(x: x, y: y)
        if resolved == .covered { return .error(Self.coveredMessage) }
        guard case .point(let point, let hits) = resolved else { return .error(fresh) }
        if let refusal = ConfirmPolicy.refusal(forClickOn: hits) { return .error("click: " + refusal.message) }
        if let refusal = await gate(.click(x: x, y: y), label: ConfirmPolicy.riskyLabel(under: hits) ?? hits.lazy.compactMap(\.label).first,
                                    modelQuestion: modelQuestion, focus: focus) { return refusal }
        if let lost = await focusLost() { return lost }
        guard case .point(point, let again) = pointer.resolve(x: x, y: y), again == hits else { return .error(fresh) }
        if stopped() { return .error("stopped by the user") }
        return keys.click(at: point) ? .ok : .error("click \(x),\(y): not posted")
    }

    /// A withheld window is refused before any question is asked.
    private func refusal(for command: Command, elementRole: String?, focus: FocusSnapshot) -> ActionRefusal? {
        ConfirmPolicy.refusal(for: command, elementRole: elementRole, frontmostBundleID: environment.frontmostBundleID,
                              focus: focus)
    }

    private static func looksAtScreen(_ command: Command) -> Bool {
        switch command {
        case .press, .focus, .set, .text, .key, .hotkey, .scroll, .menu, .click: return true
        default: return false
        }
    }

    private func withElement(id: String, verb: String, _ action: (ResolvedElement) -> Outcome) -> Outcome {
        switch resolver.element(forID: id) {
        case .found(let element): return action(element)
        case .ambiguous: return .error("\(verb) \(id): ambiguous element")
        case .missing: return .error("\(verb) \(id): no such element")
        }
    }

    /// Before keys are posted: the run's app must be frontmost. An error outcome when it will not come back.
    private func focusLost() async -> Outcome? {
        guard let focus, !(await focus.ensure()) else { return nil }
        return .error("could not return focus to the app the run started in")
    }

    /// `text` is keystrokes: into a list they act as type-to-select. When the focus is a known non-text container, a
    /// field opening just after an action (a rename editor) may not hold it yet, so poll up to `editableFocusMilliseconds`.
    /// An unreadable focus is unknown: type at once, as before.
    private func focusIsEditable() async -> Bool {
        var waited = 0
        while environment.focus.blocksTyping {
            if waited >= Self.editableFocusMilliseconds || stopped() { return false }
            await clock.sleep(milliseconds: Self.editableFocusPollMilliseconds)
            waited += Self.editableFocusPollMilliseconds
        }
        return true
    }

    /// The confirm an action needs: the policy's own question when it has one, else the model's `confirm` text.
    /// Nil: go ahead.
    private func gate(_ command: Command, label: String?, modelQuestion: String?, focus: FocusSnapshot,
                      also: ConfirmReason? = nil) async -> Outcome? {
        let question: String
        if let reason = ConfirmPolicy.reason(for: command, elementLabel: label,
                                             frontmostBundleID: environment.frontmostBundleID,
                                             focusedIsComposer: environment.focusedIsMessageComposer,
                                             focus: focus) ?? also {
            question = ConfirmPolicy.question(for: reason, label: label, language: environment.language)
        } else if let modelQuestion {
            question = modelQuestion
        } else {
            return nil
        }
        guard await confirmGate(question) else { return .error("confirm declined by the user") }
        if stopped() { return .error("stopped by the user") }
        // The user took time to answer: the front window may have changed to one that must not be acted on.
        if let refusal = refusal(for: command, elementRole: nil, focus: environment.focus) { return .error(refusal.message) }
        return nil
    }
}
