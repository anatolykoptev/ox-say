import DictationCore
import Foundation

public struct DictationValues: Equatable {
    /// The key that dictates now (e.g. "⌃Space"); nil when none is registered. Changing it stays in the menu bar.
    public var keyTitle: String?
    public var mode: HotkeyMode
    public var sound: SoundWhileDictating
    /// «Показывать пилюлю при диктовке»: whether the pill appears while a dictation runs.
    public var pillShown: Bool
    /// The last dictations, newest first (memory only, as `DictationHistory` keeps them).
    public var recent: [String]

    public init(keyTitle: String?, mode: HotkeyMode, sound: SoundWhileDictating, pillShown: Bool, recent: [String]) {
        self.keyTitle = keyTitle
        self.mode = mode
        self.sound = sound
        self.pillShown = pillShown
        self.recent = recent
    }
}

public struct VoicesValues: Equatable {
    /// The ids of the voices registered on the daemon (the read-aloud pickers list them).
    public var voices: [String]
    /// nil is "Default voice"; `MenuSections.randomVoice` is "Random each time".
    public var russianVoice: String?
    public var englishVoice: String?
    /// The library as the Voices page lists it, newest read; `load` says how the last read went (a failed read keeps
    /// the last good list, and never looks like an empty one: `VoicesPageState`).
    public var entries: [VoiceEntry]
    public var load: VoicesLoad
    /// The voice whose sample is being made or played.
    public var playingID: String?
    /// «Описать словами»: the flow the sheet shows, whether the sheet is up, and whether the studio voice can run.
    public var design: VoiceDesignFlow
    public var designOpen: Bool
    public var designAvailability: DesignAvailability
    /// «Взять из файла»: the picked clip and the typed fields while its sheet is up; nil when it is not.
    public var file: VoiceFileAdd?
    /// «Записать свой голос»: the recording sheet's state while it is up, with the live meter and the review's playback.
    public var record: VoiceRecordValues?

    public init(voices: [String], russianVoice: String?, englishVoice: String?, entries: [VoiceEntry] = [],
                load: VoicesLoad = .loaded, playingID: String? = nil, design: VoiceDesignFlow = VoiceDesignFlow(),
                designOpen: Bool = false, designAvailability: DesignAvailability = .available,
                file: VoiceFileAdd? = nil, record: VoiceRecordValues? = nil) {
        self.voices = voices
        self.russianVoice = russianVoice
        self.englishVoice = englishVoice
        self.entries = entries
        self.load = load
        self.playingID = playingID
        self.design = design
        self.designOpen = designOpen
        self.designAvailability = designAvailability
        self.file = file
        self.record = record
    }

    /// What a picker row shows for a voice id: the entry's label, the id itself when it names no entry.
    public func title(for id: String) -> String { entries.title(for: id) }
}

/// What the design sheet asks of the app. The flow decides what each one does (VoiceDesignFlow).
public enum VoiceDesignAction: Equatable {
    case open
    case submit(description: String, sentence: String, label: String)
    case next
    case replay
    case keep
    case replace(Bool)
    /// The form's text as it is typed, so Cancel keeps it.
    case edit(description: String, sentence: String, label: String)
    /// Esc, Cancel, OK on a failure.
    case escape
}

/// What the file sheet asks of the app («Взять из файла»). The model decides what each one does (VoiceFileAdd).
public enum VoiceFileAction: Equatable {
    /// A file was picked in the open panel; the app measures it (duration, size) before the sheet shows.
    case picked(URL)
    /// The form's text as it is typed, so Cancel keeps it.
    case edit(label: String, refText: String)
    /// The sheet's «Добавить».
    case add
    /// Esc, Cancel or the sheet's close.
    case escape
}

/// What the recording sheet shows: the reducer's state, the nine meter levels (0...1, from the audio thread through the
/// app) and whether the kept take is playing.
public struct VoiceRecordValues: Equatable {
    public var recording: VoiceRecording
    public var levels: [Float]
    public var playing: Bool

    public init(recording: VoiceRecording, levels: [Float] = [], playing: Bool = false) {
        self.recording = recording
        self.levels = levels
        self.playing = playing
    }
}

/// What the recording sheet asks of the app («Записать свой голос»). VoiceRecording decides what each one does.
public enum VoiceRecordAction: Equatable {
    /// The page's «Записать свой голос…».
    case open
    /// «Записать» / «Записать ещё раз»: the first press raises the macOS microphone question.
    case start
    case stop
    case nextPrompt
    case play
    case stopPlay
    case openSettings
    /// The name as typed.
    case edit(label: String)
    case save
    /// Esc, the sheet's close: a take is stopped and discarded.
    case escape
}

public struct AboutValues: Equatable {
    public var version: String
    public var engineRunning: Bool
    public var startAtLogin: Bool

    public init(version: String, engineRunning: Bool, startAtLogin: Bool) {
        self.version = version
        self.engineRunning = engineRunning
        self.startAtLogin = startAtLogin
    }
}

/// Everything the window shows. Plain values: the app fills them (lazily, when the window
/// opens), and the screenshot harness fills them with sample data.
public struct MainWindowData: Equatable {
    /// The list: newest first, without the texts.
    public var meetings: [MeetingInfo]
    /// How the last read of the list went; the list above is the last good one.
    public var meetingsLoad: MeetingsLoad
    /// Details already read, by meeting id; a row is read when it is selected.
    public var details: [String: MeetingDetail]
    /// Meetings whose detail is being read now, and why one could not be.
    public var detailLoading: Set<String>
    public var detailError: [String: String]
    /// Seconds into the recording that runs now; nil when none does.
    public var recordingElapsed: TimeInterval?
    /// A sentence for the last thing that did not go through (or one that did); the window shows it until dismissed.
    public var notice: String?
    /// The search over the meetings; `.idle` shows the days.
    public var search: MeetingSearchState
    /// The meeting audio that plays now.
    public var playback: PlaybackValues?
    public var meetingSettings: MeetingSettingsValues
    public var permissions: [PermissionItem]
    public var dictation: DictationValues
    public var voices: VoicesValues
    public var about: AboutValues
    /// The code vocabulary packs that are on (the daemon keeps them).
    public var codePacks: Set<CodePack>
    public var speak: SpeakValues
    public var transcribe: TranscribeValues
    public var clean: CleanValues
    /// The live captions of the meeting being recorded, by meeting id (`LiveFeed`: what the window holds and the cursor).
    public var live: [String: LiveFeed]
    /// «Hide OxSay overlays from screen sharing and recordings» (Settings, General).
    public var hideOverlaysFromShare: Bool
    /// The cue card's Markdown notes («Шпаргалка»), and the key the section shows.
    public var cueCardText: String
    public var cueCardKeyTitle: String?
    /// «Фон шпаргалки»: how strongly the card's material is drawn, 0.4–1.
    public var cueCardBackground: Double
    /// «Подсказки во время звонка» (Settings, cue-card section): the live-hints preference, on until turned off (the app sets it from `LiveHints`, the one source).
    public var hintsOn: Bool
    /// Command mode (Settings): the daemon's switch and the two hook commands.
    public var command: CommandSettingsValues
    /// The dictation language section (Settings); hidden until the daemon has answered.
    public var speechLanguage = SpeechLanguageValues()

    public init(meetings: [MeetingInfo], meetingsLoad: MeetingsLoad = .loaded, details: [String: MeetingDetail],
                detailLoading: Set<String> = [], detailError: [String: String] = [:], recordingElapsed: TimeInterval? = nil,
                notice: String? = nil, search: MeetingSearchState = MeetingSearchState(), playback: PlaybackValues? = nil,
                meetingSettings: MeetingSettingsValues, permissions: [PermissionItem],
                dictation: DictationValues, voices: VoicesValues, about: AboutValues, speak: SpeakValues = SpeakValues(),
                transcribe: TranscribeValues = TranscribeValues(), clean: CleanValues = CleanValues(),
                live: [String: LiveFeed] = [:], codePacks: Set<CodePack> = [], hideOverlaysFromShare: Bool = true,
                cueCardText: String = "", cueCardKeyTitle: String? = nil, cueCardBackground: Double = 1,
                command: CommandSettingsValues = CommandSettingsValues(), hintsOn: Bool) {
        self.meetings = meetings
        self.meetingsLoad = meetingsLoad
        self.details = details
        self.detailLoading = detailLoading
        self.detailError = detailError
        self.recordingElapsed = recordingElapsed
        self.notice = notice
        self.search = search
        self.playback = playback
        self.meetingSettings = meetingSettings
        self.permissions = permissions
        self.dictation = dictation
        self.voices = voices
        self.about = about
        self.speak = speak
        self.transcribe = transcribe
        self.clean = clean
        self.live = live
        self.codePacks = codePacks
        self.hideOverlaysFromShare = hideOverlaysFromShare
        self.cueCardText = cueCardText
        self.cueCardKeyTitle = cueCardKeyTitle
        self.cueCardBackground = cueCardBackground
        self.hintsOn = hintsOn
        self.command = command
    }
}

/// What the window asks the app to do. Every closure defaults to nothing, so a view renders
/// and answers clicks without the app behind it.
public struct MainWindowActions {
    public var refresh: () -> Void = {}
    public var selectMeeting: (String) -> Void = { _ in }
    public var startRecording: () -> Void = {}
    public var stopRecording: () -> Void = {}
    public var deleteMeeting: (String) -> Void = { _ in }
    public var renameMeeting: (String, String) -> Void = { _, _ in }
    public var copyNotes: (String) -> Void = { _ in }
    public var openMeetingFolder: (String) -> Void = { _ in }
    public var retryNotes: (String) -> Void = { _ in }
    public var retryVoices: (String) -> Void = { _ in }
    public var saveSpeakers: (String, SpeakerEdits) -> Void = { _, _ in }
    public var changeMeetingSetting: (MeetingSettingsModel.Change) -> Void = { _ in }
    public var openPermissionPane: (PermissionPane) -> Void = { _ in }
    public var chooseNotesFolder: () -> Void = {}
    public var openNotesFolder: () -> Void = {}
    public var downloadNotesWriter: () -> Void = {}
    /// The language picker's confirm, «Download» and «Try Again».
    public var chooseSpeechLanguage: (String) -> Void = { _ in }
    public var cancelSpeechDownload: () -> Void = {}
    /// The `/v1/models` id of a language download nothing uses.
    public var removeSpeechDownload: (String) -> Void = { _ in }
    /// A one-shot clipboard write (the endpoint URL, the key): only on the user's click.
    public var copyText: (String) -> Void = { _ in }
    /// A fresh per-install bearer for the LLM endpoint; the old one stops working at once.
    public var regenerateLLMKey: () -> Void = {}
    public var checkForUpdates: () -> Void = {}
    public var setSound: (SoundWhileDictating) -> Void = { _ in }
    /// «Показывать пилюлю при диктовке» moved: the app stores it and tells the overlay.
    public var setShowPill: (Bool) -> Void = { _ in }
    public var setHotkeyMode: (HotkeyMode) -> Void = { _ in }
    public var pickVoice: (VoiceSlot, String?) -> Void = { _, _ in }
    /// The Voices page: read the library again, play a voice's sample (one at a time), stop it, rename (id, new label),
    /// delete. The app refuses an invalid label and cleans the read-aloud picks of a deleted voice.
    public var reloadVoices: () -> Void = {}
    public var previewVoice: (String) -> Void = { _ in }
    public var stopPreview: () -> Void = {}
    public var renameVoice: (String, String) -> Void = { _, _ in }
    public var deleteVoice: (String) -> Void = { _ in }
    /// «Описать словами»: one closure for the sheet's steps (open it, submit the form, next/replay/keep a variant,
    /// answer the replace question, Esc).
    public var voiceDesign: (VoiceDesignAction) -> Void = { _ in }
    /// «Взять из файла»: one closure for the sheet's steps (a file picked in the open panel, the typed text,
    /// «Добавить», Esc).
    public var voiceFile: (VoiceFileAction) -> Void = { _ in }
    /// «Записать свой голос»: one closure for the sheet's steps.
    public var voiceRecord: (VoiceRecordAction) -> Void = { _ in }
    /// «Скачать студийный голос»: the app's own studio voice install, with its confirmation.
    public var installStudioVoice: () -> Void = {}
    public var setStartAtLogin: (Bool) -> Void = { _ in }
    /// «Hide OxSay overlays from screen sharing and recordings» moved: the app stores it and re-applies it to the panels on screen.
    public var setHideOverlaysFromShare: (Bool) -> Void = { _ in }
    /// The cue card («Шпаргалка»): persist the edited notes, insert the recording-notice
    /// line at the end of the text, and show the card.
    public var setCueCardText: (String) -> Void = { _ in }
    public var insertCueConsent: () -> Void = {}
    public var showCueCard: () -> Void = {}
    /// «Фон шпаргалки» moved: the app stores it and the card on screen redraws its material.
    public var setCueCardBackground: (Double) -> Void = { _ in }
    /// The live-hints switch moved: the app stores it and the card on screen follows.
    public var setHintsOn: (Bool) -> Void = { _ in }
    /// A code vocabulary switch: the pack and whether it is now on (the app tells the daemon).
    public var setCodePack: (CodePack, Bool) -> Void = { _, _ in }
    /// The Command mode switch moved: the app saves it in the daemon (owner call) and says why when it cannot.
    public var setCommandMode: (Bool) -> Void = { _ in }
    /// A hook command of the Command mode section was edited (the app stores it).
    public var setCommandHook: (CommandHook, String) -> Void = { _, _ in }
    public var dismissNotice: () -> Void = {}
    /// The search field's text, as typed (the app debounces, cancels and retries).
    public var searchTyped: (String) -> Void = { _ in }
    public var retrySearch: () -> Void = {}
    /// A click on a transcript line: play that meeting from this line (the app decides whether it may).
    public var playTurn: (String, TranscriptTurn) -> Void = { _, _ in }
    public var togglePlayback: () -> Void = {}
    public var seekPlayback: (TimeInterval) -> Void = { _ in }
    /// The meeting is left, the window hides or the user stops it: the audio stops.
    public var stopPlayback: () -> Void = {}
    /// Озвучка: voice the text, voice it again on a new seed («Ещё вариант»), stop a running request, play or pause
    /// the clip on screen, save it («Сохранить…»), start a new text, pick a clip of the session, and the editor's and
    /// the picker's changes as they happen.
    public var speakGenerate: () -> Void = {}
    public var speakVariant: () -> Void = {}
    public var speakStop: () -> Void = {}
    /// A button of the open voiceover's row (the window has asked first where `needsConfirmation` says so).
    public var speakRowAction: (SpeakRowAction) -> Void = { _ in }
    public var speakPlayPause: () -> Void = {}
    public var speakSave: () -> Void = {}
    public var speakNewText: () -> Void = {}
    public var speakSelect: (String) -> Void = { _ in }
    public var speakTextChanged: (String) -> Void = { _ in }
    public var speakVoiceChanged: (String?) -> Void = { _ in }
    /// «Качество» changed; the app keeps it as a view preference.
    public var speakQualityChanged: (SpeakEngine) -> Void = { _ in }
    /// «Новый ролик», the file the person picked to open as the text, and the offer to keep only the first part.
    public var speakNewReel: () -> Void = {}
    public var speakOpenDocument: (URL) -> Void = { _ in }
    public var speakKeepFirstPart: () -> Void = {}
    /// A phrase of the selected project (its chunk number): play its take, make another variant, switch to the next
    /// existing variant, set its mood (nil = as usual), rewrite its words.
    public var phrasePlay: (Int) -> Void = { _ in }
    public var phraseVariant: (Int) -> Void = { _ in }
    public var phrasePickOther: (Int) -> Void = { _ in }
    public var phraseMood: (Int, Mood?) -> Void = { _, _ in }
    public var phraseEditText: (Int, String) -> Void = { _, _ in }
    /// The Advanced voice panel: a level (applied at once to a finished project, kept for the next voicing), a pace or a pause
    /// for the chosen phrase or all of them (the scope is in `SpeakValues`), and the settings that
    /// only a new voicing reads (quality, delivery, the sound's number, variants).
    public var speakLoudness: (LoudnessTarget?) -> Void = { _ in }
    public var speakPace: (Double) -> Void = { _ in }
    public var speakPause: (Double) -> Void = { _ in }
    public var speakPanelChanged: (VoicePanelSettings) -> Void = { _ in }
    /// Расшифровка: a file picked or dropped, the list read again, a row picked, a row's text copied, a row saved in
    /// a format (the app opens the save panel), a row deleted (the page has already asked).
    public var transcribePick: (URL) -> Void = { _ in }
    public var transcribeReload: () -> Void = {}
    public var transcribeSelect: (String) -> Void = { _ in }
    public var transcribeCopy: (String) -> Void = { _ in }
    public var transcribeSave: (String, TranscriptFormat) -> Void = { _, _ in }
    public var transcribeDelete: (String) -> Void = { _ in }
    /// The cleanup bar on Расшифровка: a file picked or dropped (the app asks where the result goes), the running job
    /// cancelled, the result revealed in Finder, a finished job or a failure closed, the comparison played or paused, a side
    /// of it chosen, the position dragged.
    public var cleanPick: (URL) -> Void = { _ in }
    public var cleanCancel: () -> Void = {}
    public var cleanReveal: () -> Void = {}
    public var cleanDismiss: () -> Void = {}
    public var cleanPlayPause: () -> Void = {}
    public var cleanSide: (CleanSide) -> Void = { _ in }
    public var cleanSeek: (Double) -> Void = { _ in }

    public init() {}
}
