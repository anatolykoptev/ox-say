import DictationCore
import SwiftUI

/// The transcript: one row per turn, find inside it (⌘F, ⌘G, ⇧⌘G), and a click on a row plays the call from there.
/// The rows are a lazy stack, so a two-hour call costs what is on screen.
struct TranscriptTab: View {
    @ObservedObject var model: MainWindowModel
    let detail: MeetingDetail
    @State private var find = TranscriptFindState()
    @State private var findOpen = false
    @FocusState private var findFocused: Bool
    @State private var query = ""
    /// The parsed turns and the speakers' order, kept while the text is the same: a playback tick re-evaluates this
    /// view, and a two-hour transcript must not be parsed again for it.
    @State private var parsed = ParsedTranscript()

    private var info: MeetingInfo { detail.info }

    var body: some View {
        let (turns, order) = parsed.read(info.transcriptMD)
        if turns.isEmpty {
            Text(L10nKey.meetingTranscriptNone.text).foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            let gate = PlaybackGate.decide(audioDeleted: info.audioDeleted, recordingRunning: model.data.recordingElapsed != nil,
                                           status: info.status)
            let playing = playingTurn(turns)
            VStack(spacing: 0) {
                if findOpen { findBar(turns) }
                ScrollViewReader { proxy in
                    ScrollView {
                        LazyVStack(alignment: .leading, spacing: 6) {
                            ForEach(turns) { t in
                                TurnRow(turn: t, order: order[t.speaker] ?? 0, gate: gate, playing: playing == t.id,
                                        marks: find.marks(in: t.id)) { model.actions.playTurn(info.id, t) }
                                    .id(t.id)
                            }
                        }
                        .padding(.vertical, 18).padding(.horizontal, 14)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .onAppear { scrollToFocus(turns, proxy) }
                    .onChange(of: model.focus) { _ in scrollToFocus(turns, proxy) }
                    // The serial, not `current`: a new query that lands on the first match again, or Next with one
                    // match, leaves `current` where it was and must still scroll.
                    .onChange(of: find.serial) { _ in scrollToCurrentMatch(proxy) }
                }
            }
            .background(shortcuts(turns))
            // The Find command's ⌘F: it wins while this tab is on screen (the menu's precedence reads the flag).
            .onChange(of: model.transcriptFindSerial) { _ in openFind(turns) }
            .onAppear {
                model.transcriptOnScreen = true
                if let q = model.initialFind, !findOpen {
                    findOpen = true
                    query = q
                    find.setQuery(q, turns: turns)
                }
            }
            .onDisappear { model.transcriptOnScreen = false }
        }
    }

    // MARK: find

    private func findBar(_ turns: [TranscriptTurn]) -> some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
            TextField(L10nKey.findPlaceholder.text, text: $query)
                .textFieldStyle(.roundedBorder)
                .focused($findFocused)
                .onSubmit { find.next() }
                .onChange(of: query) { find.setQuery($0, turns: turns) }
                .frame(maxWidth: 260)
            Text(counter).font(.caption).monospacedDigit().foregroundStyle(.secondary)
                .frame(minWidth: 70, alignment: .leading)
            IconButton(symbol: "chevron.up", labelKey: .a11yFindPrevious) { find.previous() }
                .disabled(find.matches.isEmpty)
            IconButton(symbol: "chevron.down", labelKey: .a11yFindNext) { find.next() }
                .disabled(find.matches.isEmpty)
            Spacer()
            IconButton(symbol: "xmark", labelKey: .a11yFindClose) { closeFind() }
                .keyboardShortcut(.cancelAction)
        }
        .buttonStyle(.borderless)
        .padding(.horizontal, 14).padding(.vertical, 8)
        .background(.bar)
        .overlay(alignment: .bottom) { Divider() }
    }

    private var counter: String {
        if let p = find.position { return String(format: L10nKey.findCounter.text, p.index, p.total) }
        return query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? "" : L10nKey.findNone.text
    }

    /// ⌘G and ⇧⌘G step through the matches — invisible buttons that exist only while this tab does. ⌘F is not
    /// here: the one Find command lives in the Edit menu and reaches `openFind` through `transcriptFindSerial`.
    private func shortcuts(_ turns: [TranscriptTurn]) -> some View {
        ZStack {
            Button("") { find.next() }.keyboardShortcut("g", modifiers: .command)
            Button("") { find.previous() }.keyboardShortcut("g", modifiers: [.command, .shift])
        }
        .opacity(0).frame(width: 0, height: 0).allowsHitTesting(false).accessibilityHidden(true)
    }

    /// ⌘F: opens the bar, or with the bar already open only focuses the field; the match the user is on stays.
    private func openFind(_ turns: [TranscriptTurn]) {
        if !findOpen {
            findOpen = true
            find.setQuery(query, turns: turns)
        }
        // The field exists only after the bar is drawn: focus on the next turn of the run loop, not in this transaction.
        DispatchQueue.main.async { findFocused = true }
    }

    private func closeFind() {
        findOpen = false
        query = ""
        find.setQuery("", turns: [])
    }

    private func scrollToCurrentMatch(_ proxy: ScrollViewProxy) {
        guard let id = find.currentTurnID else { return }
        withAnimation { proxy.scrollTo(id, anchor: .center) }
    }

    /// A search hit that was clicked: the line it matched.
    private func scrollToFocus(_ turns: [TranscriptTurn], _ proxy: ScrollViewProxy) {
        guard let focus = model.focus, focus.meetingID == info.id,
              case .transcript(let start, let speaker) = focus.destination,
              let id = TurnLocator.turnID(start: start, speaker: speaker, in: turns) else { return }
        // After the rows are laid out.
        DispatchQueue.main.async { proxy.scrollTo(id, anchor: .center) }
    }

    private func playingTurn(_ turns: [TranscriptTurn]) -> Int? {
        guard let p = model.data.playback, p.meetingID == info.id else { return nil }
        return TurnClock.currentTurn(at: p.position, in: turns)
    }

}

/// The turns of one transcript text and the order their speakers first speak in, parsed once per text. A class, so
/// reading it during a view update changes no state and triggers no update.
final class ParsedTranscript {
    private var text: String?
    private var turns: [TranscriptTurn] = []
    private var order: [String: Int] = [:]

    func read(_ markdown: String?) -> ([TranscriptTurn], [String: Int]) {
        if text != markdown || (text == nil && turns.isEmpty && markdown != nil) {
            text = markdown
            turns = markdown.map(TranscriptTurn.parse) ?? []
            order = [:]
            for t in turns where order[t.speaker] == nil { order[t.speaker] = order.count }
        }
        return (turns, order)
    }
}

private struct TurnRow: View {
    let turn: TranscriptTurn
    let order: Int
    let gate: PlaybackGate
    let playing: Bool
    let marks: (ranges: [Range<Int>], current: Int?)
    let play: () -> Void
    @State private var hovering = false

    /// Speaker, time and the play glyph: the part of a turn that plays it. The words below stay a plain selectable text,
    /// so a double or triple click selects them and never starts the audio.
    private func header(glyph: Bool) -> some View {
        HStack(spacing: 6) {
            Text(turn.speaker).fontWeight(.semibold)
            Text(turn.time).font(.caption).monospacedDigit().foregroundStyle(.secondary)
            if glyph {
                Image(systemName: playing ? "speaker.wave.2.fill" : "play.circle")
                    .font(.caption).foregroundStyle(playing ? Color.accentColor : Color.secondary)
            }
        }
        .contentShape(Rectangle())
    }

    /// A `String`, not a literal: `.accessibilityLabel("...")` reads a literal as a localization key, so a speaker named
    /// like a key, or one with a `%`, would be looked up and misread. The `String` overload speaks it as it is.
    private var playFromHereLabel: String {
        "\(L10nKey.playFromHere.text), \(turn.speaker) \(turn.time)"
    }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            SpeakerAvatar(name: turn.speaker, index: order, size: 26)
            VStack(alignment: .leading, spacing: 2) {
                if gate.showsAffordance {
                    Button(action: play) { header(glyph: true) }
                        .buttonStyle(.plain)
                        .help(L10nKey.playFromHere.text)
                        .accessibilityLabel(playFromHereLabel)
                        .accessibilityAddTraits(.isButton)
                } else {
                    header(glyph: false)
                }
                // The turn's words as they are: no markup is read, so there is no link to make.
                Text(Highlights.styled(TextHighlight.attributed(turn.text, ranges: marks.ranges, current: marks.current)))
                    .fixedSize(horizontal: false, vertical: true).textSelection(.enabled)
            }
        }
        .padding(.horizontal, 10).padding(.vertical, 6)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(rowFill, in: RoundedRectangle(cornerRadius: 8))
        .onHover { hovering = $0 }
    }

    private var rowFill: Color {
        if playing { return Color.accentColor.opacity(0.12) }
        return hovering && gate.showsAffordance ? Color.primary.opacity(0.05) : Color.clear
    }
}

/// Play or pause, where it is, scrub, stop. Pinned between the meeting's header and its tabs (`PinnedPlayerModel`): idle
/// it offers play from the start with the call's length; while a recording runs it says why it will not play.
struct MiniPlayer: View {
    @ObservedObject var model: MainWindowModel
    let meetingID: String
    let pinned: PinnedPlayerModel
    @State private var scrub: Double?

    var body: some View {
        Group {
            if case .blocked(let reason) = pinned.mode {
                Label(reason.text, systemImage: "play.slash.fill")
                    .font(.caption).foregroundStyle(.tertiary)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .accessibilityElement(children: .combine)
            } else {
                // The full row is wider than the narrowest column — the slider holds its own minimum and the
                // close button was clipped at the edge: three variants, the first that fits wins.
                ViewThatFits(in: .horizontal) {
                    row(clock: .split)
                    row(clock: .merged)
                    row(clock: .merged, scrub: false)
                }
                .buttonStyle(.borderless)
            }
        }
        .padding(.horizontal, 16).padding(.vertical, 8)
        .background(.bar)
        .overlay(alignment: .bottom) { Divider() }
    }

    private var active: Bool { pinned.mode == .active }

    /// Where the clocks go: position and duration apart, or one "p / d" when the column is tight.
    private enum Clock { case split, merged }

    private func row(clock: Clock, scrub showsSlider: Bool = true) -> some View {
        let total = max(pinned.duration ?? pinned.position, 1)
        let position = MeetingBadgeModel.clock(scrub ?? pinned.position)
        let duration = pinned.duration.map(MeetingBadgeModel.clock) ?? "–:––"
        return HStack(spacing: 10) {
            Button {
                // Idle: nothing is loaded, so play starts from the top like a click on the first line.
                if active { model.actions.togglePlayback() } else { model.actions.playTurn(meetingID, PinnedPlayerModel.startTurn) }
            } label: {
                Image(systemName: pinned.isPlaying ? "pause.fill" : "play.fill").frame(width: 18)
            }
            .help((pinned.isPlaying ? L10nKey.playPause : L10nKey.playPlay).text)
            .accessibilityLabel((pinned.isPlaying ? L10nKey.playPause : L10nKey.playPlay).text)
            Text(clock == .split ? position : "\(position) / \(duration)")
                .font(.caption).monospacedDigit().foregroundStyle(.secondary)
            if showsSlider {
                Slider(value: Binding(get: { min(scrub ?? pinned.position, total) }, set: { scrub = $0 }), in: 0...total) { editing in
                    if !editing, let to = scrub {
                        model.actions.seekPlayback(to)
                        scrub = nil
                    }
                }
                .disabled(!active)
                .accessibilityLabel(L10nKey.playPosition.text)
            }
            if clock == .split {
                Text(duration).font(.caption).monospacedDigit().foregroundStyle(.secondary)
            }
            if active { IconButton(symbol: "xmark", labelKey: .a11yPlayStop) { model.actions.stopPlayback() } }
        }
    }
}
