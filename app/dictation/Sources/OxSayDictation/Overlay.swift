import AppKit
import DictationCore
import os

private let overlayLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "overlay")

/// The pill at the bottom of the screen that shows dictation is happening: a
/// pulsing dot and bars that move with your voice while recording, a spinner
/// while the daemon transcribes, and a short message when something went wrong.
/// It never takes focus, so the paste still goes to the app you were typing in,
/// and it lets clicks through.
@MainActor
final class Overlay {
    private let panel: NSPanel
    private let background: NSVisualEffectView
    private let bars = LevelBarsView(count: 9)
    private let spinner = NSProgressIndicator()
    private let label = NSTextField(labelWithString: L10nKey.pillTranscribing.text)
    private let hint = NSTextField(labelWithString: "esc")
    private let message = NSTextField(wrappingLabelWithString: "")
    /// The words decoded so far while dictating, next to the bars.
    private let liveText = NSTextField(labelWithString: "")
    private let pillSize = NSSize(width: 176, height: 36)
    /// The widest the pill grows for the working label and live text together.
    private let maxWidth: CGFloat = 560
    private var size: NSSize
    private var showingMessage = false
    private var messageTimeout: DispatchWorkItem?
    /// Bumped by every show, so a fade-out that finishes after a new show does
    /// not order the new pill out — and so a pending visibility check can tell
    /// it is about a stale show.
    private var shown = 0
    /// What the current show put up: "listening", "working", "playing" or
    /// "message" — the kind each show/hide log line carries.
    private var kind = "working"
    /// True from a show() until a hide() actually fades the panel out; a
    /// pending visibility check skips the pill a hide has since taken down.
    private var wantsVisible = false
    /// The controller's dictation state, read live. While it is recording or
    /// transcribing the pill belongs to the dictation: a hide() that lands
    /// mid-dictation (a stray finish, a message timeout, a playback ending)
    /// does not take it down — the dictation look is put back instead.
    var dictationState: (() -> DictationState)?
    /// «Показывать пилюлю при диктовке», read live at every show: off keeps the
    /// dictation's own looks ordered out — messages and playback are not gated.
    var showsDictationPill: (() -> Bool)?
    /// Who asked for the pill now up — set inside `show()` from the owner each
    /// show declares. The «Показывать пилюлю» switch and the refused-hide
    /// restore act on the dictation's own pill only; a task pill is left alone.
    private var pillOwner: PillOwner = .transient
    private let playPauseButton = NSButton()
    private let stopButton = NSButton()
    /// "Try Again" next to a failed dictation's error.
    private let retryButton = NSButton(title: "", target: nil, action: nil)
    var onRetry: (() -> Void)?
    /// True while the pill shows playback controls — the only state where it
    /// accepts mouse events. Everywhere else clicks fall through as before.
    private var playing = false
    private var playbackTimer: Timer?
    /// Pause/resume and stop, wired to the audio player by the app delegate.
    var onPlaybackToggle: (() -> Void)?
    var onPlaybackStop: (() -> Void)?
    /// Elapsed, total and paused state, polled while playing.
    var playbackPosition: (() -> (elapsed: TimeInterval, duration: TimeInterval, paused: Bool))?

    init() {
        size = pillSize
        panel = NSPanel(contentRect: NSRect(origin: .zero, size: size),
                        styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        PlateWindowSpec.apply(to: panel, extra: .ignoresCycle)
        panel.backgroundColor = .clear
        panel.isOpaque = false
        panel.hasShadow = true
        panel.ignoresMouseEvents = true
        panel.appearance = NSAppearance(named: .vibrantDark)

        background = NSVisualEffectView(frame: NSRect(origin: .zero, size: size))
        background.material = .hudWindow
        background.blendingMode = .behindWindow
        background.state = .active
        background.maskImage = Overlay.pill(radius: size.height / 2)
        panel.contentView = background

        bars.frame = NSRect(x: 22, y: 0, width: 96, height: size.height)
        bars.autoresizingMask = [.height]
        background.addSubview(bars)

        hint.font = .systemFont(ofSize: 10, weight: .medium)
        hint.textColor = .tertiaryLabelColor
        hint.sizeToFit()
        hint.frame.origin = NSPoint(x: size.width - hint.frame.width - 14, y: (size.height - hint.frame.height) / 2)
        // Pinned to the right edge, centred vertically, while the window resizes.
        hint.autoresizingMask = [.minXMargin, .minYMargin, .maxYMargin]
        background.addSubview(hint)

        spinner.style = .spinning
        spinner.controlSize = .small
        spinner.sizeToFit()
        spinner.frame.origin = NSPoint(x: 18, y: (size.height - spinner.frame.height) / 2)
        background.addSubview(spinner)

        // fixed-width digits: the seconds counter must not resize the pill every tick
        label.font = .monospacedDigitSystemFont(ofSize: 12, weight: .medium)
        label.textColor = .secondaryLabelColor
        label.sizeToFit()
        label.frame.origin = NSPoint(x: spinner.frame.maxX + 8, y: (size.height - label.frame.height) / 2)
        background.addSubview(label)

        message.font = .systemFont(ofSize: 12, weight: .medium)
        message.textColor = .labelColor
        message.maximumNumberOfLines = 3
        message.isHidden = true
        background.addSubview(message)

        liveText.font = .systemFont(ofSize: 12, weight: .medium)
        liveText.textColor = .labelColor
        // The newest words stay visible: the head is what truncates.
        liveText.lineBreakMode = .byTruncatingHead
        liveText.isHidden = true
        background.addSubview(liveText)

        for (button, name, action) in
            [(playPauseButton, "pause.fill", #selector(playbackToggleClicked)),
             (stopButton, "xmark", #selector(playbackStopClicked))] {
            button.isBordered = false
            button.image = NSImage(systemSymbolName: name, accessibilityDescription: nil)
            button.imageScaling = .scaleProportionallyDown
            button.contentTintColor = .secondaryLabelColor
            button.target = self
            button.action = action
            button.frame = NSRect(x: 0, y: (size.height - 20) / 2, width: 20, height: 20)
            button.isHidden = true
            background.addSubview(button)
        }
        retryButton.bezelStyle = .rounded
        retryButton.controlSize = .small
        retryButton.font = .systemFont(ofSize: NSFont.smallSystemFontSize)
        retryButton.target = self
        retryButton.action = #selector(retryClicked)
        retryButton.isHidden = true
        background.addSubview(retryButton)
        // #306.2: a check the lock or a sleeping display skipped runs once more when the screen is back.
        let wake: @Sendable (Notification) -> Void = { [weak self] _ in MainActor.assumeIsolated { self?.screenCameBack() } }
        screenObservers = [
            NSWorkspace.shared.notificationCenter.addObserver(forName: NSWorkspace.screensDidWakeNotification, object: nil, queue: .main, using: wake),
            DistributedNotificationCenter.default().addObserver(forName: Notification.Name("com.apple.screenIsUnlocked"), object: nil, queue: .main, using: wake),
        ]
    }

    /// Observers of the unlock and the display wake, held for the overlay's life.
    private var screenObservers: [NSObjectProtocol] = []
    /// The show whose visibility check the lock or a sleeping display skipped.
    private var recheck = PillRecheck()
    private var watch = PlateWatch()

    /// The screen unlocked or a display woke: the skipped check of the pill still up runs once, after the window
    /// server has had its 250 ms to put the window back.
    private func screenCameBack() {
        let expected = shown
        guard recheck.resume(show: expected, wantsVisible: wantsVisible) else { return }
        let ownerAtShow = owner
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.25) { [weak self] in
            self?.checkVisible(expected: expected, owner: ownerAtShow)
        }
    }

    /// Counts the times a new owner took the pill (listening, working,
    /// playing, a message). An owner that must clear only its own text keeps
    /// the count from when it showed it and clears while the count still stands.
    private(set) var owner = 0

    /// Recording: bars "breathe" in grey until the first sound arrives.
    /// `who` declares whether the dictation itself or a task borrowing the
    /// look asked — only the dictation's shows are gated.
    func showListening(owner who: PillOwner) {
        owner += 1
        kind = "listening"
        leaveMessage()
        leavePlaying()
        bars.reset()
        bars.isHidden = false
        spinner.stopAnimation(nil)
        spinner.isHidden = true
        label.isHidden = true
        // A suppressed show starts no timer: the bars run only while the pill
        // is on screen, and start again when a restore orders it back in.
        if show(owner: who) == .orderIn { bars.start() }
    }

    /// `who` declares whether the dictation itself or a task borrowing the
    /// look asked — only the dictation's shows are gated.
    func showWorking(owner who: PillOwner) {
        owner += 1
        kind = "working"
        leaveMessage()
        leavePlaying()
        bars.stop()
        bars.isHidden = true
        spinner.isHidden = false
        label.isHidden = false
        setWorkingText(L10nKey.pillTranscribing.text)
        if show(owner: who) == .orderIn { spinner.startAnimation(nil) }
    }

    /// While transcribing: the elapsed time, and why it takes long once it does.
    /// The pill widens to fit, up to a limit, and stays centred.
    func setWorkingText(_ text: String) {
        guard !label.isHidden else { return }
        label.stringValue = text
        label.sizeToFit()
        relayout()
    }

    /// The committed text while dictating, next to the bars or the spinner; the
    /// pill widens smoothly and the text truncates at the head. Empty text is
    /// the compact pill again.
    func setLiveText(_ text: String) {
        guard !showingMessage else { return }
        liveText.stringValue = text
        liveText.isHidden = text.isEmpty
        relayout()
    }

    /// Lays the live text out after the controls (bars while listening, spinner
    /// and label while working) and before the esc hint, growing the pill up to
    /// maxWidth and keeping its horizontal centre.
    private func relayout() {
        guard !showingMessage else { return }
        let liveX: CGFloat
        var width: CGFloat
        let hintRoom = hint.isHidden ? 0 : hint.frame.width + 8
        if !bars.isHidden {
            liveX = bars.frame.maxX + 8
            width = pillSize.width
        } else {
            label.frame.origin = NSPoint(x: spinner.frame.maxX + 8, y: (size.height - label.frame.height) / 2)
            liveX = label.frame.maxX + 8
            width = min(520, max(pillSize.width, ceil(label.frame.maxX) + hintRoom + 14))
        }
        if !liveText.isHidden {
            liveText.sizeToFit()
            let room = max(0, maxWidth - liveX - hintRoom - 14)
            liveText.frame = NSRect(x: liveX, y: (size.height - liveText.frame.height) / 2,
                                    width: min(ceil(liveText.frame.width), room), height: liveText.frame.height)
            width = liveX + liveText.frame.width + hintRoom + 14
        }
        if width != size.width {
            resize(to: NSSize(width: width, height: pillSize.height), animated: true)
        }
    }

    /// Dictation is over. A message on screen stays until it times out.
    func finish() {
        if !showingMessage { hide() }
    }

    /// «Показывать пилюлю при диктовке» moved in Settings: while a dictation
    /// runs its look is put back — through the same gate as every show, so a
    /// pill that is up comes down at once and an allowed one comes back. While
    /// nothing dictates there is nothing of the dictation's up, and a message
    /// keeps its few seconds.
    func dictationPillSettingChanged() {
        guard !showingMessage, pillOwner == .dictation,
              let state = dictationState?(), let look = PillDictationLook(dictation: state) else { return }
        restoreDictationLook(look)
    }

    /// Speaking: the pill turns into playback controls — a pause/resume button,
    /// the position counter and a stop button. This is the only state that
    /// takes mouse events; dictation keeps passing clicks through.
    func showPlaying() {
        owner += 1
        kind = "playing"
        leaveMessage()
        leavePlaying()
        playing = true
        bars.stop()
        bars.isHidden = true
        spinner.stopAnimation(nil)
        spinner.isHidden = true
        label.isHidden = false
        hint.isHidden = true
        playPauseButton.isHidden = false
        stopButton.isHidden = false
        panel.ignoresMouseEvents = false
        show(owner: .transient)
        tickPlayback()
        let timer = Timer(timeInterval: 0.25, repeats: true) { [weak self] _ in MainActor.assumeIsolated { self?.tickPlayback() } }
        RunLoop.main.add(timer, forMode: .common)
        playbackTimer = timer
    }

    /// Playback is over or cancelled; other states hide through finish().
    func finishPlaying() {
        guard playing else { return }
        leavePlaying()
        hide()
    }

    /// The esc hint is only honest where esc is wired — dictation. Speaking
    /// has no key equivalent, so the hint hides instead of lying.
    func setHintHidden(_ hidden: Bool) {
        hint.isHidden = hidden
    }

    /// Tears the playback state down: controls away, clicks fall through again.
    private func leavePlaying() {
        playing = false
        playbackTimer?.invalidate()
        playbackTimer = nil
        playPauseButton.isHidden = true
        stopButton.isHidden = true
        panel.ignoresMouseEvents = true
    }

    @objc private func retryClicked() {
        onRetry?()
    }

    @objc private func playbackToggleClicked() {
        onPlaybackToggle?()
        tickPlayback()
    }

    @objc private func playbackStopClicked() {
        onPlaybackStop?()
    }

    /// Polls the player for position and paused state, keeping the counter and
    /// the pause/resume glyph current; resizes only when the text changes.
    private func tickPlayback() {
        guard playing, let position = playbackPosition?() else { return }
        label.stringValue = "\(Overlay.clock(position.elapsed)) / \(Overlay.clock(position.duration))"
        label.sizeToFit()
        let icon = position.paused ? "play.fill" : "pause.fill"
        playPauseButton.image = NSImage(systemSymbolName: icon, accessibilityDescription: nil)
        playPauseButton.frame.origin = NSPoint(x: 18, y: playPauseButton.frame.minY)
        label.frame.origin = NSPoint(x: playPauseButton.frame.maxX + 8,
                                     y: (size.height - label.frame.height) / 2)
        stopButton.frame.origin = NSPoint(x: label.frame.maxX + 12, y: stopButton.frame.minY)
        let width = max(pillSize.width, ceil(stopButton.frame.maxX) + 14)
        if width != size.width {
            resize(to: NSSize(width: width, height: pillSize.height))
        }
    }

    private static func clock(_ seconds: TimeInterval) -> String {
        let total = max(0, Int(seconds.rounded()))
        return String(format: "%d:%02d", total / 60, total % 60)
    }

    /// Asked when a message's few seconds are up, before the pill hides: true
    /// means the app has shown another pill in its place.
    var onMessageExpired: (() -> Bool)?

    /// Says what went wrong (or where the text went) for a few seconds.
    /// `offersRetry` adds "Try Again" beside the text; the pill takes clicks only while it shows that button.
    func showMessage(_ text: String, offersRetry: Bool = false) {
        owner += 1
        kind = "message"
        leavePlaying()
        bars.stop()
        bars.isHidden = true
        spinner.stopAnimation(nil)
        spinner.isHidden = true
        label.isHidden = true
        hint.isHidden = true
        liveText.stringValue = ""
        liveText.isHidden = true
        message.stringValue = text
        message.isHidden = false
        let maxText: CGFloat = 420
        message.preferredMaxLayoutWidth = maxText
        let fit = message.sizeThatFits(NSSize(width: maxText, height: 200))
        retryButton.title = L10nKey.commonRetry.text
        retryButton.sizeToFit()
        retryButton.isHidden = !offersRetry
        panel.ignoresMouseEvents = !offersRetry
        let buttonRoom = offersRetry ? retryButton.frame.width + 10 : 0
        resize(to: NSSize(width: max(pillSize.width, ceil(fit.width) + 40 + buttonRoom), height: max(pillSize.height, ceil(fit.height) + 18)))
        message.frame = NSRect(x: 20, y: (size.height - ceil(fit.height)) / 2, width: ceil(fit.width), height: ceil(fit.height))
        retryButton.frame.origin = NSPoint(x: size.width - retryButton.frame.width - 14, y: (size.height - retryButton.frame.height) / 2)
        showingMessage = true
        show(owner: .transient)
        messageTimeout?.cancel()
        let timeout = DispatchWorkItem { [weak self] in
            guard let self else { return }
            self.showingMessage = false
            // The app may put its own pill back (an install still running).
            if self.onMessageExpired?() == true { return }
            self.hide()
        }
        messageTimeout = timeout
        // Long text needs more than the flat few seconds (the Russian remote-clipboard notice fills all three lines).
        var seconds = PillTiming.messageSeconds(characters: text.count)
        if offersRetry { seconds = max(seconds, PillTiming.retryMessageSeconds) }
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds, execute: timeout)
    }

    private func leaveMessage() {
        messageTimeout?.cancel()
        messageTimeout = nil
        showingMessage = false
        message.isHidden = true
        retryButton.isHidden = true
        panel.ignoresMouseEvents = true
        hint.isHidden = false
        resize(to: pillSize)
    }

    /// Resizes the panel around its horizontal centre; animated while visible,
    /// so live text grows the pill smoothly instead of snapping.
    private func resize(to newSize: NSSize, animated: Bool = false) {
        guard newSize != size else { return }
        size = newSize
        if panel.isVisible {
            let frame = NSRect(x: panel.frame.midX - newSize.width / 2, y: panel.frame.minY,
                               width: newSize.width, height: newSize.height)
            // One path for every visible resize, through the animator: a snap is a zero-duration animation, which
            // replaces a grow still in flight. A plain setFrame beside an animator-driven one leaves the final width to
            // whichever writes last (#191.5), as show() does for alpha.
            // setFrame(_:display:animate:) spends the animation on the main thread — on every live-text update that
            // stalls the run loop. The animator inside a group lets the window server drive it.
            NSAnimationContext.runAnimationGroup { context in
                context.duration = PillTiming.resizeSeconds(animated: animated)
                panel.animator().setFrame(frame, display: true)
            }
            // A snap also lands synchronously, the next line of the caller reads the frame.
            if !animated { panel.setFrame(frame, display: true) }
        } else {
            panel.setContentSize(newSize)
        }
        // The content view, the bars and the esc hint follow the window by
        // their autoresizing masks, frame by frame as it animates: laying them
        // out for newSize here would put the hint outside the still-small
        // window (clipped) for the 150 ms of a grow.
        background.maskImage = Overlay.pill(radius: min(size.height, pillSize.height) / 2)
    }

    private func hide() {
        if pillOwner != .task, let state = dictationState?(), let look = PillDictationLook(dictation: state) {
            // A hide landing mid-dictation must not take the dictation's own
            // pill — it belongs to the dictation until the key is up. Put the
            // dictation look back instead of fading out — before anything is
            // wiped, so the words decoded so far do not flicker away and back.
            // A task's pill is not the dictation's: the hide takes it down.
            overlayLog.error("overlay hide during dictation: re-showing kind=\(String(describing: look), privacy: .public) owner=\(self.owner, privacy: .public)")
            restoreDictationLook(look)
            return
        }
        leavePlaying()
        bars.stop()
        spinner.stopAnimation(nil)
        liveText.stringValue = ""
        liveText.isHidden = true
        overlayLog.notice("overlay hide kind=\(self.kind, privacy: .public) owner=\(self.owner, privacy: .public)")
        wantsVisible = false
        let fading = shown
        NSAnimationContext.runAnimationGroup({ context in
            context.duration = 0.15
            panel.animator().alphaValue = 0
        }, completionHandler: { [weak self] in
            MainActor.assumeIsolated {
                guard let self, self.shown == fading else { return }
                self.panel.orderOut(nil)
                self.watch = PlateWatch()
            }
        })
    }

    /// The dictation's look put back — the way a refused hide, a task pill
    /// ending mid-dictation and the «Показывать пилюлю» flip restore it.
    private func restoreDictationLook(_ look: PillDictationLook) {
        switch look {
        case .listening: showListening(owner: .dictation)
        case .working: showWorking(owner: .dictation)
        }
    }

    /// From the microphone, any thread.
    nonisolated func setLevels(_ levels: [Float]) {
        DispatchQueue.main.async { [bars] in bars.target(levels) }
    }

    // Bottom centre of a screen, above the Dock: the pointer's when the pill
    // appears, the pill's own while it only changes width.
    private func recentre(on current: NSScreen? = nil) {
        let mouse = NSEvent.mouseLocation
        let screen = current ?? NSScreen.screens.first { NSMouseInRect(mouse, $0.frame, false) } ?? NSScreen.main
        if let visible = screen?.visibleFrame {
            panel.setFrameOrigin(NSPoint(x: visible.midX - size.width / 2, y: visible.minY + 24))
        }
    }

    /// Runs the gate: the verdict DictationCore returns is applied verbatim —
    /// `.orderIn` puts the panel up, `.orderOut` takes it down and nothing
    /// else runs. The shows that animate read the verdict back.
    @discardableResult
    private func show(owner who: PillOwner) -> PillOrder {
        shown += 1
        pillOwner = who
        // «Показывать пилюлю при диктовке» gates only the shows the dictation
        // itself asked for: a task's borrowed working look (install,
        // handshake, studio, update check, "Speaking…"), a message or
        // playback always order in — whatever the dictation state.
        let verdict = PillOwnership.order(owner: who, pillShown: showsDictationPill?() ?? true)
        guard verdict == .orderIn else {
            wantsVisible = false
            panel.orderOut(nil)
            watch = PlateWatch()
            overlayLog.notice("overlay show suppressed: pill hidden kind=\(self.kind, privacy: .public) owner=\(self.owner, privacy: .public)")
            return verdict
        }
        wantsVisible = true
        recentre()
        // Deterministic: an alpha animation still in flight (a fade-out that a
        // new show is superseding) is cut short by a zero-duration animation to
        // alpha 1, then alpha is set synchronously. panel.alphaValue is never
        // read to decide anything — it is stale while animations run.
        NSAnimationContext.runAnimationGroup { context in
            context.duration = 0
            panel.animator().alphaValue = 1
        }
        panel.alphaValue = 1
        PlateWindowSpec.apply(to: panel, extra: .ignoresCycle)
        panel.orderFrontRegardless()
        panel.invalidateShadow()
        overlayLog.notice("overlay show kind=\(self.kind, privacy: .public) owner=\(self.owner, privacy: .public)")
        let expected = shown
        let ownerAtShow = owner
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.25) { [weak self] in
            self?.checkVisible(expected: expected, owner: ownerAtShow)
        }
        return verdict
    }

    /// The window server's truth about the pill's own window, ~250 ms after a show: a panel that should be up but is
    /// not onscreen or not opaque is logged at fault (with the activation policy) and re-configured and shown front
    /// again by `PlateWatch`, then checked again.
    private func checkVisible(expected: Int, owner ownerAtShow: Int) {
        guard shown == expected, wantsVisible else { return }
        // A pill cannot be onscreen while the display sleeps or the screen is locked: that is not a fault, and a
        // self-heal would fight the lock.
        guard PlateProbe.expectsOnscreen(panel) else {
            overlayLog.notice("overlay check skipped: screen locked or display asleep owner=\(ownerAtShow, privacy: .public)")
            recheck.skipped(show: expected)
            return
        }
        let server = PlateProbe.state(panel)
        let frame = NSStringFromRect(panel.frame)
        let visibleFrame = (NSScreen.screens.first { $0.frame.intersects(panel.frame) } ?? NSScreen.main)
            .map { NSStringFromRect($0.visibleFrame) } ?? "none"
        let policy = PlateProbe.policy()
        let detail = "owner=\(ownerAtShow) onscreen=\(server.onscreen) alpha=\(server.alpha) frame=\(frame) visible_frame=\(visibleFrame) policy=\(policy)"
        var again = false
        for action in watch.observe(onscreen: server.onscreen && server.alpha >= 1, expected: true) {
            switch action {
            case .log(.missed): overlayLog.fault("overlay not visible \(detail, privacy: .public)")
            case .log(.recovered): overlayLog.notice("overlay visible again \(detail, privacy: .public)")
            case .reorder:
                PlateWindowSpec.apply(to: panel, extra: .ignoresCycle)
                panel.alphaValue = 1
                recentre()
                panel.orderFrontRegardless()
                again = true
            case .tell: overlayLog.fault("overlay not visible after self-heal \(detail, privacy: .public)")
            }
        }
        if server.onscreen && server.alpha >= 1 { overlayLog.notice("overlay check \(detail, privacy: .public)") }
        if again {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.25) { [weak self] in
                self?.checkVisible(expected: expected, owner: ownerAtShow)
            }
        }
    }

    private static func pill(radius: CGFloat) -> NSImage {
        let edge = radius * 2 + 1
        let image = NSImage(size: NSSize(width: edge, height: edge), flipped: false) { rect in
            NSColor.black.setFill()
            NSBezierPath(roundedRect: rect, xRadius: radius, yRadius: radius).fill()
            return true
        }
        image.capInsets = NSEdgeInsets(top: radius, left: radius, bottom: radius, right: radius)
        image.resizingMode = .stretch
        return image
    }
}

/// A red dot and a row of bars. Bar heights ease toward the latest microphone
/// levels at 30 frames a second; before the first level arrives they breathe
/// in grey, so a microphone that has not started yet does not look like silence.
final class LevelBarsView: NSView {
    private let count: Int
    private var shown: [CGFloat]
    private var wanted: [CGFloat]
    private var heard = false
    private var timer: Timer?
    private var tick: CGFloat = 0

    init(count: Int) {
        self.count = count
        shown = Array(repeating: 0, count: count)
        wanted = Array(repeating: 0, count: count)
        super.init(frame: .zero)
    }

    required init?(coder: NSCoder) { fatalError("not used") }

    func reset() {
        heard = false
        shown = Array(repeating: 0, count: count)
        wanted = Array(repeating: 0, count: count)
        tick = 0
        needsDisplay = true
    }

    func target(_ levels: [Float]) {
        guard timer != nil else { return } // a late level after the recording ended
        heard = true
        for i in 0..<min(count, levels.count) { wanted[i] = CGFloat(levels[i]) }
    }

    func start() {
        stop()
        let timer = Timer(timeInterval: 1.0 / 30, repeats: true) { [weak self] _ in self?.step() }
        RunLoop.main.add(timer, forMode: .common)
        self.timer = timer
    }

    func stop() {
        timer?.invalidate()
        timer = nil
    }

    private func step() {
        tick += 1
        for i in 0..<count { shown[i] += (wanted[i] - shown[i]) * 0.35 }
        needsDisplay = true
    }

    override func draw(_ dirtyRect: NSRect) {
        let midY = bounds.midY
        // Pulsing dot: recording is on.
        let pulse = 0.55 + 0.45 * (0.5 + 0.5 * sin(tick / 30 * 2 * .pi * 0.8))
        NSColor.systemRed.withAlphaComponent(pulse).setFill()
        NSBezierPath(ovalIn: NSRect(x: 0, y: midY - 4, width: 8, height: 8)).fill()

        let barWidth: CGFloat = 4, gap: CGFloat = 3, maxHeight: CGFloat = 18, minHeight: CGFloat = 3
        var x: CGFloat = 20
        for i in 0..<count {
            let height: CGFloat
            let color: NSColor
            if heard {
                height = minHeight + pow(shown[i], 0.7) * (maxHeight - minHeight)
                color = .white
            } else {
                // Waiting for the microphone: a slow wave from the centre out.
                let distance = abs(CGFloat(i) - CGFloat(count - 1) / 2)
                let wave = 0.5 + 0.5 * sin(tick / 30 * 2 * .pi * 1.1 - distance * 0.6)
                height = 4 + 4 * wave
                color = NSColor.white.withAlphaComponent(0.25 + 0.3 * wave)
            }
            color.setFill()
            let rect = NSRect(x: x, y: midY - height / 2, width: barWidth, height: height)
            NSBezierPath(roundedRect: rect, xRadius: barWidth / 2, yRadius: barWidth / 2).fill()
            x += barWidth + gap
        }
    }
}
