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

    /// What the hints want: the meeting whose hints are read, and whether this app is recording it. Hints ride the same
    /// poll as the captions (`hints_after`), so a meeting with a hints demand is read whatever the card's mode; while
    /// `recording` is false nothing is read for it and no hint is asked for (the daemon's lease is not renewed).
    public struct HintsDemand: Equatable {
        public var meeting: String
        public var recording: Bool

        public init(meeting: String, recording: Bool) {
            self.meeting = meeting
            self.recording = recording
        }
    }

    /// What the window shows of the meetings, so the source can apply `LiveFeeds.retained` itself: the feeds the window
    /// keeps, and its view of them (`windowFeeds`), come from here and nowhere else.
    public struct WindowView {
        public var meetings: [MeetingInfo]
        public var selected: String?
        public var withTranscript: Set<String>

        public init(meetings: [MeetingInfo], selected: String?, withTranscript: Set<String>) {
            self.meetings = meetings
            self.selected = selected
            self.withTranscript = withTranscript
        }
    }

    public enum Event: Equatable {
        /// The feed of this meeting changed (a caption came, a poll failed, the feed was retried).
        case changed(String)
        /// `/live` said the recording is over and drained: the meetings list is worth reading again.
        case ended(String)
    }

    /// `hintsAfter` is nil unless the hints want this meeting now: then it is the hints cursor.
    public typealias Read = (_ id: String, _ after: Int, _ hintsAfter: Int?) async throws -> LiveAnswer

    /// The captions held, per meeting. Fed only by this class's polls.
    public private(set) var feeds: [String: LiveFeed] = [:]
    public private(set) var targeting = LiveTargeting()

    private let read: Read
    private let pause: (TimeInterval) async -> Void
    private var window: WindowDemand?
    private var card: CardDemand?
    private var hints: HintsDemand?
    private var windowView: WindowView?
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

    /// The hints' demand, or nil when they want nothing. Ending it forgets the hints held, so a later session starts clean.
    public func setHints(_ demand: HintsDemand?) {
        let before = hints
        // Every change of the demand is a new epoch: a reply asked for in an earlier one must not land in this one.
        if before != demand { hintsEpoch += 1 }
        hints = demand
        if let before, before.meeting != demand?.meeting { dropHints(before.meeting) }
        reconcile()
        prune()
    }

    /// Whether hints may still be asked for `id`: the daemon has not said the recording is over. LiveHints stops sending
    /// notes with the same answer.
    /// The daemon's word outlives the feed: a pruned feed (card hidden, window closed) must not make an ended recording
    /// eligible again, so a meeting seen as not recording stays in `endedRecordings`. A meeting never seen is eligible: a
    /// fresh recording has no feed until its first poll.
    public func hintsEligible(_ id: String) -> Bool {
        !endedRecordings.contains(id) && !targeting.stopped.contains(id) && (feeds[id]?.state?.recording ?? true)
    }

    /// Meetings the daemon has said are not recording. Never pruned with the feeds.
    private var endedRecordings = Set<String>()

    private func dropHints(_ id: String) {
        guard var feed = feeds[id] else { return }
        feed.dropHints()
        store(feed, for: id)
    }

    /// The window read its list or changed its selection: what it keeps of the feeds is decided from this.
    public func setWindowView(_ view: WindowView?) {
        windowView = view
        prune()
    }

    /// The feeds the window shows: the source's feeds under `LiveFeeds.retained`. Empty while the window has told the
    /// source nothing.
    public var windowFeeds: [String: LiveFeed] {
        guard let v = windowView else { return [:] }
        return LiveFeeds.retained(feeds, meetings: v.meetings, selected: v.selected, withTranscript: v.withTranscript)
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

    /// Bumped whenever the hints' demand changes; a read remembers the one it was sent in.
    private var hintsEpoch = 0

    private var hintsTarget: String? {
        guard let hints, hints.recording, hintsEligible(hints.meeting), !targeting.stopped.contains(hints.meeting), !targeting.gaveUp.contains(hints.meeting) else { return nil }
        return hints.meeting
    }

    /// The hints cursor to send with the poll of `id`, nil when the hints do not want it (so the request asks nothing of
    /// the hint worker): they want this meeting, this app records it, and the daemon has not said it is over.
    private func hintsAfter(_ id: String) -> Int? {
        guard hintsTarget == id, hintsEligible(id) else { return nil }
        return feeds[id]?.hintsCursor ?? 0
    }

    /// Starts the poll of every meeting somebody wants and stops the rest. One task per meeting, whoever asks.
    private func reconcile() {
        var wanted = Set<String>()
        if let id = windowTarget { wanted.insert(id) }
        if let id = cardTarget { wanted.insert(id) }
        if let id = hintsTarget { wanted.insert(id) }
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

    /// Whether the meeting is still being recorded, as far as the poll can tell: the app's own recording (the card's
    /// meeting) first, because a list row is only as fresh as the last successful list read; then the window's row, then
    /// what the daemon last said.
    private func isRecording(_ id: String) -> Bool {
        if let card, card.meeting == id { return card.recording }
        if let row = window?.meetings.first(where: { $0.id == id }) { return row.status == .recording }
        return feeds[id]?.state?.recording ?? true
    }

    /// One poll. False when the loop ends: the recording is over and drained, or a stopped call kept failing. A failed
    /// poll keeps what is held and is tried again; the cursor only moves with a caption that was added.
    private func poll(_ id: String) async -> Bool {
        let cursor = feeds[id]?.cursor ?? 0
        let asked = hintsAfter(id)
        let epoch = hintsEpoch
        do {
            var answer = try await read(id, cursor, asked)
            guard !Task.isCancelled else { return false }
            // The hints stopped being wanted while the request was out: its hints are not shown, and not held for a
            // later session (the captions in the same answer still count).
            if asked != nil, epoch != hintsEpoch || hintsAfter(id) == nil { answer.hints = nil }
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
        if feed.state?.recording == false { endedRecordings.insert(id) }
        guard feeds[id] != feed else { return }
        feeds[id] = feed
        notify(.changed(id))
    }

    private func notify(_ event: Event) {
        for observer in observers.values { observer(event) }
    }

    /// Feeds nobody shows any more are dropped: what the window keeps (`windowFeeds`), the card's meeting and any meeting
    /// being read stay.
    private func prune() {
        let kept = Set(windowFeeds.keys)
        feeds = feeds.filter { id, _ in kept.contains(id) || card?.meeting == id || tasks[id] != nil }
    }
}

/// The window's side of the shared source: whatever the source says (a caption came, a recording ended), the window's
/// copy of its feeds is replaced by the source's `windowFeeds`. The window owns no feeds of its own. Kept in
/// DictationCore so the production observer is the thing the tests drive.
@MainActor
public final class LiveWindowBinding {
    private let source: LiveCaptionsSource
    private let show: ([String: LiveFeed]) -> Void
    private let ended: () -> Void
    private var token: UUID?

    /// `show`: puts the feeds where the page reads them; `ended`: a recording is over, the meetings list is read again.
    public init(source: LiveCaptionsSource, show: @escaping ([String: LiveFeed]) -> Void, ended: @escaping () -> Void) {
        self.source = source
        self.show = show
        self.ended = ended
        token = source.addObserver { [weak self] event in
            guard let self else { return }
            self.publish()
            if case .ended = event { self.ended() }
        }
    }

    /// The window's feeds as the source holds them now.
    public func publish() { show(source.windowFeeds) }
}
