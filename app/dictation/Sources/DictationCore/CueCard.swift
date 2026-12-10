import AppKit
import Combine

/// The cue card («Шпаргалка»): notes the user wants in front of them during a call.
/// The text lives in defaults under one key, the frame per display UUID the way the
/// plate remembers its spot (`BadgePositions`).
public enum CueCardStore {
    /// One defaults key for the whole note text.
    public static let textKey = "cuecard.text"
    /// The most the card holds. The Settings editor shows `cuecard.limit` while the text
    /// sits at the cap — `cap` cutting a paste there is not a silent truncation.
    public static let textLimit = 20_000

    public static func text(_ d: UserDefaults) -> String { d.string(forKey: textKey) ?? "" }

    /// The cap enforced at the store, so any writer (editor, paste, insert) is cut the same way.
    public static func setText(_ text: String, _ d: UserDefaults) { d.set(cap(text), forKey: textKey) }

    public static func cap(_ text: String) -> String { String(text.prefix(textLimit)) }

    /// The recording-notice line at the end of the notes: on its own line when notes exist,
    /// alone in an empty card. The result obeys the cap like any other text.
    public static func consentAppended(to text: String, line: String) -> String {
        guard !text.isEmpty else { return line }
        return cap(text + (text.hasSuffix("\n") ? "" : "\n") + line)
    }

    /// The body text size, as a step: the card's smaller and larger buttons move it.
    public static let textStepKey = "cuecard.textStep"
    public static let textSizes: [CGFloat] = [13, 15, 17, 20]
    public static let defaultTextStep = 1

    public static func textStep(_ d: UserDefaults) -> Int {
        clampStep((d.object(forKey: textStepKey) as? Int) ?? defaultTextStep)
    }

    public static func setTextStep(_ step: Int, _ d: UserDefaults) { d.set(clampStep(step), forKey: textStepKey) }

    static func clampStep(_ step: Int) -> Int { min(max(step, 0), textSizes.count - 1) }

    /// «Фон шпаргалки»: how strongly the material behind the text is drawn. Only the material fades; the text and the
    /// buttons stay at full strength.
    public static let backgroundKey = "cuecard.backgroundAlpha"
    public static let backgroundRange: ClosedRange<Double> = 0.4...1.0

    public static func background(_ d: UserDefaults) -> Double {
        clampBackground((d.object(forKey: backgroundKey) as? Double) ?? backgroundRange.upperBound)
    }

    public static func setBackground(_ value: Double, _ d: UserDefaults) { d.set(clampBackground(value), forKey: backgroundKey) }

    static func clampBackground(_ value: Double) -> Double {
        min(max(value, backgroundRange.lowerBound), backgroundRange.upperBound)
    }

    /// What the material is drawn at. With Reduce Transparency on, macOS draws the material as an opaque fill and the
    /// slider stands down: a faded opaque fill would let the document behind show through again.
    public static func materialAlpha(stored: Double, reduceTransparency: Bool) -> Double {
        reduceTransparency ? backgroundRange.upperBound : clampBackground(stored)
    }
}

/// The card's legacy per-display frame (`[displayKey: [x, y, width, height]]`). Nothing writes it any more: the first
/// `CueCardSizes.load` reads it once into `cuecard.sizes` and removes it.
public enum CueCardFrames {
    public static let key = "cuecard.frames"

    /// Every well-formed entry. One entry that is not four numbers is skipped on its own: casting the whole dictionary
    /// would read as empty and drop every other display's frame.
    public static func load(_ d: UserDefaults) -> [String: [Double]] {
        guard let raw = d.dictionary(forKey: key) else { return [:] }
        var frames: [String: [Double]] = [:]
        for (display, value) in raw {
            guard let numbers = value as? [Double], numbers.count == 4 else { continue }
            frames[display] = numbers
        }
        return frames
    }
}

/// The card's size, remembered per display UUID: `[displayKey: [width, height]]`. The card has no place of its own
/// any more (the plate's spot is the surface's anchor, `SurfaceGeometry`), so only the size is kept. It replaces
/// `CueCardFrames`: the first `load` reads `cuecard.frames` once into this key and removes the old one.
public enum CueCardSizes {
    public static let key = "cuecard.sizes"

    /// Every well-formed entry; one bad entry is skipped on its own (see `CueCardFrames.load`). Migrates first.
    public static func load(_ d: UserDefaults) -> [String: NSSize] {
        migrate(d)
        return read(d)
    }

    public static func size(for displayKey: String, _ d: UserDefaults) -> NSSize? { load(d)[displayKey] }

    public static func save(_ size: NSSize, for displayKey: String, _ d: UserDefaults) {
        var all = load(d)
        all[displayKey] = size
        write(all, d)
    }

    private static func read(_ d: UserDefaults) -> [String: NSSize] {
        guard let raw = d.dictionary(forKey: key) else { return [:] }
        var sizes: [String: NSSize] = [:]
        for (display, value) in raw {
            guard let n = value as? [Double], n.count == 2 else { continue }
            sizes[display] = NSSize(width: n[0], height: n[1])
        }
        return sizes
    }

    private static func write(_ sizes: [String: NSSize], _ d: UserDefaults) {
        d.set(sizes.mapValues { [Double($0.width), Double($0.height)] }, forKey: key)
    }

    /// `cuecard.frames` -> `cuecard.sizes`, origins dropped. An existing size wins over a migrated one; the old key is
    /// removed whenever it is present, so a second run changes nothing.
    private static func migrate(_ d: UserDefaults) {
        guard d.object(forKey: CueCardFrames.key) != nil else { return }
        var sizes = read(d)
        for (display, f) in CueCardFrames.load(d) where sizes[display] == nil {
            sizes[display] = NSSize(width: f[2], height: f[3])
        }
        write(sizes, d)
        d.removeObject(forKey: CueCardFrames.key)
    }
}

/// Where the card goes on a display and how big it may be. Pure, so it is tested without a panel.
public enum CueCardPlacement {
    public static let defaultSize = NSSize(width: 380, height: 260)
    public static let minSize = NSSize(width: 280, height: 120)
    public static let maxWidth: CGFloat = 560
    /// The tallest the card gets, as a share of the display's usable height.
    public static let maxHeightShare: CGFloat = 0.7
    /// The row's height (the plate's) and the toolbar's: what is above the body and the hints strip in the card.
    public static let rowHeight: CGFloat = 36
    public static let toolbarHeight: CGFloat = 28
    public static let chromeHeight: CGFloat = rowHeight + toolbarHeight
    /// The body keeps at least this much height under the header, whatever the hints strip wants.
    public static let minBodyHeight: CGFloat = 60
    /// The space between the strip and the body.
    public static let stripGap: CGFloat = 2
    /// The preview footer's distance from the card's bottom edge, and from the body above it.
    public static let footerInset: CGFloat = 8
    public static let footerGap: CGFloat = 4
    /// The line of the peek under the plate's row: one line of the strip's text at its own small size.
    public static let peekHeight: CGFloat = 22
    public static let peekTextSize: CGFloat = 12

    /// The hints strip's height: what its text needs, but never so much that the body is left under `minBodyHeight`
    /// once the row, the toolbar, the gap and the footer's reserve (its height, inset and gap) are taken out. What does not fit
    /// scrolls inside the strip.
    public static func hintsHeight(content: CGFloat, card: CGFloat, footer: CGFloat = 0) -> CGFloat {
        min(content, max(0, card - chromeHeight - stripGap - minBodyHeight - footer))
    }
    public static func maxSize(on visible: NSRect) -> NSSize {
        NSSize(width: maxWidth, height: max(minSize.height, (visible.height * maxHeightShare).rounded(.down)))
    }
}

/// What the window server says about the surface's panel: on screen, how opaque, and whether it should be at all (false
/// while the screen is locked or the display asleep).
public typealias PlateProbeState = (onscreen: Bool, alpha: Double, expected: Bool)

/// Owns the surface's one panel (plan 2026-12-09-plate-card-merge): the recording plate, its questions and the cue card
/// are one window. `PlateSurface` decides what is shown; this carries it out. The toggle the global key and the status
/// menu share, and the show that Settings' «Показать шпаргалку» calls, land here.
@MainActor
public final class CueCard: NSObject {
    /// What the card's buttons that lead into Settings run, with the part of the page each is about (the empty card's
    /// button, the transcript's «captions are off», the strip's quiet line); the app opens the main window there.
    public var onOpenSettings: ((SettingsAnchor?) -> Void)?
    /// The row on top of the surface: the meeting controller drives it, the app hands it to `MeetingHost`.
    public let plate: PlateRow
    private let defaults: UserDefaults
    /// The shared live-captions source and the app's own recording: what the card reads in Transcript mode.
    private let captions: LiveCaptionsSource?
    private let recordingID: () -> String?
    /// The live hints: the card is a consumer while it is up, and draws their strip. nil: no hints in this build.
    private let hints: LiveHints?
    private var hintsObserver: AnyCancellable?
    /// The notes last shown, so a refresh that changed them tells the hints session once.
    private var lastNotes: String
    private var follow = CueCardFollow()
    /// The mode as one observable value shared with Settings (`CueCardStore` stays the truth behind it).
    public let preference: CueCardModePreference
    private var captionsObserver: UUID?
    /// How the panel goes on and off the screen. The app orders the real window; a test records the calls instead, so
    /// nothing is drawn on the screen of the person running it.
    private let present: (NSPanel) -> Void
    private let dismiss: (NSPanel) -> Void
    /// The usable area of every display now, and the main one. A test names them, so placement runs with no screen.
    private let screens: () -> [BadgePlacement.Screen]
    private let mainScreen: () -> UInt32?
    /// Moves the panel to a frame, animated unless `reduceMotion`, and calls `completion` once it is there.
    private let animateFrame: (NSPanel, NSRect, _ reduceMotion: Bool, _ completion: @escaping () -> Void) -> Void
    private let reduceMotion: () -> Bool
    private let probe: (NSPanel) -> PlateProbeState
    private let verifyEvery: TimeInterval
    private var watch = PlateWatch()
    private var lastVerified = Date.distantPast
    private var surface = PlateSurface()
    private(set) var panel: CueCardPanel?
    /// The panel is ordered in (a `present` is not yet matched by a `dismiss`).
    private var panelUp = false
    private var observers: [NSObjectProtocol] = []
    /// True while the card itself moves or resizes the panel, so only the user's drags and resizes are remembered. It
    /// spans a whole frame animation.
    private var isPlacing = false
    /// A row change that came in during a frame animation: carried out when it ends (the clock ticks all the time).
    private var rowResizePending = false
    /// The hint shown under the row now (the folded plate's peek), when the clock says it is still new.
    private var peekLine: LiveHint?
    private var peekState = HintPeek()
    private var refreshingPeek = false
    /// The peek's one deadline: armed for the hint that is showing, cancelled when it is replaced and when the plate
    /// stops watching (unfold, mini, hide, the recording's end, hints off).
    private var peekDeadline: (since: TimeInterval, cancel: () -> Void)?
    /// The next time the card opens it starts at the top: true until a card has been opened since the surface last ended.
    private var scrollPending = true
    private let clock: () -> TimeInterval
    private let schedule: (TimeInterval, @escaping @MainActor () -> Void) -> () -> Void
    /// The display the surface is on and where its top-left corner sits on it: what a fold returns to.
    private var placedOn: UInt32?
    private var anchorOffset: Double?
    private var anchorInset: Double?
    private var visible = NSRect.zero
    private var displayKey: String?

    /// What is on the screen now.
    public var presentation: PlateSurface.Presentation { surface.presentation }
    /// Whether the card is unfolded (the status menu's check mark).
    public var isShown: Bool { presentation == .card }

    public convenience init(defaults: UserDefaults = .standard, captions: LiveCaptionsSource? = nil,
                            recordingID: @escaping () -> String? = { nil }, hints: LiveHints? = nil,
                            probe: @escaping (NSPanel) -> PlateProbeState = { _ in (true, 1, true) }) {
        self.init(defaults: defaults, present: { $0.orderFrontRegardless() }, dismiss: { $0.orderOut(nil) },
                  probe: probe, captions: captions, recordingID: recordingID, hints: hints)
    }

    init(defaults: UserDefaults, plate: PlateRow? = nil, present: @escaping (NSPanel) -> Void, dismiss: @escaping (NSPanel) -> Void,
         screens: @escaping () -> [BadgePlacement.Screen] = CueCard.systemScreens,
         mainScreen: @escaping () -> UInt32? = { NSScreen.main.flatMap(PlateDisplay.id) },
         animateFrame: @escaping (NSPanel, NSRect, Bool, @escaping () -> Void) -> Void = CueCard.animate,
         reduceMotion: @escaping () -> Bool = { NSWorkspace.shared.accessibilityDisplayShouldReduceMotion },
         probe: @escaping (NSPanel) -> PlateProbeState = { _ in (true, 1, true) }, verifyEvery: TimeInterval = 2,
         captions: LiveCaptionsSource? = nil, recordingID: @escaping () -> String? = { nil }, hints: LiveHints? = nil,
         now: @escaping () -> TimeInterval = CueCard.monotonicNow,
         schedule: @escaping (TimeInterval, @escaping @MainActor () -> Void) -> () -> Void = CueCard.systemSchedule) {
        self.clock = now
        self.schedule = schedule
        self.defaults = defaults
        self.plate = plate ?? PlateRow()
        self.present = present
        self.dismiss = dismiss
        self.screens = screens
        self.mainScreen = mainScreen
        self.animateFrame = animateFrame
        self.reduceMotion = reduceMotion
        self.probe = probe
        self.verifyEvery = verifyEvery
        self.captions = captions
        self.recordingID = recordingID
        self.hints = hints
        self.lastNotes = CueCardStore.text(defaults)
        self.preference = CueCardModePreference(defaults: defaults)
        super.init()
        captionsObserver = captions?.addObserver { [weak self] _ in self?.captionsChanged() }
        // The switch is flipped from the toolbar or from Settings: the lightbulb and the strip follow either.
        hintsObserver = hints?.$enabled.dropFirst().sink { [weak self] _ in
            DispatchQueue.main.async { MainActor.assumeIsolated { self?.syncFollow(); self?.refreshHints(); self?.refreshPeek() } }
        }
        let plate = self.plate
        plate.onChange = { [weak self] _ in self?.rowChanged() }
        plate.onResize = { [weak self] in self?.rowResized() }
        plate.onToggle = { [weak self] in self?.toggle() }
        plate.onShrink = { [weak self] in self?.change { $0.setMini(true) } }
        plate.onRestore = { [weak self] in self?.change { $0.setMini(false) } }
        plate.onConceal = { [weak self] in self?.conceal() }
        plate.onClose = { [weak self] in self?.hide() }
        plate.onVerify = { [weak self] in self?.verifyOnScreen() }
    }

    deinit {
        for observer in observers {
            NotificationCenter.default.removeObserver(observer)
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    // MARK: what the user and the app ask for

    /// The global key and the status-menu row both call this — one method to mutate. During a recording it folds and
    /// unfolds and never hides; with no recording it opens and hides; from hidden it brings the plate back.
    public func toggle() { change { $0.toggle() } }

    public func show() {
        let wasCard = presentation == .card
        change { $0.show() }
        // Already up (Settings' «Показать шпаргалку» while it shows): the newest text and to the front; the place,
        // the size and the scroll position the user has stay as they are.
        if wasCard, let panel {
            syncFollow()
            refresh()
            PlateWindowSpec.apply(to: panel)
            present(panel)
        }
    }

    /// The card's × (only with no recording): the text, the size and the text size stay. The transcript the card
    /// followed is let go: the next show starts from the recording that runs then.
    public func hide() { change { $0.hide() } }

    /// The mini plate's hide: nothing on screen while the recording runs.
    public func conceal() { change { $0.conceal() } }

    /// The app's recording started or ended: a card that follows the transcript picks it up (or keeps the captions of the
    /// call that just ended).
    public func recordingChanged() {
        hints?.recordingChanged()
        refreshPeek()
        guard isShown else { return }
        syncFollow()
        refresh()
    }

    /// The mode the card shows: the toolbar's segmented control and the Settings picker both land here.
    public func setMode(_ mode: CueCardMode) {
        preference.set(mode)
        syncFollow()
        refresh()
        panel?.card.scrollToStart()
    }

    private func change(_ edit: (inout PlateSurface) -> Void) {
        edit(&surface)
        update(freshContent: false)
    }

    /// The row has new content (a prompt, a recording, an error, nothing): the reducer takes the kind.
    private func rowChanged() {
        surface.setRow(plate.kind)
        update(freshContent: true)
    }

    private func rowResized() {
        guard panelUp else { return }
        if isPlacing {
            rowResizePending = true
            return
        }
        update(freshContent: false)
    }

    // MARK: carrying the presentation out

    private var before = PlateSurface.Presentation.hidden
    /// Bumped by every placement and by a dismissal; a frame animation's completion carries the value it started with.
    private var placementGeneration = 0

    /// Puts the panel in the presentation the reducer says: the row, the card or nothing, at the right frame.
    private func update(freshContent: Bool, animateResize: Bool = false) {
        let previous = before
        let now = surface.presentation
        before = now
        guard now != .hidden else {
            if panelUp, let panel {
                dismiss(panel)
                panelUp = false
            }
            watch = PlateWatch()
            surfaceEnded()
            if previous == .card { follow.reset() }
            syncFollow()
            return
        }
        let panel = self.panel ?? makePanel()
        self.panel = panel
        let wasUp = panelUp
        plate.configure(presentation: now, controls: surface.controls, title: currentMode.title.text)
        panel.card.setBodyVisible(now == .card)
        // Only the folded plate of a recording peeks; the peek's line is set before the frame is measured.
        if !surface.peeks { peekLine = nil }
        panel.card.setPeek(peekLine)
        panel.setAccessibilityLabel(plate.panelLabel ?? currentMode.title.text)
        if now == .card, previous != .card {
            syncFollow()
            refresh()
        }
        let keep = wasUp && (!freshContent || now == .card)
        let target = frame(for: now, keepingPlace: keep, growingFrom: previous == .card && now == .card ? panel.frame.width : nil)
        if let target {
            let unfolds = wasUp && (((previous == .plate || previous == .mini) && now == .card || previous == .card && (now == .plate || now == .mini))
                || animateResize)
            // Each placement has its own generation: only the newest one's completion may set the limits.
            placementGeneration += 1
            let generation = placementGeneration
            isPlacing = true
            if unfolds {
                lift(panel)
                animateFrame(panel, target, reduceMotion()) { [weak self] in
                    MainActor.assumeIsolated { self?.finishPlacing(panel, now, target, generation: generation) }
                }
            } else {
                lift(panel)
                panel.setFrame(target, display: true)
                finishPlacing(panel, now, target, generation: generation)
            }
        }
        // The first card after the surface ended starts at the top; a fold and an unfold of the same content keep the
        // place the user reads at.
        if now == .card, previous != .card, scrollPending {
            scrollPending = false
            panel.card.scrollToStart()
        }
        if now != .card, previous == .card, now != .hidden, !isShown { follow.reset() }
        syncFollow()
        // Level and behaviour are asserted again at every presentation change, not only when the panel was built.
        PlateWindowSpec.apply(to: panel)
        if !wasUp {
            present(panel)
            panelUp = true
        }
        refreshPeek()
    }

    /// The one "surface ended" hook: the panel went away. Everything that belongs to the surface's life and not to a
    /// presentation is dropped here: an animation still running must not touch the next placement, the peek (its line,
    /// its baseline and its deadline) starts clean, and the next card opens at the top.
    private func surfaceEnded() {
        placementGeneration += 1
        isPlacing = false
        rowResizePending = false
        peekLine = nil
        peekState = HintPeek()
        cancelPeekDeadline()
        scrollPending = true
    }

    private func cancelPeekDeadline() {
        peekDeadline?.cancel()
        peekDeadline = nil
    }

    /// The folded plate's peek: the newest hint that arrived while the plate was watching shows under the row for
    /// `HintPeek.duration`; the panel grows by that line (animated, or at once under Reduce Motion) and folds back when
    /// it ends. Asked after every presentation change, every feed change and by its own timer; each time it only
    /// compares the state with the clock.
    private func refreshPeek() {
        guard !refreshingPeek else { return }
        refreshingPeek = true
        defer { refreshingPeek = false }
        let wants = panelUp && surface.peeks && (hints?.isOn ?? false)
        let shown = wants ? hints?.shown() : nil
        let newest = shown?.lines.first
        let time = clock()
        let key = newest.map { HintPeek.Key(session: shown?.session ?? "", seq: $0.seq) }
        peekState.observe(wants: wants, newest: key, now: time)
        let line = wants && peekState.isActive(now: time) ? newest : nil
        let grew = (line != nil) != (peekLine != nil)
        let changed = line != peekLine
        peekLine = line
        if grew {
            update(freshContent: false, animateResize: true)
        } else if changed, let panel {
            panel.card.setPeek(line)
        }
        if let seconds = peekState.remaining(now: time), let since = peekState.since {
            if peekDeadline?.since != since {
                cancelPeekDeadline()
                peekDeadline = (since, schedule(seconds) { [weak self] in self?.refreshPeek() })
            }
        } else {
            cancelPeekDeadline()
        }
    }

    /// The narrowest the card may be: the row's width, held to the display. The one value the expansion and the live
    /// resize limit share (`SurfaceGeometry.widthFloor`).
    private var widthFloor: CGFloat { SurfaceGeometry.widthFloor(rowWidth: plate.rowSize.width, visible: visible) }

    /// The limits that let the panel go from one frame to another: none while it moves.
    private func lift(_ panel: CueCardPanel) {
        panel.contentMinSize = .zero
        panel.contentMaxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
    }

    private func finishPlacing(_ panel: CueCardPanel, _ presentation: PlateSurface.Presentation, _ frame: NSRect, generation: Int) {
        // A completion of a placement that was replaced or dismissed in the meantime does nothing.
        guard generation == placementGeneration else { return }
        // A folded surface is not resizable: its content size is pinned to its frame (the style mask never changes).
        if presentation == .card {
            panel.contentMinSize = NSSize(width: widthFloor, height: CueCardPlacement.minSize.height)
            panel.contentMaxSize = CueCardPlacement.maxSize(on: visible)
        } else {
            panel.contentMinSize = frame.size
            panel.contentMaxSize = frame.size
        }
        isPlacing = false
        if rowResizePending {
            rowResizePending = false
            update(freshContent: false)
        }
    }

    /// Where the panel goes in `presentation`. The row's frame comes from `BadgePlacement.place`, the one placement
    /// function; the card's frame hangs from the same top-left corner (`SurfaceGeometry`). nil when no display exists
    /// (the lid closed): the panel stays where it is until the next change.
    private func frame(for presentation: PlateSurface.Presentation, keepingPlace: Bool, growingFrom width: CGFloat?) -> NSRect? {
        let rowSize = plate.rowSize
        // The peek's line hangs under the row: the folded surface is that much taller, the top-left corner stays.
        let peek: CGFloat = presentation == .plate && peekLine != nil ? CueCardPlacement.peekHeight : 0
        let screens = self.screens()
        guard let spot = BadgePlacement.place(screens: screens, placedOn: keepingPlace ? placedOn : nil, main: mainScreen(),
                                              anchoredOffset: keepingPlace ? anchorOffset : nil,
                                              anchoredInset: keepingPlace ? anchorInset : nil,
                                              saved: BadgePositions.load(defaults), width: Double(rowSize.width),
                                              height: Double(rowSize.height)),
              let screen = screens.first(where: { $0.id == spot.screenID }) else { return nil }
        placedOn = spot.screenID
        anchorOffset = spot.offset
        anchorInset = spot.topInset
        visible = Self.rect(screen)
        displayKey = screen.key
        guard presentation == .card else {
            return SurfaceGeometry.row(anchor: BadgePlacement.Saved(dx: spot.offset, topInset: spot.topInset), rowSize: rowSize,
                                       extra: peek, visible: visible)
        }
        return SurfaceGeometry.card(anchor: BadgePlacement.Saved(dx: spot.offset, topInset: spot.topInset),
                                    storedSize: CueCardSizes.size(for: screen.key, defaults), rowSize: rowSize,
                                    currentWidth: width, visible: visible)
    }

    static func rect(_ screen: BadgePlacement.Screen) -> NSRect {
        NSRect(x: screen.minX, y: screen.minY, width: screen.maxX - screen.minX, height: screen.maxY - screen.minY)
    }

    /// Seconds on the monotonic clock the deadline is scheduled with (a wall-clock jump moves neither).
    nonisolated static func monotonicNow() -> TimeInterval { TimeInterval(DispatchTime.now().uptimeNanoseconds) / 1_000_000_000 }

    nonisolated static func systemSchedule(_ seconds: TimeInterval, _ work: @escaping @MainActor () -> Void) -> () -> Void {
        let item = DispatchWorkItem { MainActor.assumeIsolated { work() } }
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds, execute: item)
        return { item.cancel() }
    }

    nonisolated static func systemScreens() -> [BadgePlacement.Screen] {
        MainActor.assumeIsolated {
            NSScreen.screens.compactMap { screen -> BadgePlacement.Screen? in
                guard let id = PlateDisplay.id(screen) else { return nil }
                let frame = screen.visibleFrame
                return BadgePlacement.Screen(id: id, minX: Double(frame.minX), maxX: Double(frame.maxX), maxY: Double(frame.maxY),
                                             minY: Double(frame.minY), key: PlateDisplay.key(screen) ?? String(id))
            }
        }
    }

    /// 0.25 s ease-out for the unfold and the fold; Reduce Motion sets the frame at once.
    nonisolated static func animate(_ panel: NSPanel, _ frame: NSRect, _ reduceMotion: Bool, _ completion: @escaping () -> Void) {
        MainActor.assumeIsolated {
            guard !reduceMotion else {
                panel.setFrame(frame, display: true)
                completion()
                return
            }
            NSAnimationContext.runAnimationGroup({ context in
                context.duration = 0.25
                context.timingFunction = CAMediaTimingFunction(name: .easeOut)
                panel.animator().setFrame(frame, display: true)
            }, completionHandler: { completion() })
        }
    }

    // MARK: remembering

    /// The user dragged or resized the surface: the display it covers most owns its new place (the row's top-left
    /// corner) and, as the card, its size. Moving it to another screen files both under that screen's UUID.
    private func userMoved() {
        guard !isPlacing, panelUp, let panel else { return }
        let frame = panel.frame
        let centre = NSPoint(x: frame.midX, y: frame.midY)
        guard let screen = screens().first(where: { NSMouseInRect(centre, Self.rect($0), false) }) else { return }
        let dx = frame.minX - screen.minX
        let inset = screen.maxY - frame.maxY
        placedOn = screen.id
        anchorOffset = dx
        anchorInset = inset
        visible = Self.rect(screen)
        displayKey = screen.key
        BadgePositions.save(key: screen.key, dx: dx, topInset: inset, defaults)
        if presentation == .card {
            CueCardSizes.save(NSSize(width: max(frame.width, widthFloor), height: frame.height), for: screen.key, defaults)
        }
    }

    // MARK: visibility

    /// The window server's truth about the surface, asked every few seconds while a row is up (the user changes Space
    /// after it was shown, which is when #517 hid it): a surface that should be up and is not is logged at fault and
    /// escalated by `PlateWatch`: configured and ordered front again; if it is still not there, the owner tells the user
    /// another way (a notification shows over a full-screen Space). Not while the panel is off the screen (the user hid it).
    private func verifyOnScreen() {
        guard plate.mode != nil, panelUp, let panel,
              Date().timeIntervalSince(lastVerified) >= verifyEvery else { return }
        lastVerified = Date()
        let state = probe(panel)
        let detail = "onscreen=\(state.onscreen) alpha=\(state.alpha) policy=\(NSApplication.shared.activationPolicy().rawValue) mode=\(plate.modeName()) presentation=\(presentation)"
        for action in watch.observe(onscreen: state.onscreen && state.alpha >= 1, expected: state.expected) {
            switch action {
            case .log(.missed(let n)): PlateRow.log.fault("plate not visible misses=\(n, privacy: .public) \(detail, privacy: .public)")
            case .log(.recovered): PlateRow.log.notice("plate visible again \(detail, privacy: .public)")
            case .reorder:
                PlateWindowSpec.apply(to: panel)
                present(panel)
            case .tell: plate.onNotVisible?()
            }
        }
    }

    // MARK: the card's content

    /// Tells the shared source what the card wants: the followed meeting, read only while the card is up in Transcript
    /// mode. A surface that is only the plate wants nothing: no hints, no captions.
    private func syncFollow() {
        hints?.setConsumers([.card: isShown, .peek: surface.peeks && (hints?.isOn ?? false)])
        guard let captions else { return }
        guard isShown else {
            captions.setCard(nil)
            return
        }
        let current = recordingID()
        follow.observe(recordingID: current)
        captions.setCard(follow.meeting.map {
            .init(meeting: $0, polling: currentMode == .transcript, recording: $0 == current)
        })
    }

    private func captionsChanged() {
        refreshPeek()
        guard isShown else { return }
        if currentMode == .transcript { refresh() } else { refreshHints() }
    }

    /// The strip and the lightbulb, from what the hints hold now. Cheap: nothing else on the card is touched.
    private func refreshHints() {
        guard let panel, isShown else { return }
        let step = CueCardStore.textStep(defaults)
        panel.card.setHints(hints?.shown() ?? .empty, size: CueCardStore.textSizes[step], on: hints?.isOn ?? false)
    }

    /// The notes, the text size or the background changed: the card on screen shows them in place. The views are the
    /// same ones before and after; nothing is rebuilt per keystroke.
    public func refresh() {
        guard let panel else { return }
        let step = CueCardStore.textStep(defaults)
        let mode = currentMode
        panel.card.setMode(mode)
        if panelUp { plate.configure(presentation: presentation, controls: surface.controls, title: mode.title.text) }
        switch mode {
        case .notes:
            panel.card.show(text: CueCardStore.text(defaults), size: CueCardStore.textSizes[step],
                            canShrink: step > 0, canGrow: step < CueCardStore.textSizes.count - 1)
        case .transcript:
            panel.card.showTranscript(transcript(), size: CueCardStore.textSizes[step], me: ownerName,
                                      them: L10nKey.meetingLiveThem.text,
                                      canShrink: step > 0, canGrow: step < CueCardStore.textSizes.count - 1)
        }
        refreshHints()
        let notes = CueCardStore.text(defaults)
        if notes != lastNotes {
            lastNotes = notes
            hints?.notesChanged()
        }
        panel.card.setMaterialAlpha(CueCardStore.materialAlpha(
            stored: CueCardStore.background(defaults),
            reduceTransparency: NSWorkspace.shared.accessibilityDisplayShouldReduceTransparency))
    }

    /// The stored mode, read through the shared preference so Settings sees what the card shows.
    private var currentMode: CueCardMode {
        preference.reload()
        return preference.mode
    }

    /// The transcript model of the followed meeting, from the shared source.
    func transcript() -> CueCardTranscript {
        let id = follow.meeting
        let current = recordingID()
        return CueCardTranscript.make(feed: id.flatMap { captions?.feeds[$0] }, meeting: id, followed: id != nil,
                                      recording: id != nil && id == current, captionsCopy: MeetingSettings.liveCaptionsCopy(defaults))
    }

    /// The name the transcript gives the microphone: the user's own, "You" when none is set.
    private var ownerName: String {
        let name = (defaults.string(forKey: MeetingSettings.nameKey) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return name.isEmpty ? L10nKey.meetingSpeakerYou.text : name
    }

    /// The toolbar's smaller and larger buttons.
    func changeTextStep(by delta: Int) {
        CueCardStore.setTextStep(CueCardStore.textStep(defaults) + delta, defaults)
        refresh()
    }

    private func makePanel() -> CueCardPanel {
        let panel = CueCardPanel(row: plate)
        let card = panel.card
        card.onSmaller = { [weak self] in self?.changeTextStep(by: -1) }
        card.onLarger = { [weak self] in self?.changeTextStep(by: 1) }
        card.onOpenLive = { [weak self] in self?.plate.onOpenLive?() }
        card.onOpenEditor = { [weak self] in self?.openEditor() }
        card.onOpenSettings = { [weak self] in self?.openSettings($0) }
        card.onMode = { [weak self] in self?.setMode($0) }
        card.onHints = { [weak self] in
            guard let hints = self?.hints else { return }
            hints.setOn(!hints.isOn)
        }
        let centre = NotificationCenter.default
        for name in [NSWindow.didMoveNotification, NSWindow.didResizeNotification] {
            observers.append(centre.addObserver(forName: name, object: panel, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.userMoved() }
            })
        }
        observers.append(NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification, object: nil, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            })
        observers.append(centre.addObserver(forName: NSApplication.didChangeScreenParametersNotification, object: nil,
                                            queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { self?.screensChanged() }
        })
        return panel
    }

    /// A display was plugged, unplugged or changed its size: the surface that is up is placed again on a screen that
    /// still exists (#342.4), the card re-clamped to that screen's limits.
    private func screensChanged() {
        guard panelUp, presentation != .hidden else { return }
        update(freshContent: false)
    }

    /// A button that leads into Settings: the card stays (except the empty card's), so the switch can be flipped and the
    /// result seen at once.
    private func openSettings(_ anchor: SettingsAnchor) { onOpenSettings?(anchor) }

    /// The empty card's button: hides the card and opens the main window on Settings.
    private func openEditor() {
        hide()
        onOpenSettings?(.cueCard)
    }
}
