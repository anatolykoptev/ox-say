import Foundation

/// Command mode's endpointer. The streaming recognizer hands over the whole transcript
/// so far on every update (its tail may be revised); this turns it into whole sentences
/// that are safe to send to the session while the user is still talking, plus spoken
/// corrections ("нет, точнее ...", "scratch that") that replace what is queued.
///
/// Lean by design: only the text after the last emitted boundary is looked at, word
/// lists are static sets built once, and the only state is one character offset.
public struct CommandUtteranceSplitter {
    public enum Event: Equatable {
        /// A complete sentence, safe to send.
        case sentence(String)
        /// A sentence that began with a correction marker: cancel queued lines and apply
        /// this text (marker removed; may be empty when the marker stood alone).
        case correction(String)
    }

    /// UTF-8 bytes of the transcript already handed out (or deliberately skipped).
    /// Bytes, not characters, so finding the tail is O(1) on a native string.
    private var offset = 0

    public init() {}

    /// Feed the latest snapshot. `isFinal` (key release) flushes an unfinished tail.
    public mutating func update(_ snapshot: String, isFinal: Bool = false) -> [Event] {
        let utf8 = snapshot.utf8
        guard offset < utf8.count else { return [] }
        let from = utf8.index(utf8.startIndex, offsetBy: offset)
        var chars = Array(snapshot[from...])
        var events: [Event] = []
        var start = 0
        // After a revision shifted earlier text, the offset can land inside a word:
        // skip that fragment instead of sending half a word.
        if let before = snapshot[..<from].last, Self.isWordChar(before), let first = chars.first,
           Self.isWordChar(first) {
            while start < chars.count, !chars[start].isWhitespace { start += 1 }
        }
        var consumed = start
        var i = start
        while i < chars.count {
            guard Self.terminators.contains(chars[i]) else { i += 1; continue }
            var end = i
            while end + 1 < chars.count, Self.terminators.contains(chars[end + 1]) { end += 1 }
            if end + 1 == chars.count || chars[end + 1].isWhitespace {
                let sentence = Self.trimmed(chars[start...end])
                if !sentence.isEmpty, let event = Self.safeEvent(sentence) {
                    events.append(event)
                    start = end + 1
                    consumed = start
                }
            }
            i = end + 1
        }
        if isFinal {
            let tail = Self.trimmed(chars[start...])
            if !tail.isEmpty { events.append(Self.classify(tail)) }
            consumed = chars.count
        }
        chars.removeSubrange(consumed...)
        offset += String(chars).utf8.count
        return events
    }

    // MARK: - Rules

    private static let terminators: Set<Character> = [".", "!", "?", "…"]

    /// Words a sentence cannot end on: prepositions, conjunctions, particles, pronoun stubs.
    /// Stored folded (lowercase, ё -> е).
    private static let unfinished: Set<String> = [
        // Russian
        "в", "во", "на", "с", "со", "к", "ко", "по", "за", "из", "изо", "от", "до", "для",
        "о", "об", "обо", "у", "при", "про", "без", "над", "под", "перед", "через",
        "и", "а", "но", "или", "либо", "что", "чтобы", "если", "когда", "пока", "как",
        "потом", "затем", "то", "не", "ни", "бы", "ли",
        "это", "эту", "этот", "эта", "эти", "этого", "этой", "мне", "мой", "моя", "мою", "мое", "мои",
        // English
        "to", "the", "a", "an", "and", "or", "but", "of", "in", "on", "for", "with", "then",
        "that", "this", "at", "by", "from", "into", "if", "when", "while", "my", "your", "our", "its",
    ]

    /// Sentence-initial correction markers as folded word sequences; longest tried first.
    private static let markers: [[String]] = [
        ["нет", "точнее"], ["нет", "не", "то"], ["стоп", "не", "так"], ["я", "имею", "в", "виду"],
        ["точнее"], ["вернее"], ["отмена"], ["а", "нет"],
        ["no", "i", "mean"], ["scratch", "that"], ["cancel", "that"], ["i", "mean"], ["actually"],
    ].sorted { $0.count > $1.count }

    private static func isWordChar(_ c: Character) -> Bool { c.isLetter || c.isNumber || c == "'" }

    private static func fold(_ s: some StringProtocol) -> String {
        s.lowercased().replacingOccurrences(of: "ё", with: "е")
    }

    private static func trimmed(_ slice: ArraySlice<Character>) -> String {
        String(slice).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// The event for a terminated sentence, or nil while it must be held. A correction
    /// marker standing alone ("scratch that.") is complete even though "that" is not.
    private static func safeEvent(_ sentence: String) -> Event? {
        let event = classify(sentence)
        if case .correction(let rest) = event, rest.isEmpty { return event }
        return endsSafely(sentence) ? event : nil
    }

    /// True when the sentence's last word is not one that must be followed by more.
    private static func endsSafely(_ sentence: String) -> Bool {
        guard let last = sentence.split(whereSeparator: { !isWordChar($0) }).last else { return true }
        return !unfinished.contains(fold(last))
    }

    /// Reads at most the first four words; a leading marker becomes a correction.
    private static func classify(_ sentence: String) -> Event {
        var words: [String] = []
        var ends: [String.Index] = []
        var wordStart: String.Index?
        var idx = sentence.startIndex
        while idx < sentence.endIndex {
            let c = sentence[idx]
            let next = sentence.index(after: idx)
            if isWordChar(c) {
                if wordStart == nil { wordStart = idx }
            } else if let s = wordStart {
                words.append(fold(sentence[s..<idx])); ends.append(idx); wordStart = nil
            }
            idx = next
            if idx == sentence.endIndex, let s = wordStart {
                words.append(fold(sentence[s..<idx])); ends.append(idx)
            }
            if words.count >= 4 { break }
        }
        for marker in markers where words.count >= marker.count && Array(words.prefix(marker.count)) == marker {
            let rest = sentence[ends[marker.count - 1]...]
                .drop(while: { $0.isWhitespace || ",;:-—–.!?…".contains($0) })
            return .correction(String(rest))
        }
        return .sentence(sentence)
    }
}
