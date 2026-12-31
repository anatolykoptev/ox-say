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

/// A screenshot for one turn: encoded bytes (`image/jpeg` or `image/png`, at most the daemon's 4 MiB). Held in memory
/// for the request only.
public struct CommandImage: Equatable {
    public var mime: String
    public var data: Data
    public init(mime: String, data: Data) {
        self.mime = mime
        self.data = data
    }
}

/// The body of `POST /v1/command/turn`.
public struct CommandTurnRequest: Equatable {
    /// Leads the history entry of a turn that carried an image (the daemon puts the same line in that turn's message).
    public static let screenshotMarker = "[screenshot]"

    public var request: String
    public var observation: String
    public var history: [CommandMessage]
    public var state: [String]
    public var image: CommandImage?
    public init(request: String, observation: String, history: [CommandMessage] = [], state: [String] = [],
                image: CommandImage? = nil) {
        self.request = request
        self.observation = observation
        self.history = history
        self.state = state
        self.image = image
    }

    var body: Data {
        let object: [String: Any] = [
            "request": request, "observation": observation, "state": state,
            "history": history.map { ["role": $0.role, "content": $0.content] },
        ]
        var data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
        // The image's base64 goes straight into the body: no String and no second JSON pass over it.
        guard let image, data.last == UInt8(ascii: "}") else { return data }
        let head = Data(#","image":{"mime":"\#(image.mime)","data":""#.utf8)
        let base64 = image.data.base64EncodedData()
        data.removeLast()
        data.reserveCapacity(data.count + head.count + base64.count + 3)
        data.append(head)
        data.append(base64)
        data.append(Data(#""}}"#.utf8))
        return data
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
    private var line: [UInt8] = []
    private var name = ""
    private var data: [String] = []

    /// One byte; an event comes out when its blank line does. Bytes are collected to the LF before they are decoded, so a
    /// multi-byte character cut between two network pieces is whole again.
    mutating func feed(_ byte: UInt8) -> SSEEvent? {
        guard byte == 0x0A else { line.append(byte); return nil }
        if line.last == 0x0D { line.removeLast() }
        defer { line.removeAll(keepingCapacity: true) }
        if line.isEmpty {
            defer { name = ""; data = [] }
            return (name.isEmpty && data.isEmpty) ? nil : SSEEvent(name: name, data: data.joined(separator: "\n"))
        }
        guard line.first != 0x3A else { return nil } // a comment
        let (field, value) = Self.split(String(decoding: line, as: UTF8.self))
        if field == "event" { name = value } else if field == "data" { data.append(value) }
        return nil
    }

    mutating func feed(_ chunk: Data) -> [SSEEvent] { chunk.compactMap { feed($0) } }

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

    public init(baseURL: URL = DaemonAddress.fallback, session: URLSession? = nil) {
        self.baseURL = baseURL
        self.session = session ?? DaemonSession.session(for: baseURL)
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
                    var closed = false
                    do {
                        for try await byte in bytes {
                            guard let event = parser.feed(byte), let mapped = Self.map(event) else { continue }
                            continuation.yield(mapped)
                            if case .line = mapped { continue }
                            closed = true
                            break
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
