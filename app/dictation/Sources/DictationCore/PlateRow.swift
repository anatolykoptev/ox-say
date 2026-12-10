import AppKit
import os

private let badgeLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "meeting")

/// The row view's container: it takes the first click and lets a drag on its empty parts move the surface's window.
final class PlateRowView: NSView {
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    override var mouseDownCanMoveWindow: Bool { true }
}

/// The row on top of the one surface (plan 2026-12-09-plate-card-merge): the always-visible recording control. A red
/// dot, the clock, a level for each side and a Stop button; or, when a call is detected and its policy is to ask, a
/// question that names the app with Record / Not now / Don't ask for <App>; or, before the first Apple Event to a
/// browser, the Automation-consent question with Allow… / Not now; or, with no meeting content, the cue card's own row
/// (its title and ×).
///
/// It builds the row and owns no window: `CueCard` puts `view` on top of its panel, which is the plate's window, the
/// card's window and the question's window. A dictation never takes it down and a recording never waits for one.
@MainActor
public final class PlateRow {
    public enum Mode: Equatable {
        case recording(auto: Bool)
        case prompt(source: String)
        /// Record was pressed on the prompt and the call is being re-checked: the prompt, its buttons off.
        case recordChecking(source: String)
        /// The check could not confirm the call: "may have ended — record anyway?" in the badge, no modal.
        case recordConfirm(source: String)
        /// macOS's Automation answer for this browser is undetermined: ask in context before the first Apple Event.
        case browserConsent(browser: String)
        /// A start that did not become a recording, with the reason in words. Stays until it is dismissed: an error
        /// that fades is an error nobody read (#518).
        case failed(text: String)
    }

    public var onStop: (() -> Void)?
    public var onDontRecord: (() -> Void)?
    public var onRecord: (() -> Void)?
    public var onNotNow: (() -> Void)?
    /// The record question's Record: the offered start. Its Cancel goes back to the prompt.
    public var onConfirmRecord: (() -> Void)?
    public var onConfirmCancel: (() -> Void)?
    /// "Don't ask for <App>": the prompt's third, quieter action.
    public var onDontAsk: (() -> Void)?
    /// The Automation badge's "Allow…": the next tab read raises macOS's prompt in context.
    public var onBrowserAllow: (() -> Void)?
    /// The Automation badge's "Not now": no Apple Event until the browser lets the microphone go.
    public var onBrowserNotNow: (() -> Void)?
    public var onCopyConsent: (() -> Void)?
    /// The card toolbar's window button: the window opens on the meeting being recorded.
    public var onOpenLive: (() -> Void)?
    /// The plate is up and the window server says it is not on screen, and every self-heal failed (#517): the owner
    /// tells the user another way.
    public var onNotVisible: (() -> Void)?

    // The surface's side: what its controls do. Set by `CueCard`.
    var onToggle: (() -> Void)?
    var onShrink: (() -> Void)?
    var onRestore: (() -> Void)?
    var onConceal: (() -> Void)?
    var onClose: (() -> Void)?
    /// The row's content changed (what kind of row it is now): the surface decides what that means for the window.
    var onChange: ((PlateSurface.RowKind?) -> Void)?
    /// The row's width changed on its own (the clock outgrows its slot, the consent button hides).
    var onResize: (() -> Void)?
    /// `verifyOnScreen` is the surface's to carry out: it owns the window.
    var onVerify: (() -> Void)?

    /// The row's container: `CueCard` puts it on top of the panel.
    let view = PlateRowView()
    private let stack = NSStackView()
    private let dot = NSView()
    private let label = NSTextField(labelWithString: "")
    private let meBar = NSProgressIndicator()
    private let themBar = NSProgressIndicator()
    /// Keeps the clock's slot as wide as the widest REC text, so the row is sized for the text it will hold and the
    /// ticking clock never resizes it.
    private let labelWidth: NSLayoutConstraint
    private let maxLabelWidth: NSLayoutConstraint
    private let heightConstraint: NSLayoutConstraint
    private var consentButton: NSButton?
    public private(set) var mode: Mode?
    /// The close button of the cue card's own row; nil in every other row.
    private(set) var closeButton: NSButton?
    /// The mini plate's hide button; nil in every other row.
    private(set) var concealButton: NSButton?
    /// The leading unfold / fold chevron; nil when the row has none.
    private(set) var toggleButton: NSButton?
    private(set) var shrinkButton: NSButton?

    private var presentation = PlateSurface.Presentation.plate
    private var controls = PlateSurface.Controls(toggle: .none, shrink: false, close: false)
    private(set) var cardTitle = L10nKey.cueCardSection.text
    private var dirty = true

    private var recordingAuto = false
    /// The consent reminder's full text while it is on the recording plate (notifications were not allowed).
    private var reminderText: String?
    /// What OK on the reminder does: the acknowledgement. Dropped, unanswered, when the plate comes down.
    private var reminderOK: (() -> Void)?
    private var lastElapsed: TimeInterval = 0

    /// The panel's accessibility label for the content now on the row.
    public private(set) var panelLabel: String?

    /// The widest clock the label shows (digits are monospaced): 9:59:59.
    private static let widestElapsed: TimeInterval = 10 * 3600 - 1
    /// The row's height; only the reminder grows it.
    public static let height: CGFloat = CueCardPlacement.rowHeight

    public init() {
        dot.wantsLayer = true
        dot.layer?.backgroundColor = NSColor.systemRed.cgColor
        dot.layer?.cornerRadius = 5
        dot.widthAnchor.constraint(equalToConstant: 10).isActive = true
        dot.heightAnchor.constraint(equalToConstant: 10).isActive = true
        for bar in [meBar, themBar] {
            bar.isIndeterminate = false
            bar.minValue = 0
            bar.maxValue = 1
            bar.controlSize = .mini
            bar.style = .bar
            bar.widthAnchor.constraint(equalToConstant: 36).isActive = true
        }
        label.font = .monospacedDigitSystemFont(ofSize: 13, weight: .semibold)
        labelWidth = label.widthAnchor.constraint(greaterThanOrEqualToConstant: 0)
        maxLabelWidth = label.widthAnchor.constraint(lessThanOrEqualToConstant: 460)
        heightConstraint = view.heightAnchor.constraint(equalToConstant: Self.height)
        dot.setAccessibilityElement(true)
        dot.setAccessibilityRole(.image)
        dot.setAccessibilityLabel(L10nKey.badgeA11yDot.text)
        meBar.setAccessibilityLabel(L10nKey.badgeA11yMe.text)
        themBar.setAccessibilityLabel(L10nKey.badgeA11yThem.text)
        stack.orientation = .horizontal
        stack.spacing = 8
        stack.edgeInsets = NSEdgeInsets(top: 6, left: 12, bottom: 6, right: 10)
        stack.translatesAutoresizingMaskIntoConstraints = false
        view.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            stack.topAnchor.constraint(equalTo: view.topAnchor),
            stack.bottomAnchor.constraint(equalTo: view.bottomAnchor),
            heightConstraint,
        ])
        // A click on the dot of the mini plate opens the plate again.
        let dotClick = PlateControls.attach({ [weak self] in
            guard let self, self.presentation == .mini else { return }
            self.onRestore?()
        }, to: dot)
        dot.addGestureRecognizer(NSClickGestureRecognizer(target: dotClick, action: #selector(PlateControls.Action.fire)))
    }

    /// What the surface's reducer needs to know about the row now.
    var kind: PlateSurface.RowKind? {
        switch mode {
        case .recording?: return reminderText == nil ? .recording : .reminder
        case .prompt?, .recordChecking?, .recordConfirm?, .browserConsent?: return .question
        case .failed?: return .failed
        case nil: return nil
        }
    }

    private var isRecording: Bool {
        if case .recording? = mode { return true }
        return false
    }

    /// The surface says what is shown and which controls the row carries; the row is drawn again when that changed.
    func configure(presentation: PlateSurface.Presentation, controls: PlateSurface.Controls, title: String) {
        if self.presentation != presentation || self.controls != controls || cardTitle != title { dirty = true }
        self.presentation = presentation
        self.controls = controls
        cardTitle = title
        renderIfNeeded()
    }

    /// The row's size for what it holds now: as wide as its buttons need (the dot and clock alone when mini), as high
    /// as one line, or the reminder's text.
    var rowSize: NSSize {
        renderIfNeeded()
        view.layoutSubtreeIfNeeded()
        let size = stack.fittingSize
        let minimum: CGFloat = presentation == .mini ? 0 : 220
        // Whole points: a window frame is pixel-aligned, and a size that is not would never equal its own frame.
        return NSSize(width: ceil(max(size.width, minimum)),
                      height: ceil(reminderText == nil ? Self.height : max(Self.height, size.height)))
    }

    private func stateChanged() {
        dirty = true
        if let onChange { onChange(kind) } else { renderIfNeeded() }
    }

    private func renderIfNeeded() {
        guard dirty else { return }
        dirty = false
        render()
    }

    // MARK: drawing

    private func iconToggle() -> NSButton? {
        switch controls.toggle {
        case .none: return nil
        case .expand: return PlateControls.iconButton("chevron.down", L10nKey.cueCardExpand.text) { [weak self] in self?.onToggle?() }
        case .fold: return PlateControls.iconButton("chevron.up", L10nKey.cueCardCollapse.text) { [weak self] in self?.onToggle?() }
        }
    }

    private func setViews(_ views: [NSView]) {
        stack.arrangedSubviews.forEach { stack.removeArrangedSubview($0); $0.removeFromSuperview() }
        // In the card the row is as wide as the card: the spare width goes before the trailing control.
        views.forEach { stack.addArrangedSubview($0) }
        heightConstraint.constant = reminderText == nil ? Self.height : max(Self.height, stack.fittingSize.height)
    }

    private func render() {
        toggleButton = nil
        shrinkButton = nil
        closeButton = nil
        concealButton = nil
        guard let mode else {
            panelLabel = nil
            consentButton = nil
            labelWidth.isActive = false
            // The card's own row: its title and ×.
            label.stringValue = cardTitle
            label.font = .systemFont(ofSize: 11, weight: .medium)
            label.textColor = .secondaryLabelColor
            label.lineBreakMode = .byTruncatingTail
            label.setContentHuggingPriority(NSLayoutConstraint.Priority(1), for: .horizontal)
            label.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            maxLabelWidth.isActive = false
            var views: [NSView] = [label]
            if controls.close {
                let close = PlateControls.iconButton("xmark", L10nKey.cueCardClose.text) { [weak self] in self?.onClose?() }
                closeButton = close
                views.append(close)
            }
            stack.distribution = .fill
            setViews(views)
            return
        }
        label.textColor = .labelColor
        label.setContentHuggingPriority(.defaultLow, for: .horizontal)
        label.setContentCompressionResistancePriority(.defaultHigh, for: .horizontal)
        stack.distribution = .gravityAreas
        switch mode {
        case .recording: renderRecording()
        case .prompt(let source): renderPrompt(source: source)
        case .recordChecking(let source): renderChecking(source: source)
        case .recordConfirm: renderConfirm()
        case .browserConsent(let id): renderConsent(browser: id)
        case .failed(let text): renderFailed(text)
        }
    }

    private func renderRecording() {
        panelLabel = L10nKey.badgeA11yPanel.text
        let toggle = iconToggle()
        toggleButton = toggle
        if let reminder = reminderText {
            // The one-time reminder, whole, with the plate still the recording's: dot, the words, OK. Dismissible, never modal.
            label.font = .systemFont(ofSize: 12, weight: .regular)
            label.maximumNumberOfLines = 0
            label.lineBreakMode = .byWordWrapping
            label.preferredMaxLayoutWidth = 440
            label.stringValue = reminder
            labelWidth.isActive = false
            maxLabelWidth.isActive = true
            label.toolTip = reminder
            consentButton = nil
            setViews([toggle, dot, label, PlateControls.button(L10nKey.badgeStop.text) { [weak self] in self?.onStop?() },
                      PlateControls.button(L10nKey.commonOk.text) { [weak self] in self?.acknowledgeReminder() }].compactMap { $0 })
            return
        }
        maxLabelWidth.isActive = false
        label.toolTip = nil
        var views: [NSView]
        if presentation == .mini {
            views = [dot, label, makeHideButton()]
            consentButton = nil
        } else {
            views = [toggle, dot, label, meBar, themBar,
                     PlateControls.button(L10nKey.badgeStop.text) { [weak self] in self?.onStop?() }].compactMap { $0 }
            if recordingAuto { views.append(PlateControls.button(L10nKey.badgeDontRecord.text) { [weak self] in self?.onDontRecord?() }) }
            let consent = PlateControls.button(L10nKey.badgeCopyConsent.text) { [weak self] in self?.onCopyConsent?() }
            consent.isHidden = !MeetingBadgeModel.showsConsentHint(elapsed: lastElapsed)
            consentButton = consent
            views.append(consent)
            if presentation == .card { views.append(Self.spacer()) }
            if controls.shrink {
                let shrink = PlateControls.iconButton("arrow.down.right.and.arrow.up.left", L10nKey.badgeCollapse.text) { [weak self] in self?.onShrink?() }
                shrinkButton = shrink
                views.append(shrink)
            }
            if controls.hide { views.append(makeHideButton()) }
        }
        // The row is sized before the first clock draw: the label must already hold text of its final width, or the
        // stack measures an empty label.
        label.font = .monospacedDigitSystemFont(ofSize: 13, weight: .semibold)
        label.maximumNumberOfLines = 1
        label.lineBreakMode = .byTruncatingTail
        label.preferredMaxLayoutWidth = 0
        label.stringValue = MeetingBadgeModel.recText(elapsed: Self.widestElapsed, format: L10nKey.badgeRec.text)
        labelWidth.constant = label.intrinsicContentSize.width
        labelWidth.isActive = true
        label.stringValue = MeetingBadgeModel.recText(elapsed: lastElapsed, format: L10nKey.badgeRec.text)
        setViews(views)
        paintLevels(me: 0, them: 0)
    }

    /// The eye-slash that takes the plate off the screen while the recording runs: on the plate and on mini.
    private func makeHideButton() -> NSButton {
        let hide = PlateControls.iconButton("eye.slash", L10nKey.badgeHide.text) { [weak self] in self?.onConceal?() }
        concealButton = hide
        return hide
    }

    private static func spacer() -> NSView {
        let v = NSView()
        v.translatesAutoresizingMaskIntoConstraints = false
        v.setContentHuggingPriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        v.setContentCompressionResistancePriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        return v
    }

    private func renderQuestionLabel(_ text: String) {
        consentButton = nil
        labelWidth.isActive = false
        label.stringValue = text
        label.font = .systemFont(ofSize: 13, weight: .semibold)
        label.maximumNumberOfLines = 1
        label.lineBreakMode = .byTruncatingTail
        label.preferredMaxLayoutWidth = 0
    }

    private func renderPrompt(source: String) {
        panelLabel = L10nKey.badgePrompt.text
        let app = CallPolicy.name(for: source)
        renderQuestionLabel(source.isEmpty ? L10nKey.badgePrompt.text : L10nKey.badgePromptCall.text(app))
        maxLabelWidth.isActive = false
        label.toolTip = nil
        var views: [NSView] = [label,
                               PlateControls.button(L10nKey.badgeRecord.text) { [weak self] in self?.onRecord?() },
                               PlateControls.button(L10nKey.badgeNotNow.text) { [weak self] in self?.onNotNow?() }]
        if !source.isEmpty {
            views.append(PlateControls.quietButton(L10nKey.badgeDontAsk.text(app)) { [weak self] in self?.onDontAsk?() })
        }
        setViews(views)
    }

    private func renderChecking(source: String) {
        panelLabel = L10nKey.badgePrompt.text
        let app = CallPolicy.name(for: source)
        renderQuestionLabel(source.isEmpty ? L10nKey.badgePrompt.text : L10nKey.badgePromptCall.text(app))
        maxLabelWidth.isActive = false
        label.toolTip = nil
        let record = PlateControls.button(L10nKey.badgeRecord.text) {}
        let notNow = PlateControls.button(L10nKey.badgeNotNow.text) {}
        record.isEnabled = false
        notNow.isEnabled = false
        setViews([label, record, notNow])
    }

    private func renderConfirm() {
        panelLabel = L10nKey.meetingRecordMayHaveEnded.text
        renderQuestionLabel(L10nKey.meetingRecordMayHaveEnded.text)
        maxLabelWidth.isActive = false
        label.toolTip = nil
        setViews([label,
                  PlateControls.button(L10nKey.badgeRecord.text) { [weak self] in self?.onConfirmRecord?() },
                  PlateControls.button(L10nKey.commonCancel.text) { [weak self] in self?.onConfirmCancel?() }])
    }

    private func renderConsent(browser id: String) {
        let text = L10nKey.badgeBrowserConsent.text(CallDetector.browserName(id))
        panelLabel = text
        renderQuestionLabel(text)
        maxLabelWidth.isActive = false
        label.toolTip = nil
        setViews([label,
                  PlateControls.button(L10nKey.badgeBrowserAllow.text) { [weak self] in self?.onBrowserAllow?() },
                  PlateControls.button(L10nKey.badgeNotNow.text) { [weak self] in self?.onBrowserNotNow?() }])
    }

    private func renderFailed(_ text: String) {
        panelLabel = text
        renderQuestionLabel(text)
        // An error is a sentence: its label is capped so the row stays on its screen.
        maxLabelWidth.isActive = true
        label.toolTip = text
        setViews([label, PlateControls.button(L10nKey.commonOk.text) { [weak self] in self?.hide() }])
    }

    private func paintLevels(me: Float, them: Float) {
        meBar.doubleValue = Double(min(1, me * 8))
        themBar.doubleValue = Double(min(1, them * 8))
    }

    // MARK: the contents

    public func showRecording(auto: Bool, elapsed: TimeInterval) {
        guard mode != .recording(auto: auto) else { return }
        mode = .recording(auto: auto)
        reminderText = nil
        reminderOK = nil
        recordingAuto = auto
        lastElapsed = elapsed
        stateChanged()
    }

    /// OK on the reminder: the plate returns to the recording and the acknowledgement is reported.
    private func acknowledgeReminder() {
        let ok = reminderOK
        reminderOK = nil
        reminderText = nil
        stateChanged()
        ok?()
    }

    /// The consent reminder's whole text on the recording plate, for when a notification cannot be delivered. False when
    /// no recording is up (nothing was surfaced: the caller asks again next time).
    public func showReminder(_ text: String, onOK: @escaping () -> Void) -> Bool {
        guard case .recording? = mode else { return false }
        reminderText = text
        reminderOK = onOK
        stateChanged()
        return true
    }

    /// A start that did not become a recording, said on the plate until the user dismisses it (#518). The same panel,
    /// the same Space guarantees as every other content.
    public func showError(_ text: String) {
        mode = .failed(text: text)
        reminderText = nil
        reminderOK = nil
        stateChanged()
    }

    /// The detected-call question, naming the app (or the site's app — a browser call says "Google Meet").
    /// It never leaves by itself: `hide()` comes from the call ending, Not now, Record, or Don't ask.
    public func showPrompt(source: String) {
        guard mode != .prompt(source: source) else { return }
        mode = .prompt(source: source)
        stateChanged()
    }

    /// Record was pressed and the call is being re-read (a browser's tabs take up to ~1.5 s): the same prompt,
    /// its buttons disabled so a second press cannot start a second check. No focus change.
    public func showRecordChecking(source: String) {
        guard mode != .recordChecking(source: source) else { return }
        mode = .recordChecking(source: source)
        stateChanged()
    }

    /// "The call may have ended. Record anyway?" with Record / Cancel, on the badge: a modal alert mid-call
    /// would take the call window's focus. Record is the offered start, Cancel returns to the prompt.
    public func showRecordConfirm(source: String) {
        guard mode != .recordConfirm(source: source) else { return }
        mode = .recordConfirm(source: source)
        stateChanged()
    }

    /// The Automation-consent question before the first Apple Event to a browser (`browser` is its bundle id):
    /// Allow… lets the real read raise macOS's own prompt here, Not now sends nothing until the mic is released.
    public func showBrowserConsent(browser id: String) {
        guard mode != .browserConsent(browser: id) else { return }
        mode = .browserConsent(browser: id)
        stateChanged()
    }

    /// Redraws the clock and levels while recording.
    public func update(elapsed: TimeInterval, me: Float, them: Float) {
        guard case .recording? = mode, reminderText == nil else { return }
        lastElapsed = elapsed
        label.font = .monospacedDigitSystemFont(ofSize: 13, weight: .semibold)
        label.stringValue = MeetingBadgeModel.recText(elapsed: elapsed, format: L10nKey.badgeRec.text)
        paintLevels(me: me, them: them)
        var changed = false
        let textWidth = label.intrinsicContentSize.width
        if textWidth > labelWidth.constant {
            labelWidth.constant = textWidth
            changed = true
        }
        // The consent button is a reminder for the first seconds only.
        if let consent = consentButton {
            let hidden = !MeetingBadgeModel.showsConsentHint(elapsed: elapsed)
            if consent.isHidden != hidden {
                consent.isHidden = hidden
                changed = true
            }
        }
        if changed { onResize?() }
    }

    /// No meeting content: the row is the card's own row when the card is open, nothing otherwise.
    public func hide() {
        guard mode != nil else { return }
        mode = nil
        consentButton = nil
        reminderText = nil
        reminderOK = nil
        label.maximumNumberOfLines = 1
        label.lineBreakMode = .byTruncatingTail
        label.preferredMaxLayoutWidth = 0
        stateChanged()
    }

    /// The window server's truth about the plate, asked every few seconds while it is up (the user changes Space after
    /// it was shown, which is when #517 hid it): the surface carries it out.
    public func verifyOnScreen() { onVerify?() }

    func modeName() -> String {
        switch mode {
        case .recording?: return "recording"
        case .prompt?: return "prompt"
        case .recordChecking?: return "record_checking"
        case .recordConfirm?: return "record_confirm"
        case .browserConsent?: return "browser_consent"
        case .failed?: return "failed"
        case nil: return "none"
        }
    }

    static var log: Logger { badgeLog }
}
