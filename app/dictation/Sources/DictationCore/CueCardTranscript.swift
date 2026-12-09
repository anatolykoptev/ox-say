import AppKit
import Combine

/// What the card shows: the notes, or the live transcript of the call.
public enum CueCardMode: String, CaseIterable, Equatable {
    case notes
    case transcript

    public var title: L10nKey {
        switch self {
        case .notes: return .cueCardModeNotes
        case .transcript: return .cueCardModeTranscript
        }
    }

    public var symbol: String {
        switch self {
        case .notes: return "note.text"
        case .transcript: return "captions.bubble"
        }
    }
}

extension CueCardStore {
    /// One defaults key for the card's mode. An absent or unknown value is the notes, which is what the card was before.
    public static let modeKey = "cuecard.mode"

    public static func mode(_ d: UserDefaults) -> CueCardMode {
        d.string(forKey: modeKey).flatMap(CueCardMode.init(rawValue:)) ?? .notes
    }

    public static func setMode(_ mode: CueCardMode, _ d: UserDefaults) { d.set(mode.rawValue, forKey: modeKey) }
}

/// The card's mode as ONE observable value, backed by `CueCardStore`: the card's header and the Settings picker both
/// write through `set` and both read `mode`, so neither shows a stale choice.
@MainActor
public final class CueCardModePreference: ObservableObject {
    @Published public private(set) var mode: CueCardMode
    private let defaults: UserDefaults

    public init(defaults: UserDefaults) {
        self.defaults = defaults
        mode = CueCardStore.mode(defaults)
    }

    public func set(_ new: CueCardMode) {
        CueCardStore.setMode(new, defaults)
        if mode != new { mode = new }
    }

    /// The stored value is the truth: a change made behind this object's back is picked up.
    public func reload() {
        let stored = CueCardStore.mode(defaults)
        if mode != stored { mode = stored }
    }
}

/// How the card's text view is scrolled after the body is drawn again.
public enum CueCardScroll {
    public enum Anchor: Equatable {
        /// Show the newest line.
        case bottom
        /// Leave the reader where they are.
        case keep
    }

    /// A different meeting starts at its newest line, and so does a reader who was already following the end; a redraw of
    /// the same meeting (the text size or a name changed) leaves one who scrolled up where they were.
    public static func anchor(meetingChanged: Bool, wasFollowing: Bool) -> Anchor {
        meetingChanged || wasFollowing ? .bottom : .keep
    }
}

/// The meeting the card follows in Transcript mode: the app's own recording, kept after it ends (its captions stay with
/// the preview footer) until the card is closed or another recording starts.
public struct CueCardFollow: Equatable {
    public private(set) var meeting: String?

    public init() {}

    /// A recording that runs now replaces what was followed; none running leaves it.
    public mutating func observe(recordingID: String?) {
        if let recordingID, !recordingID.isEmpty { meeting = recordingID }
    }

    /// The card was closed.
    public mutating func reset() { meeting = nil }
}

/// What the card's body says in Transcript mode, decided from the feed alone so it is tested without a window.
public struct CueCardTranscript: Equatable {
    public enum Kind: Equatable {
        /// Nothing is being recorded and nothing is held: one quiet line.
        case idle
        /// Live captions are off: one line and a button to Settings.
        case off
        /// Recording, no caption yet.
        case waiting
        case lines
    }

    public var kind: Kind
    /// The meeting the captions belong to: caption numbers restart at 1 in every meeting, so the card tells one meeting's
    /// text from another's by this, never by the numbers.
    public var meeting: String?
    public var captions: [LiveCaption]
    /// The feed's notice (behind, unavailable, unreadable) under the lines.
    public var notice: L10nKey?
    /// The recording is over and the transcript is being prepared.
    public var ended: Bool

    /// `feed`: what the source holds for the followed meeting; `followed`: the card follows one; `recording`: the app is
    /// recording it now; `captionsCopy`: the app's last copy of the captions switch, used until the daemon has answered.
    public static func make(feed: LiveFeed?, meeting: String? = nil, followed: Bool, recording: Bool,
                            captionsCopy: Bool?) -> CueCardTranscript {
        let captions = feed?.captions ?? []
        let notice = feed.flatMap(LiveNotice.key(for:))
        let enabled = feed?.state?.enabled ?? captionsCopy
        if !captions.isEmpty {
            return CueCardTranscript(kind: .lines, meeting: meeting, captions: captions, notice: notice, ended: !recording)
        }
        if enabled == false { return CueCardTranscript(kind: .off, meeting: meeting, captions: [], notice: nil, ended: !recording) }
        if !followed { return CueCardTranscript(kind: .idle, meeting: meeting, captions: [], notice: nil, ended: true) }
        return CueCardTranscript(kind: .waiting, meeting: meeting, captions: [], notice: notice, ended: !recording)
    }

    /// The sentences under the lines: the feed's notice, then the preview footer.
    public var footer: [L10nKey] {
        guard kind == .lines || kind == .waiting else { return [] }
        let preview: [L10nKey] = kind == .lines ? [ended ? .meetingLivePreparing : .meetingLivePreview] : []
        return (notice.map { [$0] } ?? []) + preview
    }
}

/// The captions as the card draws them: the speaker and the time when the speaker changes, then the words, at the card's
/// text size and with the notes' paragraph and shadow, so both modes look like the same object.
enum CueCardTranscriptText {
    /// `previous`: the channel of the caption before the first one given (nil: these start the text).
    static func render(_ captions: ArraySlice<LiveCaption>, previous: LiveChannel?, startsText: Bool,
                       size: CGFloat, me: String, them: String) -> NSAttributedString {
        let out = NSMutableAttributedString()
        var before = previous
        var first = startsText
        for caption in captions {
            if !first { out.append(NSAttributedString(string: "\n")) }
            first = false
            if caption.channel != before {
                let name = caption.channel == .me ? me : them
                out.append(NSAttributedString(string: "\(name)  \(MeetingBadgeModel.clock(caption.start))\n", attributes: [
                    .font: NSFont.systemFont(ofSize: size, weight: .semibold), .foregroundColor: NSColor.secondaryLabelColor,
                ]))
            }
            out.append(NSAttributedString(string: caption.text, attributes: [
                .font: NSFont.systemFont(ofSize: size), .foregroundColor: NSColor.labelColor,
            ]))
            before = caption.channel
        }
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 3
        paragraph.paragraphSpacing = 8
        let shadow = NSShadow()
        shadow.shadowColor = NSColor.black.withAlphaComponent(0.55)
        shadow.shadowBlurRadius = 2
        shadow.shadowOffset = NSSize(width: 0, height: -1)
        out.addAttributes([.paragraphStyle: paragraph, .shadow: shadow], range: NSRange(location: 0, length: out.length))
        return out
    }
}
