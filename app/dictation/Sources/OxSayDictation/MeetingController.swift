import AppKit
import AVFoundation
import DictationCore
import os

/// What the meeting feature needs of the app around it; closures, so it never
/// reaches into AppDelegate.
struct MeetingHost {
    var client: StudioClient
    var defaults: UserDefaults
    /// Told whether a call is on, for the dictation sound mode (it must not lower a call).
    var callActivity: CallActivity
    /// A modal alert over every app; returns the pressed button.
    var alert: @MainActor (_ title: String, _ text: String, _ buttons: [String]) -> NSApplication.ModalResponse
    /// A short message in the status line.
    var notify: @MainActor (String) -> Void
    /// The recording started or stopped: redraw the status icon, and let a held version handshake run.
    var recordingChanged: @MainActor () -> Void
    var daemonStatus: @MainActor () -> DaemonStatus?
    /// An update is being installed: a recording started now would be ended by the relaunch.
    var updateInstalling: @MainActor () -> Bool
    /// Opens the main window on a route (brought forward if it exists, made if not).
    var openRoute: @MainActor (MainRoute) -> Void
    /// The row of the one surface (the plate, the card): the cue card owns its window, this drives its content.
    var plate: PlateRow
}

/// What the app holds of the meeting feature.
@MainActor
protocol MeetingFeature: AnyObject {
    var submenu: NSMenu { get }
    var isRecording: Bool { get }
    /// The meeting being recorded now; nil when none is.
    var recordingID: String? { get }
    func daemonStatusChanged()
    func menuWillOpen()
    /// Closes a recording in progress and hands it to the daemon; bounded, for quit.
    func stopForQuit()
    /// Seconds into the recording that runs now; nil when none does. The main window's bar reads this.
    var recordingElapsed: TimeInterval? { get }
    /// The menu's "Record Meeting" and "Stop Recording" paths, for the main window's buttons.
    func startRecording()
    func stop()
    /// The speakers edit of the main window: saved and followed up exactly as the menu's panel does.
    func saveSpeakers(id: String, edits: SpeakerEdits) async throws -> SpeakersState
    /// The main window's "find voices again".
    func requestVoicesAgain(id: String) async throws
    /// The main window's "try again" for notes that could not be written: asked for again, then followed to the end.
    func retryNotes(id: String) async throws
    /// The main window renamed a meeting: the copy in the notes folder is of the old title.
    func rename(id: String, title: String) async throws
    /// Meetings were switched off: stops a recording, the call watcher and everything else that runs.
    func shutDown()
    /// The global call mode (or a per-app pick) changed in the main window: the watcher and the menu follow.
    func settingsChanged()
}

@MainActor
final class MeetingController: NSObject, MeetingFeature {
    let submenu = NSMenu()
    private let host: MeetingHost
    private let recorder = MeetingRecorder()
    private var badge: PlateRow { host.plate }
    private let watcher = CallWatcher()
    private let notifier = MeetingNotifier.shared
    private let exporter: MeetingExporter
    private let log = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "meeting")
    private var current: (info: MeetingInfo, origin: CallTracker.Origin)?
    private var tick: Timer?
    private var tracking: Set<String> = []
    private var retentionPushed = false
    private var notesWereAvailable = false
    private var recent: [MeetingMenuRecent] = []
    private var starting = false
    /// Meetings were switched off: a start still waiting for the daemon must not begin recording afterwards.
    private var isShutDown = false
    /// The tick's decisions (stop, say) live in DictationCore; this carries them out.
    private var monitor = RecordingMonitor()
    /// Since when some other process has been playing audio without a break (nil = none is).
    private var playingSince: Date?
    /// Since when another process, outside the call-scoped tap, has been playing; nil when none, or the tap is not scoped.
    private var outsidePlayingSince: Date?
    /// The bundle ids already named in the log as playing outside the call app, so each is logged once per recording.
    private var outsideLogged = Set<String>()
    private var playingPolledAt = Date.distantPast
    private var lastSource = ""
    private var offerLife = OfferLifetime()
    /// The call the last poll saw — the held-only memory counts: the episode goes on while its browser
    /// holds the microphone. The prompt's Record check reads it, so it is the same answer OfferLifetime saw.
    private var liveCall: CallDetector.Detection.Call?
    /// The last tick detected a call that is not only the held-browser memory. Only a FRESH call makes a manual start
    /// belong to it; `liveCall` itself keeps the held one, which the audio tap still uses.
    private var liveCallFresh = false
    /// The bundle id that held the microphone when the prompt went up: the press may come after the call
    /// (and the hold) ended, so it is kept. A browser's tabs are re-read at Record time; a native app's
    /// cannot be.
    private var promptHolder: String?
    private var sleepObserver: NSObjectProtocol?

    /// The plate's live button: the window on the meeting being recorded. The recording may have stopped since the plate was
    /// drawn; `PlateClick` then points at the list.
    private func openLive() {
        host.openRoute(PlateClick.route(recordingID: current?.info.id))
    }

    var isRecording: Bool { current != nil }
    var recordingID: String? { current?.info.id }
    var recordingElapsed: TimeInterval? { current == nil ? nil : recorder.elapsed }

    func startRecording() { start(origin: .manual, source: "manual") }

    init(host: MeetingHost) {
        self.host = host
        self.exporter = MeetingExporter(defaults: host.defaults)
        super.init()
        submenu.autoenablesItems = false
        notifier.install()
        recorder.onSystemAudioFailed = { [weak self] in
            self?.monitor.systemAudioFailed = true
            self?.host.notify(L10nKey.noticeMeetingTapLost.text)
        }
        recorder.onSystemAudioRecovered = { [weak self] in
            self?.monitor.systemAudioFailed = false
            self?.host.notify(L10nKey.noticeMeetingTapRecovered.text)
        }
        recorder.onMicrophoneFailed = { [weak self] in self?.host.notify(L10nKey.noticeMeetingMicLost.text) }
        recorder.onMicrophoneRecovered = { [weak self] in self?.host.notify(L10nKey.noticeMeetingMicRecovered.text) }
        recorder.onTapScope = { [weak self] scope in self?.tapScopeChanged(scope) }
        badge.onStop = { [weak self] in self?.stop() }
        badge.onOpenLive = { [weak self] in self?.openLive() }
        badge.onDontRecord = { [weak self] in self?.dontRecordThisOne() }
        badge.onRecord = { [weak self] in self?.recordFromPrompt() }
        badge.onConfirmRecord = { [weak self] in self?.answerRecordQuestion(.record) }
        badge.onConfirmCancel = { [weak self] in self?.answerRecordQuestion(.cancel) }
        badge.onNotNow = { [weak self] in
            self?.trace(.answered(.notNow, app: CallPolicy.name(for: self?.lastSource ?? "")))
            self?.watcher.decline()
            self?.badge.hide()
        }
        badge.onNotVisible = { [weak self] in self?.plateNotVisible() }
        notifier.reminderOpened.setHandler { [weak self] in self?.reminderAcknowledged(plateOK: false, notificationOpened: true) }
        badge.onDontAsk = { [weak self] in self?.dontAskForThisApp() }
        badge.onBrowserAllow = { [weak self] in self?.allowBrowserAutomation() }
        badge.onBrowserNotNow = { [weak self] in self?.skipBrowserAutomation() }
        badge.onCopyConsent = {
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(L10nKey.meetingConsentPhrase.text, forType: .string)
        }
        watcher.recording = { [weak self] in self?.current?.origin }
        watcher.themActive = { [weak self] in self?.recorder.themActive ?? false }
        watcher.modeFor = { [weak self] source in
            guard let self else { return CallPolicy.defaultMode(source) }
            return CallPolicy.effectiveMode(for: source, global: MeetingSettings.callMode(self.host.defaults),
                                            picked: CallPolicy.pickedMode(for: source, self.host.defaults))
        }
        watcher.onTick = { [weak self] tick in self?.observe(tick) }
        // A closed lid ends the recording cleanly: the audio devices disappear under it, and what was recorded is
        // handed to the daemon instead of waiting for its stale-recording sweep.
        sleepObserver = NSWorkspace.shared.notificationCenter.addObserver(forName: NSWorkspace.willSleepNotification, object: nil,
                                                                         queue: .main) { [weak self] _ in Task { @MainActor in self?.stopForSleep() } }
        applyCallMode()
        reconcile()
        render()
    }

    // MARK: menu

    func menuWillOpen() {
        render()
        // The meetings whose speakers can be named, newest first; the daemon is asked each time the menu opens.
        Task { @MainActor in
            guard let list = try? await host.client.meetings() else { return }
            recent = MeetingMenuRecent.from(list)
            render()
        }
    }

    func daemonStatusChanged() {
        if !retentionPushed, host.daemonStatus() != nil {
            retentionPushed = true
            let days = MeetingSettings.retention(host.defaults).days
            // A refusal is logged, not retried on every status poll: the next launch and every retention pick push it again.
            Task {
                do { try await host.client.setMeetingRetention(days: days) } catch {
                    log.error("retention push at launch failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
                }
            }
        }
        // The notes model just arrived: meetings that waited for it get their notes.
        let available = host.daemonStatus()?.notes.available ?? false
        if available, !notesWereAvailable { reconcile() }
        notesWereAvailable = available
        render()
    }

    private func render() {
        let state = MeetingMenuState(recordingElapsed: current == nil ? nil : recorder.elapsed,
                                     notes: host.daemonStatus()?.notes ?? NotesStatus(),
                                     callMode: MeetingSettings.callMode(host.defaults),
                                     retention: MeetingSettings.retention(host.defaults), recent: recent)
        MenuRenderer.fill(submenu, rows: MeetingMenu.rows(state, text: { $0.text }), target: self) { action in
            (#selector(choose(_:)), action)
        }
    }

    @objc private func choose(_ sender: NSMenuItem) {
        guard let action = sender.representedObject as? MenuAction else { return }
        switch action {
        case .startMeeting: start(origin: .manual, source: "manual")
        case .stopMeeting: stop()
        case .installNotesModel: installModel()
        case .openMeetingsFolder: openFolder()
        case .chooseMeetingsFolder: chooseFolder()
        case .setMeetingName: askName()
        case .pickMeetingCallMode(let mode):
            MeetingSettings.setCallMode(mode, host.defaults)
            applyCallMode()
        case .pickMeetingRetention(let days):
            // The daemon first, the app's copy only once it took it; a refusal is said, not swallowed.
            let pick = MeetingRetention(rawValue: days) ?? .month
            Task {
                if let failure = await MeetingSettingsApplier(defaults: host.defaults, client: host.client).apply(.retention(pick)) {
                    host.notify(failure)
                }
                render()
            }
        case .editSpeakers(let id): editSpeakers(id)
        case .retryVoices(let id): retryVoices(id)
        default: break
        }
        render()
    }

    // MARK: recording

    /// A start that did not reach `showRecording` must not leave the Record question's disabled buttons up. Only the
    /// question the start's own press showed (`pressed`: its call source, nil for a start that was not a press): an
    /// unrelated start that fails leaves another question up, which the user can still answer.
    private func settleBadge(started: Bool, began: Bool = true, pressed: String?) {
        let question: StartBadge.Question?
        switch badge.mode {
        case .recordChecking(let shown)?: question = .checking(source: shown)
        case .recordConfirm(let shown)?: question = .confirm(source: shown)
        default: question = nil
        }
        StartBadge.settle(started: started, began: began, pressedSource: pressed, question: { question }, hide: { badge.hide() })
    }

    /// `offered`: the user pressed Record on the call prompt. A menu "Record a meeting" is her own act and is not
    /// `offered`. Neither waits for a window: the one-time reminder follows the start as a notification, so an answered
    /// Record (or a detected call in auto mode) reaches the daemon with nothing between that someone must see first.
    /// Every exit that is not a recording is in the log, and a failure is said on the plate and in a notification.
    private func start(origin: CallTracker.Origin, source: String, offered: Bool = false) {
        trace(.startRequested(origin: origin == .auto ? "auto" : "manual", offered: offered, app: source))
        // Every end of the attempt that is not a recording settles the badge: the Record question's buttons
        // are disabled, so one left up would cover the call for good (see `settleBadge`).
        let done: (Bool) -> Void = { [weak self] started in self?.settleBadge(started: started, pressed: offered ? source : nil) }
        // A start the guard turns away did not begin: it must not settle the badge of the start in progress (#384.3).
        let rejected: () -> Void = { [weak self] in self?.settleBadge(started: false, began: false, pressed: offered ? source : nil) }
        guard current == nil, !starting, !isShutDown else {
            trace(.startRefused(reason: current != nil ? "already_recording" : starting ? "already_starting" : "shut_down"))
            rejected()
            return
        }
        // An install relaunches the app. A recording started now would be ended by it: automatic starts are offered
        // instead (MeetingPolicy.onCallStarted), a manual one asks the user to wait.
        let installing = host.updateInstalling()
        if origin == .auto, installing { trace(.startRefused(reason: "update_installing")); rejected(); return }
        if origin != .auto, MeetingPolicy.manualStart(installing: installing) == .waitForInstall {
            trace(.startRefused(reason: "update_installing"))
            host.notify(L10nKey.noticeMeetingWaitInstall.text)
            done(false)
            return
        }
        // A recording the user starts while a call is live belongs to that call and ends with it; a plain manual
        // start (no call live, an in-person meeting) is never stopped for them.
        let storedOrigin = MeetingPolicy.recordingOrigin(requested: origin, offered: offered,
                                                         freshCall: liveCallFresh && callBundleID(for: source) != nil)
        // Before a meeting exists in the daemon: a missing microphone permission leaves nothing to clean up.
        do { try MeetingRecorder.checkMicrophone() } catch {
            failStart(error)
            done(false)
            return
        }
        starting = true
        let defaults = host.defaults
        let me = MeetingSettings.displayName(defaults, fallback: NSFullUserName())
        let title = MeetingLimits.title(forSource: source)
        Task { @MainActor in
            var ok = false
            defer { starting = false; done(ok) }
            var created: MeetingInfo?
            do {
                let info = try await host.client.createMeeting(title: title, source: source, me: me,
                                                               them: L10nKey.meetingLabelOther.text,
                                                               speaker: L10nKey.meetingLabelSpeaker.text,
                                                               echoRisk: MeetingRecorder.echoRisk())
                created = info
                // Switched off while the daemon was opening the meeting: close it through the usual path and record nothing.
                if isShutDown {
                    trace(.startRefused(reason: "shut_down"))
                    discardEmpty(info.id)
                    return
                }
                guard let dir = info.dir else { throw StudioError.badResponse }
                try recorder.start(into: URL(fileURLWithPath: dir, isDirectory: true), callBundleID: callBundleID(for: source))
                current = (info, storedOrigin)
                syncCallActivity()
                // A calls-off switch made while the meeting was being created must not leave a .manualInCall
                // recording without its watcher.
                applyCallMode()
                monitor = RecordingMonitor()
                playingSince = nil
                outsidePlayingSince = nil
                outsideLogged = []
                playingPolledAt = .distantPast
                badge.showRecording(auto: origin == .auto, elapsed: 0)
                startTick()
                host.recordingChanged()
                trace(.started(id: info.id, origin: origin == .auto ? "auto" : "manual"))
                if origin == .auto || offered { noteConsentReminder() }
                ok = true
            } catch {
                failStart(error)
                // A meeting the daemon opened but the recorder never started would sit as "recording".
                if let created, current == nil { discardEmpty(created.id) }
            }
            render()
        }
    }

    /// The app whose sound is "the other side" (#530): the call the watcher last saw, when it is the one being recorded
    /// (a call started by hand, from the menu, takes whatever call is live). nil when no call is known, which records
    /// everything the Mac plays and says so.
    private func callBundleID(for source: String) -> String? {
        guard let call = liveCall, source == "manual" || call.source == source else { return nil }
        return call.bundleID
    }

    /// The other side's scope changed, or was first set: a fallback to the whole Mac is told once per change.
    private func tapScopeChanged(_ scope: TapScope) {
        guard scope == .global else { return }
        host.notify(L10nKey.noticeMeetingTapGlobal.text)
        log.info("system audio tap: scope is the whole Mac (the call's process is not known)")
    }

    /// A start that did not become a recording says why — in the log, in the status line, on the plate until it is
    /// dismissed, and as a notification for the user who is not looking at this screen (#518).
    private func failStart(_ error: Error) {
        trace(.startFailed(reason: MeetingTrace.reason(of: error)))
        log.error("meeting start failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
        let sentence = L10nKey.noticeMeetingStartFailed.text(MeetingErrorText.sentence(error, action: .start))
        host.notify(sentence)
        badge.showError(sentence)
        notifier.post(title: sentence)
    }

    /// One line of the prompt/recording story under the `meeting` category (`MeetingTrace`: public data only).
    private func trace(_ event: MeetingTrace.Event) {
        log.info("\(event.line, privacy: .public)")
    }

    /// The plate has been up and unseen by the window server through every self-heal. A recording must never run
    /// invisibly: a notification shows over a full-screen Space where a panel may not.
    private func plateNotVisible() {
        switch badge.mode {
        case .recording?:
            let text = L10nKey.noticeMeetingPlateHidden.text
            host.notify(text)
            notifier.post(title: L10nKey.noticeMeetingPlateHiddenTitle.text, body: text)
        case .prompt(let source)?:
            host.notify(L10nKey.noticeMeetingPromptHidden.text)
            notifier.post(title: L10nKey.badgePromptCall.text(CallPolicy.name(for: source)), body: L10nKey.noticeMeetingPromptHidden.text)
        default: break
        }
    }

    /// A meeting the daemon opened that nothing was recorded into would sit as "recording" or, finished, as an empty
    /// row in the window (#270): it is finished and deleted. A task of its own, so a daemon that is slow to let go
    /// does not hold the next start (`starting`) up; what stays behind is logged.
    private func discardEmpty(_ id: String) {
        let client = host.client
        Task {
            let outcome = await EmptyMeetingCleanup.discard(
                finish: { _ = try await client.finishMeeting(id: id) },
                delete: { try await client.deleteMeeting(id: id) },
                sleep: { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) })
            if case .left(let why, let detail) = outcome {
                log.error("empty meeting \(id, privacy: .public) was not deleted: \(why, privacy: .public) \(detail, privacy: .private)")
            }
        }
    }

    private func startTick() {
        // .common: the cap, the disk check and the silent-tap guard keep running while a menu is open.
        let timer = Timer(timeInterval: 0.25, target: self, selector: #selector(refreshBadge), userInfo: nil, repeats: true)
        RunLoop.main.add(timer, forMode: .common)
        tick = timer
    }

    @objc private func refreshBadge() {
        guard current != nil else { return }
        let l = recorder.levels
        badge.update(elapsed: recorder.elapsed, me: l.me, them: l.them)
        badge.verifyOnScreen()
        pollPlaying()
        let stats = recorder.tapStats
        let tick = RecordingMonitor.Tick(elapsed: recorder.elapsed, writeFailed: recorder.writeFailed,
                                         callbacks: stats.callbacks, peak: stats.peak,
                                         playingFor: playingSince.map { Date().timeIntervalSince($0) } ?? 0,
                                         heardLoud: recorder.heardTheOtherSide, meLoud: l.me > Self.loudMic, dt: 0.25,
                                         outsidePlayingFor: outsidePlayingSince.map { Date().timeIntervalSince($0) } ?? 0)
        for action in monitor.observe(tick) {
            switch action {
            case .stop(.diskFull):
                host.notify(L10nKey.noticeMeetingDiskFull.text)
                stop()
                return
            case .stop(.cap):
                host.notify(L10nKey.noticeMeetingCapReached.text)
                stop()
                return
            case .say(.tapSilent): tellSilentTap()
            case .say(.noSystemAudio): host.notify(L10nKey.noticeMeetingNoSystemAudio.text)
            case .say(.playingOutsideScope): host.notify(L10nKey.noticeMeetingTapOutsideScope.text)
            }
        }
    }

    /// The microphone counts as loud (somebody on this side is talking) above this RMS, the recorder's own threshold.
    private static let loudMic: Float = 0.003

    /// Once a second: is some other process playing audio, and since when. A CoreAudio error keeps the last answer.
    private func pollPlaying() {
        guard Date().timeIntervalSince(playingPolledAt) >= 1 else { return }
        playingPolledAt = Date()
        let me = getpid()
        // A process without a bundle id counts only for a scoped tap, which has to tell it from the call's; the whole-Mac
        // judgement is the one it always was.
        let scope = recorder.tapScope
        var scoped = false
        if case .call = scope { scoped = true }
        guard let processes = CoreAudioProps.scopeProcesses(keepUnnamed: scoped) else { return }
        // With the tap on the call's processes, only their sound counts as "something is playing": music elsewhere does
        // not make a quiet far side look like a silent tap. What plays outside the call app is tracked apart, so a far side
        // that plays from another app is named instead of being blamed on the permission (`SystemAudioGuard`).
        let playback = CallAudioScope.playback(processes: processes, scope: scope, call: recorder.observedCall, ownPID: me)
        if playback.inScope {
            if playingSince == nil { playingSince = Date() }
        } else {
            playingSince = nil
        }
        if case .call = scope, !playback.outside.isEmpty {
            if outsidePlayingSince == nil { outsidePlayingSince = Date() }
        } else {
            outsidePlayingSince = nil
        }
        let fresh = playback.outside.filter { outsideLogged.insert($0).inserted }
        if !fresh.isEmpty {
            log.info("system audio: playing outside the call app: \(fresh.joined(separator: ","), privacy: .public)")
        }
    }

    /// Not a modal alert: a modal mid-call takes the focus and the next stray Return, and a wrong guess (a muted far
    /// side) must cost nothing. The sentence goes to the status line, and — where notifications are allowed — to a
    /// notification whose click opens the System Audio Recording pane.
    private func tellSilentTap() {
        let sentence = L10nKey.noticeMeetingTapSilent.text
        host.notify(sentence)
        notifier.post(title: L10nKey.meetingTapSilentTitle.text, body: sentence, openURL: URL(string: SystemAudioGuard.settingsURL))
    }

    func stop() {
        guard let (info, _) = current else { return }
        trace(.stopped(id: info.id, why: "user"))
        current = nil
        syncCallActivity()
        tick?.invalidate()
        tick = nil
        logSummary(recorder.stop(), id: info.id)
        badge.hide()
        applyCallMode()
        host.recordingChanged()
        Task { @MainActor in
            do { _ = try await host.client.finishMeeting(id: info.id) } catch {
                host.notify(L10nKey.noticeMeetingFailed.text(MeetingErrorText.sentence(error, action: .finish)))
            }
            track(info.id)
            render()
        }
    }

    private func stopForSleep() {
        guard current != nil else { return }
        host.notify(L10nKey.noticeMeetingSlept.text)
        stop()
    }

    func stopForQuit() {
        guard let (info, _) = current else { return }
        current = nil
        syncCallActivity()
        tick?.invalidate()
        tick = nil
        logSummary(recorder.stop(), id: info.id)
        let done = DispatchSemaphore(value: 0)
        let client = host.client
        // Detached: the app's main thread waits below, and a task that inherited the main actor would wait for it.
        Task.detached {
            _ = try? await client.finishMeeting(id: info.id, timeout: 2)
            done.signal()
        }
        _ = done.wait(timeout: .now() + 3)
    }

    /// How the clock was handled: counts only, never audio or text (#247, #251).
    private func logSummary(_ s: MeetingRecorder.Summary, id: String) {
        log.info("""
        meeting recorded: me dropped=\(s.meDropped, privacy: .public) padded=\(s.mePadded, privacy: .public) \
        them dropped=\(s.themDropped, privacy: .public) padded=\(s.themPadded, privacy: .public) \
        failedWrites=\(s.failedWrites, privacy: .public) \
        micConversions failed=\(s.micConversions.failed, privacy: .public) empty=\(s.micConversions.empty, privacy: .public) \
        tapConversions failed=\(s.tapConversions.failed, privacy: .public) empty=\(s.tapConversions.empty, privacy: .public) \
        tapNilBuffers=\(s.tapNilBuffers, privacy: .public) tapExclusionMissing=\(s.tapExclusionMissing, privacy: .public)
        """)
    }

    /// The prompt's Record. The prompt can outlive its call (#342.1, #348): it stays up for
    /// `OfferLifetime.callGoneAfter` after the call went, and a browser's hold on the microphone is not a
    /// call either. Before starting: is the offer stale, and — for a browser holder — does some tab of THIS
    /// call's kind still read as a call page? Anything that cannot confirm asks on the badge (no modal
    /// mid-call); Record there is the offered start exactly as before, Cancel returns to the prompt. Nothing
    /// here may refuse or end a call's recording on its own.
    private func recordFromPrompt() {
        guard case .prompt(let source) = badge.mode else {
            // Not the prompt (it was taken down meanwhile): the press still starts, as it always did.
            trace(.answered(.record, app: CallPolicy.name(for: lastSource)))
            start(origin: .manual, source: lastSource, offered: true)
            return
        }
        trace(.answered(.record, app: CallPolicy.name(for: source)))
        let stale = offerLife.stale(now: Date(), offer: .prompt(source: source), liveSource: liveCall?.source)
        let holder = RecordPrompt.holder(bundleID: promptHolder)
        guard holder == .browser, let bundleID = promptHolder else {
            // A native call app has no tabs to re-read: the offer's staleness is the whole answer.
            let verdict = RecordCheck.decide(offerStale: stale, holder: holder, tabs: .unknown)
            trace(.checked(verdict, stale: stale, tabs: "native"))
            applyRecord(verdict, answer: nil, source: source)
            return
        }
        trace(.checking(holder: "browser"))
        badge.showRecordChecking(source: source)
        Task { @MainActor in
            let tabs = await watcher.callTabs(of: bundleID, source: source)
            let shownNow: RecordResume.Shown
            switch badge.mode {
            case .recordChecking(let shown)?: shownNow = .checking(source: shown)
            case nil: shownNow = .nothing
            default: shownNow = .other
            }
            let badgeNow = RecordResume.badge(shown: shownNow, pressed: source)
            switch RecordResume.decide(recordingOrStarting: current != nil || starting, badge: badgeNow) {
            case .nothing: trace(.checkSuperseded)
            case .apply:
                let verdict = RecordCheck.decide(offerStale: stale, holder: .browser, tabs: tabs)
                trace(.checked(verdict, stale: stale, tabs: tabs == .callPage ? "call_page" : tabs == .noCallPage ? "no_call_page" : "unknown"))
                applyRecord(verdict, answer: nil, source: source)
            case .start: start(origin: .manual, source: source, offered: true)
            }
        }
    }

    /// The Record question's two answers on the badge.
    private func answerRecordQuestion(_ answer: RecordPrompt.Answer) {
        guard case .recordConfirm(let source) = badge.mode else { return }
        trace(.answered(answer == .record ? .record : .cancel, app: CallPolicy.name(for: source)))
        applyRecord(.ask, answer: answer, source: source)
    }

    private func applyRecord(_ verdict: RecordCheck.Verdict, answer: RecordPrompt.Answer?, source: String) {
        switch RecordPrompt.outcome(verdict: verdict, answer: answer) {
        case .start: start(origin: .manual, source: source, offered: true)
        case .ask: badge.showRecordConfirm(source: source)
        case .backToPrompt: badge.showPrompt(source: source)
        }
    }

    private func dontRecordThisOne() {
        watcher.decline()
        if current?.origin == .auto { stop() } else { badge.hide() }
    }

    /// The prompt's quiet third action: "Don't ask for <App>" is the app's per-app "Don't record"
    /// (reversible in Settings), and this call is done asking.
    private func dontAskForThisApp() {
        guard case .prompt(let source) = badge.mode else { return }
        trace(.answered(.dontAsk, app: CallPolicy.name(for: source)))
        CallPolicy.setMode(.never, for: source, host.defaults)
        watcher.decline()
        badge.hide()
    }

    /// "Allow…" on the Automation badge: the next read is the real one — macOS's own prompt is raised in
    /// context now.
    private func allowBrowserAutomation() {
        guard case .browserConsent(let id) = badge.mode else { return }
        badge.hide()
        watcher.allowBrowserAutomation(id)
    }

    /// "Not now" on the Automation badge: nothing is sent to that browser until it lets the microphone go.
    private func skipBrowserAutomation() {
        guard case .browserConsent(let id) = badge.mode else { return }
        watcher.skipBrowserAutomation(id)
        badge.hide()
    }

    // MARK: detection

    /// Tells the dictation sound mode whether a meeting is being recorded. The call watcher's half is set in `observe`
    /// and cleared when the watcher stops. Limitation: with calls off and nothing recording the watcher does not
    /// run, so a call is not seen; no poller is started just for dictation.
    private func syncCallActivity() { host.callActivity.setRecording(current != nil) }

    private func applyCallMode() {
        let mode = MeetingSettings.callMode(host.defaults)
        // An automatic recording's silence auto-stop needs the watcher even if calls were turned off mid-call.
        if MeetingPolicy.watcherShouldRun(mode: mode, recording: current?.origin) {
            watcher.start()
        } else {
            watcher.stop()
            host.callActivity.setCallSeen(false)
            // A stopped watcher no longer knows which call is live: a recording started by hand must not take the last one
            // it saw for the app of a different call (#530).
            liveCall = nil
            liveCallFresh = false
        }
        // Off means no offers: a prompt or consent badge that is still up must not keep asking.
        if !OfferLifetime.offersAllowed(mode: mode) {
            switch badge.mode {
            case .recording?, .failed?: break
            default: badge.hide()
            }
        }
    }

    /// One poll of the call watcher: the tracker has decided (offer, start, stop); the notices it could not.
    private func observe(_ tick: CallWatcher.Tick) {
        // The call poll runs every 2 s while a prompt or question is up, so an unseen one is noticed like a recording's.
        badge.verifyOnScreen()
        host.callActivity.setCallSeen(tick.call != nil)
        liveCall = tick.call
        liveCallFresh = tick.call != nil && !tick.heldOnly
        if let call = tick.call { lastSource = call.source }
        if tick.browserDenied { host.notify(L10nKey.noticeMeetingBrowserDenied.text) }
        if tick.browserNeedsPermission { host.notify(L10nKey.noticeMeetingBrowserPending.text) }
        // The question on the badge outlives neither its call (a dropout of one poll is not the end), nor the
        // browser's hold on the microphone: OfferLifetime decides, this only draws.
        let offer: OfferLifetime.Offer?
        switch badge.mode {
        case .prompt(let source)?, .recordChecking(let source)?, .recordConfirm(let source)?: offer = .prompt(source: source)
        case .browserConsent(let id)?: offer = .browserConsent(browser: id)
        default: offer = nil
        }
        if case .hide(let why) = offerLife.verdict(now: Date(), offer: offer, liveSource: tick.call?.source, users: tick.users) {
            badge.hide()
            // Taken down without an answer, about a call that may return: asked about again when it does.
            if why.withdrawsOffer { watcher.offerWithdrawn() }
        }
        // A browser holds the microphone and nobody was asked about Automating it: ask in context before the
        // first Apple Event — unless the badge is already serving a prompt or a recording.
        if let id = tick.browserNeedsConsent, badge.mode == nil { badge.showBrowserConsent(browser: id) }
        switch tick.action {
        case .nothing: break
        case .callStarted(let source):
            switch MeetingPolicy.onCallStarted(source: source, global: MeetingSettings.callMode(host.defaults),
                                               picked: CallPolicy.pickedMode(for: source, host.defaults), installing: host.updateInstalling()) {
            case .start:
                trace(.autoStarting(app: CallPolicy.name(for: source)))
                start(origin: .auto, source: source)
            case .prompt:
                promptHolder = tick.call?.bundleID
                trace(.promptShown(app: CallPolicy.name(for: source)))
                badge.showPrompt(source: source)
            case .ignore: trace(.autoIgnored(app: CallPolicy.name(for: source), reason: "mode_never"))
            }
        case .stopRecording:
            host.notify(L10nKey.noticeMeetingCallEnded.text)
            stop()
        }
    }

    /// The one-time consent reminder after the first recording that was offered or started automatically: what is
    /// recorded, and to tell the others. A notification, never a modal alert — a modal waits for a window the user may
    /// not see (another app's full-screen call) and held the recording back (#518). The recording badge's "Copy consent
    /// phrase" button carries the same duty on screen. It never writes the call mode or an app's pick.
    private func noteConsentReminder() {
        guard !MeetingSettings.explained(host.defaults) else { return }
        let text = ConsentReminder.body(retention: MeetingSettings.retention(host.defaults), text: { $0.text })
        // The plate is the reminder, always: it shows whether or not a notification gets through. The notification is an
        // extra for a person looking at another screen. Nothing here counts it as given; only an acknowledgement does.
        _ = badge.showReminder(text) { [weak self] in self?.reminderAcknowledged(plateOK: true, notificationOpened: false) }
        notifier.post(title: L10nKey.meetingRemindTitle.text, body: text, reminder: true)
        // Creating the folder makes macOS ask for Documents access: off the main thread, so the prompt never holds the app.
        let folder = MeetingSettings.folder(host.defaults)
        Task.detached { try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true) }
    }

    /// The only place the reminder is marked given: OK pressed on the plate that showed it (so it was shown), or the
    /// reminder notification opened. A recording that stops, or an app that quits, with the reminder unanswered leaves it
    /// to be asked again at the next recording.
    private func reminderAcknowledged(plateOK: Bool, notificationOpened: Bool) {
        if ConsentReminderFlow.step(plateShown: plateOK, plateOK: plateOK, notificationOpened: notificationOpened) == .explained {
            MeetingSettings.setExplained(host.defaults)
        }
    }

    // MARK: after the call

    /// Follow a meeting through the daemon's steps, then copy it to the notes folder.
    private func track(_ id: String) {
        guard tracking.insert(id).inserted else { return }
        Task { @MainActor in
            defer { tracking.remove(id) }
            let deadline = Date().addingTimeInterval(4 * 3600)
            while Date() < deadline {
                if let info = try? await host.client.meeting(id: id), info.settled {
                    await finished(id: id, status: info)
                    return
                }
                try? await Task.sleep(nanoseconds: 5_000_000_000)
            }
        }
    }

    private func finished(id: String, status: MeetingInfo) async {
        guard let info = try? await host.client.meeting(id: id, withTexts: true) else { return }
        if info.heardNoSystemAudio { host.notify(L10nKey.noticeMeetingNoSystemAudio.text) }
        if info.aecMissing { host.notify(L10nKey.noticeMeetingAECMissing.text) }
        if info.aecFailed { host.notify(L10nKey.noticeMeetingAECFailed.text) }
        switch info.status {
        case .failed:
            host.notify(MeetingFailureNotice.announcement(for: info) ?? L10nKey.meetingFailedGeneric.text)
        case .transcribed where info.notesPending == "model_missing":
            // Not copied yet: the folder gets the transcript and the notes together, once the model is there.
            host.notify(L10nKey.noticeMeetingNotesPending.text)
        case .done, .transcribed:
            let folder = export(info)
            if info.status == .done {
                // A copy that failed has said so; "ready" would contradict it.
                if folder.failed { return }
                ready(folder: folder.dir)
            } else if let sentence = MeetingFailureNotice.announcement(for: info) {
                host.notify(sentence)
            }
        default: break
        }
    }

    /// "Meeting notes are ready", as a notification that opens the folder; the menu's status line carries the same
    /// words when notifications are not allowed (#251).
    private func ready(folder: URL?) {
        let title = L10nKey.noticeMeetingReady.text
        notifier.post(title: title, folder: folder) { [weak self] delivered in
            guard !delivered else { return }
            DispatchQueue.main.async { self?.host.notify(title) }
        }
    }

    /// Copies the meeting into the notes folder through the ledger (`MeetingExporter`) and says what the user must
    /// hear: a copy left alone, a copy that could not be made.
    @discardableResult
    private func export(_ info: MeetingInfo, say: ((String) -> Void)? = nil) -> (dir: URL?, failed: Bool, told: Bool) {
        let say = say ?? { [host] in host.notify($0) }
        let outcome = exporter.export(info)
        switch outcome {
        case .written(let dir), .refreshed(let dir): return (dir, false, false)
        case .keptEdited(let dir):
            say(L10nKey.noticeMeetingCopyKept.text)
            return (dir, false, true)
        case .alreadyExported: return (nil, false, false)
        case .failed(let why):
            say(L10nKey.noticeMeetingFailed.text(why))
            return (nil, true, true)
        }
    }

    /// At launch: follow meetings the daemon is still working on, and copy the
    /// ones that finished while the app was not running.
    private func reconcile() {
        Task { @MainActor in
            guard let list = try? await host.client.meetings() else { return }
            let notesAvailable = host.daemonStatus()?.notes.available == true
            for m in list.prefix(20) {
                switch Reconcile.action(for: m, exported: MeetingSettings.exported(host.defaults), notesAvailable: notesAvailable,
                                        currentID: current?.info.id) {
                case .skip: break
                case .track: track(m.id)
                case .retryNotesThenTrack:
                    try? await host.client.retryMeetingNotes(id: m.id)
                    track(m.id)
                }
            }
        }
    }

    // MARK: speakers

    private func editSpeakers(_ id: String) {
        Task { @MainActor in
            do {
                // The owner counts as a speaker in the daemon's duplicate check; unknown (a failed read) leaves that name to it.
                // Read beside the speakers, so the panel does not wait for a second round trip.
                async let ownerRead = try? await host.client.meeting(id: id)
                var state = try await host.client.speakers(id: id)
                let owner = await ownerRead?.ownerLabel
                let title = recent.first(where: { $0.id == id })?.title ?? ""
                while let draft = SpeakersPrompt.ask(title: title, state: state) {
                    // What the daemon would refuse with a 400 is not sent and is named; the rest of the draft is.
                    let plan = draft.savePlan(against: state, owner: owner)
                    let wasOffer = state.offersSplit
                    guard let answer = try await SpeakersSaveRun.run(
                        plan: plan,
                        send: { try await host.client.editSpeakers(id: id, edits: $0) },
                        followUp: { await afterSpeakersSave(id: id, state: $0) },
                        notify: { host.notify($0) }) else { return }
                    state = answer
                    if !SpeakersSaved.reopens(wasOffer: wasOffer, answer: state) { return }
                }
            } catch {
                log.error("meeting speakers failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
                host.notify(L10nKey.speakersFailed.text(MeetingErrorText.sentence(error, action: .speakers)))
            }
        }
    }

    /// Sends the edits and follows them up. The main window comes through here; the menu's panel runs the same
    /// `SpeakersSaveRun` with its plan.
    func saveSpeakers(id: String, edits: SpeakerEdits) async throws -> SpeakersState {
        try await SpeakersSaveRun.save(edits: edits, notSaved: nil,
                                       send: { try await host.client.editSpeakers(id: id, edits: $0) },
                                       followUp: { await afterSpeakersSave(id: id, state: $0) },
                                       notify: { host.notify($0) })
    }

    /// What follows a save: the copy is stale, and the notes are tracked or the copy is made, decided from the daemon's
    /// answer, never from the shape of the edit. Returns the copy's sentence, which stands in for "saved".
    private func afterSpeakersSave(id: String, state: SpeakersState) async -> String? {
        MeetingSettings.setExportStale(id, true, host.defaults)
        var exportSentence: String?
        if state.notesQueued {
            track(id)
        } else if let info = try? await host.client.meeting(id: id, withTexts: true) {
            // A copy left alone or not made has a sentence to say; it is the notice, "saved" would bury it.
            _ = export(info, say: { exportSentence = $0 })
        }
        return exportSentence
    }

    private func retryVoices(_ id: String) {
        Task { @MainActor in
            do { try await requestVoicesAgain(id: id) } catch {
                host.notify(L10nKey.speakersFailed.text(MeetingErrorText.sentence(error, action: .retryVoices)))
            }
        }
    }

    func requestVoicesAgain(id: String) async throws {
        // The retry transcribes the meeting again: the names typed and the notes already written are made
        // again (#340.2), so it asks first — the menu's row and the window's button both land here. A read
        // that cannot answer asks too: an unneeded question costs a click, a missed one loses the edits.
        let info = try? await host.client.meeting(id: id, withTexts: true)
        let speakers = try? await host.client.speakers(id: id)
        let asks = VoicesRetry.asksFirst(info: info, speakers: speakers)
        guard VoicesRetry.proceeds(asks: asks, confirmed: {
            host.alert(L10nKey.meetingVoicesRetryRedo.text, L10nKey.meetingVoicesRetryRedoWhy.text,
                       [L10nKey.commonRetry.text, L10nKey.commonCancel.text]) == .alertFirstButtonReturn
        }) else { return }
        try await host.client.retryMeetingVoices(id: id)
        // The transcript is written again: the copy in the notes folder is of the old one.
        MeetingSettings.setExportStale(id, true, host.defaults)
        track(id)
    }

    func retryNotes(id: String) async throws {
        try await host.client.retryMeetingNotes(id: id)
        track(id)
    }

    func rename(id: String, title: String) async throws {
        _ = try await host.client.renameMeeting(id: id, title: title)
        // The copy in the notes folder carries the old title in its name and headings. Only a finished `track` copies a
        // meeting flagged stale, and a rename starts none, so a read that fails is tried again here and then said.
        MeetingSettings.setExportStale(id, true, host.defaults)
        // Not awaited: the window's refresh must not wait for the retries (#270).
        Task { await refreshCopy(id) }
    }

    private func refreshCopy(_ id: String) async {
        let client = host.client
        let info = await StaleCopyRefresh.run(read: { try? await client.meeting(id: id, withTexts: true) },
                                              sleep: { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) })
        if let info { export(info) } else { host.notify(L10nKey.noticeMeetingCopyStale.text) }
    }

    func settingsChanged() {
        applyCallMode()
        render()
    }

    func shutDown() {
        isShutDown = true
        // A recording in progress ends the way the Stop button ends it, then everything that watches goes quiet.
        if current != nil { stop() }
        watcher.stop()
        host.callActivity.setCallSeen(false)
        badge.hide()
        tick?.invalidate()
        tick = nil
        if let sleepObserver { NSWorkspace.shared.notificationCenter.removeObserver(sleepObserver) }
        sleepObserver = nil
    }

    // MARK: settings

    private func openFolder() { NotesFolder.open(host.defaults) }

    private func chooseFolder() {
        guard let url = NotesFolder.choose(host.defaults) else { return }
        MeetingSettings.setFolder(url, host.defaults)
    }

    private func askName() {
        let alert = NSAlert()
        alert.messageText = L10nKey.menuMeetingYourName.text
        let field = NSTextField(frame: NSRect(x: 0, y: 0, width: 240, height: 24))
        field.stringValue = MeetingSettings.displayName(host.defaults, fallback: NSFullUserName())
        alert.accessoryView = field
        alert.addButton(withTitle: L10nKey.commonOk.text)
        alert.addButton(withTitle: L10nKey.commonCancel.text)
        NSApp.activate(ignoringOtherApps: true)
        if alert.runModal() == .alertFirstButtonReturn { MeetingSettings.setDisplayName(field.stringValue, host.defaults) }
    }

    private func installModel() {
        Task { @MainActor in
            do { try await host.client.installNotesModel() } catch {
                log.error("meeting notes model failed: \(LogDetail.publicText(error), privacy: .public) \(LogDetail.privateText(error), privacy: .private)")
                host.notify(MeetingErrorText.sentence(error, action: .installModel))
            }
            render()
        }
    }
}
