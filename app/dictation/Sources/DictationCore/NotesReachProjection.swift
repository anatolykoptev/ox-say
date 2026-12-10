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

    public init(get: @escaping () -> MeetingSettingsValues, set: @escaping (MeetingSettingsValues) -> Void,
                notes: @escaping () -> NotesStatus?, ask: @escaping () async throws -> NotesReachability) {
        self.get = get
        self.set = set
        self.currentNotes = notes
        self.ask = ask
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
    public func beginPass() { apply(currentNotes(), reach: .unknown) }

    /// One probe of the external server, never for a local engine. Whatever cannot be answered (a failed call, a daemon
    /// that is down) is `unknown`, never the previous answer: green is only what the last probe said.
    public func probe() async {
        guard currentNotes()?.engine == "external" else { return }
        let reach = (try? await ask()) ?? .unknown
        apply(currentNotes(), reach: reach)
    }

    /// When the open page asks again: only while Settings is on screen and the engine is external.
    nonisolated public static func recheckDelay(visible: Bool, section: MainSection, notes: NotesStatus?) -> TimeInterval? {
        visible && section == .settings && notes?.engine == "external" ? recheckInterval : nil
    }
}
