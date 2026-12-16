import Foundation

/// The headless command driver's arguments and trace: pure, so the executable stays a thin shell around them.
/// `OxSayDictation --command-drive [--daemon URL] [--timeout SECONDS] [--confirm no|yes] [--trace] [--] REQUEST...`
public struct CommandDriveArgs: Equatable {
    public static let flag = "--command-drive"
    public static let defaultTimeout: TimeInterval = 120

    public var request: String
    /// Nil: the app's own address (the LaunchAgent's, else the fallback).
    public var daemon: URL?
    public var timeout: TimeInterval
    public var confirm: Bool
    /// Approve only a confirm whose question contains this text (case-insensitive, whitespace collapsed); decline the rest.
    public var confirmMatch: String?
    /// Dev only: also print every model line, each runner outcome and every observation (screen text).
    public var trace = false

    public enum UsageError: Error, Equatable {
        case missingRequest
        case missingValue(String)
        case unknownOption(String)
        case badDaemon(String)
        case badTimeout(String)
        case badConfirm(String)
        case badConfirmMatch
        case confirmConflict

        public var message: String {
            switch self {
            case .missingRequest: return "no request text"
            case .missingValue(let option): return "\(option) needs a value"
            case .unknownOption(let option): return "unknown option \(option)"
            case .badDaemon(let value): return "--daemon: not an http(s) URL with a host: \(value)"
            case .badTimeout(let value): return "--timeout: not a positive number of seconds: \(value)"
            case .badConfirm(let value): return "--confirm: expected no or yes, got \(value)"
            case .badConfirmMatch: return "--confirm-match: text is empty"
            case .confirmConflict: return "--confirm yes and --confirm-match cannot be combined"
            }
        }
    }

    public static let usage = "usage: OxSayDictation --command-drive [--daemon URL] [--timeout SECONDS] [--confirm no|yes | --confirm-match TEXT] [--trace] [--] REQUEST..."

    /// `arguments` is argv without the program name; the `--command-drive` flag may stand anywhere in it.
    public static func parse(_ arguments: [String]) -> Result<CommandDriveArgs, UsageError> {
        var parsed = CommandDriveArgs(request: "", daemon: nil, timeout: defaultTimeout, confirm: false)
        var words: [String] = []
        var index = 0
        var optionsDone = false
        func value(_ option: String) -> String? {
            index += 1
            return index < arguments.count ? arguments[index] : nil
        }
        while index < arguments.count {
            let argument = arguments[index]
            defer { index += 1 }
            if optionsDone || !argument.hasPrefix("--") {
                words.append(argument)
                continue
            }
            switch argument {
            case "--": optionsDone = true
            case flag: break
            case "--trace": parsed.trace = true
            case "--daemon":
                guard let raw = value(argument) else { return .failure(.missingValue(argument)) }
                guard let url = URL(string: raw), ["http", "https"].contains(url.scheme?.lowercased() ?? ""),
                      let host = url.host, !host.isEmpty else { return .failure(.badDaemon(raw)) }
                parsed.daemon = url
            case "--timeout":
                guard let raw = value(argument) else { return .failure(.missingValue(argument)) }
                guard let seconds = Double(raw), seconds.isFinite, seconds > 0 else { return .failure(.badTimeout(raw)) }
                parsed.timeout = seconds
            case "--confirm":
                guard let raw = value(argument) else { return .failure(.missingValue(argument)) }
                switch raw {
                case "yes": parsed.confirm = true
                case "no": parsed.confirm = false
                default: return .failure(.badConfirm(raw))
                }
            case "--confirm-match":
                guard let raw = value(argument) else { return .failure(.missingValue(argument)) }
                guard !Self.collapse(raw).isEmpty else { return .failure(.badConfirmMatch) }
                parsed.confirmMatch = raw
            default: return .failure(.unknownOption(argument))
            }
        }
        if parsed.confirm && parsed.confirmMatch != nil { return .failure(.confirmConflict) }
        parsed.request = words.joined(separator: " ").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !parsed.request.isEmpty else { return .failure(.missingRequest) }
        return .success(parsed)
    }
}

extension CommandDriveArgs {
    /// The answer to one confirm question: `--confirm-match` approves only a question containing its text.
    public func answers(confirm question: String) -> Bool {
        guard let confirmMatch else { return confirm }
        return Self.collapse(question).contains(Self.collapse(confirmMatch))
    }

    fileprivate static func collapse(_ text: String) -> String {
        text.split(whereSeparator: { $0.isWhitespace }).joined(separator: " ").lowercased()
    }
}

/// What the driver prints and exits with, per session state.
public enum CommandDriveTrace {
    public static let exitDone: Int32 = 0, exitFailed: Int32 = 1, exitUsage: Int32 = 2, exitTimeout: Int32 = 3

    /// The state's case name and payload as one JSON object, `t_ms` first-class. Payloads are the model's own lines and
    /// reason codes; the request and the observation are not part of any state and never printed.
    public static func line(_ state: SessionState, tMs: Int) -> String {
        var object: [String: Any] = ["t_ms": tMs]
        switch state {
        case .idle: object["state"] = "idle"
        case .observing: object["state"] = "observing"
        case .thinking: object["state"] = "thinking"
        case .running(let line): object["state"] = "running"; object["line"] = line
        case .busy: object["state"] = "busy"
        case .said(let text): object["state"] = "said"; object["text"] = text
        case .asking(let question): object["state"] = "asking"; object["question"] = question
        case .confirming(let question): object["state"] = "confirming"; object["question"] = question
        case .done(let text): object["state"] = "done"; if let text { object["text"] = text }
        case .stopped(let reason): object["state"] = "stopped"; object["reason"] = reason.rawValue
        case .paused: object["state"] = "paused"
        case .failed(let code): object["state"] = "failed"; object["reason"] = code
        case .modelUnavailable(let text): object["state"] = "model_unavailable"; object["text"] = text
        case .disabled: object["state"] = "disabled"
        case .limit: object["state"] = "limit"
        }
        return json(object)
    }

    /// A driver-level line (`ask_unanswered`, `timeout`, `usage`), not a session state.
    public static func event(_ name: String, tMs: Int, _ extra: [String: Any] = [:]) -> String {
        var object = extra
        object["state"] = name
        object["t_ms"] = tMs
        return json(object)
    }

    /// 0 only for a run that ended `done`; everything else (stopped, failed, refused, limit) is 1.
    public static func exitCode(for final: SessionState) -> Int32 {
        if case .done = final { return exitDone }
        return exitFailed
    }

    private static func json(_ object: [String: Any]) -> String {
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys, .withoutEscapingSlashes])) ?? Data()
        return String(decoding: data, as: UTF8.self)
    }
}

extension CommandDriveTrace {
    /// Every confirm question the driver answered, with its decision.
    public static func confirmDecision(question: String, approved: Bool, tMs: Int) -> String {
        event("confirm_decision", tMs: tMs, ["question": question, "approved": approved])
    }

    /// `--trace`: one model line, verbatim.
    public static func modelLine(_ text: String, n: Int, tMs: Int) -> String {
        event("line", tMs: tMs, ["n": n, "text": text])
    }

    /// `--trace`: the observation the session read.
    public static func observation(_ text: String, tMs: Int) -> String {
        event("observation", tMs: tMs, ["text": text])
    }

    /// `--trace`: how a turn's lines ended.
    public static func outcome(_ outcome: RunOutcome, tMs: Int) -> String {
        var extra: [String: Any] = [:]
        switch outcome {
        case .finished(let events):
            extra["kind"] = "finished"
            extra["events"] = events.map { event -> [String: Any] in
                switch event {
                case .say(let t): return ["type": "say", "text": t]
                case .ask(let t): return ["type": "ask", "text": t]
                case .done(let t): return ["type": "done", "text": t ?? NSNull()]
                case .look: return ["type": "look"]
                }
            }
        case .failed(let line, let error, let notRun):
            extra = ["kind": "failed", "line": line, "error": error, "not_run": notRun]
        case .invalid(let line, let error, let notRun):
            extra = ["kind": "invalid", "line": line, "error": error, "not_run": notRun]
        case .stopped(let reason):
            extra = ["kind": "stopped", "reason": reason.rawValue]
        }
        return event("outcome", tMs: tMs, extra)
    }
}

/// `--trace`: forwards the lines to `inner` and reports each line and the outcome.
public struct TracingRunner: CommandRunner {
    public let inner: CommandRunner
    public let onLine: @Sendable (Int, String) -> Void
    public let onOutcome: @Sendable (RunOutcome) -> Void

    public init(inner: CommandRunner, onLine: @escaping @Sendable (Int, String) -> Void,
                onOutcome: @escaping @Sendable (RunOutcome) -> Void) {
        self.inner = inner
        self.onLine = onLine
        self.onOutcome = onOutcome
    }

    public func run(lines: AsyncStream<String>) async -> RunOutcome {
        let (forwarded, continuation) = AsyncStream<String>.makeStream()
        let onLine = self.onLine
        let pump = Task {
            var n = 0
            for await line in lines { onLine(n, line); n += 1; continuation.yield(line) }
            continuation.finish()
        }
        let outcome = await withTaskCancellationHandler {
            await inner.run(lines: forwarded)
        } onCancel: { pump.cancel() }
        pump.cancel()
        onOutcome(outcome)
        return outcome
    }
}
