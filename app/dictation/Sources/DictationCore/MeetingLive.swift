import Foundation

/// Which channel of the call a live caption came from.
public enum LiveChannel: String, Equatable {
    /// The microphone: what the user said.
    case me
    /// Everything else the Mac played: the other people.
    case them
}

/// One live caption (`GET /v1/meetings/{id}/live`): a stretch of speech recognized while the call is still going.
/// A preview: the transcript made after the call replaces it.
public struct LiveCaption: Equatable, Identifiable {
    /// Counts from 1 across the meeting and only grows: the cursor of the poll.
    public var seq: Int
    public var channel: LiveChannel
    /// Seconds into the recording.
    public var start: Double
    public var end: Double
    public var text: String

    public var id: Int { seq }

    public init(seq: Int, channel: LiveChannel, start: Double, end: Double, text: String) {
        self.seq = seq
        self.channel = channel
        self.start = start
        self.end = end
        self.text = text
    }
}

/// What the daemon says about its captioning of one meeting.
public struct LiveCaptionState: Equatable {
    /// Live captions are switched on in the daemon.
    public var enabled: Bool
    public var recording: Bool
    /// A worker is captioning this meeting now.
    public var active: Bool
    /// The captions are behind (held back for a dictation, memory or power, or the speech engine is out of reach).
    public var lagging: Bool
    /// Why a caption was held the last time (`dictation`, `memory`, `power`), nil when it was not.
    public var paused: String?
    /// `recognizer` or `disk` while the worker cannot do its job.
    public var problem: String?

    public init(enabled: Bool = true, recording: Bool = true, active: Bool = true, lagging: Bool = false,
                paused: String? = nil, problem: String? = nil) {
        self.enabled = enabled
        self.recording = recording
        self.active = active
        self.lagging = lagging
        self.paused = paused
        self.problem = problem
    }
}

/// What a live hint is: an answer to what Them asked, a note to keep, a question of Them's the notes do not answer
/// (`missing`), a question the user could ask next, or the model's own general knowledge (`general`, unverified).
public enum LiveHintKind: String, Equatable {
    case answer, note, missing, ask, general
}

/// Where a hint's facts come from. `general` is the model's own knowledge and is shown as unverified.
public enum LiveHintSource: String, Equatable {
    case notes, transcript, general
}

/// One hint (`hints.items[]` of `GET /v1/meetings/{id}/live`). Counts from 1 within a session.
public struct LiveHint: Equatable, Identifiable {
    public var seq: Int
    public var kind: LiveHintKind
    public var text: String
    public var src: LiveHintSource?
    /// The evidence unit the text is taken from (`N<line>` of the notes, `T<seq>` of a caption); nil on `ask` and `general`.
    public var unit: String?
    /// The stable label (`from_notes`, `they_said`, `you_said`, `not_in_notes`) and its words in the UI language: what
    /// the strip puts in front of the text. nil on `ask` and `general`.
    public var label: String?
    public var labelText: String?
    /// The caption seq the call's new window ended at.
    public var at: Int
    /// Seconds into the recording.
    public var t: Double

    public var id: Int { seq }

    public init(seq: Int, kind: LiveHintKind, text: String, src: LiveHintSource? = nil, unit: String? = nil,
                label: String? = nil, labelText: String? = nil, at: Int = 0, t: Double = 0) {
        self.seq = seq
        self.kind = kind
        self.text = text
        self.src = src
        self.unit = unit
        self.label = label
        self.labelText = labelText
        self.at = at
        self.t = t
    }
}

/// What the daemon says about its hint worker for this meeting.
public struct LiveHintsState: Equatable {
    public enum Status: String, Equatable {
        case off, idle, thinking, held, failed
    }

    public var status: Status
    public var reason: String?
    public var provider: String
    /// The call's text leaves this Mac for the provider.
    public var cloud: Bool
    public var dropped: Int

    public init(status: Status = .idle, reason: String? = nil, provider: String = "local", cloud: Bool = false, dropped: Int = 0) {
        self.status = status
        self.reason = reason
        self.provider = provider
        self.cloud = cloud
        self.dropped = dropped
    }
}

/// The `hints` key of a `/live` answer (present only when the poll asked with `hints_after`).
public struct LiveHintsAnswer: Equatable {
    /// Random per session start, "" when there is none. A new value means "forget what you hold, cursor 0".
    public var session: String
    public var items: [LiveHint]
    /// The cursor for the next `hints_after`: counts a hint this app could not read.
    public var next: Int
    /// The meeting is recording and the daemon holds no session for it (a restart): the app sends its context again.
    public var needsContext: Bool
    public var state: LiveHintsState?

    public init(session: String, items: [LiveHint], next: Int, needsContext: Bool = false, state: LiveHintsState? = nil) {
        self.session = session
        self.items = items
        self.next = next
        self.needsContext = needsContext
        self.state = state
    }

    /// nil for a `hints` value that is not the daemon's shape; the captions in the same answer are unaffected. An item
    /// of an unknown kind or without text is left out of `items` (`next` still counts it); unknown fields are ignored.
    static func decode(_ value: Any?) -> LiveHintsAnswer? {
        guard let obj = value as? [String: Any], let next = obj["next"] as? Int else { return nil }
        let rows = obj["items"] as? [[String: Any]] ?? []
        let items: [LiveHint] = rows.compactMap { row in
            guard let seq = row["seq"] as? Int, let kind = (row["kind"] as? String).flatMap(LiveHintKind.init(rawValue:)),
                  let text = (row["text"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else { return nil }
            return LiveHint(seq: seq, kind: kind, text: text, src: (row["src"] as? String).flatMap(LiveHintSource.init(rawValue:)),
                            unit: row["id"] as? String, label: row["label"] as? String,
                            labelText: (row["label_text"] as? String).flatMap { $0.isEmpty ? nil : $0 },
                            at: row["at"] as? Int ?? 0, t: row["t"] as? Double ?? 0)
        }
        var state: LiveHintsState?
        if let s = obj["state"] as? [String: Any] {
            state = LiveHintsState(status: (s["status"] as? String).flatMap(LiveHintsState.Status.init(rawValue:)) ?? .off,
                                   reason: (s["reason"] as? String).flatMap { $0.isEmpty ? nil : $0 },
                                   provider: s["provider"] as? String ?? "", cloud: s["cloud"] as? Bool ?? false,
                                   dropped: s["dropped"] as? Int ?? 0)
        }
        return LiveHintsAnswer(session: obj["session"] as? String ?? "", items: items, next: next,
                               needsContext: obj["needs_context"] as? Bool ?? false, state: state)
    }
}

/// One poll's answer.
public struct LiveAnswer: Equatable {
    public var captions: [LiveCaption]
    public var next: Int
    public var state: LiveCaptionState
    /// nil unless the poll asked for hints (`hints_after`) and the daemon answered them.
    public var hints: LiveHintsAnswer?

    public init(captions: [LiveCaption], next: Int, state: LiveCaptionState, hints: LiveHintsAnswer? = nil) {
        self.captions = captions
        self.next = next
        self.state = state
        self.hints = hints
    }

    /// nil for an answer that is not the daemon's shape. A caption of a channel this app does not know, or without
    /// text, is left out of `captions`; `next` still counts it, because the daemon numbered it.
    public static func decode(_ data: Data) -> LiveAnswer? {
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let rows = obj["segments"] as? [[String: Any]], let next = obj["next"] as? Int else { return nil }
        let captions: [LiveCaption] = rows.compactMap { row in
            guard let seq = row["seq"] as? Int, let channel = (row["channel"] as? String).flatMap(LiveChannel.init(rawValue:)),
                  let text = (row["text"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty else { return nil }
            return LiveCaption(seq: seq, channel: channel, start: row["start"] as? Double ?? 0, end: row["end"] as? Double ?? 0, text: text)
        }
        let s = obj["state"] as? [String: Any] ?? [:]
        let state = LiveCaptionState(enabled: s["enabled"] as? Bool ?? true, recording: s["recording"] as? Bool ?? true,
                                     active: s["active"] as? Bool ?? false, lagging: s["lagging"] as? Bool ?? false,
                                     paused: (s["paused"] as? String).flatMap { $0.isEmpty ? nil : $0 },
                                     problem: (s["problem"] as? String).flatMap { $0.isEmpty ? nil : $0 })
        return LiveAnswer(captions: captions, next: next, state: state, hints: LiveHintsAnswer.decode(obj["hints"]))
    }
}

/// The captions of one meeting as the window holds them, and where to ask next. A poll that arrives twice, late or
/// out of order never repeats a line or drops one: only a caption past the cursor is added, and the cursor moves
/// to the caption added, never past one this feed has not seen.
public struct LiveFeed: Equatable {
    public private(set) var captions: [LiveCaption] = []
    /// The `after` of the next poll: the last caption held (0: none yet).
    public private(set) var cursor = 0
    public private(set) var state: LiveCaptionState?
    /// Polls that failed one after another; an answer resets it.
    public private(set) var failures = 0
    /// The hints held, oldest first, at most `hintsKept`.
    public private(set) var hints: [LiveHint] = []
    /// The `hints_after` of the next poll.
    public private(set) var hintsCursor = 0
    /// The daemon's session the hints belong to; "" before any.
    public private(set) var hintsSession = ""
    public private(set) var hintsState: LiveHintsState?
    /// The daemon said it holds no session for this recording: the context is sent again.
    public private(set) var needsHintsContext = false

    public static let hintsKept = 50

    /// The hints are no longer asked for: what is held is forgotten, so a later session starts clean.
    public mutating func dropHints() {
        hints = []
        hintsCursor = 0
        hintsSession = ""
        hintsState = nil
        needsHintsContext = false
    }

    /// A fresh attempt (the meeting was reopened): the failures are forgotten, the captions held stay.
    public mutating func retry() { failures = 0 }

    public init() {}

    /// A poll that got no answer (the daemon down, a 404, a 500).
    public mutating func pollFailed() { failures += 1 }

    /// Several failed polls in a row: the window says it cannot read the captions and asks less often.
    public var unreadable: Bool { failures >= LivePolling.failuresBeforeBackoff }

    public mutating func apply(_ answer: LiveAnswer) {
        failures = 0
        state = answer.state
        for caption in answer.captions where caption.seq > cursor {
            captions.append(caption)
            cursor = caption.seq
        }
        // A caption this app cannot read (a channel it does not know) still moved the daemon's cursor: follow it, or
        // every poll would fetch the same unreadable line again.
        if answer.next > cursor, answer.captions.allSatisfy({ $0.seq <= cursor }) { cursor = answer.next }
        if let h = answer.hints { applyHints(h) }
    }

    private mutating func applyHints(_ h: LiveHintsAnswer) {
        // Another session (a restart, an end and a start): nothing of the old one is shown as new, the numbers start over.
        if h.session != hintsSession {
            hints = []
            hintsCursor = 0
            hintsSession = h.session
        }
        hintsState = h.state
        needsHintsContext = h.needsContext
        // Only a hint past the cursor is added: a reply that arrives twice or late repeats nothing and moves nothing back.
        for hint in h.items where hint.seq > hintsCursor {
            hints.append(hint)
            hintsCursor = hint.seq
        }
        if h.next > hintsCursor { hintsCursor = h.next }
        if hints.count > Self.hintsKept { hints.removeFirst(hints.count - Self.hintsKept) }
    }
}

/// When the open window asks for live captions: only while it is visible and the chosen meeting is being recorded.
public enum LivePolling {
    public static let interval: TimeInterval = 2
    /// After this many failed polls in a row the poll slows to `backoffInterval`.
    public static let failuresBeforeBackoff = 3
    public static let backoffInterval: TimeInterval = 10
    /// A stopped meeting whose `/live` fails this many polls in a row is given up (the captions already held stay):
    /// a recording is tried for as long as it runs, but a stopped call has nothing to wait for.
    public static let drainFailureBudget = 5

    public static func shouldGiveUp(failures: Int, recording: Bool) -> Bool {
        !recording && failures >= drainFailureBudget
    }

    /// How long to wait before the next poll.
    public static func delay(failures: Int) -> TimeInterval {
        failures >= failuresBeforeBackoff ? backoffInterval : interval
    }

    /// Whether `answer` ends the poll: the recording is over and nothing new came (the daemon pages its answers, so a
    /// long call needs more than one read after the stop).
    public static func ends(_ answer: LiveAnswer, cursorBefore: Int) -> Bool {
        !answer.state.recording && answer.next <= cursorBefore
    }

    public static func needed(visible: Bool, selected: MeetingInfo?) -> Bool {
        guard visible, let selected else { return false }
        return selected.status == .recording
    }
}

/// The sentence under the live view when the captions are not simply flowing; nil when they are.
public enum LiveNotice {
    /// The feed's notice: unreadable polls first, then what the daemon said.
    public static func key(for feed: LiveFeed) -> L10nKey? {
        feed.unreadable ? .meetingLiveUnreadable : key(for: feed.state)
    }

    public static func key(for state: LiveCaptionState?) -> L10nKey? {
        guard let state else { return nil }
        if !state.enabled { return .meetingLiveOff }
        if state.problem != nil { return .meetingLiveUnavailable }
        if state.lagging { return .meetingLiveBehind }
        return nil
    }
}

extension StudioClient {
    /// GET /v1/meetings/{id}/live?after=N: the captions after the cursor, with the daemon's state. With `hintsAfter` the
    /// answer also carries the hints past that cursor and the request renews the daemon's hint lease; without it the
    /// request is the plain one and asks nothing of the hint worker.
    public func liveCaptions(id: String, after: Int, hintsAfter: Int? = nil) async throws -> LiveAnswer {
        var request = get(try meetingPath(id, "/live"))
        if let url = request.url, var parts = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            var items = [URLQueryItem(name: "after", value: String(max(0, after)))]
            if let hintsAfter { items.append(URLQueryItem(name: "hints_after", value: String(max(0, hintsAfter)))) }
            parts.queryItems = items
            request.url = parts.url
        }
        let data = try await succeed(request)
        guard let answer = LiveAnswer.decode(data) else { throw StudioError.badResponse }
        return answer
    }

    /// PUT /v1/meetings/{id}/hints: starts or refreshes the hint session of a recording with the cue-card notes (all of
    /// them, capped like the daemon caps them) and the language to write hints in ("" = the language Them speaks).
    /// `demand` names the demand for hints: the daemon keeps its session while it is unchanged and starts a new one when it differs.
    /// Returns the session id. 409 (`StudioError.refused`) when the meeting is not recording.
    @discardableResult
    public func putHints(id: String, notes: String, language: String, demand: String) async throws -> String {
        let body = try JSONSerialization.data(withJSONObject: [
            "notes": MeetingLimits.cap(notes, to: HintsLimits.notesMax),
            "language": MeetingLimits.cap(language, to: HintsLimits.languageMax),
            "demand": MeetingLimits.cap(demand, to: HintsLimits.demandMax),
        ])
        var request = post(try meetingPath(id, "/hints"), body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PUT"
        let data = try await succeed(request)
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let session = obj["session"] as? String, !session.isEmpty else { throw StudioError.badResponse }
        return session
    }

    /// DELETE /v1/meetings/{id}/hints: ends the session now (the daemon cancels a call in flight).
    public func deleteHints(id: String) async throws {
        var request = get(try meetingPath(id, "/hints"))
        request.httpMethod = "DELETE"
        _ = try await succeed(request)
    }
}

/// The daemon's caps on a hint session's context (internal/daemon/meetings_hints.go, S1 contract).
public enum HintsLimits {
    /// The whole card is sent: the cue card's own cap, defined once there.
    public static let notesMax = CueCardStore.textLimit
    public static let languageMax = 16
    public static let demandMax = 128
}

/// Which meeting the window reads live captions for, and which it has been told are over. A meeting that answered
/// "not recording" is never targeted again: when the list read after it fails, its row still says "recording", and a
/// target taken from that row would start a new request at once, again and again.
public struct LiveTargeting: Equatable {
    public private(set) var stopped: Set<String> = []
    /// Stopped meetings whose `/live` kept failing: not read again until the meeting is reopened (`retry`).
    public private(set) var gaveUp: Set<String> = []

    public init() {}

    public mutating func reportedGaveUp(_ id: String) { gaveUp.insert(id) }

    /// The meeting was opened again: a read that was given up is tried afresh.
    public mutating func retry(_ id: String) { gaveUp.remove(id) }

    /// `/live` said the recording is over.
    public mutating func reportedStopped(_ id: String) { stopped.insert(id) }

    /// The chosen meeting while it is recording or waiting for its transcript, else the recording the plate shows (`recordingID`: the app's own
    /// recording), because its row shows the last line. nil when the window is not visible or nothing qualifies.
    public func target(visible: Bool, selected: MeetingInfo?, meetings: [MeetingInfo], recordingID: String?) -> String? {
        guard visible else { return nil }
        // A meeting that just stopped (its transcript is not there yet) is read once more: `/live` still serves its
        // captions, and the window shows them as the preview until the transcript lands (`MeetingBody`).
        if let selected, selected.status == .recording || MeetingBody.awaitsTranscript(selected), !stopped.contains(selected.id),
           !gaveUp.contains(selected.id) {
            return selected.id
        }
        guard let recordingID, !stopped.contains(recordingID) else { return nil }
        return meetings.first { $0.id == recordingID && $0.status == .recording }?.id
    }
}

/// What the detail pane puts in place of the tabs, from one meeting's state: the live captions while it is recorded,
/// the same captions as a preview in the gap between "recording stopped" and "transcript ready", the tabs otherwise.
public enum MeetingBody: Equatable {
    case live
    case preview
    case tabs

    /// The transcript exists the moment its text does, whatever the status says (`summarizing` included).
    public static func hasTranscript(_ info: MeetingInfo) -> Bool {
        !(info.transcriptMD ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// The recording is over and the transcript is not there yet.
    public static func awaitsTranscript(_ info: MeetingInfo) -> Bool {
        switch info.status {
        case .queued, .transcribing, .summarizing: return !hasTranscript(info)
        default: return false
        }
    }

    /// `hasCaptions`: the window holds captions of this meeting. Without any, the tabs stay (their own progress line
    /// says what is happening) rather than a "Listening" view for a call that is over.
    public static func of(_ info: MeetingInfo, hasCaptions: Bool) -> MeetingBody {
        if info.status == .recording { return .live }
        return awaitsTranscript(info) && hasCaptions ? .preview : .tabs
    }
}

extension MeetingBody {
    /// The transcript is there and the notes are not: the view opens on the transcript, so the text the caption preview
    /// showed is replaced in place by the real one instead of by a progress line.
    public static func opensOnTranscript(_ info: MeetingInfo) -> Bool {
        hasTranscript(info) && info.notesMD == nil
    }
}

extension LiveCaption {
    /// The caption as a transcript line, so a click on it plays the call from there like a click in the transcript.
    public func asTurn(speaker: String) -> TranscriptTurn {
        TranscriptTurn(id: seq, speaker: speaker, time: MeetingBadgeModel.clock(start), text: text)
    }
}

/// The captions the window keeps: those of a meeting that is recorded or is waiting for its transcript. A meeting that
/// was read as finished keeps them, while it is the chosen one, until the detail read that carries its transcript has
/// landed: the list says "done" before that read answers, and the pane must not fall back to empty tabs in between.
/// A failed or deleted meeting loses them.
public enum LiveFeeds {
    public static func retained(_ feeds: [String: LiveFeed], meetings: [MeetingInfo], selected: String?,
                                withTranscript: Set<String>) -> [String: LiveFeed] {
        feeds.filter { id, _ in
            guard let row = meetings.first(where: { $0.id == id }) else { return false }
            switch row.status {
            case .recording: return true
            case .failed: return false
            default:
                if MeetingBody.awaitsTranscript(row) { return true }
                return id == selected && !withTranscript.contains(id)
            }
        }
    }
}

/// Which tab an open meeting shows when the captions give way to the tabs. The preview is replaced in place by the
/// transcript, so the tab opens on Transcript, also when the notes arrive in the same detail read, unless the user
/// (or a search hit) has chosen a tab. Fed with every state the pane goes through, in order.
public struct MeetingTabPolicy: Equatable {
    private var body: MeetingBody
    private var chosen: Bool

    /// `body`: what the pane shows now; `chosen`: the tab was picked by the user or a search hit.
    public init(body: MeetingBody, chosen: Bool = false) {
        self.body = body
        self.chosen = chosen
    }

    public mutating func userChose() { chosen = true }

    /// The pane's state after a change. True: switch the tab to Transcript now.
    public mutating func observe(info: MeetingInfo, hasCaptions: Bool) -> Bool {
        let now = MeetingBody.of(info, hasCaptions: hasCaptions)
        defer { body = now }
        return body != .tabs && now == .tabs && MeetingBody.hasTranscript(info) && !chosen
    }
}
