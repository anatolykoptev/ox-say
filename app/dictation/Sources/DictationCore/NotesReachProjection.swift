import Foundation

/// The one writer of the notes engine's row in Settings: the writer state, whether the notes run on an external server,
/// and whether that server answered the daemon's last probe. Everything the window learns about the notes model goes
/// through `apply`; the rest is when to ask.
@MainActor
public final class NotesReachProjection {
    /// How often an open Settings page asks again while the engine is external.
    nonisolated public static let recheckInterval: TimeInterval = 30

    private let get: () -> MeetingSettingsValues
    private let set: (MeetingSettingsValues) -> Void
    private let currentNotes: () -> NotesStatus?
    private let ask: () async throws -> NotesReachability
    private let recheckDelay: () -> TimeInterval?
    private let sleep: (TimeInterval) async -> Void
    /// Bumped by every `beginPass()` and `probe()`: an answer is applied only while its generation is the current one,
    /// so an older success can never overwrite a newer failure or a pass's clear.
    private var generation = 0
    private var timerGeneration = 0
    private var timer: Task<Void, Never>?

    /// `recheckDelay`: when the page should ask again (nil: not now); `sleep`: injected so a test drives the timer.
    public init(get: @escaping () -> MeetingSettingsValues, set: @escaping (MeetingSettingsValues) -> Void,
                notes: @escaping () -> NotesStatus?, ask: @escaping () async throws -> NotesReachability,
                recheckDelay: @escaping () -> TimeInterval? = { nil },
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) }) {
        self.get = get
        self.set = set
        self.currentNotes = notes
        self.ask = ask
        self.recheckDelay = recheckDelay
        self.sleep = sleep
    }

    /// `reach`: a new answer replaces the old; nil keeps it (a settings-only reload re-applies the status without a
    /// probe); a status that is not external forgets it.
    public func apply(_ notes: NotesStatus?, reach: NotesReachability? = nil) {
        var values = get()
        values.notesWriter = NotesWriterState.of(notes)
        let external = notes?.engine == "external"
        values.notesExternal = external
        if !external {
            values.notesReach = .unknown
        } else if let reach {
            values.notesReach = reach
        }
        set(values)
    }

    /// A refresh pass starts: nothing known about the server survives it until the pass has asked again.
    public func beginPass() {
        generation += 1
        apply(currentNotes(), reach: .unknown)
    }

    /// One probe of the external server, never for a local engine. Whatever cannot be answered (a failed call, a daemon
    /// that is down) is `unknown`, never the previous answer: green is only what the last probe said.
    public func probe() async {
        generation += 1
        let mine = generation
        guard currentNotes()?.engine == "external" else { return }
        let reach = (try? await ask()) ?? .unknown
        // A newer probe or pass began while this one was in flight: its answer, not this one, is the truth.
        guard mine == generation else { return }
        apply(currentNotes(), reach: reach)
    }

    /// (Re)arms the page's recheck: one timer at a time, whose tick is the same `probe()`. A timer that was replaced or
    /// stopped while it slept or probed exits before it can probe, cancel or re-arm anything.
    public func armRecheck() {
        timer?.cancel()
        timer = nil
        timerGeneration += 1
        let mine = timerGeneration
        guard let delay = recheckDelay() else { return }
        timer = Task { @MainActor [weak self] in
            await self?.sleep(delay)
            guard let self, !Task.isCancelled, mine == self.timerGeneration else { return }
            await self.probe()
            guard !Task.isCancelled, mine == self.timerGeneration else { return }
            self.armRecheck()
        }
    }

    public func stopRecheck() {
        timer?.cancel()
        timer = nil
        timerGeneration += 1
    }

    /// When the open page asks again: only while Settings is on screen and the engine is external.
    nonisolated public static func recheckDelay(visible: Bool, section: MainSection, notes: NotesStatus?) -> TimeInterval? {
        visible && section == .settings && notes?.engine == "external" ? recheckInterval : nil
    }
}
