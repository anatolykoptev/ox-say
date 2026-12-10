import Combine
import Foundation

/// What the cue card renders of the live hints: the newest lines, a quiet sentence when the worker says why it is not
/// producing, and the provider's name when the call's text leaves this Mac.
public struct LiveHintsView: Equatable {
    public var lines: [LiveHint]
    public var quiet: L10nKey?
    public var cloud: String?
    /// The daemon's hint session the lines belong to: a hint's number is only meaningful within it.
    public var session: String = ""

    public static let empty = LiveHintsView(lines: [], quiet: nil, cloud: nil)

    /// The quiet line says hints cannot work until the user acts in Settings: the strip offers the way there.
    public var blocked: Bool {
        guard let quiet else { return false }
        return [.hintsNeedCaptions, .hintsSettingsOff, .hintsFailed].contains(quiet)
    }
}

/// The hints preference and the session the app keeps with the daemon. The daemon's worker runs only while somebody
/// looks, so this asks for hints (the demand on `LiveCaptionsSource`, which carries them on its one poll) only while the
/// preference is on, a consumer (the card, the folded plate's peek) wants them and this app is recording; it opens the
/// daemon's session when that begins, sends the notes again when they change or the daemon forgot them, and ends the
/// session when the demand ends.
@MainActor
public final class LiveHints: ObservableObject {
    /// `card`: the unfolded surface shows the strip. `peek`: the folded plate shows its newest hint under the row.
    public enum Consumer: Hashable { case card, peek }

    public static let defaultsKey = "hints.on"
    /// The notes are sent this long after the last edit.
    public static let notesDebounce: TimeInterval = 1
    /// At most this many lines are shown.
    public static let shownMax = 3

    public typealias Put = (_ id: String, _ notes: String, _ language: String, _ demand: String) async throws -> String
    public typealias Delete = (_ id: String) async throws -> Void

    private let defaults: UserDefaults
    private let source: LiveCaptionsSource
    private let put: Put
    private let delete: Delete
    private let notes: () -> String
    private let language: () -> String
    private let recordingID: () -> String?
    private let pause: (TimeInterval) async -> Void

    private var consumers = Set<Consumer>()
    /// The meeting whose session is open (or being opened) with the daemon.
    private var active: String?
    private var debounce: Task<Void, Never>?
    /// A PUT sent because the daemon asked for the context again; the poll in flight may still say so once more.
    private var contextAnswered = false
    private var token: UUID?
    /// The name of the current demand for hints, made here when a demand begins (off to on, or a new recording) and sent
    /// with every PUT of it. The daemon keeps its session, ring and shown hints while the token stays the same (a notes
    /// edit) and starts a new session when it changes.
    private var demandToken = ""
    /// What is owed to the daemon, in order. PUT and DELETE go one at a time, so a DELETE can never overtake the PUT
    /// before it nor a PUT land behind the DELETE that ended its session.
    private enum Op: Equatable { case put(String), delete(String) }
    private var queue: [Op] = []
    private var draining = false
    /// Whether the daemon's session for `active` is settled: every DELETE and PUT queued when the demand began has
    /// finished. Until then the source is told the hints are not wanted (captions keep polling), or a read could renew the
    /// session that is about to be ended and its hints would pass the new epoch's check.
    private var settled = false
    /// The preference as an observable value, for the switch in the card's header and the one in Settings. The defaults
    /// key stays the truth (`isOn`); this only says that it moved.
    @Published public private(set) var enabled: Bool

    public init(defaults: UserDefaults, source: LiveCaptionsSource, put: @escaping Put, delete: @escaping Delete,
                notes: @escaping () -> String, language: @escaping () -> String, recordingID: @escaping () -> String?,
                pause: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) }) {
        self.defaults = defaults
        self.source = source
        self.put = put
        self.delete = delete
        self.notes = notes
        self.language = language
        self.recordingID = recordingID
        self.pause = pause
        enabled = Self.preference(defaults)
        token = source.addObserver { [weak self] event in
            if case .changed(let id) = event { self?.feedChanged(id) }
        }
    }

    /// Hints are on until the user turns them off (owner 12-10): the notes model that reads the call's text runs on this
    /// Mac only, nothing leaves it. The one place the default is decided.
    public static func preference(_ defaults: UserDefaults) -> Bool { (defaults.object(forKey: defaultsKey) as? Bool) ?? true }

    public var isOn: Bool { Self.preference(defaults) }

    public func setOn(_ on: Bool) {
        defaults.set(on, forKey: Self.defaultsKey)
        if enabled != on { enabled = on }
        reconcile()
    }

    /// A surface that shows hints says whether it is up.
    public func setConsumer(_ consumer: Consumer, wants: Bool) { setConsumers([consumer: wants]) }

    /// Several surfaces change what they want at once (a fold hands the strip's demand to the peek): one step, so the
    /// session never sees an instant with nobody asking and ends.
    public func setConsumers(_ wants: [Consumer: Bool]) {
        for (consumer, want) in wants {
            if want { consumers.insert(consumer) } else { consumers.remove(consumer) }
        }
        reconcile()
    }

    /// Whether `consumer` is asking now (the surface's tests read this instead of a session).
    func isWanted(by consumer: Consumer) -> Bool { consumers.contains(consumer) }

    /// The app's recording started or ended.
    public func recordingChanged() { reconcile() }

    /// The cue-card notes were edited: the daemon gets the last text once the typing pauses.
    public func notesChanged() {
        guard active != nil else { return }
        debounce?.cancel()
        debounce = Task { @MainActor [weak self] in
            guard let self else { return }
            await self.pause(Self.notesDebounce)
            guard !Task.isCancelled, let id = self.active else { return }
            self.send(id)
        }
    }

    /// Hints are wanted for this meeting now, or nil.
    private var demand: String? {
        guard isOn, !consumers.isEmpty, let id = recordingID(), source.hintsEligible(id) else { return nil }
        return id
    }

    private func reconcile() {
        let wanted = demand
        if wanted == active { return }
        debounce?.cancel()
        let previous = active
        active = wanted
        demandToken = wanted == nil ? "" : UUID().uuidString
        contextAnswered = false
        settled = false
        publishDemand()
        if let previous { end(previous) }
        if let wanted { send(wanted) }
    }

    /// Tells the source what the hints want: the meeting, and `recording` only once its session is settled.
    private func publishDemand() {
        source.setHints(active.map { .init(meeting: $0, recording: settled) })
    }

    /// Asks for the context to be sent. Updates queued behind each other are one: the text is read when the PUT leaves.
    private func send(_ id: String) {
        if !queue.contains(.put(id)) { queue.append(.put(id)) }
        drain()
    }

    private func end(_ id: String) {
        queue.removeAll { $0 == .put(id) }
        queue.append(.delete(id))
        drain()
    }

    private func drain() {
        guard !draining else { return }
        draining = true
        Task { @MainActor [weak self] in
            while let self, !self.queue.isEmpty {
                switch self.queue.removeFirst() {
                case .put(let id):
                    // The demand may have ended, or the recording, since this was asked: nothing is sent then.
                    guard self.active == id, self.source.hintsEligible(id) else { continue }
                    do { _ = try await self.put(id, self.notes(), self.language(), self.demandToken) } catch {
                        // A recording that just ended answers 409, a daemon that is down answers nothing: the next
                        // trigger (a notes edit, the feed saying the context is needed) sends again.
                        if self.active == id { self.contextAnswered = false }
                    }
                case .delete(let id):
                    try? await self.delete(id)
                }
            }
            guard let self else { return }
            self.draining = false
            // Everything owed is done (or failed and will be asked again): the hints may be read now.
            if self.active != nil, !self.settled { self.settled = true; self.publishDemand() }
        }
    }

    private func feedChanged(_ id: String) {
        guard id == active, let feed = source.feeds[id] else { return }
        // The daemon says the recording is over: the demand ends here, with its pending debounce and queued notes.
        if !source.hintsEligible(id) { reconcile(); return }
        if !feed.needsHintsContext { contextAnswered = false; return }
        guard !contextAnswered else { return }
        contextAnswered = true
        send(id)
    }

    /// What the card draws now.
    public func shown() -> LiveHintsView {
        guard let id = active else { return .empty }
        // Hints are wanted for a recording that runs but the daemon has not answered yet: a neutral pending line.
        guard let feed = source.feeds[id] else { return LiveHintsView(lines: [], quiet: .hintsPending, cloud: nil) }
        let lines = Array(feed.hints.suffix(Self.shownMax).reversed())
        let state = feed.hintsState
        return LiveHintsView(lines: lines, quiet: Self.quiet(state) ?? Self.confirmation(state, failures: feed.failures, empty: lines.isEmpty), cloud: state.flatMap { $0.cloud ? $0.provider : nil },
                             session: feed.hintsSession)
    }

    /// What an empty strip says when the worker has no quiet sentence: «listening» only after a successful reply that
    /// says the worker is up (idle or thinking) with no failed poll since; pending until the first such reply; nothing
    /// while the daemon is not answering (a held connection loss must not keep claiming it listens).
    static func confirmation(_ state: LiveHintsState?, failures: Int, empty: Bool) -> L10nKey? {
        guard empty, failures == 0 else { return nil }
        guard let state else { return .hintsPending }
        return state.status == .idle || state.status == .thinking ? .hintsListening : nil
    }

    /// The sentence for a state worth saying: a worker that is held or failed, or that is off with a reason the user can
    /// act on. Idle, thinking and a plain "no session yet" say nothing.
    static func quiet(_ state: LiveHintsState?) -> L10nKey? {
        guard let state else { return nil }
        switch state.status {
        case .held: return .hintsHeld
        case .failed: return .hintsFailed
        case .off:
            switch state.reason {
            case "captions_off": return .hintsNeedCaptions
            case "settings": return .hintsSettingsOff
            default: return nil
            }
        case .idle, .thinking: return nil
        }
    }
}
