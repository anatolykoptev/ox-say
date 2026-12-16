import Foundation

/// Command mode's endpointer. The streaming recognizer hands over the whole transcript
/// so far on every update (its tail may be revised); this turns it into whole sentences
/// that are safe to send to the session while the user is still talking, plus spoken
/// corrections ("нет, точнее ...", "scratch that") that replace what is queued.
///
/// Lean by design: each update reads only the text after the last emitted boundary
/// (cost is O(that tail), never the whole transcript), word lists are static sets built
/// once, there is no regex, and the only state is one UTF-8 byte offset.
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
        var held = 0
        // After a revision shifted earlier text, the offset can land inside a word:
        // skip that fragment instead of sending half a word.
        if let before = snapshot[..<from].last, Self.isWordChar(before), let first = chars.first,
           Self.isWordChar(first) {
            while held < chars.count, !chars[held].isWhitespace { held += 1 }
        }
        // `held` starts the text not yet sent (an unsafe sentence waits there for the
        // next one); `sentence` starts the sentence being read.
        var sentence = held
        var i = held
        while i < chars.count {
            guard Self.terminators.contains(chars[i]) else { i += 1; continue }
            var end = i
            while end + 1 < chars.count, Self.terminators.contains(chars[end + 1]) { end += 1 }
            let runEnd = end
            while end + 1 < chars.count, Self.closers.contains(chars[end + 1]) { end += 1 }
            let atBoundary = end + 1 == chars.count || chars[end + 1].isWhitespace
            if atBoundary, !Self.mayContinue(chars, runStart: i, runEnd: runEnd, end: end, isFinal: isFinal) {
                let text = Self.trimmed(chars[sentence...end])
                if !Self.hasContent(text) {
                    if held == sentence { held = end + 1 }   // punctuation only: consume silently
                    sentence = end + 1
                } else {
                    if Self.markerRest(text) != nil { held = sentence }   // a correction cancels held text
                    let joined = Self.trimmed(chars[held...end])
                    if let event = Self.safeEvent(joined) {
                        events.append(event)
                        held = end + 1
                    }
                    sentence = end + 1
                }
            }
            i = end + 1
        }
        if isFinal {
            if sentence < chars.count, Self.markerRest(Self.trimmed(chars[sentence...])) != nil { held = sentence }
            let tail = Self.trimmed(chars[held...])
            if Self.hasContent(tail) { events.append(Self.classify(tail)) }
            held = chars.count
        }
        chars.removeSubrange(held...)
        offset += String(chars).utf8.count
        return events
    }

    // MARK: - Rules

    private static let terminators: Set<Character> = [".", "!", "?", "…"]
    /// Quotes and brackets that may close right after a terminator: `."` `.)` `.»`.
    private static let closers: Set<Character> = ["\"", "'", "»", ")", "]", "”", "’"]

    /// Words a sentence cannot end on: prepositions, conjunctions, articles, a few particles.
    /// Stored folded (lowercase, ё -> е). Words that can end a command ("Дай мне.",
    /// "Turn it on.", "Undo that.") are deliberately absent: holding them delays the run.
    private static let unfinished: Set<String> = [
        // Russian
        "в", "во", "на", "с", "со", "к", "ко", "по", "за", "из", "изо", "от", "до", "для",
        "о", "об", "обо", "у", "при", "про", "без", "над", "под", "перед", "через",
        "и", "а", "но", "или", "либо", "чтобы", "если", "когда", "пока", "затем", "бы", "ли", "ни",
        "причем", "притом",
        // English
        "to", "the", "a", "an", "and", "or", "but", "of", "for", "with", "at", "by", "from", "into",
        "if", "when", "while",
    ]

    private struct Marker {
        let words: [String]
        /// The marker only counts when a comma follows it ("Actually, open Chrome").
        var needsComma = false
    }

    /// Sentence-initial correction markers as folded word sequences; longest tried first.
    private static let markers: [Marker] = [
        Marker(words: ["нет", "точнее"]), Marker(words: ["нет", "не", "то"]),
        Marker(words: ["стоп", "не", "так"]), Marker(words: ["я", "имею", "в", "виду"]),
        Marker(words: ["точнее"]), Marker(words: ["вернее"]), Marker(words: ["отмена"]),
        Marker(words: ["а", "нет"]),
        Marker(words: ["no", "i", "mean"]), Marker(words: ["scratch", "that"]),
        Marker(words: ["cancel", "that"]),
        Marker(words: ["i", "mean"], needsComma: true), Marker(words: ["actually"], needsComma: true),
    ].sorted { $0.words.count > $1.words.count }

    private static func isWordChar(_ c: Character) -> Bool { c.isLetter || c.isNumber || c == "'" }

    private static func hasContent(_ s: String) -> Bool { s.contains { $0.isLetter || $0.isNumber } }

    private static func fold(_ s: some StringProtocol) -> String {
        s.lowercased().replacingOccurrences(of: "ё", with: "е")
    }

    private static func trimmed(_ slice: ArraySlice<Character>) -> String {
        String(slice).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// True when the terminator run at `runStart...runEnd` is not (yet) a sentence end:
    /// "3." at the very end of a snapshot may still grow into "3.5", and a single "."
    /// after one letter is an abbreviation ("т. д.", "e.g.").
    private static func mayContinue(_ chars: [Character], runStart: Int, runEnd: Int, end: Int,
                                    isFinal: Bool) -> Bool {
        guard runStart == runEnd, chars[runStart] == ".", runStart > 0 else { return false }
        let prev = chars[runStart - 1]
        if prev.isNumber, end + 1 == chars.count, !isFinal { return true }
        // A one-letter word that cannot end a sentence ("и.", "a.") is a held sentence, not an abbreviation.
        guard prev.isLetter, !unfinished.contains(fold(String(prev))) else { return false }
        return runStart == 1 || !isWordChar(chars[runStart - 2])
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

    private static func classify(_ sentence: String) -> Event {
        if let rest = markerRest(sentence) { return .correction(rest) }
        return .sentence(sentence)
    }

    /// The text after a leading correction marker, or nil when the sentence has none.
    /// Reads at most the first four words.
    private static func markerRest(_ sentence: String) -> String? {
        var words: [String] = []
        var ends: [String.Index] = []
        var wordStart: String.Index?
        var idx = sentence.startIndex
        while idx < sentence.endIndex, words.count < 4 {
            if isWordChar(sentence[idx]) {
                if wordStart == nil { wordStart = idx }
            } else if let s = wordStart {
                words.append(fold(sentence[s..<idx])); ends.append(idx); wordStart = nil
            }
            idx = sentence.index(after: idx)
            if idx == sentence.endIndex, let s = wordStart {
                words.append(fold(sentence[s..<idx])); ends.append(idx)
            }
        }
        for marker in markers where words.count >= marker.words.count
            && Array(words.prefix(marker.words.count)) == marker.words {
            let after = ends[marker.words.count - 1]
            if marker.needsComma, sentence[after...].first != "," { continue }
            let rest = sentence[after...]
                .drop(while: { $0.isWhitespace || ",;:-—–.!?…".contains($0) })
            return String(rest)
        }
        return nil
    }
}
