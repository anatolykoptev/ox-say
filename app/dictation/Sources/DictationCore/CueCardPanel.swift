import AppKit

/// The one window of the surface (plan 2026-12-09-plate-card-merge): the recording plate, its questions and the cue card.
/// A borderless non-activating panel that never becomes key, so the call app keeps the typing focus and every button
/// fires on the first click; the plate's material behind the content; dragged by any part that is not a button; resized
/// from its edges while it is the card. Every window-level decision (level, all Spaces, hide-from-share) goes through
/// `PlateWindowSpec.apply`, as for the pill. Always dark.
public final class CueCardPanel: NSPanel {
    /// The surface's content: material, the row on top, then the toolbar and the body.
    let card: CueCardView

    public init(row: PlateRow) {
        card = CueCardView(frame: NSRect(origin: .zero, size: CueCardPlacement.defaultSize), row: row.view)
        super.init(contentRect: NSRect(origin: .zero, size: CueCardPlacement.defaultSize),
                   styleMask: [.borderless, .nonactivatingPanel, .resizable], backing: .buffered, defer: true)
        PlateWindowSpec.apply(to: self)
        isReleasedWhenClosed = false
        isMovableByWindowBackground = true
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true
        appearance = NSAppearance(named: .vibrantDark)
        contentMinSize = CueCardPlacement.minSize
        contentView = card
    }

    public override var canBecomeKey: Bool { false }
    public override var canBecomeMain: Bool { false }
}

/// The surface's content view. The material is the bottom layer; the row, the toolbar and the body are its siblings
/// above it, so «Фон шпаргалки» fades the material only and never the text or the buttons. Only the row shows while the
/// surface is the plate; the toolbar, the hints strip and the body belong to the card.
final class CueCardView: NSView {
    let material = NSVisualEffectView()
    /// The plate's row on top (a `PlateRowView`, owned by `PlateRow`).
    let rowView: NSView
    private var toolbar: NSStackView!
    /// Notes / Transcript: two symbol segments, named by tooltip and VoiceOver; the title names the one shown.
    private(set) var modeControl: NSSegmentedControl!
    private(set) var smaller: NSButton!
    private(set) var larger: NSButton!
    /// The toolbar's lightbulb, the live-hints switch: `onHints` flips the preference.
    private(set) var hintsToggle: NSButton!
    /// The toolbar's window button: OxSay's window opens on the recording.
    private(set) var openLive: NSButton!
    private(set) var emptyButton: NSButton!
    /// The transcript's one quiet line (nothing recording, captions off, waiting) and the button that opens Settings.
    private(set) var settingsButton: NSButton!
    /// The transcript says captions are off. With `stripBlocked` it is the only input to the captions Settings button.
    private var captionsOff = false
    /// The live hints under the toolbar: the newest lines and the quiet line. Inside the card's body area, so a later
    /// merge of the plate and the card carries it along; hidden (and out of the layout) when there is nothing to say.
    let hintsStrip = CueCardTextView(frame: .zero)
    let hintsScroll = NSScrollView()
    private var hintsHeight: NSLayoutConstraint!
    /// The strip's quiet line is one only the user can cure (captions off, the setting unreadable, hints failed).
    private var stripBlocked = false
    private static let stripButtonHeight: CGFloat = 24
    private var toolbarHeight: NSLayoutConstraint!
    /// The folded plate's peek: the newest hint as one line under the row, the strip's glyph and words.
    let peek = NSTextField(labelWithString: "")
    let scroll = NSScrollView()
    let text = CueCardTextView(frame: .zero)
    let empty = NSStackView()
    let quiet = NSStackView()
    private let quietLabel = NSTextField(wrappingLabelWithString: "")
    /// The sentences under the transcript: the feed's notice and the preview footer.
    private let footer = NSTextField(wrappingLabelWithString: "")
    private var scrollTopToToolbar: NSLayoutConstraint!
    private var scrollTopToStrip: NSLayoutConstraint!
    private var scrollBottomToCard: NSLayoutConstraint!
    private var scrollBottomToFooter: NSLayoutConstraint!

    var onSmaller: (() -> Void)?
    var onLarger: (() -> Void)?
    var onOpenLive: (() -> Void)?
    var onOpenEditor: (() -> Void)?
    /// The buttons that lead into Settings say which part: the page scrolls to it.
    var onOpenSettings: ((SettingsAnchor) -> Void)?
    /// The strip's «Open Settings», shown under a quiet line that only the user can cure.
    private(set) var stripSettings: NSButton!
    var onMode: ((CueCardMode) -> Void)?
    var onHints: (() -> Void)?

    /// What the body shows now, so an unchanged text is not laid out again.
    private var shown: (text: String, size: CGFloat)?
    /// The transcript on screen: which captions, at which size and under which names, so a new caption is appended.
    private var shownTranscript: (meeting: String?, first: Int, count: Int, last: Int, size: CGFloat, me: String, them: String)?

    private enum Body { case notes, notesEmpty, transcript, quiet }
    private var body = Body.notesEmpty

    init(frame: NSRect, row: NSView) {
        rowView = row
        super.init(frame: frame)
        autoresizingMask = [.width, .height]

        material.material = .hudWindow
        material.blendingMode = .behindWindow
        material.state = .active
        material.wantsLayer = true
        material.layer?.cornerRadius = 12
        material.layer?.masksToBounds = true
        material.frame = bounds
        material.autoresizingMask = [.width, .height]
        addSubview(material)

        addSubview(rowView)
        let header = makeToolbar()
        toolbar = header
        configureBody()
        emptyButton = PlateControls.button(L10nKey.cueCardEmptyOpen.text) { [weak self] in self?.onOpenEditor?() }
        let emptyLabel = NSTextField(labelWithString: L10nKey.cueCardEmpty.text)
        emptyLabel.textColor = .secondaryLabelColor
        empty.orientation = .vertical
        empty.spacing = 10
        empty.setViews([emptyLabel, emptyButton], in: .center)
        empty.translatesAutoresizingMaskIntoConstraints = false
        addSubview(empty)
        configureQuietAndFooter()
        stripSettings = PlateControls.button(L10nKey.cueCardTranscriptOffOpen.text) { [weak self] in self?.onOpenSettings?(.hints) }
        stripSettings.isHidden = true

        hintsStrip.isEditable = false
        hintsStrip.isSelectable = false
        hintsStrip.drawsBackground = false
        hintsStrip.isVerticallyResizable = true
        hintsStrip.isHorizontallyResizable = false
        hintsStrip.autoresizingMask = [.width]
        hintsStrip.textContainerInset = NSSize(width: 14, height: 0)
        hintsStrip.textContainer?.lineFragmentPadding = 0
        hintsStrip.textContainer?.widthTracksTextView = true
        hintsScroll.documentView = hintsStrip
        hintsScroll.hasVerticalScroller = true
        hintsScroll.scrollerStyle = .overlay
        hintsScroll.autohidesScrollers = true
        hintsScroll.drawsBackground = false
        hintsScroll.contentView.drawsBackground = false
        hintsScroll.translatesAutoresizingMaskIntoConstraints = false
        hintsScroll.isHidden = true
        addSubview(hintsScroll)
        // Above the strip in z-order: the button sits inside the scroll view's frame (its bottom inset) and must get the click.
        addSubview(stripSettings)
        peek.lineBreakMode = .byTruncatingTail
        peek.maximumNumberOfLines = 1
        peek.cell?.usesSingleLineMode = true
        peek.isSelectable = false
        peek.setContentCompressionResistancePriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        peek.setContentHuggingPriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        peek.translatesAutoresizingMaskIntoConstraints = false
        peek.isHidden = true
        addSubview(peek)
        hintsHeight = hintsScroll.heightAnchor.constraint(equalToConstant: 0)
        // The toolbar takes room only with the body: a folded surface is the row alone, and the layout must not hold the
        // window taller than that (a layout pass snaps a window to the content's constraints).
        toolbarHeight = header.heightAnchor.constraint(equalToConstant: 0)
        scrollTopToToolbar = scroll.topAnchor.constraint(equalTo: header.bottomAnchor)
        scrollTopToStrip = scroll.topAnchor.constraint(equalTo: hintsScroll.bottomAnchor, constant: CueCardPlacement.stripGap)
        scrollBottomToCard = scroll.bottomAnchor.constraint(equalTo: bottomAnchor)
        scrollBottomToFooter = scroll.bottomAnchor.constraint(equalTo: footer.topAnchor, constant: -CueCardPlacement.footerGap)
        NSLayoutConstraint.activate([
            rowView.topAnchor.constraint(equalTo: topAnchor),
            rowView.leadingAnchor.constraint(equalTo: leadingAnchor),
            rowView.trailingAnchor.constraint(equalTo: trailingAnchor),
            peek.topAnchor.constraint(equalTo: rowView.bottomAnchor),
            peek.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 14),
            peek.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -14),
            peek.heightAnchor.constraint(equalToConstant: CueCardPlacement.peekHeight),
            header.topAnchor.constraint(equalTo: rowView.bottomAnchor),
            header.leadingAnchor.constraint(equalTo: leadingAnchor),
            header.trailingAnchor.constraint(equalTo: trailingAnchor),
            toolbarHeight,
            hintsScroll.topAnchor.constraint(equalTo: header.bottomAnchor),
            hintsScroll.leadingAnchor.constraint(equalTo: leadingAnchor),
            hintsScroll.trailingAnchor.constraint(equalTo: trailingAnchor),
            hintsHeight,
            scrollTopToToolbar,
            scroll.leadingAnchor.constraint(equalTo: leadingAnchor),
            scroll.trailingAnchor.constraint(equalTo: trailingAnchor),
            scrollBottomToCard,
            empty.centerXAnchor.constraint(equalTo: scroll.centerXAnchor),
            empty.centerYAnchor.constraint(equalTo: scroll.centerYAnchor),
            quiet.centerXAnchor.constraint(equalTo: scroll.centerXAnchor),
            quiet.centerYAnchor.constraint(equalTo: scroll.centerYAnchor),
            quiet.leadingAnchor.constraint(greaterThanOrEqualTo: leadingAnchor, constant: 20),
            quiet.trailingAnchor.constraint(lessThanOrEqualTo: trailingAnchor, constant: -20),
            footer.leadingAnchor.constraint(equalTo: leadingAnchor, constant: 14),
            footer.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -14),
            footer.bottomAnchor.constraint(equalTo: bottomAnchor, constant: -CueCardPlacement.footerInset),
        ])
    }

    required init?(coder: NSCoder) { nil }

    /// The panel is never key; the first click on it must still act (a button) or start a drag (anywhere else).
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
    override var mouseDownCanMoveWindow: Bool { true }

    /// The toolbar, trailing-aligned: the mode, the hints lightbulb, smaller, larger and the window button — the plate's
    /// symbol buttons, each with a 24 pt target.
    private func makeToolbar() -> NSStackView {
        // The spare width goes before the buttons, so they sit at the right edge.
        let spring = NSView()
        spring.setContentHuggingPriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        spring.setContentCompressionResistancePriority(NSLayoutConstraint.Priority(1), for: .horizontal)
        smaller = PlateControls.iconButton("textformat.size.smaller", L10nKey.cueCardSmaller.text) { [weak self] in self?.onSmaller?() }
        larger = PlateControls.iconButton("textformat.size.larger", L10nKey.cueCardLarger.text) { [weak self] in self?.onLarger?() }
        hintsToggle = PlateControls.toggleButton(symbolOff: "lightbulb", symbolOn: "lightbulb.fill", title: L10nKey.hintsButton.text,
                                                 label: L10nKey.hintsTitle.text) { [weak self] in self?.onHints?() }
        openLive = PlateControls.iconButton("macwindow", L10nKey.badgeOpenLive.text) { [weak self] in self?.onOpenLive?() }
        modeControl = PlateControls.segmented(CueCardMode.allCases.map { ($0.symbol, $0.title.text) }, selected: 0) { [weak self] index in
            self?.onMode?(CueCardMode.allCases[index])
        }
        let toolbar = NSStackView(views: [spring, modeControl, hintsToggle, smaller, larger, openLive])
        toolbar.orientation = .horizontal
        toolbar.distribution = .fill
        toolbar.spacing = 4
        // 24 pt targets in a 28 pt row leave 2 pt above and below.
        toolbar.edgeInsets = NSEdgeInsets(top: 2, left: 12, bottom: 2, right: 8)
        for button in [smaller, larger, openLive] as [NSButton] {
            button.widthAnchor.constraint(equalToConstant: 24).isActive = true
            button.heightAnchor.constraint(equalToConstant: 24).isActive = true
        }
        // The hints button has words: its width is its own, its height the same 24 pt target.
        hintsToggle.heightAnchor.constraint(equalToConstant: 24).isActive = true
        toolbar.translatesAutoresizingMaskIntoConstraints = false
        addSubview(toolbar)
        return toolbar
    }

    private func configureQuietAndFooter() {
        quietLabel.textColor = .secondaryLabelColor
        quietLabel.alignment = .center
        settingsButton = PlateControls.button(L10nKey.cueCardTranscriptOffOpen.text) { [weak self] in self?.onOpenSettings?(.captions) }
        quiet.orientation = .vertical
        quiet.spacing = 10
        quiet.setViews([quietLabel, settingsButton], in: .center)
        quiet.translatesAutoresizingMaskIntoConstraints = false
        quiet.isHidden = true
        addSubview(quiet)
        footer.font = .systemFont(ofSize: 11)
        footer.textColor = .secondaryLabelColor
        footer.isSelectable = false
        footer.translatesAutoresizingMaskIntoConstraints = false
        footer.isHidden = true
        addSubview(footer)
    }

    /// A read-only text view in a scroll view with overlay scrollers. Not selectable: the whole body is a drag area.
    private func configureBody() {
        text.isEditable = false
        text.isSelectable = false
        text.drawsBackground = false
        text.isRichText = true
        text.isVerticallyResizable = true
        text.isHorizontallyResizable = false
        text.autoresizingMask = [.width]
        text.textContainerInset = NSSize(width: 14, height: 10)
        text.textContainer?.lineFragmentPadding = 0
        text.textContainer?.widthTracksTextView = true
        text.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        scroll.documentView = text
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = false
        scroll.scrollerStyle = .overlay
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.contentView.drawsBackground = false
        scroll.translatesAutoresizingMaskIntoConstraints = false
        addSubview(scroll)
    }

    /// The hints strip: the newest lines, then the quiet line. Hidden, and out of the layout, when there is nothing to say
    /// or the card is folded. The lightbulb shows whether the preference is on.
    func setHints(_ view: LiveHintsView, size: CGFloat, on: Bool) {
        PlateControls.render(hintsToggle, on: on, title: L10nKey.hintsButton.text, label: L10nKey.hintsTitle.text)
        hintsStrip.textStorage?.setAttributedString(on ? Self.renderHints(view, size: size) : NSAttributedString())
        stripBlocked = on && view.blocked
        applyHintsVisibility()
        needsLayout = true
    }

    /// The peek's line, or nothing: the newest hint as the strip draws it (same glyph, label and text).
    func setPeek(_ hint: LiveHint?) {
        guard let hint else {
            peek.isHidden = true
            peek.attributedStringValue = NSAttributedString()
            peek.toolTip = nil
            return
        }
        let line = Self.renderHints(LiveHintsView(lines: [hint], quiet: nil, cloud: nil), size: CueCardPlacement.peekTextSize)
        peek.attributedStringValue = line
        peek.toolTip = hint.text
        peek.isHidden = false
    }

    /// The strip is as tall as its text, up to what leaves the body its minimum; the rest scrolls inside it.
    override func setFrameSize(_ newSize: NSSize) {
        super.setFrameSize(newSize)
        needsLayout = true
    }

    override func layout() {
        if !hintsScroll.isHidden, let container = hintsStrip.textContainer, let manager = hintsStrip.layoutManager {
            hintsStrip.frame.size.width = bounds.width
            container.containerSize = NSSize(width: max(0, bounds.width - 28), height: .greatestFiniteMagnitude)
            manager.ensureLayout(for: container)
            let content = ceil(manager.usedRect(for: container).height) + 2
            // The body's real bottom anchor: the card edge, or the footer above it with its inset and its gap.
            var footerReserve: CGFloat = 0
            if !footer.isHidden {
                let width = max(0, bounds.width - 28)
                let height = ceil(footer.attributedStringValue.boundingRect(
                    with: NSSize(width: width, height: .greatestFiniteMagnitude), options: [.usesLineFragmentOrigin]).height)
                footerReserve = height + CueCardPlacement.footerInset + CueCardPlacement.footerGap
            }
            let reserve = stripBlocked ? Self.stripButtonHeight : 0
            hintsHeight.constant = CueCardPlacement.hintsHeight(content: content + reserve, card: bounds.height, footer: footerReserve)
            hintsScroll.automaticallyAdjustsContentInsets = false
            hintsScroll.contentInsets = NSEdgeInsets(top: 0, left: 0, bottom: reserve, right: 0)
        }
        // Below 300 pt the hints button keeps its symbol and drops its word: the button stays, the room is the toolbar's.
        hintsToggle.imagePosition = bounds.width < 300 ? .imageOnly : .imageLeading
        super.layout()
        let showStripButton = stripBlocked && !hintsScroll.isHidden
        stripSettings.isHidden = !showStripButton
        // The captions Settings button, decided here and nowhere else: only while captions are off, and only when the
        // strip has no Open Settings of its own (one at a time; the strip's wins).
        settingsButton.isHidden = !(captionsOff && !showStripButton)
        if showStripButton {
            let size = stripSettings.fittingSize
            stripSettings.frame = NSRect(x: 14, y: hintsScroll.frame.minY + 2, width: size.width, height: Self.stripButtonHeight - 4)
        }
    }

    private func applyHintsVisibility() {
        let has = !hintsStrip.string.isEmpty && bodyVisible
        hintsScroll.isHidden = !has
        scrollTopToToolbar.isActive = !has
        scrollTopToStrip.isActive = has
    }

    /// One line per hint, a glyph first, then the label in the secondary colour, then the text; the quiet line last.
    static func renderHints(_ view: LiveHintsView, size: CGFloat) -> NSAttributedString {
        let out = NSMutableAttributedString()
        let font = NSFont.systemFont(ofSize: size)
        func newline() { if out.length > 0 { out.append(NSAttributedString(string: "\n", attributes: [.font: font])) } }
        for line in LiveHintsStrip.lines(view) {
            newline()
            let attachment = NSTextAttachment()
            attachment.image = NSImage(systemSymbolName: line.symbol, accessibilityDescription: nil)
            let glyph = NSMutableAttributedString(attachment: attachment)
            glyph.addAttribute(.foregroundColor, value: NSColor.secondaryLabelColor, range: NSRange(location: 0, length: glyph.length))
            out.append(glyph)
            out.append(NSAttributedString(string: " ", attributes: [.font: font]))
            if let label = line.label, !label.isEmpty {
                out.append(NSAttributedString(string: label + LiveHintsStrip.separator, attributes: [
                    .font: NSFont.systemFont(ofSize: size, weight: .semibold),
                    .foregroundColor: NSColor.secondaryLabelColor,
                ]))
            }
            out.append(NSAttributedString(string: line.text, attributes: [.font: font, .foregroundColor: NSColor.labelColor]))
        }
        if let quiet = view.quiet {
            newline()
            out.append(NSAttributedString(string: quiet.text, attributes: [.font: NSFont.systemFont(ofSize: size - 2),
                                                                            .foregroundColor: NSColor.secondaryLabelColor]))
        }
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 2
        paragraph.paragraphSpacing = 3
        out.addAttribute(.paragraphStyle, value: paragraph, range: NSRange(location: 0, length: out.length))
        return out
    }

    /// The notes in place, or the empty state; the smaller and larger buttons go grey at the ends of the range.
    func show(text value: String, size: CGFloat, canShrink: Bool, canGrow: Bool) {
        let isEmpty = value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        body = isEmpty ? .notesEmpty : .notes
        smaller.isEnabled = canShrink
        larger.isEnabled = canGrow
        setFooter([])
        applyVisibility()
        // A transcript left in the text view is replaced even by an unchanged note.
        if shownTranscript != nil { shown = nil; shownTranscript = nil }
        if shown?.text != value || shown?.size != size {
            shown = (value, size)
            text.textStorage?.setAttributedString(CueCardText.render(value, size: size))
        }
    }

    /// The live transcript in place of the notes. A caption that arrives is appended to the text on screen; the view
    /// follows the newest line unless the reader has scrolled up, and follows again once they scroll back to the end.
    func showTranscript(_ transcript: CueCardTranscript, size: CGFloat, me: String, them: String, canShrink: Bool, canGrow: Bool) {
        smaller.isEnabled = canShrink
        larger.isEnabled = canGrow
        setFooter(transcript.footer.map(\.text))
        switch transcript.kind {
        case .lines:
            body = .transcript
            captionsOff = false
            applyVisibility()
            drawTranscript(transcript.captions, meeting: transcript.meeting, size: size, me: me, them: them)
        case .idle, .off, .waiting:
            body = .quiet
            let line: L10nKey = transcript.kind == .idle ? .cueCardTranscriptIdle : transcript.kind == .off ? .meetingLiveOff : .meetingLiveWaiting
            quietLabel.stringValue = line.text
            captionsOff = transcript.kind == .off
            needsLayout = true
            applyVisibility()
        }
    }

    private func drawTranscript(_ captions: [LiveCaption], meeting: String?, size: CGFloat, me: String, them: String) {
        guard let first = captions.first, let last = captions.last else { return }
        if shown != nil { shown = nil }
        let storage = text.textStorage
        let held = shownTranscript
        // Caption numbers restart at 1 in every meeting: the text on screen is the same text only for the same meeting.
        let sameMeeting = held?.meeting == meeting
        if let held, sameMeeting, held.first == first.seq, held.size == size, held.me == me, held.them == them,
           held.count <= captions.count, captions[held.count - 1].seq == held.last {
            guard captions.count > held.count else { return }
            let following = isAtBottom
            storage?.append(CueCardTranscriptText.render(captions[held.count...], previous: captions[held.count - 1].channel,
                                                         startsText: false, size: size, me: me, them: them))
            shownTranscript = (meeting, first.seq, captions.count, last.seq, size, me, them)
            if CueCardScroll.anchor(meetingChanged: false, wasFollowing: following) == .bottom { scrollToBottom() }
        } else {
            // A whole redraw: a new meeting starts at its newest line; the same meeting drawn again (the size or a name
            // changed) leaves a reader who scrolled up where they were.
            let following = held == nil || isAtBottom
            let origin = scroll.contentView.bounds.origin
            storage?.setAttributedString(CueCardTranscriptText.render(captions[...], previous: nil, startsText: true,
                                                                      size: size, me: me, them: them))
            shownTranscript = (meeting, first.seq, captions.count, last.seq, size, me, them)
            if CueCardScroll.anchor(meetingChanged: !sameMeeting, wasFollowing: following) == .bottom {
                scrollToBottom()
            } else {
                scroll.contentView.scroll(to: origin)
                scroll.reflectScrolledClipView(scroll.contentView)
            }
        }
    }

    /// The footer's lines; none hides it and gives the body the room.
    func setFooter(_ lines: [String]) {
        footer.stringValue = lines.joined(separator: "\n")
        let has = !lines.isEmpty
        footer.isHidden = !has || !bodyVisible
        scrollBottomToCard.isActive = !has
        scrollBottomToFooter.isActive = has
    }

    /// Whether the end of the text is on screen (a little slack for the rounding of the layout).
    var isAtBottom: Bool { scroll.contentView.bounds.maxY >= text.frame.maxY - 12 }

    func scrollToBottom() {
        text.layoutManager?.ensureLayout(for: text.textContainer!)
        text.scrollToEndOfDocument(nil)
    }

    /// The selected segment; its words are the card row's title (`CueCard` hands them to the row).
    func setMode(_ mode: CueCardMode) {
        modeControl.selectedSegment = CueCardMode.allCases.firstIndex(of: mode) ?? 0
    }

    private func applyVisibility() {
        let hasText = body == .notes || body == .transcript
        toolbar.isHidden = !bodyVisible
        scroll.isHidden = !bodyVisible || !hasText
        empty.isHidden = !bodyVisible || body != .notesEmpty
        quiet.isHidden = !bodyVisible || body != .quiet
        footer.isHidden = !bodyVisible || footer.stringValue.isEmpty
        applyHintsVisibility()
    }

    func setMaterialAlpha(_ alpha: Double) { material.alphaValue = CGFloat(alpha) }

    /// The toolbar, the strip and the body belong to the card; the plate is the row alone. The body keeps its scroll
    /// position across the change.
    private(set) var bodyVisible = false

    func setBodyVisible(_ visible: Bool) {
        bodyVisible = visible
        toolbarHeight.constant = visible ? CueCardPlacement.toolbarHeight : 0
        applyVisibility()
    }

    /// A card that opens starts at the top of its notes, or at the newest line of its transcript.
    func scrollToStart() {
        if body == .transcript {
            scrollToBottom()
        } else {
            scroll.contentView.scroll(to: .zero)
            scroll.reflectScrolledClipView(scroll.contentView)
        }
    }
}

/// The body's text view: read-only, and a mouse-down on it moves the window like the rest of the card.
final class CueCardTextView: NSTextView {
    override var mouseDownCanMoveWindow: Bool { true }
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
}

/// The notes as the card draws them. Inline Markdown (bold, italic, code; a link shows as its words) through Foundation's own parser, line
/// breaks kept as typed; a line that starts with `#` is a heading, drawn semibold without its marker. Lists stay as
/// typed. A line the parser refuses is shown as plain text.
enum CueCardText {
    static func render(_ text: String, size: CGFloat) -> NSAttributedString {
        let out = NSMutableAttributedString()
        let lines = text.components(separatedBy: "\n")
        for (index, line) in lines.enumerated() {
            if index > 0 { out.append(NSAttributedString(string: "\n", attributes: [.font: NSFont.systemFont(ofSize: size)])) }
            if let heading = headingText(line) {
                out.append(inline(heading, size: size, weight: .semibold))
            } else {
                out.append(inline(line, size: size, weight: .regular))
            }
        }
        let paragraph = NSMutableParagraphStyle()
        paragraph.lineSpacing = 3
        paragraph.paragraphSpacing = 8
        let shadow = NSShadow()
        shadow.shadowColor = NSColor.black.withAlphaComponent(0.55)
        shadow.shadowBlurRadius = 2
        shadow.shadowOffset = NSSize(width: 0, height: -1)
        let all = NSRange(location: 0, length: out.length)
        out.addAttributes([.paragraphStyle: paragraph, .shadow: shadow, .foregroundColor: NSColor.labelColor], range: all)
        return out
    }

    /// `# Title` … `###### Title`: the words after the marker. `#tag` (no space) is not a heading.
    static func headingText(_ line: String) -> String? {
        let marks = line.prefix(while: { $0 == "#" }).count
        guard (1...6).contains(marks) else { return nil }
        let rest = line.dropFirst(marks)
        guard rest.isEmpty || rest.first == " " else { return nil }
        return rest.trimmingCharacters(in: .whitespaces)
    }

    private static func inline(_ line: String, size: CGFloat, weight: NSFont.Weight) -> NSAttributedString {
        let base = NSFont.systemFont(ofSize: size, weight: weight)
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        guard let parsed = try? AttributedString(markdown: line, options: options) else {
            return NSAttributedString(string: line, attributes: [.font: base])
        }
        let out = NSMutableAttributedString()
        for run in parsed.runs {
            let intent = run.inlinePresentationIntent ?? []
            var attributes: [NSAttributedString.Key: Any] = [.font: font(base, size: size, weight: weight, intent: intent)]
            if intent.contains(.strikethrough) { attributes[.strikethroughStyle] = NSUnderlineStyle.single.rawValue }
            // A link is drawn as its words only: the body is not selectable or clickable, so a link style would be a
            // control that does nothing.
            out.append(NSAttributedString(string: String(parsed[run.range].characters), attributes: attributes))
        }
        return out
    }

    private static func font(_ base: NSFont, size: CGFloat, weight: NSFont.Weight, intent: InlinePresentationIntent) -> NSFont {
        if intent.contains(.code) { return .monospacedSystemFont(ofSize: size * 0.92, weight: weight) }
        var font = intent.contains(.stronglyEmphasized) ? NSFont.systemFont(ofSize: size, weight: .bold) : base
        if intent.contains(.emphasized) {
            font = NSFont(descriptor: font.fontDescriptor.withSymbolicTraits(.italic), size: size) ?? font
        }
        return font
    }
}
