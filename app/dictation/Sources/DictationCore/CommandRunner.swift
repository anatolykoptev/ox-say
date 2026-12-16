import Foundation

/// How one turn's lines ended.
public enum RunOutcome: Equatable {
    /// Every line ran (or an `ask`/`done` ended the run); the events are the say/ask/done lines in order.
    case finished([CommandRunEvent])
    /// A line held the run. `notRun` are the lines after it.
    case failed(line: String, error: String, notRun: [String])
    /// A line is not a command at all.
    case invalid(line: String, error: String, notRun: [String])
    /// The stop layer ended the run.
    case stopped(StopReason)
}

/// The seam between the session and whatever runs command lines. Lines arrive as the model writes them. The
/// session cancels the task on a stop; an implementation must return promptly when it is cancelled.
public protocol CommandRunner {
    func run(lines: AsyncStream<String>) async -> RunOutcome
}

/// What the session needs of the stop layer. `StopController` is the real one.
public protocol CommandStopControl {
    func start()
    func finish()
    /// The quiet is over: the run may post again.
    func resume()
    /// A question waits for the person's answer (true) or no longer does (false): input then is not a pause.
    func waiting(_ on: Bool)
    /// The person said to go on in the app that is in front now: keys go there, not to the app the run began in.
    func adoptFrontmost()
    /// When the person last acted, on the session's clock; `-infinity` when never.
    var lastInput: TimeInterval { get }
}

extension CommandStopControl {
    public func resume() {}
    public func waiting(_ on: Bool) {}
    public func adoptFrontmost() {}
    public var lastInput: TimeInterval { -.infinity }
}

extension StopController: CommandStopControl {}

/// Runs the streamed lines through a `CommandExecutor`, one line at a time as each arrives. Blank lines and code-fence
/// lines never reach the parser (a model that wraps its reply in a fence would otherwise hold the run). After a failure,
/// an `ask` or a `done`, the rest of the stream is read and dropped, and counted as not run.
public struct ExecutorRunner: CommandRunner {
    public let executor: CommandExecutor

    public init(executor: CommandExecutor) { self.executor = executor }

    static func isNoise(_ line: String) -> Bool {
        let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty || trimmed.hasPrefix("```")
    }

    public func run(lines: AsyncStream<String>) async -> RunOutcome {
        var events: [CommandRunEvent] = []
        var held: (line: String, error: String, invalid: Bool)?
        var notRun: [String] = []
        var ended = false
        for await raw in lines {
            if Task.isCancelled { break }
            guard !Self.isNoise(raw) else { continue }
            let line = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if held != nil || ended { notRun.append(line); continue }
            switch CommandParser.parse(line) {
            case .failure(let error): held = (line, error.message, true)
            case .success(let command):
                switch await executor.run(command) {
                case .ok: break
                case .event(let event, let ends):
                    events.append(event)
                    ended = ends
                case .error(let message): held = (line, message, false)
                }
            }
        }
        if let held {
            return held.invalid ? .invalid(line: held.line, error: held.error, notRun: notRun)
                                : .failed(line: held.line, error: held.error, notRun: notRun)
        }
        return .finished(events)
    }
}

/// The executor's element lookups over the current observation. The observation changes every turn, so it is read
/// through a closure. The label is filled from the observation, which is what lets the policy see a risky `Send`.
public struct ObservationResolver<Element: Equatable>: ElementResolver {
    private let current: () -> CommandObservation<Element>?

    public init(current: @escaping () -> CommandObservation<Element>?) { self.current = current }

    public func element(forID id: String) -> ElementLookup {
        guard let observation = current(), observation.element(forID: id) != nil else { return .missing }
        return .found(resolved(id, in: observation))
    }

    public var focusedIsAgentChatInput: Bool {
        current()?.agent.chats.contains { $0.isFocused && $0.inputID != nil } ?? false
    }

    private func resolved(_ id: String, in observation: CommandObservation<Element>) -> ResolvedElement {
        ResolvedElement(id: id, label: observation.label(forID: id), role: observation.role(forID: id),
                        isAgentChatInput: observation.agent.chats.contains { $0.inputID == id })
    }

    public func nearLabels(to label: String, limit: Int) -> [String] {
        current()?.nearLabels(to: label, limit: limit) ?? []
    }

    public func element(forLabel label: String) -> ElementLookup {
        guard let observation = current() else { return .missing }
        switch observation.id(forLabel: label) {
        case .missing: return .missing
        case .ambiguous(let count): return .ambiguous(count)
        case .found(let id):
            return .found(resolved(id, in: observation))
        }
    }
}
