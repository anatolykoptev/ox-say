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

/// The card's frame, remembered per display UUID: one defaults key holding a
/// `[displayKey: [x, y, width, height]]` dictionary — the shape `BadgePositions` uses.
public enum CueCardFrames {
    public static let key = "cuecard.frames"

    /// Every well-formed entry. One entry that is not four numbers is skipped on its own: casting the whole dictionary
    /// would read as empty, and the next save would then drop every other display's frame.
    public static func load(_ d: UserDefaults) -> [String: [Double]] {
        guard let raw = d.dictionary(forKey: key) else { return [:] }
        var frames: [String: [Double]] = [:]
        for (display, value) in raw {
            guard let numbers = value as? [Double], numbers.count == 4 else { continue }
            frames[display] = numbers
        }
        return frames
    }

    public static func frame(for displayKey: String, _ d: UserDefaults) -> NSRect? {
        guard let v = load(d)[displayKey], v.count == 4 else { return nil }
        return NSRect(x: v[0], y: v[1], width: v[2], height: v[3])
    }

    public static func save(_ frame: NSRect, for displayKey: String, _ d: UserDefaults) {
        var all = load(d)
        all[displayKey] = [frame.origin.x, frame.origin.y, frame.width, frame.height]
        d.set(all, forKey: key)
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
    /// The default card's top edge sits this far under the top of the usable area, clear of the plate's row.
    public static let topGap: CGFloat = 56
    /// The header row: what a collapsed card folds to.
    public static let headerHeight: CGFloat = 28
    /// The body keeps at least this much height under the header, whatever the hints strip wants.
    public static let minBodyHeight: CGFloat = 60
    /// The space between the strip and the body.
    public static let stripGap: CGFloat = 2
    /// The preview footer's distance from the card's bottom edge, and from the body above it.
    public static let footerInset: CGFloat = 8
    public static let footerGap: CGFloat = 4

    /// The hints strip's height: what its text needs, but never so much that the body is left under `minBodyHeight`
    /// once the header, the gap and the footer's reserve (its height, inset and gap) are taken out. What does not fit
    /// scrolls inside the strip.
    public static func hintsHeight(content: CGFloat, card: CGFloat, footer: CGFloat = 0) -> CGFloat {
        min(content, max(0, card - headerHeight - stripGap - minBodyHeight - footer))
    }
    /// How much of a remembered frame must still be visible to be taken back.
    static let minimumOverlap = 60.0

    public static func maxSize(on visible: NSRect) -> NSSize {
        NSSize(width: maxWidth, height: max(minSize.height, (visible.height * maxHeightShare).rounded(.down)))
    }

    /// The remembered frame when it still overlaps the screen enough, else the default place: top-centre, under the
    /// plate, so the reading eye line stays near the camera. A remembered size outside this display's limits (saved on
    /// a taller display, or before a resolution change) is brought inside them, keeping its top-left corner.
    public static func frame(saved: NSRect?, on visible: NSRect) -> NSRect {
        guard let saved else { return topCentre(on: visible) }
        let limit = maxSize(on: visible)
        let size = NSSize(width: min(max(saved.width, minSize.width), limit.width),
                          height: min(max(saved.height, minSize.height), limit.height))
        let clamped = NSRect(x: saved.minX, y: saved.maxY - size.height, width: size.width, height: size.height)
        let onScreen = clamped.intersection(visible)
        guard onScreen.width >= minimumOverlap, onScreen.height >= minimumOverlap else { return topCentre(on: visible) }
        return clamped
    }

    static func topCentre(on visible: NSRect) -> NSRect {
        let size = NSSize(width: min(defaultSize.width, visible.width - 40),
                          height: min(defaultSize.height, visible.height - topGap - 20))
        return NSRect(origin: NSPoint(x: (visible.midX - size.width / 2).rounded(), y: visible.maxY - topGap - size.height),
                      size: size)
    }

    /// Folding keeps the top-left corner: the strip is the header row, as wide as the card.
    public static func collapsed(from frame: NSRect) -> NSRect {
        NSRect(x: frame.minX, y: frame.maxY - headerHeight, width: frame.width, height: headerHeight)
    }

    /// Unfolding restores the earlier size under the strip's current top-left corner (the strip may have been dragged).
    public static func expanded(strip: NSRect, size: NSSize) -> NSRect {
        NSRect(x: strip.minX, y: strip.maxY - size.height, width: size.width, height: size.height)
    }
}

/// Owns the card's one panel: the toggle the global key and the status-menu row share, and the show that Settings'
/// «Показать шпаргалку» calls.
@MainActor
public final class CueCard: NSObject {
    /// What the empty card's button runs; the app points it at the Settings section.
    public var onOpenEditor: (() -> Void)?
    /// What the transcript's «captions are off» button runs; the app points it at the Settings section.
    public var onOpenSettings: (() -> Void)?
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
    /// The display a moved or resized panel is filed under: the UUID of the screen it is on. A test names one, so the
    /// remembering runs the same with no screen attached.
    private let displayKey: (NSPanel) -> String?
    private(set) var panel: CueCardPanel?
    private var observers: [NSObjectProtocol] = []
    /// True while the card itself moves or resizes the panel, so only the user's drags and resizes are remembered.
    private var isPlacing = false
    /// The size to come back to after a fold; nil while the card is unfolded.
    private var unfoldedSize: NSSize?
    /// Whether the card is on screen.
    public private(set) var isShown = false

    public convenience init(defaults: UserDefaults = .standard, captions: LiveCaptionsSource? = nil,
                            recordingID: @escaping () -> String? = { nil }, hints: LiveHints? = nil) {
        self.init(defaults: defaults, present: { $0.orderFrontRegardless() }, dismiss: { $0.orderOut(nil) },
                  captions: captions, recordingID: recordingID, hints: hints)
    }

    init(defaults: UserDefaults, present: @escaping (NSPanel) -> Void, dismiss: @escaping (NSPanel) -> Void,
         displayKey: @escaping (NSPanel) -> String? = { ($0.screen ?? NSScreen.main).flatMap(PlateDisplay.key) },
         captions: LiveCaptionsSource? = nil, recordingID: @escaping () -> String? = { nil }, hints: LiveHints? = nil) {
        self.defaults = defaults
        self.present = present
        self.dismiss = dismiss
        self.displayKey = displayKey
        self.captions = captions
        self.recordingID = recordingID
        self.hints = hints
        self.lastNotes = CueCardStore.text(defaults)
        self.preference = CueCardModePreference(defaults: defaults)
        super.init()
        captionsObserver = captions?.addObserver { [weak self] _ in self?.captionsChanged() }
        // The switch is flipped from the header or from Settings: the lightbulb and the strip follow either.
        hintsObserver = hints?.$enabled.dropFirst().sink { [weak self] _ in
            DispatchQueue.main.async { MainActor.assumeIsolated { self?.refreshHints() } }
        }
    }

    deinit {
        for observer in observers {
            NotificationCenter.default.removeObserver(observer)
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    /// The global key and the status-menu row both call this — one method to mutate.
    public func toggle() {
        if isShown { hide() } else { show() }
    }

    public func show() {
        // Already up (Settings' «Показать шпаргалку» while it shows): the newest text and to the front; the place,
        // the fold and the scroll position the user has stay as they are.
        if isShown, let panel {
            syncFollow()
            refresh()
            PlateWindowSpec.apply(to: panel)
            present(panel)
            return
        }
        let panel = self.panel ?? makePanel()
        self.panel = panel
        // A fold lasts until the card is hidden: every show opens the whole card, at the top of the notes.
        if unfoldedSize != nil { setCollapsed(false) }
        isShown = true
        syncFollow()
        refresh()
        place(panel)
        panel.card.scrollToStart()
        // Re-applying the spec at every show picks up a hide-from-share flip made while hidden.
        PlateWindowSpec.apply(to: panel)
        present(panel)
    }

    /// The close button and the key both land here: the text, the frame and the text size stay. The transcript the card
    /// followed is let go: the next show starts from the recording that runs then.
    public func hide() {
        if let panel { dismiss(panel) }
        isShown = false
        follow.reset()
        syncFollow()
    }

    /// The app's recording started or ended: a card that follows the transcript picks it up (or keeps the captions of the
    /// call that just ended).
    public func recordingChanged() {
        hints?.recordingChanged()
        guard isShown else { return }
        syncFollow()
        refresh()
    }

    /// The mode the card shows: the header's segmented control and the Settings picker both land here.
    public func setMode(_ mode: CueCardMode) {
        preference.set(mode)
        syncFollow()
        refresh()
        panel?.card.scrollToStart()
    }

    /// Tells the shared source what the card wants: the followed meeting, read only while the card is up in Transcript
    /// mode. A hidden card wants nothing.
    private func syncFollow() {
        // A folded card hides the strip: it asks for no hints either.
        hints?.setConsumer(.card, wants: isShown && !isCollapsed)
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

    /// The header's smaller and larger buttons.
    func changeTextStep(by delta: Int) {
        CueCardStore.setTextStep(CueCardStore.textStep(defaults) + delta, defaults)
        refresh()
    }

    /// Folds the card to its header row at the same top-left corner, or unfolds it to the size it had. The body keeps
    /// its scroll position across the fold.
    func setCollapsed(_ collapsed: Bool) {
        guard let panel, collapsed == (unfoldedSize == nil) else { return }
        isPlacing = true
        defer { isPlacing = false }
        if collapsed {
            unfoldedSize = panel.frame.size
            panel.card.setCollapsed(true)
            panel.contentMinSize = NSSize(width: CueCardPlacement.minSize.width, height: CueCardPlacement.headerHeight)
            panel.contentMaxSize = NSSize(width: CueCardPlacement.maxWidth, height: CueCardPlacement.headerHeight)
            panel.setFrame(CueCardPlacement.collapsed(from: panel.frame), display: true)
        } else {
            let size = unfoldedSize ?? CueCardPlacement.defaultSize
            unfoldedSize = nil
            panel.card.setCollapsed(false)
            panel.contentMinSize = CueCardPlacement.minSize
            panel.contentMaxSize = (panel.screen ?? NSScreen.main).map { CueCardPlacement.maxSize(on: $0.visibleFrame) }
                ?? NSSize(width: CueCardPlacement.maxWidth, height: CGFloat.greatestFiniteMagnitude)
            panel.setFrame(CueCardPlacement.expanded(strip: panel.frame, size: size), display: true)
        }
        syncFollow()
        refreshHints()
    }

    var isCollapsed: Bool { unfoldedSize != nil }

    private func makePanel() -> CueCardPanel {
        let panel = CueCardPanel()
        let card = panel.card
        card.onSmaller = { [weak self] in self?.changeTextStep(by: -1) }
        card.onLarger = { [weak self] in self?.changeTextStep(by: 1) }
        card.onCollapse = { [weak self] in
            guard let self else { return }
            self.setCollapsed(!self.isCollapsed)
        }
        card.onClose = { [weak self] in self?.hide() }
        card.onOpenEditor = { [weak self] in self?.openEditor() }
        card.onOpenSettings = { [weak self] in self?.openSettings() }
        card.onMode = { [weak self] in self?.setMode($0) }
        card.onHints = { [weak self] in
            guard let hints = self?.hints else { return }
            hints.setOn(!hints.isOn)
        }
        let centre = NotificationCenter.default
        for name in [NSWindow.didMoveNotification, NSWindow.didResizeNotification] {
            observers.append(centre.addObserver(forName: name, object: panel, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.rememberFrame() }
            })
        }
        observers.append(NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification, object: nil, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.refresh() }
            })
        return panel
    }

    /// The remembered frame for the display the card opens on (the one with the keyboard focus); none remembered, or
    /// one dragged mostly off that display since, falls back to the default place.
    private func place(_ panel: CueCardPanel) {
        guard let screen = NSScreen.main ?? NSScreen.screens.first else { return }
        let visible = screen.visibleFrame
        panel.contentMaxSize = CueCardPlacement.maxSize(on: visible)
        let saved = PlateDisplay.key(screen).flatMap { CueCardFrames.frame(for: $0, defaults) }
        isPlacing = true
        panel.setFrame(CueCardPlacement.frame(saved: saved, on: visible), display: true)
        isPlacing = false
    }

    /// The display under the panel after the user's drag or resize owns the remembered frame: moving the card to
    /// another screen files it under that screen's UUID. A folded card is filed at its unfolded size.
    private func rememberFrame() {
        guard !isPlacing, let panel, let key = displayKey(panel) else { return }
        let frame = unfoldedSize.map { CueCardPlacement.expanded(strip: panel.frame, size: $0) } ?? panel.frame
        CueCardFrames.save(frame, for: key, defaults)
    }

    /// The transcript's «captions are off» button: opens the main window on Settings; the card stays, so the switch can be
    /// flipped and the captions seen at once.
    private func openSettings() { onOpenSettings?() }

    /// The empty card's button: hides the card and opens the main window on Settings.
    private func openEditor() {
        hide()
        onOpenEditor?()
    }
}
