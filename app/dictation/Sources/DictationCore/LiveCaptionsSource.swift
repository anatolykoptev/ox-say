import Foundation

/// The one reader of live captions the app has. Two places show them: the main window (the chosen meeting, only while the
/// window is visible on the Meetings page) and the floating cue card (the app's own recording, window open or not). Both
/// state what they want here and read the feeds from here, so a meeting is polled once however many of them show it, with
/// the backoff and give-up rules of `LivePolling` and the stop rules of `LiveTargeting`.
@MainActor
public final class LiveCaptionsSource {
    /// What the window wants: the inputs of `LiveTargeting.target`. nil (no demand) while the window is closed, hidden or
    /// not on the Meetings page.
    public struct WindowDemand {
        public var visible: Bool
        public var selected: MeetingInfo?
        public var meetings: [MeetingInfo]
        public var recordingID: String?

        public init(visible: Bool, selected: MeetingInfo?, meetings: [MeetingInfo], recordingID: String?) {
            self.visible = visible
            self.selected = selected
            self.meetings = meetings
            self.recordingID = recordingID
        }
    }

    /// What the card wants: the meeting it follows. `polling` is false while the card shows its notes (the feed is kept,
    /// not read); `recording` is whether that meeting is still being recorded by this app.
    public struct CardDemand: Equatable {
        public var meeting: String
        public var polling: Bool
        public var recording: Bool

        public init(meeting: String, polling: Bool, recording: Bool) {
            self.meeting = meeting
            self.polling = polling
            self.recording = recording
        }
    }

    public enum Event: Equatable {
        /// The feed of this meeting changed (a caption came, a poll failed, the feed was retried).
        case changed(String)
        /// `/live` said the recording is over and drained: the meetings list is worth reading again.
        case ended(String)
    }

    public typealias Read = (_ id: String, _ after: Int) async throws -> LiveAnswer

    /// The captions held, per meeting. Fed only by this class's polls.
    public private(set) var feeds: [String: LiveFeed] = [:]
    public private(set) var targeting = LiveTargeting()

    private let read: Read
    private let pause: (TimeInterval) async -> Void
    private var window: WindowDemand?
    private var card: CardDemand?
    private var windowKeeps: Set<String> = []
    private var tasks: [String: Task<Void, Never>] = [:]
    private var observers: [UUID: (Event) -> Void] = [:]

    public init(read: @escaping Read,
                pause: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) }) {
        self.read = read
        self.pause = pause
    }

    /// Listens for changes; the token removes the listener.
    @discardableResult
    public func addObserver(_ observer: @escaping (Event) -> Void) -> UUID {
        let token = UUID()
        observers[token] = observer
        return token
    }

    public func removeObserver(_ token: UUID) { observers[token] = nil }

    // MARK: demands

    /// The window's demand, or nil when it wants nothing.
    public func setWindow(_ demand: WindowDemand?) {
        window = demand
        reconcile()
    }

    /// The card's demand, or nil when the card is closed.
    public func setCard(_ demand: CardDemand?) {
        card = demand
        reconcile()
        prune()
    }

    /// The feeds the window still shows (`LiveFeeds.retained`): the others are dropped, except the card's.
    public func windowRetains(_ ids: Set<String>) {
        windowKeeps = ids
        prune()
    }

    /// The meeting the window reads now, if any.
    public var windowTarget: String? {
        window.flatMap { targeting.target(visible: $0.visible, selected: $0.selected, meetings: $0.meetings, recordingID: $0.recordingID) }
    }

    /// The meeting was opened again: a read that was given up is tried afresh.
    public func retry(_ id: String) {
        targeting.retry(id)
        if feeds[id] != nil {
            feeds[id]?.retry()
            notify(.changed(id))
        }
        reconcile()
    }

    /// Meetings being read now (for tests and the app's own bookkeeping).
    public var polling: Set<String> { Set(tasks.keys) }

    // MARK: polling

    private var cardTarget: String? {
        guard let card, card.polling, !targeting.stopped.contains(card.meeting), !targeting.gaveUp.contains(card.meeting) else { return nil }
        return card.meeting
    }

    /// Starts the poll of every meeting somebody wants and stops the rest. One task per meeting, whoever asks.
    private func reconcile() {
        var wanted = Set<String>()
        if let id = windowTarget { wanted.insert(id) }
        if let id = cardTarget { wanted.insert(id) }
        for id in tasks.keys where !wanted.contains(id) { stop(id) }
        for id in wanted where tasks[id] == nil { start(id) }
    }

    private func start(_ id: String) {
        tasks[id] = Task { @MainActor [weak self] in
            while !Task.isCancelled {
                guard let self, await self.poll(id) else { return }
                await self.pause(LivePolling.delay(failures: self.feeds[id]?.failures ?? 0))
            }
        }
    }

    private func stop(_ id: String) {
        tasks[id]?.cancel()
        tasks[id] = nil
    }

    /// Whether the meeting is still being recorded, as far as the poll can tell: the window's row first, then the card's
    /// own recording, then what the daemon last said.
    private func isRecording(_ id: String) -> Bool {
        if let row = window?.meetings.first(where: { $0.id == id }) { return row.status == .recording }
        if let card, card.meeting == id { return card.recording }
        return feeds[id]?.state?.recording ?? true
    }

    /// One poll. False when the loop ends: the recording is over and drained, or a stopped call kept failing. A failed
    /// poll keeps what is held and is tried again; the cursor only moves with a caption that was added.
    private func poll(_ id: String) async -> Bool {
        let cursor = feeds[id]?.cursor ?? 0
        do {
            let answer = try await read(id, cursor)
            guard !Task.isCancelled else { return false }
            var feed = feeds[id] ?? LiveFeed()
            let cursorBefore = feed.cursor
            feed.apply(answer)
            store(feed, for: id)
            if LivePolling.ends(answer, cursorBefore: cursorBefore) {
                // Never targeted again, even if the list read behind this fails and the row keeps saying "recording".
                targeting.reportedStopped(id)
                stop(id)
                notify(.ended(id))
                return false
            }
        } catch {
            // The next poll asks again from the same cursor; a run of failures is counted, so the views say so and the
            // poll slows down (`LivePolling.delay`) instead of asking a dead daemon every 2 s behind "Listening".
            guard !Task.isCancelled else { return false }
            var feed = feeds[id] ?? LiveFeed()
            feed.pollFailed()
            store(feed, for: id)
            // A stopped call is not waited for: its captions stay, the read is tried again when the meeting is reopened.
            if LivePolling.shouldGiveUp(failures: feed.failures, recording: isRecording(id)) {
                targeting.reportedGaveUp(id)
                stop(id)
                return false
            }
        }
        return true
    }

    private func store(_ feed: LiveFeed, for id: String) {
        guard feeds[id] != feed else { return }
        feeds[id] = feed
        notify(.changed(id))
    }

    private func notify(_ event: Event) {
        for observer in observers.values { observer(event) }
    }

    /// Feeds nobody shows any more are dropped; one that is being read is kept.
    private func prune() {
        feeds = feeds.filter { id, _ in windowKeeps.contains(id) || card?.meeting == id || tasks[id] != nil }
    }
}
