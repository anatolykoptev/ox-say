import DictationCore
import SwiftUI

/// Where a meeting opens when a search hit was clicked: the tab, and for a transcript hit the line.
public struct MeetingFocus: Equatable {
    public var meetingID: String
    public var destination: HitDestination
    /// Distinguishes two clicks on the same hit.
    public var serial: Int
}

/// The window's state: which section and which meeting are selected, and the data.
/// It holds no timer and no observer. The app calls `refresh` when the window opens and on
/// the events it already has (a meeting finished, a setting changed), so a closed window costs nothing.
@MainActor
public final class MainWindowModel: ObservableObject {
    @Published public var section: MainSection {
        // A sheet of a page that was left does not come back with it.
        didSet { if section != .settings { speechPickerOpen = false } }
    }
    /// The Advanced switch above Settings. The app saves a flip and moves the window off Models (`advancedChanged`).
    @Published public var advanced = false {
        // A hidden voice panel is a closed one: it does not come back by itself when Advanced is turned on again.
        didSet { data.speak.panelShown = VoicePanelModel.panelShown(data.speak.panelShown, advanced: advanced) }
    }
    public var advancedChanged: (Bool) -> Void = { _ in }
    @Published public var selectedMeeting: String? {
        // A hit that was clicked in one meeting does not follow the user to another, or back to this one later.
        didSet { if selectedMeeting != oldValue, !openingHit { focus = nil } }
    }
    private var openingHit = false
    @Published public var data: MainWindowData
    public var actions: MainWindowActions
    /// The search field's text.
    @Published public var queryText = ""
    /// The hit that was clicked last; the open meeting follows it.
    @Published public var focus: MeetingFocus?
    private var focusSerial = 0
    /// The transcript tab flags itself while it is on screen: the Find command's precedence reads it.
    public var transcriptOnScreen = false
    /// Bumped by the Find command: the transcript's bar opens and focuses on the change.
    @Published public var transcriptFindSerial = 0
    /// The Find command's other answer: the .list branch's `.searchable` binds it, so ⌘F wakes that field.
    @Published public var searchPresented = false
    /// The tab a chosen meeting opens on.
    public var initialMeetingTab: MeetingTab = .notes
    /// The text the transcript's find opens with; the screenshot harness sets it, the app leaves it nil.
    public var initialFind: String?
    /// Whether Settings shows the per-app list; it starts folded, because most people never open it.
    @Published public var appsExpanded = false
    /// The dictation language sheet, the line marked in it and its search text.
    @Published public var speechPickerOpen = false
    @Published public var speechPicker = SpeechPickerState()
    /// The Settings section a deep link points at (`MainRoute.settingsAnchor`); the page scrolls to it and clears it.
    @Published public var settingsAnchor: SettingsAnchor?
    /// A live-captions save is in flight (the app sets it): the hints status waits for the daemon's answer.
    @Published public var captionsSaving = false
    /// "Now", for the day headings; a test or the harness pins it.
    public var clock: () -> Date = { Date() }

    public init(data: MainWindowData, actions: MainWindowActions = MainWindowActions(),
                section: MainSection = MainWindowSpec.firstRunSection, selectedMeeting: String? = nil) {
        self.data = data
        self.actions = actions
        self.section = section
        self.selectedMeeting = selectedMeeting
    }

    /// A click on a search hit: the meeting opens at the hit (Notes for a notes or title hit, the Transcript at its line).
    func openHit(_ meetingID: String, _ hit: SearchHit) {
        focusSerial += 1
        openingHit = true
        selectedMeeting = meetingID
        openingHit = false
        focus = MeetingFocus(meetingID: meetingID, destination: hit.destination, serial: focusSerial)
    }

    /// Where the user left the divider between the meeting list and the meeting: kept here so it survives a switch to
    /// another section and back. Not published: nothing redraws when it changes.
    var meetingsListWidth: CGFloat = 290

    /// The meeting that is selected, with its texts when they were read.
    var selectedDetail: MeetingDetail? {
        guard let id = selectedMeeting else { return nil }
        if let d = data.details[id] { return d }
        return data.meetings.first { $0.id == id }.map { MeetingDetail(info: $0) }
    }

    /// Meetings off: the Meetings page offers to turn them on instead of an empty list.
    var meetingsEnabled: Bool { data.meetingSettings.enabled }

    /// What the Meetings page shows: one decision, in DictationCore.
    public var pageState: MeetingsPageState {
        MeetingsPageState.of(enabled: meetingsEnabled, load: data.meetingsLoad, hasMeetings: !data.meetings.isEmpty,
                             recording: data.recordingElapsed != nil)
    }

    /// The Settings values with every edit passed on to the app, which saves it where it lives. The page shows the
    /// edit at once; the app reloads the values (and says why) when a save did not go through.
    var meetingSettings: Binding<MeetingSettingsValues> {
        Binding(get: { self.data.meetingSettings }, set: { self.setMeetingSettings($0) })
    }

    func setMeetingSettings(_ new: MeetingSettingsValues) {
        let old = data.meetingSettings
        data.meetingSettings = new
        for change in MeetingSettingsModel.changes(from: old, to: new) { actions.changeMeetingSetting(change) }
    }

    /// What the Voices page shows: one decision, in DictationCore.
    var voicesState: VoicesPageState {
        VoicesPageState.of(load: data.voices.load, hasVoices: !data.voices.entries.isEmpty)
    }

    /// What the Расшифровка page shows: one decision, in DictationCore.
    var transcribeState: TranscribePageState {
        TranscribePageState.of(load: data.transcribe.load, hasItems: !data.transcribe.entries.isEmpty, working: data.transcribe.working)
    }

    /// What the Озвучка page shows: one decision, in DictationCore. The engine is the fast voice unless the studio voice
    /// is chosen and can run.
    var speakState: SpeakPageState {
        SpeakPageState.of(reach: data.speak.reach,
                          problem: SpeakInputCheck.problem(data.speak.text, engine: data.speak.engine, text: { $0.text }),
                          phase: data.speak.phase)
    }

    /// The studio voice's note under «Качество», nil when it can be chosen or nothing is known yet.
    var speakStudioNote: String? { SpeakControls.studioNote(data.speak.studio, text: { $0.text }) }

    var speakText: Binding<String> {
        Binding(get: { self.data.speak.text }, set: { self.data.speak.text = $0; self.actions.speakTextChanged($0) })
    }

    var speakQuality: Binding<SpeakEngine> {
        Binding(get: { self.data.speak.quality }, set: { self.data.speak.quality = $0; self.actions.speakQualityChanged($0) })
    }

    /// The panel button's state; the panel is open only while Advanced is on, so switching Advanced off closes it.
    var speakPanelShown: Binding<Bool> {
        Binding(get: { self.data.speak.panelShown }, set: { self.data.speak.panelShown = $0 })
    }

    var speakPanelOpen: Binding<Bool> {
        Binding(get: { VoicePanelModel.panelShown(self.data.speak.panelShown, advanced: self.advanced) }, set: { self.data.speak.panelShown = $0 })
    }

    /// The settings a new voicing reads; the level has its own action because it also acts on a finished project.
    var speakPanelSettings: Binding<VoicePanelSettings> {
        Binding(get: { self.data.speak.panel }, set: { self.data.speak.panel = $0; self.actions.speakPanelChanged($0) })
    }

    /// The level shown is the one the app holds: a choice that is refused (another project busy, this one not finished) never
    /// shows, because the source stores it only once the change is accepted.
    var speakLoudness: Binding<LoudnessTarget?> {
        Binding(get: { self.data.speak.panel.loudness }, set: { self.actions.speakLoudness($0) })
    }

    var speakVoice: Binding<String?> {
        Binding(get: { self.data.speak.voice }, set: { self.data.speak.voice = $0; self.actions.speakVoiceChanged($0) })
    }

    var sound: Binding<SoundWhileDictating> {
        Binding(get: { self.data.dictation.sound }, set: { self.data.dictation.sound = $0; self.actions.setSound($0) })
    }

    var showPill: Binding<Bool> {
        Binding(get: { self.data.dictation.pillShown }, set: { self.data.dictation.pillShown = $0; self.actions.setShowPill($0) })
    }

    var hotkeyMode: Binding<HotkeyMode> {
        Binding(get: { self.data.dictation.mode }, set: { self.data.dictation.mode = $0; self.actions.setHotkeyMode($0) })
    }

    func voice(_ slot: VoiceSlot) -> Binding<String?> {
        Binding(get: { slot == .russian ? self.data.voices.russianVoice : self.data.voices.englishVoice },
                set: {
                    if slot == .russian { self.data.voices.russianVoice = $0 } else { self.data.voices.englishVoice = $0 }
                    self.actions.pickVoice(slot, $0)
                })
    }

    func codePack(_ pack: CodePack) -> Binding<Bool> {
        Binding(get: { self.data.codePacks.contains(pack) },
                set: { self.data.codePacks = CodeVocabulary.toggled(self.data.codePacks, pack, on: $0); self.actions.setCodePack(pack, $0) })
    }

    var hideOverlaysFromShare: Binding<Bool> {
        Binding(get: { self.data.hideOverlaysFromShare },
                set: { self.data.hideOverlaysFromShare = $0; self.actions.setHideOverlaysFromShare($0) })
    }

    /// The cue card's draft: persisted on every keystroke through the action, capped at the
    /// card's limit — the section says so while the text sits at the cap.
    var cueCardText: Binding<String> {
        Binding(get: { self.data.cueCardText },
                set: { self.data.cueCardText = CueCardStore.cap($0); self.actions.setCueCardText(self.data.cueCardText) })
    }

    var hintsOn: Binding<Bool> {
        Binding(get: { self.data.hintsOn },
                set: { self.data.hintsOn = $0; self.actions.setHintsOn($0) })
    }

    var cueCardBackground: Binding<Double> {
        Binding(get: { self.data.cueCardBackground },
                set: { self.data.cueCardBackground = $0; self.actions.setCueCardBackground($0) })
    }

    var startAtLogin: Binding<Bool> {
        Binding(get: { self.data.about.startAtLogin }, set: { self.data.about.startAtLogin = $0; self.actions.setStartAtLogin($0) })
    }
}
