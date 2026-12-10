import Foundation

/// A place inside Settings that a deep link scrolls to (`MainRoute.settingsAnchor`). The page gives each of its sections
/// (and the captions row) the id of one of these, so a button elsewhere ("Open Settings" on the card, a status action)
/// lands on the thing it is about instead of at the top of a long page.
public enum SettingsAnchor: String, Equatable, CaseIterable {
    case meetings
    case captions
    case hints
    case cueCard
    case permissions
}

/// What Settings says about whether live hints can work, as one line with at most one action. Pure: a recording's own
/// state (held, failed) is the card's strip's job, Settings cannot see it. The first matching row of the table wins.
public enum HintsReadiness: Equatable {
    case off
    case needsMeetings
    case captionsUnknown
    case needsCaptions
    case modelMissing
    case modelDownloading(percent: Int)
    /// The last download failed; the key names why. The download can be tried again.
    case modelDownloadFailed(L10nKey)
    /// This Mac or install cannot write notes; the key names why. Nothing to press.
    case modelUnavailable(L10nKey)
    case ready

    /// The one button a row may carry.
    public enum Action: Equatable {
        /// Jumps to the Meetings section: never flips the recording switch, whose choice carries its own consent footer.
        case goToMeetings
        /// Writes the same `liveCaptions` value the Meetings row writes.
        case turnOnCaptions
        case downloadModel
    }

    public enum Tone: Equatable {
        case secondary
        case orange
        case green
    }

    /// First match wins; the order is the precedence (Meetings off wins over captions off).
    public static func resolve(on: Bool, meetingsEnabled: Bool, captionsOn: Bool, captionsVerified: Bool,
                               notesWriter: NotesWriterState) -> HintsReadiness {
        guard on else { return .off }
        guard meetingsEnabled else { return .needsMeetings }
        guard captionsVerified else { return .captionsUnknown }
        guard captionsOn else { return .needsCaptions }
        switch notesWriter {
        case .missing: return .modelMissing
        case .downloading(let percent): return .modelDownloading(percent: percent)
        case .downloadFailed(let why): return .modelDownloadFailed(why)
        case .unavailable(let why): return .modelUnavailable(why)
        // engineFailed still writes notes, so hints can still be asked for.
        case .ready, .engineFailed: return .ready
        }
    }

    /// The same, from the values the Settings page already holds.
    public static func resolve(on: Bool, _ values: MeetingSettingsValues) -> HintsReadiness {
        resolve(on: on, meetingsEnabled: values.enabled, captionsOn: values.liveCaptions,
                captionsVerified: values.liveCaptionsVerified, notesWriter: values.notesWriter)
    }

    public var symbol: String? {
        switch self {
        case .off: return "lightbulb.slash"
        case .needsMeetings, .needsCaptions, .modelDownloadFailed, .modelUnavailable: return "exclamationmark.triangle.fill"
        case .captionsUnknown: return "questionmark.circle"
        case .modelMissing: return "arrow.down.circle"
        case .modelDownloading: return nil
        case .ready: return "checkmark.circle.fill"
        }
    }

    public var tone: Tone {
        switch self {
        case .off, .captionsUnknown, .modelMissing, .modelDownloading: return .secondary
        case .needsMeetings, .needsCaptions, .modelDownloadFailed, .modelUnavailable: return .orange
        case .ready: return .green
        }
    }

    /// The sentence; nil while the model downloads (the progress bar says it).
    public var message: L10nKey? {
        switch self {
        case .off: return .hintsStatusOff
        case .needsMeetings: return .hintsStatusNeedsMeetings
        case .captionsUnknown: return .hintsStatusCaptionsUnknown
        case .needsCaptions: return .hintsNeedCaptions
        case .modelMissing: return .hintsStatusModelMissing
        case .modelDownloading: return nil
        case .modelDownloadFailed(let why), .modelUnavailable(let why): return why
        case .ready: return .hintsStatusReady
        }
    }

    public var action: Action? {
        switch self {
        case .needsMeetings: return .goToMeetings
        case .needsCaptions: return .turnOnCaptions
        case .modelMissing, .modelDownloadFailed: return .downloadModel
        case .off, .captionsUnknown, .modelDownloading, .modelUnavailable, .ready: return nil
        }
    }

    /// The anchor an action jumps to, when it jumps.
    public static func anchor(of action: Action) -> SettingsAnchor? { action == .goToMeetings ? .meetings : nil }

    /// What turning captions on does to the Settings values: the very edit the Meetings row's switch makes, so both end
    /// on `MeetingSettingsValues.liveCaptions` and the daemon is told through the same `Change`.
    public static func turningOnCaptions(_ values: MeetingSettingsValues) -> MeetingSettingsValues {
        var next = values
        next.liveCaptions = true
        return next
    }
}

extension HintsReadiness.Action {
    public var title: L10nKey {
        switch self {
        case .goToMeetings: return .hintsStatusGoMeetings
        case .turnOnCaptions: return .hintsStatusTurnOnCaptions
        case .downloadModel: return .settingsNotesWriterDownload
        }
    }
}
