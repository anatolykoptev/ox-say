import Foundation

/// Carries out the speech language section: reads, changes, and the one timer, which runs only while the section is in
/// view and there is something to wait for: a running download or a daemon that does not answer.
@MainActor
public final class SpeechLanguageController {
    public typealias Sleep = (TimeInterval) async throws -> Void

    public private(set) var values = SpeechLanguageValues() {
        didSet { if values != oldValue { changed(values) } }
    }
    private let client: StudioClient
    private let sleep: Sleep
    private let changed: (SpeechLanguageValues) -> Void
    private var active = false
    /// The newest read or change; an answer to an older one is dropped.
    private var latest = 0
    private var poll: Task<Void, Never>?

    public init(client: StudioClient,
                sleep: @escaping Sleep = { try await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) },
                changed: @escaping (SpeechLanguageValues) -> Void) {
        self.client = client
        self.sleep = sleep
        self.changed = changed
    }

    public var isPolling: Bool { poll != nil }

    /// A second between reads of a running download; five while the daemon does not answer or names a state the app
    /// does not know.
    public nonisolated static func pollDelay(_ values: SpeechLanguageValues) -> TimeInterval? {
        if values.availability == .unreachable { return 5 }
        switch values.status?.pack?.state {
        case .downloading: return 1
        case .unknown: return 5
        default: return nil
        }
    }

    /// Whether Settings is on screen. Arriving reads at once; leaving stops the timer.
    public func setActive(_ on: Bool) {
        guard on != active else { return }
        active = on
        if on {
            values.problem = nil
            Task { await reload() }
        } else {
            poll?.cancel()
            poll = nil
        }
    }

    public func reload() async {
        // A change in flight reads the newer state itself.
        guard !values.busy else { return }
        await read()
    }

    private func read() async {
        latest += 1
        let read = latest
        do {
            let status = try await client.speechLanguage()
            guard read == latest else { return }
            if let status {
                let rows = try? await client.speechModels()
                guard read == latest else { return }
                var next = values
                next.availability = .ready
                next.status = status
                if let rows { next.downloaded = SpeechDownloadedLanguage.of(rows, status: status) }
                values = next
            } else {
                values = SpeechLanguageValues()
            }
        } catch {
            guard read == latest else { return }
            values.availability = .unreachable
        }
        schedule()
    }

    private func schedule() {
        poll?.cancel()
        poll = nil
        guard active, let delay = Self.pollDelay(values) else { return }
        poll = Task { [weak self, sleep] in
            do { try await sleep(delay) } catch { return }
            guard !Task.isCancelled, let self else { return }
            self.poll = nil
            await self.reload()
        }
    }

    /// Picking a language, «Download» and «Try Again» are all this call.
    public func choose(_ code: String) async {
        await change(.choose) {
            let status = try await self.client.setSpeechLanguage(code)
            self.values.status = status
            self.values.availability = .ready
        }
    }

    public func cancelDownload() async {
        await change(.cancel) { try await self.client.cancelSpeechDownload() }
    }

    public func remove(_ id: String) async {
        await change(.remove) { try await self.client.removeSpeechModel(id: id) }
    }

    private func change(_ kind: SpeechLanguageText.Change, _ send: () async throws -> Void) async {
        guard !values.busy else { return }
        latest += 1
        values.busy = true
        values.problem = nil
        do { try await send() } catch { values.problem = SpeechLanguageText.problem(error, change: kind) }
        // Still busy while reading: the buttons wait for the state the change left behind.
        await read()
        values.busy = false
    }
}
