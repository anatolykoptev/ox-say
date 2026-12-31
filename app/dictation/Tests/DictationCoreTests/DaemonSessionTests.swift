import Foundation
import XCTest
@testable import DictationCore

/// Records the requests to one port that go through `URLSession.shared` (a registered protocol class reaches that
/// session only) and fails them, so they never reach the server.
final class SharedSessionTrap: URLProtocol {
    private static let lock = NSLock()
    private static var port = 0
    private static var trapped: [String] = []

    static func arm(port: Int) {
        lock.withLock {
            self.port = port
            trapped = []
        }
    }

    static var seen: [String] { lock.withLock { trapped } }

    override class func canInit(with request: URLRequest) -> Bool {
        lock.withLock { request.url?.port == port }
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        Self.lock.withLock { Self.trapped.append(request.url?.path ?? "") }
        client?.urlProtocol(self, didFailWithError: URLError(.cannotConnectToHost))
    }

    override func stopLoading() {}
}

/// The owner bearer must not be handed to a system or PAC proxy. Setting a system proxy is not something a test may
/// do, so this proves the two halves: the production client leaves `URLSession.shared` (which follows that proxy) for
/// a loopback daemon, and the session it uses has an empty proxy dictionary.
final class DaemonSessionTests: XCTestCase {
    private static let token = String(repeating: "0a", count: 32)

    func testTheStudioClientSendsAndUploadsToALoopbackDaemonOutsideTheSharedSession() async throws {
        let listener = try LoopbackListener()
        defer { listener.stop() }
        SharedSessionTrap.arm(port: Int(listener.port))
        XCTAssertTrue(URLProtocol.registerClass(SharedSessionTrap.self))
        defer { URLProtocol.unregisterClass(SharedSessionTrap.self) }
        let studio = StudioClient(baseURL: URL(string: listener.origin)!)

        // The listener answers 404, so the call throws; where the request went is what is asserted.
        _ = try? await GlossaryClient(studio: studio, ownerToken: { Self.token }).approve(id: "abc")
        let file = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent("ox-say-session-\(UUID().uuidString)")
        try Data("clip".utf8).write(to: file)
        defer { try? FileManager.default.removeItem(at: file) }
        _ = try? await studio.upload(studio.post("v1/upload-probe", body: nil, timeout: 5), file)

        XCTAssertEqual(SharedSessionTrap.seen, [], "went through URLSession.shared, which follows the system proxy")
        // The trap does see the shared session, so its silence above means something.
        _ = try? await URLSession.shared.data(from: URL(string: "\(listener.origin)/control")!)
        XCTAssertEqual(SharedSessionTrap.seen, ["/control"])
        XCTAssertEqual(listener.connections.sorted(),
                       ["POST /v1/glossary/abc/approve HTTP/1.1", "POST /v1/upload-probe HTTP/1.1"])
    }

    /// Every other daemon client, built with its production default transport. A row fails when its client goes back to
    /// `URLSession.shared`.
    func testEveryDaemonClientReachesALoopbackDaemonOutsideTheSharedSession() async throws {
        let turn = CommandTurnRequest(request: "open settings", observation: "frontmost: Notes", history: [], state: [])
        let rows: [(client: String, expected: String, call: (URL) async -> Void)] = [
            ("SessionClient", "DELETE /v1/audio/transcriptions/sessions/abc HTTP/1.1",
             { try? await SessionClient(baseURL: $0).delete(id: "abc") }),
            ("SpeechClient", "GET /v1/audio/voices HTTP/1.1", { _ = try? await SpeechClient(baseURL: $0).voices() }),
            ("TranscriptionClient", "GET /status HTTP/1.1", { _ = await TranscriptionClient(baseURL: $0).reachable() }),
            ("StreamingTranscriber", "POST /v1/audio/transcriptions/sessions HTTP/1.1", { base in
                let transcriber = StreamingTranscriber(baseURL: base)
                transcriber.begin() // creates the session in its own task: wait for that request to land somewhere
                for _ in 0..<200 where !Self.reached() { try? await Task.sleep(nanoseconds: 10_000_000) }
            }),
            ("CommandClient", "POST /v1/command/turn HTTP/1.1",
             { do { for try await _ in CommandClient(baseURL: $0).turn(turn) {} } catch {} }),
        ]
        XCTAssertTrue(URLProtocol.registerClass(SharedSessionTrap.self))
        defer { URLProtocol.unregisterClass(SharedSessionTrap.self) }
        for row in rows {
            let listener = try LoopbackListener()
            defer { listener.stop() }
            SharedSessionTrap.arm(port: Int(listener.port))
            Self.current = listener

            await row.call(URL(string: listener.origin)!)

            XCTAssertEqual(SharedSessionTrap.seen, [], "\(row.client) went through URLSession.shared")
            XCTAssertEqual(listener.connections, [row.expected], row.client)
            Self.current = nil
        }
    }

    private static var current: LoopbackListener?

    /// Whether a request to the current row's server has arrived, there or in the trap.
    private static func reached() -> Bool {
        current?.connections.isEmpty == false || !SharedSessionTrap.seen.isEmpty
    }

    func testOnlyALoopbackHostGetsTheSessionWithNoProxy() {
        XCTAssertEqual(DaemonSession.direct.configuration.connectionProxyDictionary?.isEmpty, true)
        for address in ["http://127.0.0.1:8094", "http://127.1.2.3:8094", "http://localhost:8094", "http://[::1]:8094",
                        "http://localhost.:8094", "http://127.0.0.1.:8094", "http://[::ffff:127.0.0.1]:8094"] {
            XCTAssertTrue(DaemonSession.session(for: URL(string: address)) === DaemonSession.direct, address)
        }
        for address in ["http://192.168.1.20:8094", "http://example.com:8094", "http://[fe80::1]:8094",
                        "http://127.0.0.1.nip.io:8094", "http://localhost.example.com:8094", "http://[::ffff:8.8.8.8]:8094",
                        "http://127.0.0.1@example.com:8094", "http://localhost:80@example.com:8094"] {
            XCTAssertTrue(DaemonSession.session(for: URL(string: address)) === URLSession.shared, address)
        }
    }
}
