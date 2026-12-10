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
    /// A captions save is in flight: neither ready nor failed until the daemon has answered.
    case checkingCaptions
    case captionsUnknown
    case needsCaptions
    case modelMissing
    case modelDownloading(percent: Int)
    /// The last download failed; the key names why. The download can be tried again.
    case modelDownloadFailed(L10nKey)
    /// This Mac or install cannot write notes; the key names why. Nothing to press.
    case modelUnavailable(L10nKey)
    /// Notes can run, but the last start of the notes model was refused; the next try may start it again.
    case modelEngineFailed
    /// Notes run on a model server that is configured or discovered: /status does not ask it, so nothing here proves it answers.
    case modelUnconfirmed
    /// The external model server did not answer the daemon's probe.
    case modelNotAnswering
    /// It answers but does not serve the notes model.
    case modelNotServed(model: String)
    /// The daemon cannot read the server's key.
    case modelKeyUnreadable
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
                               captionsSaving: Bool = false, notesWriter: NotesWriterState,
                               notesExternal: Bool = false, notesReach: NotesReachability = .unknown) -> HintsReadiness {
        guard on else { return .off }
        guard meetingsEnabled else { return .needsMeetings }
        guard !captionsSaving else { return .checkingCaptions }
        guard captionsVerified else { return .captionsUnknown }
        guard captionsOn else { return .needsCaptions }
        switch notesWriter {
        case .missing: return .modelMissing
        case .downloading(let percent): return .modelDownloading(percent: percent)
        case .downloadFailed(let why): return .modelDownloadFailed(why)
        case .unavailable(let why): return .modelUnavailable(why)
        case .engineFailed: return .modelEngineFailed
        case .ready:
            guard notesExternal else { return .ready }
            switch notesReach {
            case .unknown: return .modelUnconfirmed
            case .reachable: return .ready
            case .notAnswering: return .modelNotAnswering
            case .modelNotServed(let model): return .modelNotServed(model: model)
            case .keyUnreadable: return .modelKeyUnreadable
            }
        }
    }

    /// The same, from the values the Settings page already holds.
    public static func resolve(on: Bool, _ values: MeetingSettingsValues, captionsSaving: Bool = false) -> HintsReadiness {
        resolve(on: on, meetingsEnabled: values.enabled, captionsOn: values.liveCaptions,
                captionsVerified: values.liveCaptionsVerified, captionsSaving: captionsSaving,
                notesWriter: values.notesWriter, notesExternal: values.notesExternal, notesReach: values.notesReach)
    }

    public var symbol: String? {
        switch self {
        case .off: return "lightbulb.slash"
        case .needsMeetings, .needsCaptions, .modelDownloadFailed, .modelUnavailable, .modelEngineFailed,
             .modelNotAnswering, .modelNotServed, .modelKeyUnreadable: return "exclamationmark.triangle.fill"
        case .captionsUnknown, .modelUnconfirmed: return "questionmark.circle"
        case .checkingCaptions: return "clock"
        case .modelMissing: return "arrow.down.circle"
        case .modelDownloading: return nil
        case .ready: return "checkmark.circle.fill"
        }
    }

    public var tone: Tone {
        switch self {
        case .off, .captionsUnknown, .checkingCaptions, .modelMissing, .modelDownloading, .modelUnconfirmed: return .secondary
        case .needsMeetings, .needsCaptions, .modelDownloadFailed, .modelUnavailable, .modelEngineFailed,
             .modelNotAnswering, .modelNotServed, .modelKeyUnreadable: return .orange
        case .ready: return .green
        }
    }

    /// The sentence; nil while the model downloads (the progress bar says it).
    public var message: L10nKey? {
        switch self {
        case .off: return .hintsStatusOff
        case .needsMeetings: return .hintsStatusNeedsMeetings
        case .captionsUnknown: return .hintsStatusCaptionsUnknown
        case .checkingCaptions: return .hintsStatusCheckingCaptions
        case .modelEngineFailed: return .settingsNotesWriterEngineFailed
        case .modelUnconfirmed: return .hintsStatusModelUnconfirmed
        case .modelNotAnswering: return .hintsStatusModelNotAnswering
        case .modelNotServed: return .hintsStatusModelNotServed
        case .modelKeyUnreadable: return .hintsStatusModelKeyUnreadable
        case .needsCaptions: return .hintsNeedCaptions
        case .modelMissing: return .hintsStatusModelMissing
        case .modelDownloading: return nil
        case .modelDownloadFailed(let why), .modelUnavailable(let why): return why
        case .ready: return .hintsStatusReady
        }
    }

    /// The sentence as shown: `message` with the model's id filled in where the sentence names it.
    public var messageText: String? {
        if case .modelNotServed(let model) = self { return String(format: L10nKey.hintsStatusModelNotServed.text, model.isEmpty ? "?" : model) }
        return message?.text
    }

    public var action: Action? {
        switch self {
        case .needsMeetings: return .goToMeetings
        case .needsCaptions: return .turnOnCaptions
        case .modelMissing, .modelDownloadFailed: return .downloadModel
        case .off, .captionsUnknown, .checkingCaptions, .modelDownloading, .modelUnavailable, .modelEngineFailed,
             .modelUnconfirmed, .modelNotAnswering, .modelNotServed, .modelKeyUnreadable, .ready: return nil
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
