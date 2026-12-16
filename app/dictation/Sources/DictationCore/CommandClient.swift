import Foundation

/// One earlier message of the same run, as the daemon's `history` takes it.
public struct CommandMessage: Equatable {
    public var role: String
    public var content: String
    public init(role: String, content: String) {
        self.role = role
        self.content = content
    }
}

/// The body of `POST /v1/command/turn`.
public struct CommandTurnRequest: Equatable {
    public var request: String
    public var observation: String
    public var history: [CommandMessage]
    public var state: [String]
    public init(request: String, observation: String, history: [CommandMessage] = [], state: [String] = []) {
        self.request = request
        self.observation = observation
        self.history = history
        self.state = state
    }

    var body: Data {
        let object: [String: Any] = [
            "request": request, "observation": observation, "state": state,
            "history": history.map { ["role": $0.role, "content": $0.content] },
        ]
        return (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
    }
}

/// What the daemon streams for one turn.
public enum CommandTurnEvent: Equatable {
    case line(String)
    case done(lines: Int)
    /// The turn did not run: `dictation`, `notes`, `memory`, `not_installed` or `model_busy`.
    case held(reason: String)
    /// `superseded`, `timeout`, `truncated`, `model_error`, or `interrupted` when the stream ended without a closing event.
    case error(String)
}

public enum CommandClientError: Error, Equatable {
    /// 403: command mode is off in the daemon's settings.
    case disabled
    case refused(Int)
    case unreachable
}

/// The seam the session talks through.
public protocol CommandTurning {
    func turn(_ request: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error>
}

struct SSEEvent: Equatable {
    var name: String
    var data: String
}

/// Server-sent events, fed in whatever pieces the network delivers. A line ends at LF (a CR before it is dropped), so a
/// multi-byte character cut between two pieces is whole again before it is decoded.
struct SSEParser {
    private var buffer = Data()
    private var name = ""
    private var data: [String] = []

    mutating func feed(_ chunk: Data) -> [SSEEvent] {
        buffer.append(chunk)
        var events: [SSEEvent] = []
        while let end = buffer.firstIndex(of: 0x0A) {
            var raw = buffer[buffer.startIndex..<end]
            buffer = Data(buffer[buffer.index(after: end)...])
            if raw.last == 0x0D { raw = raw.dropLast() }
            let line = String(decoding: raw, as: UTF8.self)
            if line.isEmpty {
                if !name.isEmpty || !data.isEmpty { events.append(SSEEvent(name: name, data: data.joined(separator: "\n"))) }
                name = ""
                data = []
            } else if !line.hasPrefix(":") {
                let (field, value) = Self.split(line)
                if field == "event" { name = value } else if field == "data" { data.append(value) }
            }
        }
        return events
    }

    private static func split(_ line: String) -> (String, String) {
        guard let colon = line.firstIndex(of: ":") else { return (line, "") }
        var value = line[line.index(after: colon)...]
        if value.first == " " { value = value.dropFirst() }
        return (String(line[..<colon]), String(value))
    }
}

/// `POST /v1/command/turn` on the ox-say daemon. The route is open to the app (only turning command mode on is an
/// owner change), so no bearer goes with it. Nothing here is logged: the request and the lines are the user's screen.
public struct CommandClient: CommandTurning {
    /// A turn is cut off by the daemon after 2 minutes; this bound is on silence, not on the whole turn.
    static let idleTimeout: TimeInterval = 130

    public var baseURL: URL
    public var session: URLSession

    public init(baseURL: URL = DaemonAddress.fallback, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.session = session
    }

    /// The app's own client: the daemon's address from the LaunchAgent.
    public static func current() -> CommandClient {
        CommandClient(baseURL: DaemonAddress.url(agentPlist: try? Data(contentsOf: DaemonAddress.agentPlist)))
    }

    /// Cancelling the consumer cancels the HTTP request.
    public func turn(_ turn: CommandTurnRequest) -> AsyncThrowingStream<CommandTurnEvent, Error> {
        var request = URLRequest(url: baseURL.appendingPathComponent("v1/command/turn"))
        request.httpMethod = "POST"
        request.timeoutInterval = Self.idleTimeout
        request.httpBody = turn.body
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
        let session = self.session
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let (bytes, response): (URLSession.AsyncBytes, URLResponse)
                    do { (bytes, response) = try await session.bytes(for: request) } catch is CancellationError { throw CancellationError() } catch {
                        throw CommandClientError.unreachable
                    }
                    let status = (response as? HTTPURLResponse)?.statusCode ?? 200
                    if status == 403 { throw CommandClientError.disabled }
                    guard status == 200 else { throw CommandClientError.refused(status) }
                    var parser = SSEParser()
                    var chunk = Data()
                    var closed = false
                    do {
                        for try await byte in bytes {
                            chunk.append(byte)
                            guard byte == 0x0A else { continue }
                            for event in parser.feed(chunk) {
                                let mapped = Self.map(event)
                                if let mapped {
                                    continuation.yield(mapped)
                                    switch mapped {
                                    case .line: break
                                    default: closed = true
                                    }
                                }
                            }
                            chunk = Data()
                            if closed { break }
                        }
                    } catch is CancellationError { throw CancellationError() } catch {
                        if Task.isCancelled { throw CancellationError() }
                        throw CommandClientError.unreachable
                    }
                    if !closed { continuation.yield(.error("interrupted")) }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    private static func map(_ event: SSEEvent) -> CommandTurnEvent? {
        func field(_ key: String) -> Any? {
            (try? JSONSerialization.jsonObject(with: Data(event.data.utf8)) as? [String: Any])?[key]
        }
        switch event.name {
        case "line": return .line(event.data)
        case "done": return .done(lines: field("lines") as? Int ?? 0)
        case "held": return .held(reason: field("reason") as? String ?? "")
        case "error": return .error(field("error") as? String ?? "model_error")
        default: return nil
        }
    }
}
