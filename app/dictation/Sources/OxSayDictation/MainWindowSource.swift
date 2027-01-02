import AppKit
import AVFoundation
import Combine
import DictationCore
import MainWindowUI
import UserNotifications

/// What the main window needs of the app around it. Closures, so the source never reaches into AppDelegate.
struct MainWindowHost {
    var client: StudioClient
    var speech: SpeechClient
    var defaults: UserDefaults
    /// The running meeting feature, nil while meetings are off.
    var meetings: () -> MeetingFeature?
    /// Meetings were switched on or off in the window: create or tear down the feature, the menu item and the icon.
    var meetingsEnabledChanged: () -> Void
    var daemonStatus: () -> DaemonStatus?
    /// Reads /status now: the window's rows must not show what the last menu open saw.
    var refreshStatus: () async -> Void
    var dictationKeyTitle: () -> String?
    var recentDictations: () -> [String]
    var knownVoices: () -> [String]
    var setHotkeyMode: (HotkeyMode) -> Void
    /// The sound pick was saved: the menu's check marks follow it.
    var soundChanged: () -> Void
    /// «Показывать пилюлю при диктовке» was saved: the overlay takes a dictation pill that is up down or puts it back.
    var pillShownChanged: () -> Void
    /// The cue card's key ("⌃⌥K") while it is registered, else nil.
    var cueCardKeyTitle: () -> String?
    /// «Показать шпаргалку» in Settings: the same controller the global key and the menu row toggle.
    var showCueCard: () -> Void
    /// The editor wrote the cue-card text or moved its background: a card that is up shows it in place.
    var cueCardChanged: () -> Void
    /// The live hints: the preference the Settings switch and the card's lightbulb share.
    var liveHints: LiveHints
    /// The one source of live captions the window and the cue card share.
    var liveCaptions: LiveCaptionsSource
    var pickVoice: (VoiceSlot, String?) -> Void
    /// The voice library changed (a voice was deleted or renamed, or the list was read): the menu's voice list and
    /// its read-aloud checkmarks follow.
    var voicesChanged: ([String]) -> Void
    var startAtLogin: () -> Bool
    var setStartAtLogin: (Bool) -> Void
    var checkForUpdates: () -> Void
    /// The studio voice install (its own confirmation alert included): the Voices page's «Скачать студийный голос».
    var installStudioVoice: () -> Void
    /// The describe-a-voice driver, owned by the Studio controller: its `running` is what the version handshake reads.
    var designer: () -> VoiceDesigner
    /// A dictation is recording and holding the microphone, read live: a voice take must never start beside it.
    var dictationRecording: () -> Bool
    /// Work the window was doing has ended (a voice take closed, saved or was thrown away): a version handshake
    /// held back for it runs again.
    var workEnded: () -> Void
    /// True once, on the first ever launch: Озвучка opens with its sample text instead of an empty editor.
    var consumeFirstRun: () -> Bool
    /// Why a new speak request must wait (an update is installing), else nil.
    var speechRefusal: () -> String?
    /// The one OxSay window, for the save panel to attach to.
    var mainWindow: () -> NSWindow?
    /// Stops the app's own speech player (speak-selection and voiceover playback): a clip never overlaps it.
    var stopSpeechPlayer: () -> Void
    /// The voiceover the app follows, shared with the Studio menu: a studio project started on Озвучка is followed by it.
    var voiceover: () -> VoiceoverService
    /// The save panel for a transcript (a sheet on the main window); the answer says whether the file was written.
    var saveFile: (TranscriptFile, @escaping (Bool) -> Void) -> Void
    /// The save panel of the voice cleanup (a sheet on the main window): where the cleaned copy goes; nil when cancelled.
    var chooseCleanOutput: (CleanOutputRequest, @escaping (URL?) -> Void) -> Void
    /// The daemon's command-mode flag, as just read or saved: the session and its key follow it.
    var commandModeChanged: (Bool) -> Void
}

/// Fills the main window with what the app really has and carries out what the window asks. The window holds no timer:
/// this class polls while the window is open and a meeting is still being processed, and ticks the clock of a running
/// recording once a second; both stop when the window closes. Decisions are DictationCore's.
@MainActor
final class MainWindowSource {
    let model: MainWindowModel
    private let host: MainWindowHost
    private let service: MeetingWindowService
    private var visible = false
    /// The one writer of the notes engine's Settings row (see `NotesReachProjection`).
    private lazy var notesReach = NotesReachProjection(
        get: { [unowned self] in self.model.data.meetingSettings }, set: { [unowned self] in self.model.data.meetingSettings = $0 },
        notes: { [unowned self] in self.host.daemonStatus()?.notes }, ask: { [unowned self] in try await self.host.client.notesModelReachability() },
        recheckDelay: { [unowned self] in
            NotesReachProjection.recheckDelay(visible: self.visible, section: self.model.section, notes: self.host.daemonStatus()?.notes)
        })
    private var pollTask: Task<Void, Never>?
    /// The dictation language section; it has a timer of its own for a running download.
    private lazy var speechLanguage = SpeechLanguageController(client: host.client) { [weak self] in
        self?.model.data.speechLanguage = $0
    }
    private var clockTimer: Timer?
    /// The code vocabulary switches: one save at a time, the latest choice last, the page shows the daemon's answer.
    private lazy var codePackSync = CodePackSync(
        put: { [unowned self] packs, unknown in try await self.host.client.setCodeVocabulary(packs, keeping: unknown) },
        read: { [unowned self] in try await self.host.client.codeVocabularyAnswer() },
        apply: { [unowned self] answer in self.model.data.codePacks = answer.packs })
    private var gate = RefreshGate()
    /// The window's side of the shared live-captions source (`host.liveCaptions`): the polls, the backoff, the stop rules
    /// and which feeds are kept live there, shared with the cue card; the window states what it wants and shows what
    /// the source holds (`model.data.live` is only a copy of `windowFeeds`).
    private var liveBinding: LiveWindowBinding?
    private var hintsSink: AnyCancellable?
    /// Saves of the live-captions switch: one at a time, newest intent last.
    private lazy var liveSaves = LiveCaptionsSaveQueue(
        send: { [unowned self] on in
            await MeetingSettingsApplier(defaults: self.host.defaults, client: self.host.client).apply(.liveCaptions(on))
        },
        finished: { [weak self] outcome in self?.liveSaveFinished(outcome) })
    private let audio = MeetingAudioPlayer()
    /// "New key" taps of the model-access section, one rotation at a time (see `LLMEndpointKeyQueue`).
    private lazy var llmKeys = LLMEndpointKeyQueue(
        send: { [weak self] in
            guard let self else { throw StudioError.daemonUnreachable }
            return try await self.host.client.regenerateLLMEndpointKey(ownerToken: OwnerToken.read(home: DaemonHome.current()))
        },
        finished: { [weak self] in self?.llmKeyRotated($0) })
    private var voiceSource: VoiceSource!
    private var speakSource: SpeakSource!
    private var transcribeSource: TranscribeSource!
    private var cleanSource: CleanSource!
    /// Each click on a line is one request; a probe that comes back after another click, a stop or a close is dropped.
    private var playRequests = PlayRequestGuard()
    private var detailReads = DetailReads()
    /// Reads again when the app becomes active (a permission granted in System Settings); alive only while the window is open.
    private var activeObserver: NSObjectProtocol?
    /// When the permissions were last read (monotonic clock), to tell an activation that follows a read from a real return.
    private var lastPermissionRead: TimeInterval?
    /// The last notification answer; stands until the next read lands (nil until the first one: the row stays out meanwhile).
    private var notificationAuth: PermissionAuth?
    /// The notification read in flight, if any; cleared when it lands.
    private var notificationRead: Task<Void, Never>?
    /// Open (shown, hidden or covered) until the window is closed. A hidden window keeps its audio playing.
    private var windowOpen = false
    private var searchTimer: Task<Void, Never>?
    private var searchRequest: Task<Void, Never>?
    /// Saves the route on every change (a quit with the window open never calls windowClosed).
    private var routeSaver: AnyCancellable?
    /// The section the window showed before the last change, for the arrival rule of the Озвучка recheck.
    private var lastSection: MainSection = .speak
    /// A meeting restored from the last run is checked against the first non-empty list that loads: an empty
    /// one says nothing yet (the daemon may still be coming up), so the check stays armed for the next list.
    private var restoredMeetingUnchecked = false

    init(host: MainWindowHost) {
        self.host = host
        self.service = MeetingWindowService(client: host.client)
        self.model = MainWindowModel(data: Self.blank(host))
        model.advanced = AdvancedMode.isOn(host.defaults)
        let restored = WindowRestoration.load(host.defaults, advanced: model.advanced)
        model.section = restored.section
        lastSection = restored.section
        model.selectedMeeting = restored.meetingID
        restoredMeetingUnchecked = restored.meetingID != nil
        voiceSource = VoiceSource(model: model, client: host.client, speech: host.speech, defaults: host.defaults,
                                  recordingRunning: { host.meetings()?.recordingElapsed != nil },
                                  dictationRecording: { host.dictationRecording() },
                                  windowGone: { [weak self] in self?.windowOpen == false },
                                  workEnded: { host.workEnded() },
                                  designer: host.designer(),
                                  changed: { [weak self] voices in
                                      host.voicesChanged(voices)
                                      self?.speakSource.voicesChanged()
                                  })
        speakSource = SpeakSource(model: model, host: host)
        transcribeSource = TranscribeSource(model: model, host: host)
        cleanSource = CleanSource(model: model, host: host)
        if let id = restored.speakID { speakSource.openProject(id) }
        speakSource.stopOtherAudio = { [weak self] in
            self?.voiceSource.stopPreview()
            self?.stopPlayback()
            self?.cleanSource.stopPlayback()
            host.stopSpeechPlayer()
        }
        cleanSource.statusRefreshed = { [weak self] in self?.schedulePolling() }
        cleanSource.stopOtherAudio = { [weak self] in
            self?.voiceSource.stopPreview()
            self?.stopPlayback()
            self?.speakSource.stopClip()
            host.stopSpeechPlayer()
        }
        let defaults = host.defaults
        model.advancedChanged = { [weak model] on in
            AdvancedMode.set(on, in: defaults)
            guard let model else { return }
            model.section = AdvancedMode.section(after: on, current: model.section)
        }
        let openVoiceover = model.$data.map(\.speak.routeProjectID).removeDuplicates()
        routeSaver = Publishers.CombineLatest3(model.$section, model.$selectedMeeting, openVoiceover).dropFirst().sink { [weak self] section, meeting, speak in
            WindowRestoration.save(MainRoute(section: section, meetingID: meeting, speakID: speak), to: defaults)
            // The comparison belongs to the file page: leaving it leaves no sound with no control.
            if section != .transcribe { self?.cleanSource.stopPlayback() }
            // Arriving on Озвучка with the daemon down reads at once (the backoff grew on passes made elsewhere) and starts
            // its recheck without waiting for another refresh pass.
            Task { @MainActor in
                guard let self else { return }
                let arrived = SpeakRecheck.refreshOnArrival(to: self.model.section, from: self.lastSection, reach: self.speakSource.reach)
                self.lastSection = self.model.section
                self.schedulePolling()
                if arrived { self.refresh() }
            }
        }
        model.actions = actions()
        liveBinding = LiveWindowBinding(source: host.liveCaptions,
                                        show: { [weak self] feeds in
                                            guard let self, self.model.data.live != feeds else { return }
                                            self.model.data.live = feeds
                                        },
                                        ended: { [weak self] in self?.refresh() })
        hintsSink = host.liveHints.$enabled.sink { [weak self] in self?.model.data.hintsOn = $0 }
        audio.onChange = { [weak self] values in self?.model.data.playback = values }
        audio.onFailure = { [weak self] in self?.model.data.notice = L10nKey.playFailed.text }
    }

    // MARK: window lifecycle

    /// Every open: the data is read again, whatever it was when the window was last closed.
    func windowOpened() {
        windowOpen = true
        visible = true
        observeActivation()
        // A search that was running when the window closed was cancelled: run it again rather than show a spinner.
        if model.data.search.phase == .searching { searchEvent(.retry) }
        refresh()
    }

    /// The window comes back from System Settings (or any app) with the old permissions on screen: the app becoming
    /// active reads everything again. `refresh()` is gated, so this never runs reads beside another pass.
    private func observeActivation() {
        if let activeObserver { NotificationCenter.default.removeObserver(activeObserver) }
        activeObserver = NotificationCenter.default.addObserver(forName: NSApplication.didBecomeActiveNotification,
                                                                object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor in
                guard let self else { return }
                self.voiceSource.microphoneMayHaveChanged()
                guard ActivationRefresh.shouldRefresh(windowOpen: self.windowOpen, visible: self.visible,
                                                      now: ProcessInfo.processInfo.systemUptime,
                                                      lastPermissionRead: self.lastPermissionRead) else { return }
                self.refresh()
            }
        }
    }

    /// The menu's Create a Voice: the sheet over the Voices page (the caller has already shown that section).
    func openVoiceDesign() {
        // The studio voice cannot run (the status changed since the menu drew the row): the page the caller has shown
        // has the disabled button and its reason; the same reason is said on top of it.
        guard model.data.voices.designAvailability == .available else {
            if case .unavailable(let reason) = model.data.voices.designAvailability { model.data.notice = reason }
            else { model.data.notice = L10nKey.voicesDescribeInstallable.text }
            return
        }
        voiceSource.design(.open)
    }

    /// The person is recording their own voice (a take in progress, kept or being sent): the version handshake waits.
    var recordingVoice: Bool { voiceSource.recordingVoice }

    /// A voice take is recording this very moment: it holds the microphone (a take kept for review does not).
    var holdingMicrophone: Bool { voiceSource.holdingMicrophone }

    /// The app's own player starts (speak-selection, voiceover): a clip on Озвучка stops first.
    func stopSpeakClip() { speakSource.stopClip() }

    /// A speak request is on its way or a clip sounds: the version handshake waits for it.
    var speakBusy: Bool { speakSource.busy }

    /// A file is being uploaded, transcribed or cleaned: the version handshake waits for it.
    var transcribing: Bool { transcribeSource.transcribing || cleanSource.working }

    /// Points the window at a section (and a meeting). A route without a meeting leaves the open one alone.
    func apply(_ route: MainRoute) {
        let route = route.resolved(visible: MainWindowSpec.sections(advanced: model.advanced))
        model.section = route.section
        model.selectedMeeting = route.selection(current: model.selectedMeeting)
        if let anchor = route.settingsAnchor { model.settingsAnchor = anchor }
        if let id = route.speakID { speakSource.showProject(id) }
    }

    func windowClosed() {
        windowOpen = false
        if let activeObserver { NotificationCenter.default.removeObserver(activeObserver) }
        activeObserver = nil
        cancelSearchWork()
        stopPlayback()
        cleanSource.stopPlayback()
        speakSource.windowClosed()
        voiceSource.stopPreview()
        voiceSource.quietDesign()
        voiceSource.quietFile()
        voiceSource.dropFileSheet()
        voiceSource.quietRecording()
        stopClocks()
    }

    /// Minimised, covered or the app hidden: nothing is polled and no clock ticks; shown again, it reads once. The audio
    /// is not touched: someone listening to a meeting while working in another app keeps hearing it.
    func visibilityChanged(_ nowVisible: Bool) {
        guard nowVisible != visible else { return }
        if nowVisible {
            visible = true
            refresh()
        } else {
            stopClocks()
        }
    }

    private func stopClocks() {
        visible = false
        notesReach.stopRecheck()
        speechLanguage.setActive(false)
        stopLive()
        pollTask?.cancel()
        pollTask = nil
        clockTimer?.invalidate()
        clockTimer = nil
    }

    /// The meeting feature started or stopped a recording (or was switched off).
    func recordingChanged() {
        // A call's audio never plays while a recording runs, visible window or not — nor does a voice's sample.
        if host.meetings()?.recordingElapsed != nil { stopPlayback(); voiceSource.stopPreview(); voiceSource.quietDesign(); voiceSource.quietFile(); voiceSource.meetingStarted() }
        if host.meetings()?.recordingElapsed != nil { cleanSource.stopPlayback() }
        if host.meetings()?.recordingElapsed != nil { speakSource.recordingStarted() }
        guard visible else { return }
        syncRecording()
        refresh()
    }

    /// A sentence the app said elsewhere (the status line) that the window must not miss while it is open.
    func noticeFromApp(_ message: String) {
        guard visible else { return }
        model.data.notice = message
    }

    /// ⌘F (Edit ▸ Find…): the transcript's own find bar while a transcript is on screen, the meetings
    /// search field otherwise; nowhere when neither shows — the item stays enabled because a disabled
    /// item never matches its key equivalent.
    func openFind() {
        var searchOnScreen = false
        if case .list = model.pageState { searchOnScreen = true }
        switch FindTarget.decide(transcriptOnScreen: model.transcriptOnScreen,
                                meetingsSearchOnScreen: model.section == .meetings && searchOnScreen) {
        case .transcript: model.transcriptFindSerial += 1
        case .meetingsSearch: model.searchPresented = true
        case nil: break
        }
    }

    // MARK: reading

    private func actions() -> MainWindowActions {
        var a = MainWindowActions()
        a.refresh = { [weak self] in self?.refresh() }
        a.selectMeeting = { [weak self] id in self?.selectMeeting(id) }
        a.startRecording = { [weak self] in self?.host.meetings()?.startRecording() }
        a.stopRecording = { [weak self] in self?.host.meetings()?.stop() }
        a.deleteMeeting = { [weak self] id in self?.delete(id) }
        a.renameMeeting = { [weak self] id, title in self?.rename(id, title) }
        a.copyNotes = { [weak self] id in self?.copyNotes(id) }
        a.openMeetingFolder = { [weak self] id in self?.openFolder(id) }
        a.retryNotes = { [weak self] id in self?.retryNotes(id) }
        a.retryVoices = { [weak self] id in self?.retryVoices(id) }
        a.saveSpeakers = { [weak self] id, edits in self?.saveSpeakers(id, edits) }
        a.changeMeetingSetting = { [weak self] change in self?.apply(change) }
        a.openPermissionPane = { pane in
            // The one prompt for Screen Recording is this click; a look during a command never asks.
            if pane == .screenRecording, !CommandLookCapture.hasPermission { CommandLookCapture.requestPermission() }
            if let url = URL(string: pane.settingsURL) { NSWorkspace.shared.open(url) }
        }
        a.chooseNotesFolder = { [weak self] in
            guard let self, let url = NotesFolder.choose(self.host.defaults) else { return }
            self.reloadSettings(pickedFolder: url)
        }
        a.openNotesFolder = { [weak self] in
            guard let self else { return }
            NotesFolder.open(self.host.defaults)
        }
        a.downloadNotesWriter = { [weak self] in self?.downloadNotesWriter() }
        a.chooseSpeechLanguage = { [weak self] code in Task { await self?.speechLanguage.choose(code) } }
        a.cancelSpeechDownload = { [weak self] in Task { await self?.speechLanguage.cancelDownload() } }
        a.removeSpeechDownload = { [weak self] id in Task { await self?.speechLanguage.remove(id) } }
        a.copyText = { text in
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(text, forType: .string)
        }
        a.regenerateLLMKey = { [weak self] in self?.regenerateLLMKey() }
        a.checkForUpdates = { [weak self] in self?.host.checkForUpdates() }
        dictationActions(&a)
        a.pickVoice = { [weak self] slot, voice in self?.host.pickVoice(slot, voice) }
        a.reloadVoices = { [weak self] in self?.voiceSource.reload() }
        a.previewVoice = { [weak self] id in self?.speakSource.stopClip(); self?.cleanSource.stopPlayback(); self?.voiceSource.preview(id) }
        a.stopPreview = { [weak self] in self?.voiceSource.stopPreview() }
        a.renameVoice = { [weak self] id, label in self?.voiceSource.rename(id, label) }
        a.deleteVoice = { [weak self] id in self?.voiceSource.delete(id) }
        a.voiceDesign = { [weak self] step in self?.voiceSource.design(step) }
        a.voiceFile = { [weak self] step in self?.voiceSource.file(step) }
        a.voiceRecord = { [weak self] step in self?.voiceSource.recording(step) }
        a.installStudioVoice = { [weak self] in self?.host.installStudioVoice() }
        a.setStartAtLogin = { [weak self] on in
            guard let self else { return }
            self.host.setStartAtLogin(on)
            self.model.data.about.startAtLogin = self.host.startAtLogin()
        }
        a.setCodePack = { [weak self] _, _ in
            guard let self else { return }
            // The model already holds the new set (the switch's binding wrote it); the sync sends the latest set one
            // request at a time and then shows what the daemon confirms.
            let packs = self.model.data.codePacks
            Task { @MainActor in await self.codePackSync.choose(packs) }
        }
        a.dismissNotice = { [weak self] in self?.model.data.notice = nil }
        cueCardActions(&a)
        a.searchTyped = { [weak self] text in self?.searchEvent(.typed(text)) }
        a.retrySearch = { [weak self] in self?.searchEvent(.retry) }
        a.playTurn = { [weak self] id, turn in self?.playTurn(id, turn) }
        a.togglePlayback = { [weak self] in self?.audio.toggle() }
        a.seekPlayback = { [weak self] seconds in self?.audio.seek(to: seconds) }
        a.stopPlayback = { [weak self] in self?.stopPlayback() }
        a.speakGenerate = { [weak self] in self?.speakSource.generate() }
        a.speakVariant = { [weak self] in self?.speakSource.generate(variant: true) }
        a.speakStop = { [weak self] in self?.speakSource.stop() }
        a.speakRowAction = { [weak self] action in self?.speakSource.runRowAction(action) }
        a.speakPlayPause = { [weak self] in self?.speakSource.playPause() }
        a.speakSave = { [weak self] in self?.speakSource.save() }
        a.speakNewText = { [weak self] in self?.speakSource.newText() }
        a.speakSelect = { [weak self] id in self?.speakSource.select(id) }
        a.speakTextChanged = { [weak self] text in self?.speakSource.textChanged(text) }
        a.speakVoiceChanged = { [weak self] voice in self?.speakSource.voiceChanged(voice) }
        a.speakQualityChanged = { [weak self] quality in self?.speakSource.qualityChanged(quality) }
        a.speakNewReel = { [weak self] in self?.speakSource.newReel() }
        a.speakOpenDocument = { [weak self] url in self?.speakSource.openDocument(url) }
        a.speakKeepFirstPart = { [weak self] in self?.speakSource.keepFirstPart() }
        a.phrasePlay = { [weak self] n in self?.speakSource.playPhrase(n) }
        a.phraseVariant = { [weak self] n in self?.speakSource.anotherVariant(n) }
        a.phrasePickOther = { [weak self] n in self?.speakSource.pickOtherVariant(n) }
        a.phraseMood = { [weak self] n, mood in self?.speakSource.setMood(n, mood) }
        a.phraseEditText = { [weak self] n, text in self?.speakSource.editPhraseText(n, text) }
        a.speakLoudness = { [weak self] target in self?.speakSource.setLoudness(target) }
        a.speakPace = { [weak self] value in self?.speakSource.setPace(value) }
        a.speakPause = { [weak self] value in self?.speakSource.setPause(value) }
        a.speakPanelChanged = { [weak self] settings in self?.speakSource.panelChanged(settings) }
        a.transcribePick = { [weak self] url in self?.transcribeSource.pick(url) }
        a.transcribeReload = { [weak self] in self?.transcribeSource.reload() }
        a.transcribeSelect = { [weak self] id in self?.transcribeSource.select(id) }
        a.transcribeCopy = { [weak self] id in self?.transcribeSource.copy(id) }
        a.transcribeSave = { [weak self] id, format in self?.transcribeSource.save(id, format) }
        a.transcribeDelete = { [weak self] id in self?.transcribeSource.delete(id) }
        a.cleanPick = { [weak self] url in self?.cleanSource.pick(url) }
        a.cleanCancel = { [weak self] in self?.cleanSource.cancel() }
        a.cleanReveal = { [weak self] in self?.cleanSource.reveal() }
        a.cleanDismiss = { [weak self] in self?.cleanSource.dismiss() }
        a.cleanPlayPause = { [weak self] in self?.cleanSource.playPause() }
        a.cleanSide = { [weak self] side in self?.cleanSource.choose(side) }
        a.cleanSeek = { [weak self] seconds in self?.cleanSource.seek(seconds) }
        return a
    }

    /// The dictation section's settings writes: each stores the pick through
    /// DictationSettings and tells the app — the menu's check marks for the
    /// sound, the overlay's gate for the pill.
    private func dictationActions(_ a: inout MainWindowActions) {
        a.setSound = { [weak self] mode in
            guard let self else { return }
            DictationSettings.setSound(mode, self.host.defaults)
            self.host.soundChanged()
        }
        a.setShowPill = { [weak self] on in
            guard let self else { return }
            DictationSettings.setShowPill(on, self.host.defaults)
            self.host.pillShownChanged()
        }
        a.setHotkeyMode = { [weak self] mode in self?.host.setHotkeyMode(mode) }
        a.setHideOverlaysFromShare = { [weak self] on in
            guard let self else { return }
            DictationSettings.setHideFromShare(on, self.host.defaults)
            PlateWindowSpec.hideFromShareChanged()
        }
    }

    /// The cue card's section: the editor writes through to the defaults key on every
    /// keystroke (the store caps), the notice button appends the consent line at the end,
    /// and «Показать шпаргалку» asks the app — the same controller the ⌃⌥K key toggles.
    private func cueCardActions(_ a: inout MainWindowActions) {
        a.setCueCardText = { [weak self] text in
            guard let self else { return }
            CueCardStore.setText(text, self.host.defaults)
            self.host.cueCardChanged()
        }
        a.insertCueConsent = { [weak self] in
            guard let self else { return }
            let text = CueCardStore.consentAppended(to: self.model.data.cueCardText, line: L10nKey.cueCardConsent.text)
            self.model.data.cueCardText = text
            CueCardStore.setText(text, self.host.defaults)
            self.host.cueCardChanged()
        }
        a.showCueCard = { [weak self] in self?.host.showCueCard() }
        a.setHintsOn = { [weak self] on in self?.host.liveHints.setOn(on) }
        a.setCommandMode = { [weak self] on in self?.setCommandMode(on) }
        a.setCommandHook = { [weak self] hook, text in
            guard let self else { return }
            switch hook {
            case .start: CommandModeSettings.setStartHook(text, self.host.defaults)
            case .end: CommandModeSettings.setEndHook(text, self.host.defaults)
            }
        }
        a.setCueCardBackground = { [weak self] value in
            guard let self else { return }
            CueCardStore.setBackground(value, self.host.defaults)
            self.host.cueCardChanged()
        }
    }

    /// Reads everything the window shows. The list and the settings come from the daemon, so they are awaited; a failed
    /// read keeps what is on screen and says why. A request made while a read runs makes one more pass.
    func refresh() {
        guard gate.request() else { return }
        Task { @MainActor in
            repeat {
                notesReach.beginPass()
                syncRecording()
                loadSimpleSections()
                voiceSource.reload()
                transcribeSource.reload()
                // Beside the pass, not in it: the list must not wait for this read.
                Task { await speechLanguage.reload() }
                // The permission rows are read before any daemon call (microphone and Accessibility at once). The
                // notification answer merges when it lands; the pass never waits for it, so a stuck read holds
                // nothing back, least of all the gate.
                readPermissions()
                // The daemon status is read beside the list, not before it: a hung /status must not hold back the
                // list read, whose answer ("unreachable" included) is what the window shows. It is awaited at the
                // end of the pass, so passes never overlap it.
                let status = Task { @MainActor in await host.refreshStatus() }
                let (list, load) = await service.list()
                if let list {
                    model.data.meetings = list
                    // a meeting with its transcript no longer needs the live preview; one still waiting for it keeps it
                    publishWindowView()
                    if restoredMeetingUnchecked {
                        restoredMeetingUnchecked = list.isEmpty
                        model.selectedMeeting = MainRoute(section: model.section, meetingID: model.selectedMeeting)
                            .pruned(knownMeetingIDs: list.map(\.id)).meetingID
                    }
                }
                model.data.meetingsLoad = load
                await reloadSettingsAsync()
                refreshSelectedDetail()
                await status.value
                // The settings read may have finished before /status: the writer row follows the status of this pass.
                applyNotesStatus(host.daemonStatus()?.notes)
                await notesReach.probe()
                updateDesignAvailability()
                speakSource.statusRead()
                cleanSource.statusRead()
            } while gate.finish()
            schedulePolling()
        }
    }

    private func schedulePolling() {
        pollTask?.cancel()
        pollTask = nil
        scheduleReachRecheck()
        syncLive()
        speechLanguage.setActive(visible && model.section == .settings)
        // The next read is due when a meeting is still being processed, or when Озвучка is in view and the daemon does not
        // answer (it backs off, so a daemon that never comes up is asked rarely): whichever is sooner.
        let meetings = MeetingsPolling.needed(visible: visible, meetings: model.data.meetings, writer: model.data.meetingSettings.notesWriter)
        let due = [meetings ? MeetingsPolling.interval : nil, speakSource.recheckDelay(visible: visible, section: model.section),
                   cleanSource.recheckDelay(visible: visible)].compactMap { $0 }
        guard let delay = due.min() else { return }
        pollTask = Task { @MainActor [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(delay * 1_000_000_000))
            guard !Task.isCancelled else { return }
            self?.refresh()
        }
    }

    // MARK: live captions

    /// States what the window wants of the shared live-captions source: only while it is visible, on the Meetings page,
    /// with a meeting being recorded (the chosen one, else the one in the list). Called after every refresh pass and every
    /// route change.
    private func syncLive() {
        publishWindowView()
        let selected = model.selectedMeeting.flatMap { id in model.data.meetings.first { $0.id == id } }
        // The recording is read even while another meeting is open: its row in the list shows the last line.
        guard model.section == .meetings else {
            stopLive()
            return
        }
        host.liveCaptions.setWindow(.init(visible: visible, selected: selected, meetings: model.data.meetings,
                                          recordingID: host.meetings()?.recordingID))
    }

    private func stopLive() { host.liveCaptions.setWindow(nil) }

    /// Tells the source what the window shows of the meetings: it decides which feeds are kept (`LiveFeeds.retained`) and
    /// hands back the window's copy.
    private func publishWindowView() {
        host.liveCaptions.setWindowView(.init(
            meetings: model.data.meetings, selected: model.selectedMeeting,
            withTranscript: Set(model.data.details.filter { MeetingBody.hasTranscript($0.value.info) }.keys)))
        liveBinding?.publish()
    }

    /// The recording bar: elapsed time from the meeting feature itself, ticking once a second while one runs.
    private func syncRecording() {
        model.data.recordingElapsed = host.meetings()?.recordingElapsed
        guard visible, model.data.recordingElapsed != nil else {
            clockTimer?.invalidate()
            clockTimer = nil
            return
        }
        // Already ticking: a refresh does not rebuild the clock.
        guard clockTimer == nil else { return }
        let timer = Timer(timeInterval: 1, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self else { return }
                self.model.data.recordingElapsed = self.host.meetings()?.recordingElapsed
                if self.model.data.recordingElapsed == nil { self.syncRecording() }
            }
        }
        RunLoop.main.add(timer, forMode: .common)
        clockTimer = timer
    }

    private func loadSimpleSections() {
        let d = host.defaults
        model.data.dictation = DictationValues(keyTitle: host.dictationKeyTitle(), mode: DictationSettings.mode(d),
                                               sound: DictationSettings.sound(d), pillShown: DictationSettings.showPill(d),
                                               recent: host.recentDictations())
        // The library itself (entries, playing) belongs to VoiceSource; only the ids are borrowed from the menu's list
        // until its first read lands.
        model.data.voices.russianVoice = d.string(forKey: DictationSettings.speakVoiceRUKey)
        model.data.voices.englishVoice = d.string(forKey: DictationSettings.speakVoiceENKey)
        if model.data.voices.entries.isEmpty, model.data.voices.load != .loaded { model.data.voices.voices = host.knownVoices() }
        model.data.about = AboutValues(version: AboutPanel.appVersion, engineRunning: host.daemonStatus() != nil,
                                       startAtLogin: host.startAtLogin())
        model.data.hideOverlaysFromShare = DictationSettings.hideFromShare(d)
        model.data.cueCardText = CueCardStore.text(d)
        model.data.cueCardKeyTitle = host.cueCardKeyTitle()
        model.data.cueCardBackground = CueCardStore.background(d)
        model.data.hintsOn = host.liveHints.isOn
        updateDesignAvailability()
    }

    /// The notes model's row of Settings: one projection writes the writer state, the external flag and the server's answer.
    private func applyNotesStatus(_ notes: NotesStatus?, reach: NotesReachability? = nil) { notesReach.apply(notes, reach: reach) }

    /// While Settings is on screen and the notes run on an external server, the projection asks it again on a timer: green
    /// must not outlive the server. Re-armed by every pass and section change (`schedulePolling`); stopped when the window hides.
    private func scheduleReachRecheck() { notesReach.armRecheck() }

    /// Whether «Описать словами» can be used, from the daemon's last /status.
    private func updateDesignAvailability() {
        let availability = DesignAvailability.of(host.daemonStatus())
        if model.data.voices.designAvailability != availability { model.data.voices.designAvailability = availability }
    }

    private func reloadSettings(pickedFolder url: URL) { Task { @MainActor in await reloadSettingsAsync(pickedFolder: url) } }

    /// The settings from their stores; the daemon's retention wins over the app's copy. A picked
    /// folder is stored before the daemon round-trip (up to 10 s), so new notes go to it at once, and
    /// read back through the model's one step after the reply, so the iCloud answer is the new folder's own.
    private func reloadSettingsAsync(pickedFolder: URL? = nil) async {
        if let pickedFolder { MeetingSettings.setFolder(pickedFolder, host.defaults) }
        let keyRead = llmKeys.beginRead()
        let token = liveSaves.beginRead()
        let daemon = try? await host.client.meetingDaemonSettings()
        // An edit of the switch that ran or began since the read started is newer than what the daemon answered.
        let stale = liveSaves.isStale(token)
        let liveCaptions = stale ? nil : daemon?.liveCaptions
        let notes = host.daemonStatus()?.notes
        // The code packs ride the same read: a settings edit that began since it started is newer than the answer, and a
        // pack save in flight is newer too (CodePackSync.isBusy).
        if let answer = try? await host.client.codeVocabularyAnswer() {
            codePackSync.learn(answer)
            if !stale, !codePackSync.isBusy { model.data.codePacks = answer.packs }
        }
        // Read after the last await, with no suspension before the assignment: a rotation that finished while the
        // settings request was in flight is in here, so the key the page already shows survives the reload.
        let shown = model.data.meetingSettings.llmEndpoint
        let keptReach = model.data.meetingSettings.notesReach
        let endpoint = LLMEndpointValues.of(daemon)
        let loaded = pickedFolder.map {
            MeetingSettingsModel.folderPicked($0, defaults: host.defaults, daemonRetention: daemon?.retention,
                                              daemonLiveCaptions: liveCaptions, liveCaptionsDefault: daemon?.liveCaptionsDefault,
                                              llmEndpoint: endpoint, notesWriter: NotesWriterState.of(notes),
                                              fullName: NSFullUserName())
        } ?? MeetingSettingsModel.load(
            defaults: host.defaults, daemonRetention: daemon?.retention, daemonLiveCaptions: liveCaptions,
            liveCaptionsDefault: daemon?.liveCaptionsDefault, llmEndpoint: endpoint, notesWriter: NotesWriterState.of(notes),
            fullName: NSFullUserName())
        model.data.meetingSettings = stale ? MeetingSettingsModel.keepingPendingEdit(loaded, current: model.data.meetingSettings) : loaded
        model.data.command = CommandSettingsValues.load(defaults: host.defaults, daemon: daemon)
        if let flag = daemon?.commandModeEnabled { host.commandModeChanged(flag) }
        // A settings-only reload (a picked folder, a failed save) asks nothing, so it carries the last answer over.
        applyNotesStatus(notes, reach: keptReach)
        if shown.on, model.data.meetingSettings.llmEndpoint.on {
            model.data.meetingSettings.llmEndpoint.key = shown.key
            model.data.meetingSettings.llmEndpoint.keyUnavailable = shown.keyUnavailable
        }
        await loadLLMKey(after: keyRead)
    }

    /// The endpoint's key, from the owner-only route: asked only while the endpoint is on, with the owner token read
    /// now. A failure is shown as "not readable", never as a stale or empty key; an answer that a rotation has
    /// overtaken since the read began is dropped, so the page keeps the newer key.
    private func loadLLMKey(after token: LLMEndpointKeyQueue.ReadToken) async {
        let ep = model.data.meetingSettings.llmEndpoint
        guard ep.on, ep.verified else { return }
        let key = try? await host.client.llmEndpointKey(ownerToken: OwnerToken.read(home: DaemonHome.current()))
        guard !llmKeys.isStale(token), model.data.meetingSettings.llmEndpoint.on else { return }
        model.data.meetingSettings.llmEndpoint.key = key ?? ""
        model.data.meetingSettings.llmEndpoint.keyUnavailable = key == nil
    }

    /// Stamps and sets the microphone and Accessibility rows at once, and starts the notification read unless one is
    /// already running. The pass does not wait for it; the last answer stands until it lands. One read in flight:
    /// a stuck read blocks nothing, two reads cannot overlap, and a newer answer is never overwritten by an older one.
    private func readPermissions() {
        // Stamped before the first read. A toggle that lands after the last read is not seen by this read; the gap is
        // about one second after it, and the next poll or activation heals that.
        lastPermissionRead = ProcessInfo.processInfo.systemUptime
        applyPermissions()
        guard notificationRead == nil else { return }
        notificationRead = Task { @MainActor in
            let center = await UNUserNotificationCenter.current().notificationSettings()
            notificationAuth = (center.authorizationStatus == .authorized || center.authorizationStatus == .provisional)
                ? .authorized : (center.authorizationStatus == .notDetermined ? .notDetermined : .denied)
            notificationRead = nil
            applyPermissions()
        }
    }

    /// The rows from the two synchronous reads and the last known notification answer.
    private func applyPermissions() {
        let mic: PermissionAuth
        switch AVCaptureDevice.authorizationStatus(for: .audio) {
        case .authorized: mic = .authorized
        case .notDetermined: mic = .notDetermined
        default: mic = .denied
        }
        model.data.permissions = PermissionModel.items(microphone: mic, accessibility: AXIsProcessTrusted(),
                                                      screenRecording: CommandLookCapture.hasPermission, notifications: notificationAuth)
    }

    // MARK: search

    /// The search runs as DictationCore decides: the state is the core's, and this carries out its effects.
    private func searchEvent(_ event: MeetingSearchEvent) {
        var state = model.data.search
        let effects = MeetingSearch.reduce(&state, event)
        model.data.search = state
        for effect in effects {
            switch effect {
            case .cancelInFlight:
                cancelSearchWork()
            case .startTimer(let generation, let delay):
                searchTimer?.cancel()
                searchTimer = Task { @MainActor [weak self] in
                    try? await Task.sleep(nanoseconds: UInt64(delay * 1_000_000_000))
                    guard !Task.isCancelled else { return }
                    self?.searchEvent(.timerFired(generation: generation))
                }
            case .run(let generation, let query):
                searchRequest?.cancel()
                let client = host.client
                searchRequest = Task { @MainActor [weak self] in
                    let answer = await client.searchMeetings(query: query)
                    // A cancelled request is a stale one: its answer, whatever it is, is not read.
                    guard !Task.isCancelled else { return }
                    self?.searchEvent(.answered(generation: generation, answer))
                }
            }
        }
    }

    /// The timer and the request that run now stop; nothing of a search outlives a closed window.
    private func cancelSearchWork() {
        searchTimer?.cancel()
        searchRequest?.cancel()
        searchTimer = nil
        searchRequest = nil
    }

    // MARK: playback

    /// Stops the audio and forgets any click whose probe is still on its way.
    private func stopPlayback() {
        playRequests.invalidate()
        audio.stop()
    }

    private func selectMeeting(_ id: String) {
        // Opened again: a captions read that was given up is tried afresh.
        host.liveCaptions.retry(id)
        syncLive()
        if audio.activeMeeting != id { stopPlayback() }
        loadDetail(id)
    }

    /// A click on a transcript line. The gate is read here, from the live recording state, not from what the page
    /// drew: a recording that began a moment ago still refuses.
    private func playTurn(_ id: String, _ turn: TranscriptTurn) {
        guard let info = model.data.details[id]?.info else { return }
        let gate = PlaybackGate.decide(audioDeleted: info.audioDeleted, recordingRunning: host.meetings()?.recordingElapsed != nil,
                                       status: info.status)
        switch PlaybackPlan.start(turn: turn, gate: gate) {
        case .refused(.recording):
            stopPlayback()
            model.data.notice = L10nKey.playBlockedRecording.text
        case .refused(.unavailable):
            break
        case .play(let start):
            let request = playRequests.begin()
            Task { @MainActor in
                let probe = await host.client.probeMeetingAudio(id: id)
                guard playRequests.isCurrent(request, windowOpen: windowOpen) else { return }
                switch probe {
                case .available:
                    // The recording may have begun while the probe was on its way.
                    guard host.meetings()?.recordingElapsed == nil else {
                        model.data.notice = L10nKey.playBlockedRecording.text
                        return
                    }
                    speakSource.stopClip()
                    cleanSource.stopPlayback()
                    audio.play(url: host.client.meetingAudioURL(id: id), meetingID: id, from: start)
                case .removed:
                    // Retention took it: the line says so once (the header notice) and offers no play any more.
                    model.data.details[id]?.info.audioDeleted = true
                    if let i = model.data.meetings.firstIndex(where: { $0.id == id }) { model.data.meetings[i].audioDeleted = true }
                case .stillRecording:
                    model.data.notice = L10nKey.playBlockedRecording.text
                case .failed(let sentence):
                    model.data.notice = sentence
                }
            }
        }
    }

    // MARK: meetings

    /// One read per meeting at a time (`DetailReads`): a polling pass that finds one running asks for one more after it.
    private func loadDetail(_ id: String) {
        guard let token = detailReads.request(id) else { return }
        model.data.detailLoading.insert(id)
        model.data.detailError[id] = nil
        Task { @MainActor in
            let result = await service.detail(id: id)
            let outcome = detailReads.finish(id, token: token)
            guard outcome.apply else { return } // given up (the meeting was deleted): nothing of it lands
            var again = outcome.rerun
            switch result {
            case .success(let detail):
                model.data.details[id] = detail
                // The row may have moved while this read ran — the list's own reads land a newer state, and a
                // settled row then stops the polling that would read the stale landing again. One more read.
                if !again, let row = model.data.meetings.first(where: { $0.id == id }),
                   DetailRead.needed(row: row, shown: detail.info, failed: false) { again = true }
            case .failure(let failure): model.data.detailError[id] = failure.sentence
            }
            if again { loadDetail(id) } else { model.data.detailLoading.remove(id) }
        }
    }

    /// The chosen meeting is read when it was never read (a restored selection fires no `onChange`) or when the
    /// list says it moved on (processing finished, the notes arrived).
    private func refreshSelectedDetail() {
        guard let id = model.selectedMeeting, let row = model.data.meetings.first(where: { $0.id == id }) else { return }
        guard DetailRead.needed(row: row, shown: model.data.details[id]?.info, failed: model.data.detailError[id] != nil, loading: model.data.detailLoading.contains(id)) else { return }
        loadDetail(id)
    }

    private func delete(_ id: String) {
        Task { @MainActor in
            switch await service.delete(id: id) {
            case .done, .alreadyGone:
                detailReads.cancel(id)
                model.data.detailLoading.remove(id)
                model.data.details[id] = nil
                if model.selectedMeeting == id { model.selectedMeeting = nil }
                model.data.meetings.removeAll { $0.id == id }
                refresh()
            case .failed(let sentence):
                model.data.notice = sentence
            }
        }
    }

    private func rename(_ id: String, _ title: String) {
        Task { @MainActor in
            do {
                guard let meetings = host.meetings() else { throw MeetingFeatureError.switchedOff }
                try await meetings.rename(id: id, title: title)
                loadDetail(id)
                refresh()
            } catch {
                model.data.notice = MeetingErrorText.sentence(error, action: .rename)
            }
        }
    }

    private func saveSpeakers(_ id: String, _ edits: SpeakerEdits) {
        Task { @MainActor in
            do {
                guard let meetings = host.meetings() else { throw MeetingFeatureError.switchedOff }
                let state = try await meetings.saveSpeakers(id: id, edits: edits)
                if var detail = model.data.details[id] { detail.speakers = state; model.data.details[id] = detail }
                loadDetail(id)
                refresh()
            } catch {
                model.data.notice = L10nKey.speakersFailed.text(MeetingErrorText.sentence(error, action: .speakers))
            }
        }
    }

    private func retryVoices(_ id: String) {
        Task { @MainActor in
            do {
                guard let meetings = host.meetings() else { throw MeetingFeatureError.switchedOff }
                try await meetings.requestVoicesAgain(id: id)
                refresh()
            } catch {
                model.data.notice = L10nKey.speakersFailed.text(MeetingErrorText.sentence(error, action: .retryVoices))
            }
        }
    }

    private func retryNotes(_ id: String) {
        Task { @MainActor in
            do {
                guard let meetings = host.meetings() else { throw MeetingFeatureError.switchedOff }
                try await meetings.retryNotes(id: id)
                refresh()
            } catch {
                model.data.notice = MeetingErrorText.sentence(error, action: .retry)
            }
        }
    }

    /// The one clipboard write of the window, and only on the user's click: the notes' Markdown as the daemon wrote it.
    private func copyNotes(_ id: String) {
        guard let markdown = model.data.details[id]?.info.notesMD else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(markdown, forType: .string)
        model.data.notice = L10nKey.meetingCopied.text
    }

    private func openFolder(_ id: String) {
        let fm = FileManager.default
        let target = MeetingFolderTarget.resolve(exportPath: MeetingSettings.exportPath(id, host.defaults),
                                                 notesFolder: MeetingSettings.folder(host.defaults),
                                                 exists: { fm.fileExists(atPath: $0) })
        switch target {
        case .copy(let url): NSWorkspace.shared.activateFileViewerSelecting([url])
        case .notesFolder(let url): NSWorkspace.shared.open(url)
        case .nowhere: model.data.notice = L10nKey.meetingFolderNone.text
        }
    }

    private func downloadNotesWriter() {
        Task { @MainActor in
            do { try await host.client.installNotesModel() } catch {
                model.data.notice = MeetingErrorText.sentence(error, action: .settings)
            }
            // The writer now reads "downloading", which keeps the poll going until it is done.
            refresh()
        }
    }

    /// A fresh endpoint bearer, rotated through the owner-only route. Taps are serialized (`llmKeys`): the key shown is
    /// the answer of the last rotation, never a late answer to an earlier one.
    private func regenerateLLMKey() { llmKeys.regenerate() }

    private func llmKeyRotated(_ result: Result<String, Error>) {
        switch result {
        case .success(let key):
            model.data.meetingSettings.llmEndpoint.key = key
            model.data.meetingSettings.llmEndpoint.keyUnavailable = false
            model.data.notice = L10nKey.settingsLLMEndpointKeyNew.text
        case .failure(let error):
            model.data.notice = MeetingErrorText.sentence(error, action: .settings)
        }
    }

    // MARK: settings

    /// The command-mode switch: the daemon takes it first (turning it on is the owner's call); the page shows the stored
    /// value again when it did not.
    private func setCommandMode(_ on: Bool) {
        Task { @MainActor in
            let owner = { OwnerToken.read(home: DaemonHome.current()) }
            if let failure = await CommandSettings.setEnabled(on, client: host.client, ownerToken: owner) {
                model.data.notice = failure
                await reloadSettingsAsync()
                return
            }
            host.commandModeChanged(on)
        }
    }

    /// Saves one edit where it lives. A save that did not go through is said, and the page shows the stored value again.
    private func apply(_ change: MeetingSettingsModel.Change) {
        // Switching meetings off ends the audio at once, whatever the save then says.
        if case .enabled(false) = change { stopPlayback() }
        if case .liveCaptions(let on) = change {
            // Until the daemon has taken the value, the hints status says so instead of "ready" on a value it may refuse.
            model.captionsSaving = true
            liveSaves.submit(on)
            return
        }
        Task { @MainActor in
            let applier = MeetingSettingsApplier(defaults: host.defaults, client: host.client)
            if let failure = await applier.apply(change) {
                model.data.notice = failure
                await reloadSettingsAsync()
                return
            }
            switch change {
            case .enabled: host.meetingsEnabledChanged()
            case .callMode: host.meetings()?.settingsChanged()
            case .retention, .mode, .name, .llmEndpoint: break
            case .liveCaptions: break // saved through `liveSaves` above; unreachable here
            }
            if case .retention = change { model.data.meetingSettings.retentionVerified = true }
            if case .llmEndpoint(let on) = change { model.data.meetingSettings.llmEndpoint.on = on }
            // A name is typed letter by letter: only a change that alters other parts of the page reads it all again.
            if change.needsRefresh { refresh() }
        }
    }

    /// The last save of the switch ended: the page shows what the daemon took last; a refused one is said, and the page reads
    /// the stored value again.
    private func liveSaveFinished(_ outcome: LiveCaptionsSaveQueue.Outcome) {
        model.captionsSaving = false
        switch outcome {
        case .saved(let on):
            model.data.meetingSettings.liveCaptions = on
            model.data.meetingSettings.liveCaptionsVerified = true
        case .failed(let sentence):
            model.data.notice = sentence
            // The optimistic value is not a fact any more: unverified until the read below says what the daemon holds.
            model.data.meetingSettings.liveCaptionsVerified = false
            Task { @MainActor in await reloadSettingsAsync() }
        }
    }

    // MARK: first values

    /// What the window shows before the first read: nothing real yet, so nothing is made up.
    private static func blank(_ host: MainWindowHost) -> MainWindowData {
        MainWindowData(
            meetings: [], meetingsLoad: .loading, details: [:],
            meetingSettings: MeetingSettingsModel.load(defaults: host.defaults, daemonRetention: nil, notesWriter: .unavailable(.meetingErrDaemonDown),
                                                       fullName: NSFullUserName()),
            permissions: [],
            dictation: DictationValues(keyTitle: nil, mode: DictationSettings.mode(host.defaults),
                                       sound: DictationSettings.sound(host.defaults), pillShown: DictationSettings.showPill(host.defaults), recent: []),
            voices: VoicesValues(voices: [], russianVoice: nil, englishVoice: nil),
            about: AboutValues(version: AboutPanel.appVersion, engineRunning: false, startAtLogin: false),
            command: CommandSettingsValues(enabled: CommandSettings.enabledCopy(host.defaults), verified: false,
                                           startHook: CommandModeSettings.startHook(host.defaults),
                                           endHook: CommandModeSettings.endHook(host.defaults)),
            hintsOn: host.liveHints.isOn)
    }
}
