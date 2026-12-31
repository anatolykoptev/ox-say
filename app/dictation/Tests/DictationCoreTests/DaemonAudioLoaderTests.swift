import AVFoundation
import XCTest
@testable import DictationCore

/// `DaemonAudioLoader` behind a real `AVURLAsset`, against a loopback server that answers Range as the daemon does.
final class DaemonAudioLoaderTests: XCTestCase {
    private static let seconds = 60
    private static let chunk = 1 << 16
    private static let wav = WAV.pcm16([Float](repeating: 0, count: seconds * 16_000), sampleRate: 16_000)

    private static func range(_ head: String) -> (first: Int, last: Int)? {
        guard let line = head.components(separatedBy: "\r\n").first(where: { $0.hasPrefix("Range: bytes=") }) else { return nil }
        let numbers = line.split { !$0.isNumber }.compactMap { Int($0) }
        return numbers.count == 2 ? (numbers[0], numbers[1]) : nil
    }

    /// The 206 for `head`; `short` cuts the body to half while the headers stay consistent with what is sent.
    private static func partial(_ head: String, short: Bool = false) -> Data {
        guard let asked = range(head) else { return Data("HTTP/1.1 400 Bad\r\nContent-Length: 0\r\n\r\n".utf8) }
        let last = min(asked.last, wav.count - 1)
        var body = wav.subdata(in: asked.first..<(last + 1))
        if short { body = body.prefix(body.count / 2) }
        let headers = "HTTP/1.1 206 Partial Content\r\nContent-Type: audio/wav\r\nContent-Length: \(body.count)\r\n"
            + "Content-Range: bytes \(asked.first)-\(last)/\(wav.count)\r\nConnection: close\r\n\r\n"
        return Data(headers.utf8) + body
    }

    private func loader(_ listener: LoopbackListener) -> DaemonAudioLoader {
        DaemonAudioLoader(url: URL(string: "\(listener.origin)/v1/meetings/m/audio")!, chunkBytes: Self.chunk)
    }

    private func wait(_ what: String, until done: () -> Bool) async {
        for _ in 0..<1000 where !done() { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(done(), "timed out waiting for \(what)")
    }

    /// Mutation: DaemonAudioLoader.asset, the plain HTTP address -> AVFoundation loads it itself -> RED.
    func testTheAssetLoadsAndSeeksThroughBoundedRangesOutsideTheSharedSession() async throws {
        let listener = try LoopbackListener { Self.partial($0) }
        defer { listener.stop() }
        SharedSessionTrap.arm(port: Int(listener.port))
        XCTAssertTrue(URLProtocol.registerClass(SharedSessionTrap.self))
        defer { URLProtocol.unregisterClass(SharedSessionTrap.self) }
        let loader = loader(listener)
        defer { loader.cancel() }
        let item = AVPlayerItem(asset: loader.asset)
        let player = AVPlayer(playerItem: item)
        defer { player.replaceCurrentItem(with: nil) }

        await wait("the item") { item.status != .unknown }
        XCTAssertEqual(item.status, .readyToPlay, "\(String(describing: item.error))")
        XCTAssertEqual(item.duration.seconds, Double(Self.seconds), accuracy: 0.01)
        let target = CMTime(seconds: 50, preferredTimescale: 600)
        let landed = await player.seek(to: target, toleranceBefore: .zero, toleranceAfter: .zero)
        XCTAssertTrue(landed)
        XCTAssertEqual(player.currentTime().seconds, 50, accuracy: 0.01)

        let byte = 44 + 50 * 32_000
        await wait("a range at the seek target") {
            listener.heads.contains { Self.range($0).map { $0.first <= byte && byte <= $0.last } ?? false }
        }
        for head in listener.heads {
            let asked = Self.range(head)
            XCTAssertTrue(asked.map { $0.last - $0.first < Self.chunk } ?? false, "an unbounded request: \(head)")
            XCTAssertFalse(head.contains("AppleCoreMedia"), "AVFoundation loaded it itself, by the system proxy: \(head)")
        }
        XCTAssertEqual(SharedSessionTrap.seen, [], "went through URLSession.shared, which follows the system proxy")
    }

    func testAServerErrorFailsTheItem() async throws {
        let listener = try LoopbackListener { _ in Data("HTTP/1.1 500 No\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".utf8) }
        defer { listener.stop() }
        try await assertTheItemFails(listener)
    }

    func testABodyShorterThanAskedFailsTheItem() async throws {
        let listener = try LoopbackListener { Self.partial($0, short: true) }
        defer { listener.stop() }
        try await assertTheItemFails(listener)
    }

    private func assertTheItemFails(_ listener: LoopbackListener) async throws {
        let loader = loader(listener)
        defer { loader.cancel() }
        let item = AVPlayerItem(asset: loader.asset)
        let player = AVPlayer(playerItem: item)
        defer { player.replaceCurrentItem(with: nil) }
        await wait("the item") { item.status != .unknown }
        XCTAssertEqual(item.status, .failed)
    }

    /// Mutation: DaemonAudioLoader.cancel, delete `fetches.values.forEach { $0.cancel() }` -> RED.
    func testCancelStopsAFetchInFlight() async throws {
        let listener = try LoopbackListener { _ in nil }
        defer { listener.stop() }
        let loader = loader(listener)
        let item = AVPlayerItem(asset: loader.asset)
        let player = AVPlayer(playerItem: item)
        defer { player.replaceCurrentItem(with: nil) }
        await wait("the fetch") { !listener.connections.isEmpty }
        XCTAssertEqual(listener.abandoned, 0)

        loader.cancel()

        await wait("the client to hang up") { listener.abandoned == listener.connections.count }
    }

    func testOnlyAWholeRangeCounts() {
        func total(_ status: Int, _ contentRange: String, _ bytes: Int) -> Int64? {
            let response = HTTPURLResponse(url: URL(string: "http://127.0.0.1/")!, statusCode: status, httpVersion: nil,
                                           headerFields: ["Content-Range": contentRange])
            return DaemonAudioLoader.total(response, holding: bytes, from: 10, count: 10)
        }
        XCTAssertEqual(total(206, "bytes 10-19/100", 10), 100)
        XCTAssertEqual(total(206, "bytes 10-14/15", 5), 15, "cut short by the end of the resource")
        XCTAssertNil(total(200, "bytes 10-19/100", 10))
        XCTAssertNil(total(206, "bytes 10-19/100", 9), "a body shorter than its range")
        XCTAssertNil(total(206, "bytes 10-14/100", 5), "a range shorter than asked")
        XCTAssertNil(total(206, "bytes 0-9/100", 10), "another range")
        XCTAssertNil(total(206, "bytes */100", 10))
    }
}
