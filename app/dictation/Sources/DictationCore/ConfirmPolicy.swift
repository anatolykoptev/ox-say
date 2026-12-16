import Foundation

public enum CommandLanguage: Equatable {
    case en
    case ru
}

/// Why an action needs the user's yes even when the model did not ask for one.
public enum ConfirmReason: Equatable {
    case riskyLabel
    case sendKey
    case cardNumber
}

/// Decides, in code and independent of the model, which actions need a confirm.
public enum ConfirmPolicy {
    /// Chat and mail apps, where Enter sends.
    static let chatBundleIDs: Set<String> = [
        "ru.keepcoder.Telegram", "org.telegram.desktop", "net.whatsapp.WhatsApp", "desktop.WhatsApp",
        "com.tinyspeck.slackmacgap", "com.apple.MobileSMS", "com.apple.mail", "com.hnc.Discord",
        "org.whispersystems.signal-desktop",
    ]

    /// A label token is risky when it is a stem plus one of these endings: `Send`, `Sending`,
    /// but not `Sender`.
    private static let englishStems = ["send", "delet", "remov", "pay", "buy", "order", "publish", "post", "submit"]
    private static let englishEndings: Set<String> = ["", "e", "es", "s", "ing", "ed", "ted"]

    /// Russian stems match at the START of a word, any ending: `Удалённая работа` matches `удал`,
    /// so it over-asks (one extra yes is the cheaper mistake). Stems avoid known nouns:
    /// `Отправитель` does not match, `Отправить` does.
    private static let russianStems = ["отправь", "отправить", "отправл", "отправк", "удал", "убра", "убер",
                                       "оплат", "оплач", "купи", "заказа", "закажи", "опублик", "запост",
                                       "подтвер"]

    /// Does a pressed element's label carry a risk word? Words are split on anything that is
    /// not a letter or digit (Unicode-aware), so Cyrillic labels work.
    static func isRiskyLabel(_ label: String) -> Bool {
        let tokens = label.lowercased().replacingOccurrences(of: "ё", with: "е")
            .split(whereSeparator: { !$0.isLetter && !$0.isNumber }).map(String.init)
        return tokens.contains { token in
            russianStems.contains { token.hasPrefix($0) }
                || englishStems.contains { stem in
                    token.hasPrefix(stem) && englishEndings.contains(String(token.dropFirst(stem.count)))
                }
        }
    }

    /// A 13-19 digit run (single spaces or dashes between digits allowed) that passes the Luhn check.
    static func containsCardNumber(_ text: String) -> Bool {
        var digits: [Int] = []
        func flush() -> Bool {
            defer { digits.removeAll() }
            guard (13...19).contains(digits.count) else { return false }
            var sum = 0
            for (offset, digit) in digits.reversed().enumerated() {
                var value = digit
                if offset % 2 == 1 { value *= 2; if value > 9 { value -= 9 } }
                sum += value
            }
            return sum % 10 == 0
        }
        var previous: Character = " "
        for character in text {
            if character.isASCII, let digit = character.wholeNumberValue {
                digits.append(digit)
            } else if (character == " " || character == "-"), previous.isASCII, previous.isNumber {
                // a separator may sit between two digits of one run
            } else if flush() { return true }
            previous = character
        }
        return flush()
    }

    private static func isSendKey(_ combo: KeyCombo) -> Bool {
        switch combo.keyCode {
        case 36, 76: return combo.modifiers.isEmpty || combo.modifiers == .command
        case 51: return combo.modifiers == .command
        default: return false
        }
    }

    /// - Parameters:
    ///   - elementLabel: the label of the element a `press` resolved to.
    ///   - focusedIsComposer: the focused element is a message composer, in any app.
    public static func reason(for command: Command, elementLabel: String?, frontmostBundleID: String?,
                              focusedIsComposer: Bool) -> ConfirmReason? {
        switch command {
        case .press:
            if let elementLabel, isRiskyLabel(elementLabel) { return .riskyLabel }
        case .menu(let path):
            if let last = path.last, isRiskyLabel(last) { return .riskyLabel }
        case .key(let combo):
            let chat = frontmostBundleID.map(chatBundleIDs.contains) ?? false
            if (chat || focusedIsComposer), isSendKey(combo) { return .sendKey }
        case .set(_, let text), .text(let text):
            if containsCardNumber(text) { return .cardNumber }
        default: break
        }
        return nil
    }

    /// The question for a confirm the model did not write itself.
    public static func question(for reason: ConfirmReason, label: String?, language: CommandLanguage) -> String {
        switch (reason, language) {
        case (.riskyLabel, .ru): return "Нажать «\(label ?? "")»?"
        case (.riskyLabel, .en): return "Press \"\(label ?? "")\"?"
        case (.sendKey, .ru): return "Отправить сообщение?"
        case (.sendKey, .en): return "Send the message?"
        case (.cardNumber, .ru): return "Ввести номер карты?"
        case (.cardNumber, .en): return "Enter a card number?"
        }
    }
}
