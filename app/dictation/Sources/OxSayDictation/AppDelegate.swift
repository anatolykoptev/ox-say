import AppKit
import AVFoundation
import Carbon
import DictationCore
import os
import ServiceManagement

/// The menu-bar app: an icon that shows the dictation state, a menu with the
/// settings, an overlay while dictating, and the wiring between the hotkey, the
/// recorder, the ox-say daemon and the paste output.
@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private var statusItem: NSStatusItem!
    private let statusLine = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    /// Repair for a stale Accessibility grant; sits at the top of the menu
    /// only while the permission does not work (recomputed each open).
    private let allowPastingItem = NSMenuItem(title: L10nKey.menuAllowPasting.text,
                                              action: #selector(allowPasting), keyEquivalent: "")
    /// Repair for a version split the kickstart could not fix: the same
    /// conditional top slot, offered only while the daemon stays off the
    /// on-disk bundle's version.
    private let repairItem = NSMenuItem(title: L10nKey.updateRepairItem.text,
                                        action: #selector(repairOxSay), keyEquivalent: "")
    /// The always-present top row that opens the main window.
    private let openItem = NSMenuItem(title: L10nKey.menuOpenOxSay.text,
                                    action: #selector(openMainWindow), keyEquivalent: "")
    /// The top row that installs the release the background check found; its
    /// title carries the version and it is in the menu only while `updateOffer`
    /// is set.
    private let updateItem = NSMenuItem(title: "", action: #selector(installOfferedUpdate), keyEquivalent: "")
    /// The release tag the background check found newer than this build; nil
    /// when none (also after a later check finds the build current).
    private var updateOffer: String?
    /// True while a background check is in flight, so a tick and a wake do not
    /// stack two.
    private var autoUpdateRunning = false
    /// True once a background check in this process got an answer from GitHub;
    /// until then every slot is due (see `AutoUpdateSchedule.shouldCheck`).
    private var autoUpdateAnswered = false
    /// When the last background check started, answered or not; a wake within
    /// `AutoUpdateSchedule.wakeDebounce` of it does not start another.
    private var lastAutoUpdateAttempt: Date?
    private var autoUpdateTimers: [Timer] = []
    /// The symbol the status icon shows now; the update badge is drawn on it.
    private var statusSymbol = "mic"
    /// Whether the Allow-pasting row is due, as of the last menu open; a
    /// handshake pass ending on an open menu re-syncs against it.
    private var wantAllowPasting = false
    /// What actually failed behind a sentence shown to the user: the pill speaks the user's language, this keeps the cause.
    private let errorLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "errors")
    private let toggleItem = NSMenuItem(title: L10nKey.menuToggleMode.text, action: #selector(toggleMode), keyEquivalent: "")
    private let loginItem = NSMenuItem(title: L10nKey.menuStartAtLogin.text, action: #selector(toggleLogin), keyEquivalent: "")
    /// "Sound While Dictating": a submenu of three exclusive rows — pause the
    /// music players, lower the whole output, or leave everything alone.
    private let soundSubmenu = NSMenu()
    private lazy var soundItem: NSMenuItem = {
        for item in soundModeItems { soundSubmenu.addItem(item) }
        return submenuItem(L10nKey.menuSoundWhileDictating.text, soundSubmenu)
    }()
    private lazy var soundModeItems: [NSMenuItem] = SoundWhileDictating.allCases.map { mode in
        let item = NSMenuItem(title: mode.titleKey.text,
                              action: #selector(pickSoundMode(_:)), keyEquivalent: "")
        item.representedObject = mode.rawValue
        return item
    }
    /// Runs the picked mode — pause Music and Spotify, or duck the output —
    /// while a dictation records and undoes it after; driven by the
    /// controller's state changes (`controller.onState`).
    /// Whether the user is on a call (a meeting recording, or a call the
    /// watcher sees); the meeting controller writes it, the sound runner reads it.
    private let callActivity = CallActivity()
    private lazy var soundWhileDictating = SoundWhileDictatingSystem.makeRunner(callActive: { [callActivity] in callActivity.isActive }) { [weak self] in
        DispatchQueue.main.async { self?.notice(L10nKey.noticeMediaDenied.text) }
    }
    private var hotKey: HotKey?
    private var escapeKey: HotKey?
    private var controller: DictationController!
    private let recorder = MicRecorder()
    /// The one memory of a clipboard that was too slow to read: the paste and the speak-selection copy share it.
    private let slowClipboard = SlowClipboardMemory()
    private lazy var output = PasteOutput(slowClipboard: slowClipboard)
    /// Plain-text clipboard writes for a click in Recent Dictations.
    private let clipboard = SystemPasteboard(promised: false)
    private let recentSubmenu = NSMenu()
    private lazy var recentItem = submenuItem(L10nKey.menuRecentDictations.text, recentSubmenu)
    private let pasteLastItem = NSMenuItem(title: L10nKey.menuPasteLastDictation.text,
                                           action: nil, keyEquivalent: "")
    private let overlay = Overlay()
    private let speakService = SpeakServiceProvider()
    private let player = AudioPlayer()
    private var speechClient: SpeechClient!
    private var studioClient: StudioClient!
    private var studio: StudioController!
    /// Meeting notes: nil until the feature flag (MeetingSettings.enabledKey) is on.
    private var meetings: MeetingFeature?
    /// The menu's "Meetings" row; present only while meetings are on (the main window can switch them).
    private var meetingsMenuItem: NSMenuItem?
    /// The one main window; created on first "Open OxSay…", kept across closes.
    private lazy var mainWindow = MainWindowController(appDelegate: self)
    /// Runs once when the playback that was started with a completion ends on its own.
    private var playbackDone: (() -> Void)?
    /// The daemon's last /status answer, fetched on every menu open; nil when it
    /// could not be reached.
    private var serviceStatus: DaemonStatus?
    /// Version-handshake episode state (DictationCore): the disk version being
    /// chased, the kickstarts spent on it, and the version Repair would
    /// reinstall. A /status answer matching the disk version ends the episode.
    private var handshake = VersionHandshake.Episode()
    /// True while a handshake pass runs, so a /status refresh arriving during
    /// a kickstart's backoff does not stack a second pass.
    private var handshakeRunning = false
    /// True when the last pass held an action back for work in flight: the
    /// moment that work ends, a fresh /status is read and the pass runs again.
    private var handshakeDeferred = false
    /// One slot per non-dictation pill: `beginPill` captures the overlay's
    /// owner count right after the task's show, `endPill` is the only way the
    /// task takes it down — while that count still stands and no dictation
    /// runs; with one running, the dictation's look is put back (PillSlot).
    /// The handshake's slot is its "Finishing the update…" text.
    private var handshakePill = PillSlot()
    private var speakPill = PillSlot()
    /// Studio tasks can run at once (a voice design while a document is read): one slot per task.
    private var studioPills = TaskPills()
    private var updateCheckPill = PillSlot()
    private var installPill = PillSlot()
    /// The one tccutil reset that may run at a time.
    private let repairRun = AccessibilityRepairRun()
    /// The "Installing…" line while an install runs, so the pill can come back
    /// when a dictation that held it ends; nil outside an install.
    private var installPillText: String?
    private var wakeObserver: NSObjectProtocol?
    /// The small version line at the bottom of the menu.
    private let footerItem = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let updater = UpdateChecker()
    private let autoUpdateDefaults = UserDefaults.standard
    /// True from the menu click until the result alert is up, so a second click
    /// does not stack a second check.
    private var updateCheckRunning = false
    /// True from the moment Update is chosen until installUpdate ends, however
    /// it ends; Check for Updates is refused meanwhile (a second get.sh would
    /// race the first on the same install).
    private var updateInstalling = false
    private let voiceSubmenu = NSMenu()
    /// One submenu for both hotkeys; its rows are rebuilt from the latest plans.
    private let shortcutsSubmenu = NSMenu()
    private var dictationKeyRows: [ShortcutMenu.Item] = []
    private var speakKeyRows: [ShortcutMenu.Item] = []
    private let speakVoiceRUKey = DictationSettings.speakVoiceRUKey
    private let speakVoiceENKey = DictationSettings.speakVoiceENKey
    /// The single choice from before the per-language menus; migrated into
    /// both on first launch of a build that has them.
    private let legacySpeakVoiceKey = "speakVoice"
    /// Voices fetched from the daemon; nil until the first answer arrives.
    private var knownVoices: [String]?
    private var voicesLoading = false
    /// Bumped per speak request, so a late answer cannot stop the playback of a
    /// newer one.
    private var speakGeneration = 0
    /// True from a speak request until its audio is in hand (or it failed);
    /// the newest request owns it. A daemon restart or a relaunch in between
    /// would lose the synthesis.
    private var speakInFlight = false
    /// The first ever launch, until Озвучка takes it for its sample text.
    private var firstRunPending = false
    /// The speak-selection hotkey and its menu state; mirrors the dictation
    /// key machinery with its own offered combinations.
    private var speakHotKey: HotKey?
    /// The cue card («Шпаргалка»): panel, store and toggle live in DictationCore; the
    /// app side holds the menu row, the global key and the empty card's way into the window.
    private lazy var cueCard = CueCard(captions: liveCaptions, recordingID: { [unowned self] in self.meetings?.recordingID },
                                       hints: liveHints, probe: { panel in
        let state = PlateProbe.state(panel)
        return (state.onscreen, state.alpha, PlateProbe.expectsOnscreen(panel))
    })
    /// The live hints: one preference and one session with the daemon, shared by the card (and later the notch panel) and
    /// the Settings switch. On until the user turns it off (owner 12-10); the call's text goes to the notes model on this Mac only.
    private lazy var liveHints = LiveHints(
        defaults: .standard, source: liveCaptions,
        put: { [unowned self] id, notes, language, demand in
            try await self.studioClient.putHints(id: id, notes: notes, language: language, demand: demand)
        },
        delete: { [unowned self] id in try await self.studioClient.deleteHints(id: id) },
        notes: { CueCardStore.text(.standard) },
        // The hints and their labels are written in the language of the interface ("ru" or "en").
        language: { L10nBundle.bundle.preferredLocalizations.first ?? "en" },
        recordingID: { [unowned self] in self.meetings?.recordingID })
    /// The one reader of live captions: the main window and the cue card both state what they want of it.
    private lazy var liveCaptions = LiveCaptionsSource(read: { [unowned self] id, after, hintsAfter in
        try await self.studioClient.liveCaptions(id: id, after: after, hintsAfter: hintsAfter)
    })
    private var cueCardKey: HotKey?
    /// Command mode, alive only while the daemon's flag is on: the controller (it registers ⌃⇧Space and lets it go with
    /// it) and the pill panel are made when it turns on and released when it turns off.
    private var commandMode: CommandModeController?
    /// Reads command-mode lines aloud; lives with command mode.
    private var commandSpeaker: CommandSpeaker?
    private var commandSession: CommandSession?
    private var commandPill: CommandPillPresenter?
    /// The status menu's «Шпаргалка» row: shows and hides the card.
    private let cueCardItem = NSMenuItem(title: L10nKey.menuCueCard.text,
                                        action: #selector(toggleCueCard), keyEquivalent: "")
    private lazy var capture = SelectionCapture(slowClipboard: slowClipboard)
    private let speakShortcutKey = "speakShortcut"
    private let speakKeyInUseKey = "speakKeyInUse"
    private var speakActive: SpeakShortcut?
    private var speakRegisterFailFor: SpeakShortcut?
    /// The "how to speak" hint line; its title follows the registered key.
    private let speakHint = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let modeKey = "hotkeyMode"
    private let shortcutKey = "shortcut"
    /// The last problem worth telling the user; the menu shows it until the
    /// next dictation starts.
    private var lastNotice: String?
    private var client: TranscriptionClient!
    /// Counts the seconds of a transcription on the pill, and after a while says
    /// why it takes long (CPU while the voice engine is loaded, or the GPU's
    /// first run after an update), so a slow run does not look like a hang.
    private var workingTimer: Timer?
    private var workingStarted = Date()
    private var slowReason: String?
    /// Bumped per transcription, so a late /status answer for one cannot label the next.
    private var workingGeneration = 0
    /// Why the recording ended on its own (length cap, microphone change); said
    /// once the text has been delivered.
    private var endedReason: String?
    /// A notice that landed mid-dictation, shown once the dictation is idle.
    private var noticeGate = NoticeGate()
    private var termSource: DispatchSourceSignal?
    /// The key that is registered right now; what the menu tells the user to press.
    private var active: Shortcut?
    /// The key the last successful registration used, kept across launches.
    private let keyInUseKey = "dictationKeyInUse"
    /// The key last reported as held by another app, so an open menu does not
    /// repeat the notice and the beep while the conflict lasts.
    private var registrationGates = RegistrationGates()

    /// What the system shortcuts right now mean for the offered keys: which
    /// one dictation should listen to and what each menu item shows.
    private func shortcutPlan() -> ShortcutMenu.Plan {
        let defaults = UserDefaults.standard
        return ShortcutMenu.plan(
            stored: defaults.string(forKey: shortcutKey).flatMap(Shortcut.init(rawValue:)).map(choice),
            active: active.map(choice),
            lastSession: defaults.string(forKey: keyInUseKey).flatMap(Shortcut.init(rawValue:)).map(choice),
            choices: Shortcut.allCases.map(choice),
            system: Shortcut.systemShortcuts())
    }

    private func choice(_ shortcut: Shortcut) -> ShortcutMenu.Choice {
        ShortcutMenu.Choice(title: shortcut.title, keyCode: Int(shortcut.keyCode), modifiers: Int(shortcut.modifiers),
                            id: shortcut.rawValue)
    }

    /// The same plan question for the speak-selection key: which offered
    /// combination should be registered and what the menu rows show.
    private func speakShortcutPlan() -> ShortcutMenu.Plan {
        let defaults = UserDefaults.standard
        return ShortcutMenu.plan(
            stored: defaults.string(forKey: speakShortcutKey).flatMap(SpeakShortcut.init(rawValue:)).map(speakChoice),
            active: speakActive.map(speakChoice),
            lastSession: defaults.string(forKey: speakKeyInUseKey).flatMap(SpeakShortcut.init(rawValue:)).map(speakChoice),
            choices: SpeakShortcut.allCases.map(speakChoice),
            system: Shortcut.systemShortcuts())
    }

    private func speakChoice(_ shortcut: SpeakShortcut) -> ShortcutMenu.Choice {
        ShortcutMenu.Choice(title: shortcut.title, keyCode: Int(shortcut.keyCode), modifiers: Int(shortcut.modifiers))
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        // First: the migration below writes a marker that reads as "an earlier copy ran".
        let openWindowOnFirstLaunch = FirstLaunch.claim(UserDefaults.standard, atLogin: launchedAtLogin())
        firstRunPending = openWindowOnFirstLaunch
        // Once, before anything reads the per-app picks (#342.2).
        CallPolicy.migrateStaleAutoPicks(UserDefaults.standard)
        // A crash between a take's write and its cleanup left a private clip on disk: sweep leftovers of «Записать
        // свой голос» (named folders only, never a symlink).
        VoiceTakeCleanup.sweep(in: FileManager.default.temporaryDirectory)
        let baseURL = DaemonAddress.url(agentPlist: try? Data(contentsOf: DaemonAddress.agentPlist))
        let client = TranscriptionClient(baseURL: baseURL)
        self.client = client
        speechClient = SpeechClient(baseURL: baseURL)
        studioClient = StudioClient(baseURL: baseURL)
        studio = StudioController(host: studioHost())
        // A click on a "Voiceover ready" notification opens the window on that project (also with meetings switched off).
        MeetingNotifier.shared.install()
        MeetingNotifier.shared.openRoute = { [unowned self] route in self.mainWindow.show(route) }
        setUpMeetings()
        speakService.onSpeak = { [weak self] text in self?.speak(text) }
        NSApp.servicesProvider = speakService
        overlay.onPlaybackToggle = { [weak self] in self?.player.toggle() }
        overlay.onPlaybackStop = { [weak self] in self?.stopSpeechPlayback() }
        overlay.playbackPosition = { [weak self] in
            guard let self else { return (0, 0, false) }
            return (self.player.currentTime, self.player.duration, self.player.isPaused)
        }
        player.onFinish = { [weak self] in
            self?.overlay.finishPlaying()
            let done = self?.playbackDone
            self?.playbackDone = nil
            done?()
            self?.handshakeWorkEnded()
        }
        let streamer = StreamingTranscriber(baseURL: baseURL)
        let mode = HotkeyMode(rawValue: UserDefaults.standard.string(forKey: modeKey) ?? "") ?? .hold
        controller = DictationController(recorder: recorder, output: output, mode: mode, transcriber: streamer)
        // A notice that replaced the "Installing…" pill gives it back when its
        // few seconds are up, while the install still runs.
        overlay.onMessageExpired = { [weak self] in
            guard let self, InstallPill.restoreAfterNotice(installing: updateInstalling, dictation: controller.state) else { return false }
            showInstallPill()
            return installPillText != nil
        }
        // While a dictation runs the pill belongs to it: the overlay asks the
        // controller's state before letting any hide take it down.
        overlay.dictationState = { [weak self] in self?.controller?.state ?? .idle }
        // «Показывать пилюлю при диктовке», read at every show so the Settings
        // switch needs no restart; off gates the listening/working looks only.
        overlay.showsDictationPill = { DictationSettings.showPill(.standard) }
        streamer.onText = { [weak self] text in
            guard let self, PillOwnership.acceptsLiveText(dictation: self.controller.state) else { return }
            self.overlay.setLiveText(text)
            self.commandMode?.holdPartial(text)
        }
        // Every way a recording ends (release, tap, esc, error, length cap)
        // changes this state, so one forward covers the media resume.
        controller.onState = { [weak self] state in self?.soundWhileDictating.dictationStateChanged(state); self?.show(state) }
        // A process killed mid-duck left the output quiet: give it back now.
        soundWhileDictating.recoverInterruptedDuck()
        // An update installing restarts the daemon: a dictation started now would lose its text (#211).
        // A voice take records the microphone: a dictation started over it is refused too (#442).
        controller.startAllowed = { [weak self] in self?.dictationStartRefusal == nil }
        controller.onStartRefused = { [weak self] in
            if let refusal = self?.dictationStartRefusal { self?.notice(refusal.message()) }
        }
        controller.onError = { [weak self] message in self?.notice(message, kind: .outcome) }
        controller.onErrorDetail = { [weak self] error in
            self?.errorLog.error("dictation failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
        }
        // One line per dictation, no text: read with
        // `log show --predicate 'subsystem == "io.github.anatolykoptev.ox-say.dictation"'`.
        // Notice level, so the unified log persists it.
        let timingLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "timing")
        // The id ties it to the `paste settled` line of the same delivery.
        controller.onTiming = { [output] timing in
            timingLog.notice("\(timing.line(deliveryID: output.deliverySerial), privacy: .public)")
        }
        // A settled paste nobody read is what a paste that went nowhere looks
        // like — the dictation claimed `delivered` and reached no app.
        output.onPasteSettled = { id, read in
            timingLog.notice("\(PasteSettledLog.text(id: id, read: read), privacy: .public)")
        }
        output.onTypedOverSlowClipboard = { chars, seconds in
            let ms = Int(seconds * 1000)
            timingLog.notice("clipboard read took too long: posted the text as keystrokes, clipboard untouched chars=\(chars, privacy: .public) post_ms=\(ms, privacy: .public)")
        }
        output.onTypedOverRemoteClipboard = { chars, seconds in
            let ms = Int(seconds * 1000)
            timingLog.notice("clipboard held a Universal Clipboard copy: posted the text as keystrokes, clipboard untouched chars=\(chars, privacy: .public) post_ms=\(ms, privacy: .public)")
        }
        // One line per speak press, no text: which path served the selection
        // (ax, copy, remote, none) and the AX read's error code and source.
        capture.onSelection = { report in timingLog.notice("\(report.line, privacy: .public)") }
        // Not into the restore ramp of the dictation that just ended.
        controller.onBusy = { [weak self] in self?.soundWhileDictating.afterSettled { NSSound.beep() } }
        // A transcription that fails while its recording is still held can be
        // the daemon restarting — an install reloads its agent, a crash is
        // relaunched: poll /status on the same client and upload the held audio
        // once it answers. The pill keeps the Transcribing look meanwhile; the
        // slow-transcription reason already names the wait.
        controller.daemonRetry = DaemonRetry(probe: { [client] in await client.reachable() })
        controller.onRetry = { event in timingLog.notice("\(event.line, privacy: .public)") }
        output.onNotice = { [weak self] message in self?.notice(message, kind: .outcome) }
        output.onLateNotice = { [weak self] message in self?.notice(.lateClipboard(message)) }
        output.onPasteUnread = { [weak self] in self?.notice(.unreadPaste(L10nKey.noticePasteUnread.text)) }
        recorder.onLevels = { [overlay] levels in overlay.setLevels(levels) }
        recorder.onEnded = { [weak self] reason in
            // Transcribe what was recorded; say why it ended once it is delivered.
            guard let self, self.controller.state == .recording else { return }
            self.endedReason = reason
            self.controller.finishRecording()
        }
        // The pasted text is a promise this process keeps; give the clipboard
        // back before quitting, also on a plain `kill`.
        signal(SIGTERM, SIG_IGN)
        let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        term.setEventHandler { NSApp.terminate(nil) }
        term.resume()
        termSource = term

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        buildMenu()
        cueCard.onOpenEditor = { [weak self] in self?.mainWindow.show(MainRoute(section: .settings)) }
        cueCard.onOpenSettings = { [weak self] in self?.mainWindow.show(MainRoute(section: .settings)) }
        registerShortcut(shortcutPlan())
        registerSpeakShortcut(speakShortcutPlan())
        registerCueCardKey()
        // The app's copy of the flag brings the key up at once; the daemon's answer (one read, only when the copy is on) wins.
        if CommandSettings.enabledCopy(.standard) {
            applyCommandMode(true)
            Task { @MainActor in
                if let flag = try? await studioClient.meetingDaemonSettings().commandModeEnabled, !flag { applyCommandMode(false) }
            }
        }
        show(.idle)
        refreshServiceStatus()
        // A wake is the other moment the app and the daemon can split, e.g.
        // the daemon restarted while the Mac slept. It reuses the menu-open
        // /status refresh, which also runs the handshake.
        wakeObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didWakeNotification, object: nil, queue: .main
        ) { [weak self] _ in
            // The notification arrives on the main queue, but the closure is not known to be main-actor isolated.
            Task { @MainActor in
                self?.refreshServiceStatus()
                guard let self, AutoUpdateSchedule.wakeCheckAllowed(now: Date(), lastAttempt: self.lastAutoUpdateAttempt) else { return }
                self.backgroundUpdateCheck()
            }
        }
        startAutoUpdateChecks()
        studio.render()
        // A fresh install shows an icon and permission prompts; the window says what to do next. Never at login or after an update.
        if openWindowOnFirstLaunch { mainWindow.open() }

        // Ask for both permissions up front, so the first dictation does not stall
        // on a prompt. The Accessibility prompt shows once; the microphone prompt
        // too, then both live in System Settings → Privacy & Security.
        let prompt = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
        _ = AXIsProcessTrustedWithOptions(prompt)
        AVCaptureDevice.requestAccess(for: .audio) { _ in }
        // One voice pref from before per-language picks applies to both.
        let defaults = UserDefaults.standard
        if let legacy = defaults.string(forKey: legacySpeakVoiceKey) {
            defaults.removeObject(forKey: legacySpeakVoiceKey)
            if defaults.string(forKey: speakVoiceRUKey) == nil { defaults.set(legacy, forKey: speakVoiceRUKey) }
            if defaults.string(forKey: speakVoiceENKey) == nil { defaults.set(legacy, forKey: speakVoiceENKey) }
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        // A recording in progress is closed and handed to the daemon, not lost.
        meetings?.stopForQuit()
        // Quitting mid-dictation must not leave the music paused or the output
        // ducked — bounded, so a hung player cannot hold the quit open.
        soundWhileDictating.dictationStateChanged(.idle)
        soundWhileDictating.drain(timeout: 3)
        output.settle()
        // The end hook of command mode's exclusive model window must not wait for a timer that dies with the app.
        endCommandWindow(timeout: 3)
    }

    /// Runs the end hook now if the window is open, waiting at most `timeout` seconds.
    private func endCommandWindow(timeout: TimeInterval) {
        guard let session = commandSession else { return }
        let done = DispatchSemaphore(value: 0)
        Task.detached { await session.endWindow(); done.signal() }
        _ = done.wait(timeout: .now() + timeout)
    }

    /// Registers the dictation key. `ShortcutRegistration.run` decides the
    /// order of keys, what to say and when to stay quiet; this supplies the
    /// real registration and shows the result.
    private func registerShortcut(_ plan: ShortcutMenu.Plan) {
        let previous = active.flatMap { Shortcut.allCases.firstIndex(of: $0) }
        hotKey = nil
        active = nil
        let outcome = ShortcutRegistration.run(
            plan: plan, choices: Shortcut.allCases.map(choice), previous: previous,
            attempt: { [weak self] (index: Int) -> HotKey? in
                let key = Shortcut.allCases[index]
                guard let candidate = HotKey(keyCode: key.keyCode, modifiers: key.modifiers) else { return nil }
                candidate.onDown = { self?.controller.keyDown() }
                candidate.onUp = { self?.controller.keyUp() }
                return candidate
            },
            gates: &registrationGates, store: UserDefaults.standard)
        hotKey = outcome.hotKey
        active = outcome.registered.map { Shortcut.allCases[$0] }
        if let inUse = outcome.keyInUse { UserDefaults.standard.set(inUse, forKey: keyInUseKey) }
        applyShortcutItems(outcome.items)
        if outcome.clearsStatusLine { lastNotice = nil }
        if !outcome.notices.isEmpty { notice(ShortcutMenu.sentence(outcome.notices)) }
    }

    /// Registers the speak-selection key from the plan. The keypress fires
    /// once per press — there is no hold state to protect, so the plan is
    /// applied at any time, unlike the dictation key.
    private func registerSpeakShortcut(_ plan: ShortcutMenu.Plan) {
        speakHotKey = nil
        speakActive = nil
        applySpeakShortcutItems(plan.items)
        guard let index = plan.key else {
            notice(L10nKey.noticeSpeakAllMacOS.text)
            return
        }
        let key = SpeakShortcut.allCases[index]
        speakHotKey = HotKey(keyCode: key.keyCode, modifiers: key.modifiers)
        speakHotKey?.onDown = { [weak self] in self?.speakSelection() }
        guard speakHotKey != nil else {
            if speakRegisterFailFor != key {
                speakRegisterFailFor = key
                notice(L10nKey.noticeSpeakTaken.text(key.title))
            }
            return
        }
        speakRegisterFailFor = nil
        speakActive = key
        let defaults = UserDefaults.standard
        defaults.set(key.rawValue, forKey: speakKeyInUseKey)
        if let from = plan.movedFrom {
            let taken = SpeakShortcut.allCases[from]
            notice(L10nKey.noticeSpeakMoved.text(taken.title, key.title))
        }
    }

    /// The status-menu row and the ⌃⌥K press land on the same toggle. «Показать шпаргалку» in Settings
    /// calls the same controller's `show()` via `host.showCueCard`: a Show button never hides the card.
    @objc private func toggleCueCard() {
        cueCard.toggle()
    }

    /// The cue-card key is one fixed combination (⌃⌥K), not part of either offered-key
    /// plan. Like those keys it is not taken while a macOS shortcut uses it (a Carbon hotkey
    /// registers on top of one, so only `ShortcutConflict` can tell); a refused registration
    /// means another app holds it exclusively. Either way it is said once, and the menu row
    /// and Settings keep working.
    private func registerCueCardKey() {
        let taken = ShortcutConflict.taken(keyCode: Int(CueCardShortcut.keyCode), modifiers: Int(CueCardShortcut.modifiers),
                                           by: Shortcut.systemShortcuts())
        cueCardKey = taken ? nil : HotKey(keyCode: CueCardShortcut.keyCode, modifiers: CueCardShortcut.modifiers)
        cueCardKey?.onDown = { [weak self] in self?.toggleCueCard() }
        if cueCardKey == nil { notice(L10nKey.cueCardKeyUnavailable.text) }
    }

    /// The command key is one fixed combination, like the cue card's: a macOS shortcut on it or another app's
    /// exclusive registration leaves it off, said once; command mode still works from nothing but the window.
    /// Held down it is a spoken command (see `CommandModeController.keyPressed`), so the release matters too.
    private func registerCommandKey(_ press: @escaping () -> Void) -> AnyObject? {
        let taken = ShortcutConflict.taken(keyCode: Int(CommandShortcut.keyCode), modifiers: Int(CommandShortcut.carbonModifiers),
                                           by: Shortcut.systemShortcuts())
        let key = taken ? nil : HotKey(keyCode: CommandShortcut.keyCode, modifiers: CommandShortcut.carbonModifiers)
        key?.onDown = press
        key?.onUp = { [weak self] in self?.commandMode?.keyReleased() }
        if key == nil { notice(L10nKey.noticeCommandKeyUnavailable.text) }
        return key
    }

    /// The command session with its real pieces (accessibility actions, marked key poster, app launcher, event monitor
    /// tied to the run).
    private func makeCommandBackend() -> CommandSessionBackend? {
        let session = CommandBackendFactory.make()
        commandSession = session
        return session
    }

    /// The daemon's command-mode flag, as read or saved: the session, its key and the pill follow it, and the app keeps
    /// a copy so the key works at the next launch before the daemon answers.
    private func applyCommandMode(_ on: Bool) {
        CommandSettings.setEnabledCopy(on, .standard)
        if on, commandMode == nil {
            guard let backend = makeCommandBackend() else { return }
            let speaker = makeCommandSpeaker()
            commandSpeaker = speaker
            let speech = CommandSpeechRouter(speaker: speaker, enabled: { CommandModeSettings.speakAnswers(.standard) },
                                             secure: { CommandWorld().speechIsSecure })
            let controller = CommandModeController(driver: CommandSessionDriver(backend: backend, speech: speech),
                                                   registerKey: { [unowned self] press in self.registerCommandKey(press) },
                                                   voice: self.controller)
            commandPill = CommandPillPresenter(controller: controller)
            commandMode = controller
        } else if !on, let controller = commandMode {
            endCommandWindow(timeout: 3)
            commandSession = nil
            controller.close()
            commandSpeaker?.stop()
            commandSpeaker = nil
            commandPill?.close()
            commandPill = nil
            commandMode = nil
        }
    }

    /// The speak feature's client and player, with its voice pick and its update refusal.
    private func makeCommandSpeaker() -> CommandSpeaker {
        CommandSpeaker(
            client: speechClient,
            player: player,
            voice: { [unowned self] text in
                let defaults = UserDefaults.standard
                return VoicePick.voice(for: text, russian: defaults.string(forKey: self.speakVoiceRUKey),
                                       english: defaults.string(forKey: self.speakVoiceENKey))
            },
            allowed: { [unowned self] in
                CommandSpeechGate.mayPlay(recordingRunning: self.meetings?.recordingElapsed != nil, updating: self.updateInstalling)
            },
            beforePlay: { [unowned self] in
                // As a new speak request does: a voiceover's finish hook is not this clip's.
                self.playbackDone = nil
                self.mainWindow.source?.stopSpeakClip()
            })
    }

    private func applySpeakShortcutItems(_ rows: [ShortcutMenu.Item]) {
        speakKeyRows = rows
        rebuildShortcutsMenu()
    }

    /// The menu rows follow the live system shortcuts: a key macOS freed is
    /// clickable again, a key it took greys out — whether or not the
    /// registered key changes.
    private func applyShortcutItems(_ rows: [ShortcutMenu.Item]) {
        dictationKeyRows = rows
        rebuildShortcutsMenu()
    }

    private func rebuildShortcutsMenu() {
        let rows = MenuSections.shortcutRows(dictation: dictationKeyRows, speak: speakKeyRows)
        MenuRenderer.fill(shortcutsSubmenu, rows: rows, target: self) { action in
            switch action {
            case .pickDictationKey(let index): return (#selector(pickShortcut(_:)), Shortcut.allCases[index].rawValue)
            case .pickSpeakKey(let index): return (#selector(pickSpeakShortcut(_:)), SpeakShortcut.allCases[index].rawValue)
            default: return (#selector(pickVoice(_:)), [String: String]())
            }
        }
    }

    /// System Settings may have freed or taken a key since: the items always
    /// follow it, and the registered key moves only when the plan says so.
    func menuWillOpen(_ menu: NSMenu) {
        rebuildVoiceMenus()
        rebuildRecentMenu()
        refreshVoices()
        refreshServiceStatus()
        studio.render()
        meetings?.menuWillOpen()
        let plan = shortcutPlan()
        let open = ShortcutMenu.onOpen(plan, registered: active.flatMap { Shortcut.allCases.firstIndex(of: $0) },
                                       idle: controller.state == .idle)
        if open.register {
            registerShortcut(plan)
            show(.idle)
        } else {
            applyShortcutItems(open.items)
        }
        let speakPlan = speakShortcutPlan()
        let speakOpen = ShortcutMenu.onOpen(speakPlan, registered: speakActive.flatMap { SpeakShortcut.allCases.firstIndex(of: $0) },
                                            idle: true)
        if speakOpen.register {
            registerSpeakShortcut(speakPlan)
        } else {
            applySpeakShortcutItems(speakOpen.items)
        }
        speakHint.title = speakActive.map { L10nKey.menuSpeakHintKey.text($0.title) }
            ?? L10nKey.menuSpeakHintNone.text
        cueCardItem.state = cueCard.isShown ? .on : .off
        // A grant recorded for a differently-signed build (an ad-hoc build's
        // cdhash, an older release) never matches again and the Settings
        // toggle cannot fix it; the repair item is offered only while the
        // grant does not work.
        wantAllowPasting = AccessibilityRepair.shouldOffer(accessibilityTrusted: AXIsProcessTrusted())
        // Both conditional top rows go through one plan, decided by what the
        // menu holds: the Repair row exists only while the daemon refuses the
        // bundle's version. The mismatch itself is never a menu state.
        syncTopRows(in: menu)
    }

    /// Brings the conditional top rows (Repair, Allow pasting) in line with
    /// what is wanted now — on a menu open, and on an open menu when a pass
    /// retracts or offers the repair. Membership decides, never "first
    /// item": inserting an item the menu already holds raises an Objective-C
    /// exception the app cannot survive.
    private func syncTopRows(in menu: NSMenu) {
        let items: [(TopRow, NSMenuItem)] = [(.update, updateItem), (.repair, repairItem),
                                             (.allowPasting, allowPastingItem), (.openOxSay, openItem)]
        let current = menu.items.compactMap { item in items.first { $0.1 === item }?.0 }
        let plan = TopRows.plan(current: current, wantRepair: handshake.repairTarget != nil,
                                wantAllowPasting: wantAllowPasting, wantUpdate: updateOffer != nil)
        for row in plan.remove {
            guard let item = items.first(where: { $0.0 == row })?.1, item.menu === menu else { continue }
            menu.removeItem(item)
        }
        for insertion in plan.insert {
            guard let item = items.first(where: { $0.0 == insertion.row })?.1, item.menu == nil else { continue }
            menu.insertItem(item, at: min(insertion.index, menu.items.count))
        }
    }

    private func buildMenu() {
        let menu = NSMenu()
        menu.delegate = self
        allowPastingItem.target = self
        repairItem.target = self
        openItem.target = self
        updateItem.target = self
        cueCardItem.target = self
        // Under the managed top rows (Repair, Allow pasting, Open OxSay…), which
        // syncTopRows inserts above this separator.
        menu.addItem(.separator())
        menu.addItem(statusLine)
        speakHint.isEnabled = false
        menu.addItem(speakHint)
        menu.addItem(.separator())
        menu.addItem(submenuItem(L10nKey.menuVoice.text, voiceSubmenu))
        shortcutsSubmenu.autoenablesItems = false // or AppKit re-enables the greyed-out keys
        menu.addItem(submenuItem(L10nKey.menuKeyboardShortcuts.text, shortcutsSubmenu))
        menu.addItem(submenuItem(L10nKey.menuStudio.text, studio.submenu))
        if let meetings {
            let item = submenuItem(L10nKey.menuMeetings.text, meetings.submenu)
            meetingsMenuItem = item
            menu.addItem(item)
        }
        // «Шпаргалка»: shows and hides the cue card — the same toggle ⌃⌥K presses.
        menu.addItem(cueCardItem)
        menu.addItem(.separator())
        menu.addItem(recentItem)
        pasteLastItem.target = self
        menu.addItem(pasteLastItem)
        rebuildRecentMenu()
        menu.addItem(.separator())
        menu.addItem(submenuItem(L10nKey.menuSettings.text, buildSettingsMenu()))
        menu.addItem(.separator())
        menu.addItem(withTitle: L10nKey.menuAppAbout.text, action: #selector(showAbout), keyEquivalent: "").target = self
        menu.addItem(withTitle: L10nKey.settingsCheckUpdates.text, action: #selector(checkForUpdates), keyEquivalent: "").target = self
        menu.addItem(withTitle: L10nKey.menuAppQuit.text, action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        menu.addItem(.separator())
        footerItem.isEnabled = false
        menu.addItem(footerItem)
        updateFooter()
        // The managed top rows (Repair, Allow pasting, Open OxSay…) land above
        // the status line; syncTopRows keeps them in plan order on every open.
        syncTopRows(in: menu)
        statusItem.menu = menu
    }

    /// The bundle's version in small secondary-colour text, never clickable.
    private func updateFooter() {
        let text = MenuFooter.text(appVersion: AboutPanel.appVersion)
        footerItem.attributedTitle = NSAttributedString(string: text, attributes: [
            .font: NSFont.menuFont(ofSize: NSFont.smallSystemFontSize),
            .foregroundColor: NSColor.secondaryLabelColor,
        ])
    }

    /// Asks the daemon for /status on every menu open; a failure clears the last
    /// answer so the About panel does not name a stale service version.
    private func refreshServiceStatus() {
        Task { await refreshServiceStatusNow() }
    }

    /// The same read, awaitable: the main window needs a fresh answer before it shows the notes writer and the engine.
    private func refreshServiceStatusNow() async {
        let status = try? await studioClient.status()
        serviceStatus = status
        studio.statusChanged(status)
        meetings?.daemonStatusChanged()
        runVersionHandshake()
    }

    /// The installed bundle's version (~/Applications, else the running copy),
    /// read from its Info.plist file — never Bundle.main, which caches the plist
    /// this process launched with, the exact stale answer the handshake exists to catch.
    nonisolated private static func diskVersion() -> String? {
        let plist = InstalledApp.bundleURL(running: Bundle.main.bundleURL).appendingPathComponent("Contents/Info.plist")
        return (NSDictionary(contentsOf: plist)?["CFBundleShortVersionString"]) as? String
    }

    /// Why the dictation key may not start a recording now: an update is installing, or a voice take is recording (holds the microphone; a kept take does not).
    private var dictationStartRefusal: DictationStartRefusal? {
        DictationStartRefusal.decide(installing: updateInstalling, recordingVoice: mainWindow.source?.holdingMicrophone ?? false)
    }

    /// The work in this process a relaunch would lose and a daemon restart
    /// would fail mid-way. The daemon's own half is /status `idle`.
    private func appWork() -> VersionHandshake.AppWork {
        VersionHandshake.AppWork(dictating: controller.state != .idle,
                                 speaking: speakInFlight || player.isActivelyPlaying || (mainWindow.source?.speakBusy ?? false),
                                 designing: studio.designing,
                                 followingVoiceover: studio.voiceover.following,
                                 recordingMeeting: meetings?.isRecording ?? false,
                                 recordingVoice: mainWindow.source?.recordingVoice ?? false,
                                 transcribing: mainWindow.source?.transcribing ?? false)
    }

    /// Work in this process ended: a pass that held an action back runs
    /// again, on a fresh /status (the daemon's busy flag may have cleared too).
    private func handshakeWorkEnded() {
        guard handshakeDeferred, appWork().idle else { return }
        refreshServiceStatus()
    }

    /// One pass of the version handshake over the latest /status: app, on-disk
    /// bundle and daemon should be one version. DictationCore's table decides;
    /// this gathers its inputs and performs what it returns. Skipped while an
    /// install runs — the installer is already moving the versions, and a
    /// kickstart then would fight its own agent reload. A kickstart or a
    /// relaunch never fires with work in flight — on the daemon's side
    /// (/status `idle`) or the app's — it waits for the work to end, and the
    /// guards are re-read before every action.
    private func runVersionHandshake() {
        guard !updateInstalling, !handshakeRunning else { return }
        handshakeRunning = true
        let client = studioClient!
        Task { @MainActor [weak self] in
            guard let self else { return }
            defer {
                self.handshakeRunning = false
                if let menu = self.statusItem.menu { self.syncTopRows(in: menu) }
            }
            let disk = Self.diskVersion()
            while !self.updateInstalling {
                switch self.handshake.decide(app: AboutPanel.appVersion, disk: disk,
                                             status: self.serviceStatus, work: self.appWork()) {
                case .none, .offerRepair:
                    self.handshakeDeferred = false
                    self.finishHandshakePill()
                    return
                case .deferUntilIdle:
                    self.handshakeDeferred = true
                    self.finishHandshakePill()
                    return
                case .relaunchSelf:
                    self.handshakeDeferred = false
                    await self.relaunch()
                    return
                case .kickstartDaemon:
                    self.handshakeDeferred = false
                    self.showHandshakePill()
                    _ = await VersionHandshake.runKickstart(argv: VersionHandshake.kickstartCommand(uid: getuid()))
                    try? await Task.sleep(nanoseconds: UInt64(VersionHandshake.kickstartBackoff * 1_000_000_000))
                    let status = try? await client.status()
                    self.serviceStatus = status
                    self.studio.statusChanged(status)
                }
            }
            // An install started between actions: it owns the versions now.
            self.finishHandshakePill()
        }
    }

    /// The bounded "Finishing the update…" pill while a kickstart runs. A
    /// recording owns the pill, so during dictation the kickstart is silent.
    private func showHandshakePill() {
        guard controller.state == .idle else { return }
        overlay.showWorking(owner: .task)
        overlay.setWorkingText(L10nKey.updateFinishingPill.text)
        overlay.setHintHidden(true)
        beginPill(&handshakePill)
    }

    /// Clears a pill a task put up — only while the owner count its show
    /// captured still stands (nobody since took the pill) and no dictation is
    /// running: a late async finish must never hide the dictation's pill or a
    /// pill another owner shows now. The caller then drops its captured count.
    private func endPill(_ slot: inout PillSlot) {
        switch slot.end(current: overlay.owner, dictation: controller.state) {
        case .finish: overlay.finish()
        case .restore(.listening): overlay.showListening(owner: .dictation)
        case .restore(.working):
            overlay.showWorking(owner: .dictation)
            tickWorking()
        case .leave: break
        }
    }

    /// Records the pill a task just put up; call right after its show.
    private func beginPill(_ slot: inout PillSlot) {
        slot.begin(owner: overlay.owner)
    }

    /// A Studio task's pill: the newest live task shows.
    private func showStudioPill(task: String, text: String) {
        overlay.showWorking(owner: .task)
        overlay.setWorkingText(text)
        overlay.setHintHidden(true)
        studioPills.begin(task: task, text: text, owner: overlay.owner)
    }

    /// Ends one Studio task's pill through the common endPill, or — when it was the one showing and another
    /// task is still live — shows that task again instead of a blank pill.
    private func endStudioPill(task: String) {
        let ended = studioPills.end(task: task, current: overlay.owner, dictation: controller.state)
        if let next = ended.reveal {
            showStudioPill(task: next.task, text: next.text)
        } else {
            var slot = ended.slot
            endPill(&slot)
        }
    }

    /// Clears the handshake's pill, but only while its own text is still the
    /// one showing: a speak, a studio pill or an install that took the overlay
    /// since keeps it.
    private func finishHandshakePill() {
        endPill(&handshakePill)
    }

    /// The user-chosen repair: reinstall the on-disk bundle's version over the
    /// mismatched service. Never automatic — the row exists only while the
    /// daemon stays off the bundle's version, and asks before running the
    /// installer.
    @objc private func repairOxSay() {
        guard let target = handshake.repairTarget else { return }
        guard UpdateGate.decide(installing: updateInstalling) == .proceed else {
            runAlert(UpdateDialogs.busy())
            return
        }
        let sure = runAlert(UpdateDialogs.repair(target: target))
        guard sure == .alertFirstButtonReturn else { return }
        installUpdate(tag: UpdateInstaller.tag(forVersion: target), kind: .update)
    }

    /// End this process and start this app's own bundle path — the current copy
    /// on disk — once no dictation runs. A detached waiter opens the bundle only
    /// after this process has exited: the old copy holds the exclusive dictation
    /// hotkey, and two instances would fight over it. The installer's success
    /// path and the handshake's relaunchSelf are the same act. Returns false,
    /// without terminating, when the waiter could not be started: the app keeps
    /// working and the new bundle starts at the next launch.
    @MainActor @discardableResult private func relaunch() async -> Bool {
        let log = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "update")
        // Never in the middle of a dictation: wait up to idleTimeout for it to
        // be idle (one that starts while the install runs is allowed). After
        // that the dictation is still live and the relaunch goes ahead over it.
        if await InstallTermination.waitForIdle(state: { [unowned self] in self.controller.state }) == .timedOut {
            log.error("relaunch: dictation still not idle after \(Int(InstallTermination.idleTimeout), privacy: .public) s; relaunching over it")
        }
        let argv = InstallTermination.openAfterExit(pid: ProcessInfo.processInfo.processIdentifier,
                                                    bundlePath: InstalledApp.bundleURL(running: Bundle.main.bundleURL).path)
        let waiter = Process()
        waiter.executableURL = URL(fileURLWithPath: argv[0])
        waiter.arguments = Array(argv.dropFirst())
        waiter.standardInput = FileHandle.nullDevice
        waiter.standardOutput = FileHandle.nullDevice
        waiter.standardError = FileHandle.nullDevice
        do {
            try waiter.run()
        } catch {
            log.error("relaunch: could not start the waiter that opens the new copy: \(error.localizedDescription, privacy: .public); not terminating")
            return false
        }
        NSApp.terminate(nil)
        return true
    }

    @objc func showAbout() {
        AboutPanel.show(serviceVersion: serviceStatus?.version)
    }

    /// Whether launchd started this launch as a login item (the 'oapp' event carries 'lgit').
    private func launchedAtLogin() -> Bool {
        let event = NSAppleEventManager.shared().currentAppleEvent
        return FirstLaunch.isLoginLaunch(eventID: event?.eventID,
                                         propData: event?.paramDescriptor(forKeyword: FirstLaunch.propDataKeyword)?.enumCodeValue)
    }

    /// Launching OxSay again (Spotlight, Finder, `open -a`) or a click on the Dock icon: the same window, in front.
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        mainWindow.open()
        return false
    }

    /// A section key of the menu bar (⌘, and ⌘1...): the window opens on that section.
    @objc func showSectionFromMenu(_ sender: NSMenuItem) {
        guard let raw = sender.representedObject as? String, let section = MainSection(rawValue: raw) else { return }
        mainWindow.show(MainRoute(section: section, meetingID: nil))
    }

    /// Edit ▸ Find… (⌘F): the window decides which field the command wakes.
    @objc func findFromMenu(_ sender: NSMenuItem) {
        mainWindow.find()
    }

    /// "Open OxSay…": the one main window, opened or brought forward.
    @objc private func openMainWindow() {
        mainWindow.open()
    }

    /// The Meetings submenu and its recorder, behind the feature flag.
    private func setUpMeetings() {
        guard MeetingSettings.enabled(.standard) else { return }
        meetings = MeetingController(host: MeetingHost(
            client: studioClient, defaults: .standard, callActivity: callActivity,
            alert: { [unowned self] title, text, buttons in self.runAlert(title: title, text: text, buttons: buttons) },
            notify: { [unowned self] message in
                self.notice(message)
                self.mainWindow.source?.noticeFromApp(message)
            },
            recordingChanged: { [unowned self] in
                self.applyStatusIcon()
                self.handshakeWorkEnded()
                self.mainWindow.source?.recordingChanged()
                self.cueCard.recordingChanged()
            },
            daemonStatus: { [unowned self] in self.serviceStatus },
            updateInstalling: { [unowned self] in self.updateInstalling },
            openRoute: { [unowned self] route in self.mainWindow.show(route) },
            plate: cueCard.plate))
    }

    /// The meetings switch changed in the main window: the feature, its menu item and the icon follow at once.
    private func applyMeetingsEnabled() {
        let on = MeetingSettings.enabled(UserDefaults.standard)
        if on, meetings == nil {
            setUpMeetings()
            if let meetings, let menu = statusItem.menu {
                let item = submenuItem(L10nKey.menuMeetings.text, meetings.submenu)
                meetingsMenuItem = item
                let after = menu.items.firstIndex { $0.submenu === studio.submenu }.map { $0 + 1 } ?? menu.items.count
                menu.insertItem(item, at: after)
            }
            refreshServiceStatus()
        } else if !on, let current = meetings {
            current.shutDown()
            meetings = nil
            if let item = meetingsMenuItem { statusItem.menu?.removeItem(item) }
            meetingsMenuItem = nil
        }
        applyStatusIcon()
        handshakeWorkEnded()
        mainWindow.source?.recordingChanged()
    }

    /// What the main window reads and does in the app.
    func windowHost() -> MainWindowHost {
        MainWindowHost(
            client: studioClient, speech: speechClient, defaults: .standard,
            meetings: { [unowned self] in self.meetings },
            meetingsEnabledChanged: { [unowned self] in self.applyMeetingsEnabled() },
            daemonStatus: { [unowned self] in self.serviceStatus },
            refreshStatus: { [unowned self] in await self.refreshServiceStatusNow() },
            dictationKeyTitle: { [unowned self] in self.active?.title },
            recentDictations: { [unowned self] in self.controller.history.texts },
            knownVoices: { [unowned self] in self.knownVoices ?? [] },
            setHotkeyMode: { [unowned self] mode in self.applyHotkeyMode(mode) },
            soundChanged: { [unowned self] in self.syncSoundModeItems() },
            pillShownChanged: { [unowned self] in self.overlay.dictationPillSettingChanged() },
            cueCardKeyTitle: { [unowned self] in self.cueCardKey != nil ? CueCardShortcut.title : nil },
            showCueCard: { [unowned self] in self.cueCard.show() },
            cueCardChanged: { [unowned self] in self.cueCard.refresh() },
            liveHints: liveHints,
            liveCaptions: liveCaptions,
            pickVoice: { [unowned self] slot, voice in
                self.applyVoicePick(key: slot == .russian ? self.speakVoiceRUKey : self.speakVoiceENKey, voice: voice)
            },
            voicesChanged: { [unowned self] voices in
                self.knownVoices = voices
                self.rebuildVoiceMenus()
            },
            startAtLogin: { SMAppService.mainApp.status == .enabled },
            setStartAtLogin: { [unowned self] on in
                if (SMAppService.mainApp.status == .enabled) != on { self.toggleLogin() }
            },
            checkForUpdates: { [unowned self] in self.checkForUpdates() },
            installStudioVoice: { [unowned self] in self.installStudioVoice() },
            designer: { [unowned self] in self.studio.designer },
            dictationRecording: { [unowned self] in self.controller.state == .recording },
            workEnded: { [unowned self] in self.handshakeWorkEnded() },
            consumeFirstRun: { [unowned self] in
                defer { self.firstRunPending = false }
                return self.firstRunPending
            },
            speechRefusal: { UpdateGate.allowsNewDaemonWork(installing: self.updateInstalling) ? nil : L10nKey.noticeUpdatingSpeak.text },
            mainWindow: { [unowned self] in self.mainWindow.window },
            stopSpeechPlayer: { [unowned self] in self.stopSpeechPlayback() },
            voiceover: { [unowned self] in self.studio.voiceover },
            saveFile: { [unowned self] file, done in
                TranscriptSave.present(file, in: self.mainWindow.window, completion: done)
            },
            chooseCleanOutput: { [unowned self] request, done in
                CleanOutputPanel.present(request, in: self.mainWindow.window, completion: done)
            },
            commandModeChanged: { [unowned self] on in self.applyCommandMode(on) })
    }

    private func submenuItem(_ title: String, _ submenu: NSMenu) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        item.submenu = submenu
        return item
    }

    /// The extra settings: dictation mode, login item and the two permission panes.
    private func buildSettingsMenu() -> NSMenu {
        let settings = NSMenu()
        toggleItem.target = self
        toggleItem.state = controller.mode == .toggle ? .on : .off
        settings.addItem(toggleItem)
        loginItem.target = self
        loginItem.state = SMAppService.mainApp.status == .enabled ? .on : .off
        settings.addItem(loginItem)
        for item in soundModeItems { item.target = self }
        syncSoundModeItems()
        settings.addItem(soundItem)
        settings.addItem(.separator())
        settings.addItem(withTitle: L10nKey.menuMicrophoneAccess.text, action: #selector(openMicrophoneSettings), keyEquivalent: "").target = self
        settings.addItem(withTitle: L10nKey.menuAccessibilityAccess.text, action: #selector(openAccessibilitySettings), keyEquivalent: "").target = self
        return settings
    }

    private func show(_ state: DictationState) {
        let symbol: String
        switch state {
        case .idle:
            symbol = "mic"
            statusLine.title = lastNotice ?? active.map { key in
                controller.mode == .hold ? L10nKey.statusHold.text(key.title) : L10nKey.statusPress.text(key.title)
            } ?? L10nKey.statusNoKey.text
            overlay.finish()
            // An install still running has no pill once the dictation that held
            // it ends; a notice released below replaces it, as it would any pill.
            if updateInstalling { showInstallPill() }
            if let held = noticeGate.release(state: controller.state) {
                // The pill holds one message: a released notice takes the
                // pending reason as its prefix so both are said — except the
                // lost-text pointer, which the reason is dropped for.
                let resolved = DictationNotice.released(held, flushing: endedReason)
                endedReason = resolved.endedReason
                notice(resolved.notice)
            }
            if let reason = endedReason {
                endedReason = nil
                notice(reason)
            }
            handshakeWorkEnded()
        case .recording:
            commandSpeaker?.stop() // the person is dictating: nothing talks over them
            symbol = "mic.fill"
            lastNotice = nil
            statusItem.button?.toolTip = nil
            statusLine.title = L10nKey.statusListening.text
            overlay.showListening(owner: .dictation)
        case .transcribing:
            symbol = "ellipsis.circle"
            statusLine.title = L10nKey.statusTranscribing.text
            // The paste goes to the app the user was dictating into, or nowhere.
            output.target = NSWorkspace.shared.frontmostApplication?.processIdentifier
            overlay.showWorking(owner: .dictation)
            startWorkingTimer()
        }
        if state != .transcribing {
            workingTimer?.invalidate()
            workingTimer = nil
        }
        // Esc cancels, but only while there is something to cancel: a registered
        // hotkey takes the key away from every other app.
        if state == .idle {
            // Not from inside the Esc handler itself: Carbon is still dispatching it.
            DispatchQueue.main.async { [weak self] in
                if self?.controller.state == .idle { self?.escapeKey = nil }
            }
        } else if escapeKey == nil {
            escapeKey = HotKey(keyCode: UInt32(kVK_Escape), modifiers: 0)
            escapeKey?.onDown = { [weak self] in self?.controller.cancel() }
        }
        refreshPasteLastItem()
        statusSymbol = symbol
        applyStatusIcon()
    }

    /// The status icon for `statusSymbol`, with a small dot at its corner while
    /// an update is on offer.
    private func applyStatusIcon() {
        // One place decides symbol and colour from BOTH states: a dictation and a meeting recording. The red is painted
        // into the image: the menu bar ignores `contentTintColor` for a template image and draws it black (#519).
        let style = StatusIconStyle.style(meetingRecording: meetings?.isRecording == true,
                                          dictationRecording: controller.state == .recording, dictationSymbol: statusSymbol)
        // The symbol already follows the recording state (`style.symbol`); the update dot is composed onto whichever
        // image that is, so an update offered mid-recording keeps its dot.
        let description = meetings?.isRecording == true ? "OxSay is recording a meeting" : "OxSay Dictation"
        guard let base = StatusIconImage.make(symbol: style.symbol, red: style.red, description: description) else { return }
        statusItem.button?.image = updateOffer != nil
            ? StatusIconImage.badged(base, red: style.red, description: description + " — update available") : base
    }

    private func startWorkingTimer() {
        workingTimer?.invalidate()
        workingStarted = Date()
        slowReason = nil
        workingGeneration += 1
        let timer = Timer(timeInterval: 1, repeats: true) { [weak self] _ in Task { @MainActor in self?.tickWorking() } }
        // .common: keep counting while the status-bar menu is open
        RunLoop.main.add(timer, forMode: .common)
        workingTimer = timer
    }

    private func tickWorking() {
        guard controller.state == .transcribing else { return }
        let elapsed = Date().timeIntervalSince(workingStarted)
        let seconds = Int(elapsed)
        if elapsed >= SlowTranscription.explainAfter(recordingSeconds: controller.recordingSeconds) && slowReason == nil {
            slowReason = "" // asked once per transcription
            let client = self.client!
            let generation = workingGeneration
            Task { @MainActor [weak self] in
                let state = await client.sttServerState()
                guard let self, self.workingGeneration == generation, self.controller.state == .transcribing else { return }
                self.slowReason = SlowTranscription.reason(sttServerState: state)
            }
        }
        guard seconds >= 3 else { return }
        overlay.setWorkingText(SlowTranscription.pillText(seconds: seconds, reason: slowReason))
    }

    /// Sends the text to the daemon with the pick for its script's language.
    private func speak(_ text: String) {
        guard !refuseSpeechWhileUpdating() else { return }
        let defaults = UserDefaults.standard
        let voice = VoicePick.voice(for: text,
                                    russian: defaults.string(forKey: speakVoiceRUKey),
                                    english: defaults.string(forKey: speakVoiceENKey))
        speakRequest(text, voice: voice)
    }

    /// The one way the app's own speech player (speak-selection and a finished voiceover's preview) is stopped from
    /// outside. `AudioPlayer.stop()` drops the delegate, so `player.onFinish` never runs: the playing pill, the
    /// "ready" dialog that would follow a preview and the version handshake are settled here instead.
    private func stopSpeechPlayback() {
        playbackDone = nil
        player.stop()
        overlay.finishPlaying()
        handshakeWorkEnded()
    }

    /// Synthesizes the text through the daemon and plays it. The pill says
    /// "Speaking…" for the wait; playback then runs in the background. A newer
    /// request supersedes an in-flight one, so a slow answer cannot stop what
    /// already plays.
    private func speakRequest(_ text: String, voice: String?, language: String? = nil) {
        playbackDone = nil // a speech request supersedes a voiceover that was playing
        speakGeneration += 1
        let generation = speakGeneration
        speakInFlight = true
        // A running dictation owns the pill — the install and handshake pills
        // guard the same way. Speech still plays; it just does not take the
        // pill over the recording's look.
        if controller.state == .idle {
            overlay.showWorking(owner: .task)
            overlay.setWorkingText(L10nKey.pillSpeaking.text)
            overlay.setHintHidden(true)
            beginPill(&speakPill)
        }
        let client = speechClient!
        Task { @MainActor [weak self] in
            var playing = false
            do {
                let wav = try await client.speak(text, voice: voice, language: language)
                guard let self, self.speakGeneration == generation else { return }
                self.speakInFlight = false
                playing = true
                self.mainWindow.source?.stopSpeakClip()
                try self.player.play(wav: wav)
                // The reply can land after a dictation started: the playback
                // pill is shown only while our own pill still stands and no
                // dictation runs.
                if self.speakPill.stillOurs(current: self.overlay.owner, dictation: self.controller.state) {
                    self.overlay.showPlaying()
                }
                self.speakPill = PillSlot()
            } catch {
                guard let self, self.speakGeneration == generation else { return }
                self.speakInFlight = false
                self.endPill(&self.speakPill)
                self.errorLog.error("speak failed (playing=\(playing, privacy: .public)): \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
                self.notice(SpeechError.plain(error, whilePlaying: playing))
                self.handshakeWorkEnded()
            }
        }
    }

    /// Rebuilds "Recent Dictations" from the history, and greys out it and
    /// "Paste Last Dictation" while the history is empty. A row carries its full
    /// text, not an index: a dictation that lands while the menu is open must
    /// not shift what a click copies. A submenu-less, action-less item is what
    /// AppKit's auto-enable leaves greyed out.
    private func rebuildRecentMenu() {
        let history = controller.history
        let enabled = RecentDictationsMenu.isEnabled(history: history)
        MenuRenderer.fill(recentSubmenu, rows: RecentDictationsMenu.rows(history: history), target: self) { action in
            guard case .copyDictation(let index) = action, history.texts.indices.contains(index) else {
                return (#selector(copyRecentDictation(_:)), "")
            }
            return (#selector(copyRecentDictation(_:)), history.texts[index])
        }
        recentItem.submenu = enabled ? recentSubmenu : nil
        refreshPasteLastItem()
    }

    /// "Paste Last Dictation" is greyed out while the history is empty and
    /// while a dictation runs; `show` re-evaluates it on every state change.
    private func refreshPasteLastItem() {
        let canPaste = RecentDictationsMenu.canPasteLast(history: controller.history, dictation: controller.state)
        pasteLastItem.action = canPaste ? #selector(pasteLastDictation) : nil
    }

    @objc private func copyRecentDictation(_ sender: NSMenuItem) {
        guard let text = sender.representedObject as? String, !text.isEmpty else { return }
        clipboard.writeText(text)
    }

    /// "Paste Last Dictation": the newest dictation, through the same
    /// PasteOutput path (secure input, focus, accessibility) as a fresh one.
    /// The status menu does not take focus, so the front app is the target,
    /// passed to the delivery directly: `output.target` is the running
    /// dictation's and is never reassigned here. Refused while one runs (the
    /// menu row can still be clicked if a dictation started with it open).
    @objc private func pasteLastDictation() {
        guard RecentDictationsMenu.canPasteLast(history: controller.history, dictation: controller.state),
              let text = controller.history.latest else { return }
        _ = output.deliver(text, to: NSWorkspace.shared.frontmostApplication?.processIdentifier)
    }

    /// Rebuilds the Voice submenu: per language the daemon's configured
    /// default, the engine's random voice, then the cloned voices the daemon knows.
    private func rebuildVoiceMenus() {
        let defaults = UserDefaults.standard
        let rows = MenuSections.voiceRows(known: knownVoices, russian: defaults.string(forKey: speakVoiceRUKey),
                                          english: defaults.string(forKey: speakVoiceENKey))
        MenuRenderer.fill(voiceSubmenu, rows: rows, target: self) { action in
            guard case .pickVoice(let slot, let name) = action else { return (#selector(pickVoice(_:)), [String: String]()) }
            // Each item carries the pref key it writes, so one selector serves both languages.
            var pick = ["key": slot == .russian ? speakVoiceRUKey : speakVoiceENKey]
            if let name { pick["voice"] = name }
            return (#selector(pickVoice(_:)), pick)
        }
    }

    /// Speaks a sample phrase through the just-picked voice, so a menu choice
    /// is heard right away. "Default voice" sends no voice — the explicit
    /// language routes it to that language's configured default even when a
    /// daemon-wide OX_SAY_LANG overrides script detection. A pick while
    /// speech plays supersedes it.
    private func previewVoice(key: String) {
        let russian = key == speakVoiceRUKey
        let text = russian ? "Это пример выбранного голоса." : "This is a preview of the selected voice."
        speakRequest(text, voice: UserDefaults.standard.string(forKey: key), language: russian ? "russian" : "english")
    }

    /// Refreshes the daemon's voice list on every menu open; a failed fetch
    /// keeps the last good list and retries on the next open.
    private func refreshVoices() {
        guard !voicesLoading else { return }
        voicesLoading = true
        let client = speechClient!
        Task { @MainActor [weak self] in
            let voices = try? await client.voices()
            guard let self else { return }
            self.voicesLoading = false
            self.knownVoices = voices ?? self.knownVoices
            self.rebuildVoiceMenus()
        }
    }

    /// What the Studio features use of the app: alerts, the pill, the player and the installer.
    private func studioHost() -> StudioHost {
        StudioHost(
            client: studioClient,
            pill: { [unowned self] task, text in
                if let text {
                    self.showStudioPill(task: task, text: text)
                } else {
                    self.endStudioPill(task: task)
                }
            },
            notify: { [unowned self] message in self.notice(message) },
            play: { [unowned self] wav, showPill, onFinish in
                self.playbackDone = onFinish
                do {
                    self.mainWindow.source?.stopSpeakClip()
                    try self.player.play(wav: wav)
                    if showPill && PillOwnership.mayShowPlayback(dictation: self.controller.state) { self.overlay.showPlaying() }
                } catch {
                    self.playbackDone = nil
                    self.errorLog.error("voiceover playback failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
                    self.notice(L10nKey.playFailed.text)
                }
            },
            stopPlayback: { [unowned self] in self.stopSpeechPlayback() },
            playbackSerial: { [unowned self] in self.player.serial },
            installStudioVoice: { [unowned self] in self.installStudioVoice() },
            installing: { [unowned self] in self.updateInstalling },
            workEnded: { [unowned self] in self.handshakeWorkEnded() },
            openVoiceDesign: { [unowned self] in
                self.mainWindow.show(MainRoute(section: .voices, meetingID: nil))
                self.mainWindow.source?.openVoiceDesign()
            },
            openSpeak: { [unowned self] in self.mainWindow.show(MainRoute(section: .speak, meetingID: nil)) },
            openSpeakProject: { [unowned self] id in self.mainWindow.show(MainRoute(section: .speak, speakID: id)) },
            windowShown: { [unowned self] in
                let window = self.mainWindow.window
                let visible = window.map {
                    $0.isVisible && $0.isKeyWindow && !$0.isMiniaturized && $0.isOnActiveSpace && $0.occlusionState.contains(.visible)
                } ?? false
                return ShownWindow(appActive: NSApp.isActive, windowVisible: visible,
                                   section: self.mainWindow.source?.model.section,
                                   speakID: self.mainWindow.source?.model.data.speak.selectedProject?.id)
            })
    }

    /// Install Studio Voice: confirm, then the update install pinned to the
    /// installed version with the studio model switched on.
    private func installStudioVoice() {
        guard UpdateGate.decide(installing: updateInstalling) == .proceed else {
            runAlert(UpdateDialogs.busy())
            return
        }
        let sure = runAlert(UpdateDialogs.studioVoice())
        guard sure == .alertFirstButtonReturn else { return }
        installUpdate(tag: UpdateInstaller.tag(forVersion: AboutPanel.appVersion), kind: .studioVoice)
    }

    /// The menu's update check: GitHub's latest release against the bundle's
    /// build version. Every outcome ends in an alert that waits for the user —
    /// a pill message times out and is easy to miss.
    @objc private func checkForUpdates() {
        guard UpdateGate.decide(installing: updateInstalling) == .proceed else {
            runAlert(UpdateDialogs.busy())
            return
        }
        guard !updateCheckRunning else { return }
        updateCheckRunning = true
        let local = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0.0.0"
        overlay.showWorking(owner: .task)
        overlay.setWorkingText(L10nKey.updateCheckingPill.text)
        overlay.setHintHidden(true)
        beginPill(&updateCheckPill)
        Task { @MainActor [weak self] in
            guard let self else { return }
            let fetch = await self.updater.fetchResult()
            self.endPill(&self.updateCheckPill)
            self.updateCheckRunning = false
            self.present(UpdatePrompt.make(local: local, fetch: fetch))
        }
    }

    /// Arms the background check: once shortly after launch, then a tick that
    /// asks the clock whether a day has passed (a wake asks it too).
    private func startAutoUpdateChecks() {
        let timers = [
            Timer(timeInterval: AutoUpdateSchedule.firstDelay, repeats: false) { [weak self] _ in
                Task { @MainActor in self?.backgroundUpdateCheck() }
            },
            Timer(timeInterval: AutoUpdateSchedule.tick, repeats: true) { [weak self] _ in
                Task { @MainActor in self?.backgroundUpdateCheck() }
            },
        ]
        // .common: keep firing while the status-bar menu is open
        for timer in timers { RunLoop.main.add(timer, forMode: .common) }
        autoUpdateTimers = timers
    }

    /// The automatic update check. Silent by construction: no working pill, no
    /// alert, no install. A newer release becomes the menu row, the icon dot
    /// and one notice per version (through NoticeGate, so a dictation holds
    /// it); a failed check changes nothing and the next slot retries.
    private func backgroundUpdateCheck() {
        guard UpdateGate.decide(installing: updateInstalling) == .proceed,
              !updateCheckRunning, !autoUpdateRunning else { return }
        guard AutoUpdateSchedule.shouldCheck(now: Date(), lastCheck: AutoUpdateState.load(from: autoUpdateDefaults).lastCheck,
                                             answeredThisProcess: autoUpdateAnswered) else { return }
        autoUpdateRunning = true
        lastAutoUpdateAttempt = Date()
        let local = AboutPanel.appVersion
        Task { @MainActor [weak self] in
            guard let self else { return }
            let fetch = await self.updater.fetchResult()
            self.autoUpdateRunning = false
            // An install that began while the request was out owns the menu now.
            guard UpdateGate.decide(installing: self.updateInstalling) == .proceed else { return }
            var state = AutoUpdateState.load(from: self.autoUpdateDefaults)
            let outcome = AutoUpdateSchedule.apply(fetch: fetch, local: local, now: Date(), state: &state)
            state.save(to: self.autoUpdateDefaults)
            if outcome != .unchanged { self.autoUpdateAnswered = true }
            switch outcome {
            case .unchanged:
                return
            case .clear:
                self.updateOffer = nil
            case .offer(let tag, let notify):
                self.updateOffer = tag
                self.updateItem.title = L10nKey.menuUpdateAvailable.text(AutoUpdateSchedule.displayVersion(tag))
                if notify {
                    // Remembered as told only when shown (notice() does it), not
                    // when raised: a dictation may hold it and a costlier notice
                    // may replace it.
                    self.notice(.updateAvailable(L10nKey.noticeUpdateAvailable.text(AutoUpdateSchedule.displayVersion(tag)), tag: tag))
                }
            }
            if let menu = self.statusItem.menu { self.syncTopRows(in: menu) }
            self.applyStatusIcon()
        }
    }

    /// The "Update to vX.Y.Z…" row: the install the manual check's prompt runs
    /// on Update, with the tag the background check found.
    @objc private func installOfferedUpdate() {
        guard let tag = updateOffer else { return }
        // An install (or its relaunch wait) comes first: a click then must not
        // claim the update did not start.
        guard UpdateGate.decide(installing: updateInstalling) == .proceed else {
            runAlert(UpdateDialogs.busy())
            return
        }
        // Not while a dictation runs. The row stays; the notice (shown once the
        // dictation is idle) says to click it again.
        guard controller.state == .idle else {
            notice(.updateRefused(L10nKey.noticeUpdateBusy.text))
            return
        }
        installUpdate(tag: tag, kind: .update)
    }

    /// Renders the prompt; the pure decision is UpdatePrompt.make.
    private func present(_ prompt: UpdatePrompt) {
        switch prompt {
        case .upToDate, .developmentBuild, .unsupported:
            runAlert(UpdateDialogs.prompt(prompt))
        case .available(let remote, let local, let notes, let url):
            confirmInstall(remote: remote, local: local, notes: notes, url: url)
        case .failed:
            if runAlert(UpdateDialogs.prompt(prompt)) == .alertFirstButtonReturn {
                checkForUpdates()
            }
        }
    }

    @discardableResult
    func runAlert(_ dialog: UpdateDialog) -> NSApplication.ModalResponse {
        runAlert(title: dialog.title, text: dialog.text, buttons: dialog.buttons)
    }

    /// Shows a modal alert over every app and returns the pressed button.
    @discardableResult
    func runAlert(title: String, text: String, buttons: [String]) -> NSApplication.ModalResponse {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = text
        alert.alertStyle = .informational
        for button in buttons { alert.addButton(withTitle: button) }
        NSApp.activate(ignoringOtherApps: true)
        return alert.runModal()
    }

    /// Update / Later / Release Notes…; the notes button opens the release page
    /// and asks again, so reading them does not forfeit the decision.
    private func confirmInstall(remote: String, local: String, notes: String, url: URL?) {
        switch runAlert(UpdateDialogs.prompt(.available(remote: remote, local: local, notes: notes, url: url))) {
        case .alertFirstButtonReturn:
            installUpdate(tag: remote, kind: .update)
        case .alertThirdButtonReturn:
            if let url { NSWorkspace.shared.open(url) }
            confirmInstall(remote: remote, local: local, notes: notes, url: url)
        default:
            break
        }
    }

    /// Where the installer's output of the last attempt lands.
    nonisolated private static var updateLogURL: URL {
        FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/ox-say/update.log")
    }

    /// What the installer printed since byte `since` of the update log, its last 8 KB at most: the failed alert
    /// quotes the installer's last sentence (UpdateInstaller.refusalReason).
    nonisolated private static func updateLogText(since: UInt64) -> String? {
        guard let handle = try? FileHandle(forReadingFrom: updateLogURL) else { return nil }
        defer { try? handle.close() }
        guard let end = try? handle.seekToEnd() else { return nil }
        try? handle.seek(toOffset: max(since, end > 8192 ? end - 8192 : 0))
        return (try? handle.readToEnd()).flatMap { String(decoding: $0, as: UTF8.self) }
    }

    /// Opens (truncating) the update log; nil when the directory or file cannot
    /// be created, in which case the installer's output is discarded.
    private static func openUpdateLog() -> FileHandle? {
        let url = updateLogURL
        try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        guard FileManager.default.createFile(atPath: url.path, contents: nil) else { return nil }
        return try? FileHandle(forWritingTo: url)
    }

    /// Installs the release (DictationCore's UpdateInstaller.run: download get.sh,
    /// run it, check the bundle's version). Output lands in the update log. The
    /// app relaunches only when the installed bundle really reports the target
    /// version; every other outcome is the failed alert. The installer runs
    /// with `UpdateInstaller.appRelaunchesVariable`: install-app.sh swaps the
    /// bundle but leaves this process alone, and `relaunch()` ends it once no
    /// dictation runs and opens the new copy.
    private func installUpdate(tag: String, kind: UpdateInstaller.Kind) {
        // The install relaunches the app: it must not end a recording.
        guard meetings?.isRecording != true else {
            runAlert(title: UpdateGate.busyAlertTitle(), text: L10nKey.meetingUpdateBlocked.text, buttons: [L10nKey.commonOk.text])
            return
        }
        updateInstalling = true
        studio.render()
        // A running dictation owns the pill — the handshake pill guards the
        // same way. Shown over it, "Installing…" would replace the recording's
        // look and then outlive the install through the whole relaunch wait.
        installPillText = UpdateInstaller.installingPill(kind: kind, tag: tag)
        if controller.state == .idle { showInstallPill() }
        Task { @MainActor in
            let log = Self.openUpdateLog()
            let statusClient = studioClient!
            let failure = await UpdateInstaller.run(kind: kind, tag: tag, log: log,
                                                    installerOutput: Self.updateLogText(since:),
                                                    installedVersion: Self.diskVersion,
                                                    daemonVersion: { (try? await statusClient.status(timeout: UpdateInstaller.daemonCheckTimeout))?.version })
            try? log?.close()
            if let failure {
                self.endInstall()
                runAlert(title: UpdateInstaller.failureTitle(kind: kind, tag: tag),
                         text: failure.alertText(logPath: Self.updateLogURL.path),
                         buttons: [L10nKey.commonOk.text])
                return
            }
            // On success `updateInstalling` stays set until the process ends:
            // the relaunch may wait for a dictation, and nothing else may start
            // an install or a handshake action meanwhile. Only a relaunch that
            // could not start ends the install here: the app keeps running.
            guard await relaunch() else {
                self.endInstall()
                return
            }
        }
    }

    /// Puts the "Installing…" pill up and remembers it as the install's own.
    /// `show(.idle)` calls it too: an install that began during a dictation
    /// shows nothing then, so the pill appears when the dictation ends.
    private func showInstallPill() {
        guard let text = installPillText else { return }
        overlay.showWorking(owner: .task)
        overlay.setWorkingText(text)
        overlay.setHintHidden(true)
        beginPill(&installPill)
    }

    /// The install is over and the app stays: re-enable what it disabled and
    /// take the "Installing…" pill down.
    private func endInstall() {
        updateInstalling = false
        installPillText = nil
        studio.render()
        endPill(&installPill)
    }

    /// Read-aloud needs the daemon, which an installing update restarts (#211): true, with a notice, when a new
    /// request must not start now.
    private func refuseSpeechWhileUpdating() -> Bool {
        guard !UpdateGate.allowsNewDaemonWork(installing: updateInstalling) else { return false }
        notice(L10nKey.noticeUpdatingSpeak.text)
        return true
    }

    /// The speak-selection hotkey press: read whatever is selected in the
    /// frontmost app and speak it, or say on the pill why nothing came.
    private func speakSelection() {
        guard !refuseSpeechWhileUpdating() else { return }
        guard capture.beginPress() else { return }
        let (text, problem) = capture.capture()
        if let text {
            speak(text)
        } else {
            overlay.showMessage(problem ?? L10nKey.noticeSelectionNothing.text)
        }
    }

    @objc private func pickSpeakShortcut(_ sender: NSMenuItem) {
        guard let raw = sender.representedObject as? String, SpeakShortcut(rawValue: raw) != nil else { return }
        UserDefaults.standard.set(raw, forKey: speakShortcutKey)
        registerSpeakShortcut(speakShortcutPlan())
    }

    @objc private func pickVoice(_ sender: NSMenuItem) {
        guard let pick = sender.representedObject as? [String: String],
              let key = pick["key"], key == speakVoiceRUKey || key == speakVoiceENKey else { return }
        applyVoicePick(key: key, voice: pick["voice"])
    }

    /// A read-aloud voice pick, from the Voice menu or the main window: stored, the menus rebuilt, a sample spoken.
    private func applyVoicePick(key: String, voice: String?) {
        if let voice {
            UserDefaults.standard.set(voice, forKey: key)
        } else {
            UserDefaults.standard.removeObject(forKey: key)
        }
        rebuildVoiceMenus()
        previewVoice(key: key)
    }

    private func notice(_ message: String, kind: DictationNotice.Kind = .unrelated) {
        notice(.init(message: message, kind: kind))
    }

    private func notice(_ raised: NoticeGate.Notice) {
        // The pill, the beep and the status line belong to a running dictation:
        // hold the notice until it is idle (`show(.idle)` releases it).
        guard let admitted = noticeGate.admit(raised, state: controller.state) else { return }
        // Shown from here on: an announced release counts as told only now.
        var told = AutoUpdateState.load(from: autoUpdateDefaults)
        AutoUpdateSchedule.noticeShown(admitted, state: &told)
        told.save(to: autoUpdateDefaults)
        // A recording that ended on its own says why together with what happened
        // to its text, not instead of it — and spends that reason on nothing else.
        let merged = DictationNotice.merge(endedReason: endedReason, into: admitted.message, kind: admitted.kind)
        endedReason = merged.endedReason
        lastNotice = merged.message
        statusLine.title = merged.message
        statusItem.button?.toolTip = merged.message
        overlay.showMessage(merged.message)
        // Not into the restore ramp of the dictation that just ended.
        soundWhileDictating.afterSettled { NSSound.beep() }
    }

    @objc private func pickShortcut(_ sender: NSMenuItem) {
        guard let raw = sender.representedObject as? String, Shortcut(rawValue: raw) != nil else { return }
        controller.cancel()
        UserDefaults.standard.set(raw, forKey: shortcutKey)
        registerShortcut(shortcutPlan())
        show(controller.state)
    }

    @objc private func toggleMode() {
        applyHotkeyMode(controller.mode == .hold ? .toggle : .hold)
    }

    /// Hold or toggle, from the menu row or the main window.
    private func applyHotkeyMode(_ mode: HotkeyMode) {
        controller.mode = mode
        UserDefaults.standard.set(controller.mode.rawValue, forKey: modeKey)
        toggleItem.state = controller.mode == .toggle ? .on : .off
        show(controller.state)
    }

    @objc private func toggleLogin() {
        do {
            if SMAppService.mainApp.status == .enabled {
                try SMAppService.mainApp.unregister()
            } else {
                try SMAppService.mainApp.register()
            }
        } catch {
            notice(L10nKey.noticeLoginFailed.text(error.localizedDescription))
        }
        loginItem.state = SMAppService.mainApp.status == .enabled ? .on : .off
    }

    /// A "Sound While Dictating" row carries its mode's rawValue.
    @objc private func pickSoundMode(_ sender: NSMenuItem) {
        guard let raw = sender.representedObject as? String,
              let mode = SoundWhileDictating(rawValue: raw) else { return }
        SoundWhileDictatingSetting.choose(mode, in: .standard)
        syncSoundModeItems()
    }

    /// Exactly the stored mode's row is checked.
    private func syncSoundModeItems() {
        let mode = SoundWhileDictatingSetting.mode(.standard).rawValue
        for item in soundModeItems {
            item.state = (item.representedObject as? String) == mode ? .on : .off
        }
    }

    @objc private func openMicrophoneSettings() {
        NSWorkspace.shared.open(URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone")!)
    }

    @objc private func openAccessibilitySettings() {
        NSWorkspace.shared.open(URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")!)
    }

    /// "Allow pasting…": reset this app's own Accessibility entry so a new grant
    /// can match the running build, then raise the trust prompt AND open the
    /// Accessibility pane. Both, because the prompt is not guaranteed to show
    /// again for an app that is already listed (it may stay silent), and a
    /// click that shows nothing is worse than two windows; the pane is where the
    /// switch is. A reset that hangs is terminated after
    /// `AccessibilityRepairRun.timeoutSeconds` and reported as a failure. The
    /// reset is scoped to this app's bundle id and the one service, and
    /// offered only while the entry does not work — nothing else's TCC state
    /// is touched.
    @objc private func allowPasting() {
        let failure = L10nKey.noticeAccessibilityRefresh.text
        // The reset runs off the main thread (a stuck tccd must not hang the
        // menu-bar app); the item is greyed until it ends, so a second click
        // cannot start a second reset.
        allowPastingItem.isEnabled = false
        let started = repairRun.start(bundleID: Bundle.main.bundleIdentifier, launch: { arguments, onExit in
            let reset = Process()
            reset.executableURL = URL(fileURLWithPath: "/usr/bin/tccutil")
            reset.arguments = arguments
            let ended = ProcessEnded()
            reset.terminationHandler = { process in
                ended.mark()
                let status = process.terminationStatus
                DispatchQueue.main.async { onExit(status) }
            }
            try reset.run()
            let pid = reset.processIdentifier
            // Not `reset.terminate()`: it raises on a process that exited between an `isRunning` check on this (main)
            // thread and the call, while the termination handler runs on another. A signal is sent only while the
            // handler has not run, and `kill` on a gone pid just fails.
            return { ended.signalIfRunning(pid, SIGTERM) }
        }, completion: { [weak self] ok in
            guard let self else { return }
            self.allowPastingItem.isEnabled = true
            guard ok else { return self.notice(failure) }
            // The prompt may stay silent for an app that is already listed, so
            // the pane opens too: it is where the switch is.
            let prompt = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            _ = AXIsProcessTrustedWithOptions(prompt)
            self.openAccessibilitySettings()
        })
        switch started {
        case .started, .busy:
            break
        case .unavailable, .launchFailed:
            allowPastingItem.isEnabled = true
            notice(failure)
        }
    }
}

/// Whether a child process's termination handler has run, readable from another thread.
private final class ProcessEnded {
    private let lock = NSLock()
    private var ended = false
    func mark() { lock.withLock { ended = true } }
    /// `kill(pid, signal)` unless the process is known to have ended; the lock is held across the call, so the handler
    /// cannot mark the exit between the check and the signal.
    func signalIfRunning(_ pid: pid_t, _ signal: Int32) {
        lock.withLock { if !ended { _ = kill(pid, signal) } }
    }
}

extension AppDelegate: NSMenuItemValidation {
    /// The menu auto-enables every item whose target answers its action, which
    /// would undo `allowPastingItem.isEnabled = false`; the Allow-pasting row
    /// stays greyed while its reset runs.
    func validateMenuItem(_ item: NSMenuItem) -> Bool {
        !(item === allowPastingItem && repairRun.isRunning)
    }
}

extension UserDefaults: ShortcutStore {
    public func setString(_ value: String?, forKey key: String) { set(value, forKey: key) }
}
