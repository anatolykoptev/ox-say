import Foundation

/// What the cue card's hints strip draws, as plain values: one line per hint, newest first, the glyph that names where
/// it comes from, the label in front of the text, and whether it is the model's own knowledge (`general`, unverified).
public enum LiveHintsStrip {
    public struct Line: Equatable {
        public var symbol: String
        /// `label_text` of the daemon ("from notes"); for an unverified line the "unverified" mark; nil on an `ask`.
        public var label: String?
        public var text: String
        public var unverified: Bool
    }

    /// One glyph per line (system symbols only): the notes, a caption, a general-knowledge line, a question to ask.
    public static func symbol(for hint: LiveHint) -> String {
        switch hint.kind {
        case .ask: return "arrow.turn.down.right"
        case .general: return "questionmark.circle"
        case .missing: return "captions.bubble"
        case .answer, .note: return hint.src == .transcript ? "captions.bubble" : "text.quote"
        }
    }

    public static func lines(_ view: LiveHintsView) -> [Line] {
        view.lines.map { hint in
            let unverified = hint.kind == .general || hint.src == .general
            return Line(symbol: symbol(for: hint), label: unverified ? L10nKey.hintsUnverified.text : hint.labelText,
                        text: hint.text, unverified: unverified)
        }
    }

    /// The separator between a line's label and its text.
    public static let separator = " · "
}
