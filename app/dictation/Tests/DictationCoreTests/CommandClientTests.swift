import XCTest
@testable import DictationCore

/// The command turn client: the request body and the SSE stream of events. A URLProtocol stub stands in for the
/// daemon; nothing touches the network.
final class CommandClientTests: XCTestCase {
    // MARK: the SSE parser

    private func parse(_ chunks: [String]) -> [SSEEvent] {
        var parser = SSEParser()
        return chunks.flatMap { parser.feed(Data($0.utf8)) }
    }

    func testAnEventSplitAcrossChunksIsDeliveredOnceWhole() {
        let wire = "event: line\ndata: press \"Save\"\n\nevent: done\ndata: {\"lines\":1}\n\n"
        let whole = parse([wire])
        XCTAssertEqual(whole, [SSEEvent(name: "line", data: "press \"Save\""), SSEEvent(name: "done", data: "{\"lines\":1}")])
        // Every possible single cut of the stream gives the same events.
        for cut in 1..<wire.utf8.count {
            let bytes = Array(wire.utf8)
            var parser = SSEParser()
            let events = parser.feed(Data(bytes[..<cut])) + parser.feed(Data(bytes[cut...]))
            XCTAssertEqual(events, whole, "cut at \(cut)")
        }
    }

    func testAMultiByteCharacterCutInTheMiddleSurvives() {
        let bytes = Array("event: line\ndata: type \"Привет\"\n\n".utf8)
        let at = bytes.firstIndex(of: 0xD0)! + 1 // between the two bytes of "П"
        var parser = SSEParser()
        let events = parser.feed(Data(bytes[..<at])) + parser.feed(Data(bytes[at...]))
        XCTAssertEqual(events, [SSEEvent(name: "line", data: "type \"Привет\"")])
    }

    func testCRLFCommentsAndUnknownFieldsAreHandled() {
        let events = parse([": keep-alive\r\n\r\nevent: line\r\nid: 7\r\ndata: a\r\n\r\n"])
        XCTAssertEqual(events, [SSEEvent(name: "line", data: "a")])
    }

    func testAnUnfinishedEventIsNotDelivered() {
        XCTAssertEqual(parse(["event: line\ndata: half"]), [])
    }

    // MARK: the client

    private func client() -> CommandClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        return CommandClient(baseURL: URL(string: "http://127.0.0.1:1")!, session: URLSession(configuration: config))
    }

    private func collect(_ stream: AsyncThrowingStream<CommandTurnEvent, Error>) async throws -> [CommandTurnEvent] {
        var out: [CommandTurnEvent] = []
        for try await event in stream { out.append(event) }
        return out
    }

    private let turn = CommandTurnRequest(request: "open settings", observation: "frontmost: Notes",
                                          history: [CommandMessage(role: "user", content: "open settings"),
                                                    CommandMessage(role: "assistant", content: "press \"Gear\"")],
                                          state: ["failed: press \"x\": not found"])

    func testTheTurnIsPostedWithItsFourFieldsAndTheEventsComeBackInOrder() async throws {
        StubProtocol.script = .reply(status: 200, chunks: [
            "event: line\ndata: press \"Gear\"\n\nevent: li", "ne\ndata: say \"ok\"\n\n",
            "event: done\ndata: {\"lines\":2}\n\n",
        ])
        let events = try await collect(client().turn(turn))
        XCTAssertEqual(events, [.line("press \"Gear\""), .line("say \"ok\""), .done(lines: 2)])
        let seen = try XCTUnwrap(StubProtocol.lastRequest)
        XCTAssertEqual(seen.method, "POST")
        XCTAssertEqual(seen.path, "/v1/command/turn")
        let body = try XCTUnwrap(JSONSerialization.jsonObject(with: seen.body) as? [String: Any])
        XCTAssertEqual(Set(body.keys), ["request", "observation", "history", "state"])
        XCTAssertEqual(body["request"] as? String, "open settings")
        XCTAssertEqual(body["observation"] as? String, "frontmost: Notes")
        XCTAssertEqual(body["state"] as? [String], ["failed: press \"x\": not found"])
        let history = try XCTUnwrap(body["history"] as? [[String: String]])
        XCTAssertEqual(history, [["role": "user", "content": "open settings"], ["role": "assistant", "content": "press \"Gear\""]])
    }

    func testHeldAndErrorEventsCarryTheirReason() async throws {
        StubProtocol.script = .reply(status: 200, chunks: ["event: held\ndata: {\"reason\":\"model_busy\"}\n\n"])
        let held = try await collect(client().turn(turn))
        XCTAssertEqual(held, [.held(reason: "model_busy")])
        StubProtocol.script = .reply(status: 200, chunks: ["event: error\ndata: {\"error\":\"timeout\"}\n\n"])
        let error = try await collect(client().turn(turn))
        XCTAssertEqual(error, [.error("timeout")])
    }

    func testAStreamThatEndsWithoutAClosingEventIsAnInterruption() async throws {
        StubProtocol.script = .reply(status: 200, chunks: ["event: line\ndata: press \"A\"\n\n"])
        let events = try await collect(client().turn(turn))
        XCTAssertEqual(events, [.line("press \"A\""), .error("interrupted")])
    }

    func testA403IsTheCommandModeOffRefusal() async {
        StubProtocol.script = .reply(status: 403, chunks: ["{\"error\":\"command_mode_off\"}"])
        do {
            _ = try await collect(client().turn(turn))
            XCTFail("a 403 must throw")
        } catch {
            XCTAssertEqual(error as? CommandClientError, .disabled)
        }
    }

    func testAnotherStatusAndAnUnreachableDaemonAreNamed() async {
        StubProtocol.script = .reply(status: 400, chunks: ["{}"])
        do { _ = try await collect(client().turn(turn)); XCTFail() } catch {
            XCTAssertEqual(error as? CommandClientError, .refused(400))
        }
        StubProtocol.script = .fail
        do { _ = try await collect(client().turn(turn)); XCTFail() } catch {
            XCTAssertEqual(error as? CommandClientError, .unreachable)
        }
    }

    func testCancellingTheConsumerCancelsTheRequest() async throws {
        let stopped = expectation(description: "the request was cancelled")
        StubProtocol.script = .hang(onStop: { stopped.fulfill() })
        let stream = client().turn(turn)
        let consumer = Task { for try await _ in stream {} }
        try await Task.sleep(nanoseconds: 300_000_000) // the request is under way: the stub never answers
        consumer.cancel()
        await fulfillment(of: [stopped], timeout: 5)
    }
}

/// One scripted answer at a time; the tests in this file run one after another.
final class StubProtocol: URLProtocol {
    enum Script {
        case reply(status: Int, chunks: [String])
        case hang(onStop: () -> Void)
        case fail
    }

    static var script: Script = .fail
    static var lastRequest: (method: String, path: String, body: Data)?

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        var body = request.httpBody ?? Data()
        if let stream = request.httpBodyStream {
            stream.open()
            var buffer = [UInt8](repeating: 0, count: 4096)
            while stream.hasBytesAvailable {
                let n = stream.read(&buffer, maxLength: buffer.count)
                if n <= 0 { break }
                body.append(contentsOf: buffer[..<n])
            }
            stream.close()
        }
        Self.lastRequest = (request.httpMethod ?? "", request.url?.path ?? "", body)
        switch Self.script {
        case .fail:
            client?.urlProtocol(self, didFailWithError: URLError(.cannotConnectToHost))
        case .hang:
            break
        case let .reply(status, chunks):
            let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: "HTTP/1.1",
                                           headerFields: ["Content-Type": "text/event-stream"])!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            for chunk in chunks { client?.urlProtocol(self, didLoad: Data(chunk.utf8)) }
            client?.urlProtocolDidFinishLoading(self)
        }
    }

    override func stopLoading() {
        if case let .hang(onStop) = Self.script { onStop() }
    }
}
