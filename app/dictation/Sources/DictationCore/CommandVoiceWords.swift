import Foundation

/// The words command mode understands by voice, as data: one row per class, a Russian and an English column. Matching
/// is on the WHOLE utterance after folding (lowercase, ё -> е, punctuation and quotes dropped), so «стоп-кран» and
/// «не останавливайся» are not a stop. A transcript is never logged.
public enum CommandVoiceWords {
    public struct Row {
        public let ru: [String]
        public let en: [String]
        fileprivate let folded: Set<String>

        init(ru: [String], en: [String]) {
            self.ru = ru
            self.en = en
            folded = Set((ru + en).map(CommandVoiceWords.fold))
        }
    }

    /// Ends the run, like the Stop button.
    public static let stop = Row(ru: ["стоп", "хватит", "остановись", "отмена", "отмени"], en: ["stop", "cancel", "abort"])
    /// Answers a confirm yes.
    public static let yes = Row(ru: ["да", "давай", "подтверждаю", "отправляй", "ок", "окей"],
                                en: ["yes", "yep", "confirm", "go ahead"])
    /// Answers a confirm no. «стоп» and «отмена» are here too: inside a confirm they mean no.
    public static let no = Row(ru: ["нет", "не надо", "отмена", "стоп"], en: ["no", "cancel", "don't"])

    /// Lowercase, ё -> е, every run of non-letters (punctuation, hyphens, quotes) one space, apostrophes kept as `'`.
    static func fold(_ text: String) -> String {
        var out = ""
        var gap = false
        for c in text.lowercased() {
            let ch: Character = c == "ё" ? "е" : (c == "’" ? "'" : c)
            if ch.isLetter || ch.isNumber || ch == "'" {
                if gap, !out.isEmpty { out.append(" ") }
                gap = false
                out.append(ch)
            } else {
                gap = true
            }
        }
        return out
    }

    /// The whole utterance is a stop word.
    public static func isStop(_ transcript: String) -> Bool { stop.folded.contains(fold(transcript)) }

    /// true / false for a yes / no, nil for anything else (never read as yes). A word in both rows cannot happen:
    /// the shared ones («отмена», «стоп», «cancel») are in `no` only.
    public static func answer(_ transcript: String) -> Bool? {
        let text = fold(transcript)
        if no.folded.contains(text) { return false }
        return yes.folded.contains(text) ? true : nil
    }
}
