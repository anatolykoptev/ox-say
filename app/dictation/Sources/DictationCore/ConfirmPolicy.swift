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
    /// Enter (or text that ends a line) in a terminal runs a command.
    case terminalCommand
    /// Cmd+Q / Cmd+W while the focused window has unsaved changes.
    case unsavedDocument
    /// `open` of an app whose name carries a risk word (an uninstaller, an eraser).
    case openRisky
    /// `open` of a file path: it may be a script, an app or an installer.
    case openFile
}

/// What the policy needs to know about the screen at the moment an action runs. Read live by the environment;
/// the empty value means nothing is known, so nothing is withheld on its account (the real environment always fills it).
public struct FocusSnapshot: Equatable {
    public var windowTitle: String?
    /// AX role of the focused element, e.g. `AXSecureTextField`.
    public var elementRole: String?
    /// The focused element's title or description (a VS Code terminal says so there).
    public var elementDescription: String?
    /// The focused window has unsaved changes.
    public var documentEdited: Bool
    /// The focused element says it takes text: AXEditable is true or its AXValue is settable.
    public var acceptsText: Bool

    public init(windowTitle: String? = nil, elementRole: String? = nil, elementDescription: String? = nil,
                documentEdited: Bool = false, acceptsText: Bool = false) {
        self.windowTitle = windowTitle
        self.elementRole = elementRole
        self.elementDescription = elementDescription
        self.documentEdited = documentEdited
        self.acceptsText = acceptsText
    }

    /// The focused element is an agent chat input: what `AgentChatCollector` recognises, read off the role and label.
    public var isAgentChatInput: Bool {
        guard let elementRole else { return false }
        return AgentChatLocator.chatKind(role: elementRole, title: nil, description: elementDescription,
                                         patterns: AgentChatPattern.standard) != nil
    }

    /// A role was read and it is a non-text container (a list, a table): keystrokes there are shortcuts or
    /// type-to-select, not text. An unread (nil) or unlisted role is unknown, not blocked.
    public var blocksTyping: Bool {
        guard let elementRole, !acceptsText else { return false }
        return Self.containerRoles.contains(elementRole)
    }

    /// Generic roles (AXGroup, AXWindow, ...) are left out: Chromium and Electron report them while a web editor has the focus.
    private static let containerRoles: Set<String> = ["AXList", "AXOutline", "AXTable", "AXBrowser", "AXScrollArea"]
}

/// An action the executor never runs, whatever the model or the user says.
public enum ActionRefusal: Equatable {
    case withheld
    case systemPrompt
    case secureField
    /// A line the model wrote aimed at an agent chat's input: the input only takes `handoff`.
    case agentChatInput

    public var message: String {
        switch self {
        case .withheld: return ConfirmPolicy.withheldLine
        case .systemPrompt: return ConfirmPolicy.systemPromptLine
        case .secureField: return "secure text field: nothing is typed there"
        case .agentChatInput: return "refused: agent chat inputs only take handoff \"<chat>\" : <task>"
        }
    }
}

/// Decides, in code and independent of the model, which actions need a confirm.
public enum ConfirmPolicy {
    /// Chat and mail apps, where Enter sends.
    static let chatBundleIDs: Set<String> = [
        "ru.keepcoder.Telegram", "org.telegram.desktop", "net.whatsapp.WhatsApp", "desktop.WhatsApp",
        "com.tinyspeck.slackmacgap", "com.apple.MobileSMS", "com.apple.mail", "com.hnc.Discord",
        "org.whispersystems.signal-desktop",
    ]

    static let terminalBundleIDs: Set<String> = [
        "com.apple.Terminal", "com.googlecode.iterm2", "dev.warp.Warp-Stable", "dev.warp.Warp",
        "com.mitchellh.ghostty", "net.kovidgoyal.kitty", "org.alacritty",
    ]

    /// Editors with an integrated terminal: Enter there is a command only when the focused element says terminal.
    static let editorBundleIDs: Set<String> = [
        "com.microsoft.VSCode", "com.microsoft.VSCodeInsiders", "com.visualstudio.code.oss",
        "com.todesktop.230313mzl4w4u92",
    ]

    /// Apps whose windows are never observed or acted on: secrets live there.
    static let withheldBundleIDs: Set<String> = [
        "com.1password.1password", "com.agilebits.onepassword7", "com.agilebits.onepassword-osx",
        "com.bitwarden.desktop", "org.keepassxc.keepassxc", "com.dashlane.dashlane",
        "com.lastpass.lastpassmacdesktop", "com.apple.Passwords", "com.apple.keychainaccess",
        "com.apple.coreauthd", "com.apple.coreautha",
    ]

    /// The system's own permission and authentication UI: consent alerts ("X wants to control Y"), password sheets,
    /// the Accessibility grant prompt. Only the person answers these; a model that presses Allow grants a permission
    /// nobody asked for. Verified against the bundles on macOS 27 (`SecurityAgent.bundle`, `coreautha.bundle`, the
    /// CoreServices / UniversalAccess agents).
    static let systemPromptBundleIDs: Set<String> = [
        "com.apple.UserNotificationCenter", "com.apple.SecurityAgent", "com.apple.coreservices.uiagent",
        "com.apple.accessibility.universalAccessAuthWarn", "com.apple.LocalAuthentication.UIAgent",
    ]

    /// A window title with one of these (lowercased) is a private-browsing window.
    private static let privateTitleMarkers = ["private browsing", "private window", "incognito", "inprivate",
                                              "частный доступ", "приватное окно", "приватный просмотр", "инкогнито"]

    public static let withheldLine = "window withheld: private"
    public static let systemPromptLine =
        "this is a macOS permission or password prompt: only the person answers it; ask them"

    /// The frontmost app is the system's permission or password UI.
    public static func isSystemPrompt(bundleID: String?) -> Bool {
        bundleID.map(systemPromptBundleIDs.contains) ?? false
    }

    /// What the model reads in place of a withheld window: a system prompt says to ask the person.
    public static func withheldText(bundleID: String?) -> String {
        isSystemPrompt(bundleID: bundleID) ? systemPromptLine : withheldLine
    }

    /// Observation and actions both stop here: a secrets app, the system's permission UI, or a private-browsing window.
    public static func isWithheld(bundleID: String?, windowTitle: String?) -> Bool {
        if let bundleID, withheldBundleIDs.contains(bundleID) || systemPromptBundleIDs.contains(bundleID) { return true }
        guard let title = windowTitle?.lowercased() else { return false }
        return privateTitleMarkers.contains { title.contains($0) }
    }

    /// A label token is risky when it is a stem plus one of these endings: `Send`, `Sending`,
    /// but not `Sender`.
    private static let englishStems = ["send", "delet", "remov", "pay", "buy", "order", "publish", "post", "submit",
                                        "discard", "eras", "transfer", "install", "uninstall", "checkout", "purchas",
                                        "subscrib", "payment", "reset", "revok", "logout", "signout"]
    private static let englishEndings: Set<String> = ["", "e", "es", "s", "ing", "ed", "ted", "ting", "red", "ring"]
    /// Word sequences, each word exact. `format` alone is a menu, so only a disk-like object after it counts.
    private static let englishPhrases: [[String]] = [
        ["empty", "trash"], ["empty", "bin"], ["sign", "out"], ["log", "out"], ["sign", "off"], ["check", "out"],
        ["format", "disk"], ["format", "drive"], ["format", "volume"], ["format", "usb"],
    ]
    /// Russian phrase words match at their start.
    private static let russianPhrases: [[String]] = [
        ["выйти", "из", "аккаунт"], ["выход", "из", "аккаунт"], ["выйти", "из", "учетн"], ["выход", "из", "учетн"],
    ]
    /// Whole words only: `перевод` is a transfer, `переводчик` is a translator.
    private static let russianWholeWords: Set<String> = ["стер", "перевод", "перевода", "переводу", "переводы", "переводом",
                                                         "переводов"]

    /// Russian stems match at the START of a word, any ending: `Удалённая работа` matches `удал`,
    /// so it over-asks (one extra yes is the cheaper mistake). Stems avoid known nouns:
    /// `Отправитель` does not match, `Отправить` does.
    private static let russianStems = ["отправь", "отправить", "отправл", "отправк", "удал", "убра", "убер",
                                       "оплат", "оплач", "купи", "заказа", "закажи", "опублик", "запост",
                                       "подтвер", "стерет", "стерл", "стерт", "очист", "очищ", "корзин",
                                       "перевест", "переведи", "покупк", "покупае", "покупаю", "покупать",
                                       "подписк", "подпишис", "подпишит", "установи", "установк", "установл",
                                       "сброс", "сбрас", "отозв"]

    /// Does a pressed element's label carry a risk word? Words are split on anything that is
    /// not a letter or digit (Unicode-aware), so Cyrillic labels work.
    static func isRiskyLabel(_ label: String) -> Bool {
        let tokens = label.lowercased().replacingOccurrences(of: "ё", with: "е")
            .split(whereSeparator: { !$0.isLetter && !$0.isNumber }).map(String.init)
        return tokens.contains { token in
            russianWholeWords.contains(token)
                || russianStems.contains { token.hasPrefix($0) }
                || englishStems.contains { stem in
                    token.hasPrefix(stem) && englishEndings.contains(String(token.dropFirst(stem.count)))
                }
        } || containsPhrase(tokens, englishPhrases, prefix: false) || containsPhrase(tokens, russianPhrases, prefix: true)
    }

    private static func containsPhrase(_ tokens: [String], _ phrases: [[String]], prefix: Bool) -> Bool {
        phrases.contains { phrase in
            guard tokens.count >= phrase.count else { return false }
            return (0...(tokens.count - phrase.count)).contains { start in
                phrase.indices.allSatisfy { i in
                    prefix ? tokens[start + i].hasPrefix(phrase[i]) : tokens[start + i] == phrase[i]
                }
            }
        }
    }

    private static func isTerminal(bundleID: String?, focus: FocusSnapshot) -> Bool {
        guard let bundleID else { return false }
        if terminalBundleIDs.contains(bundleID) { return true }
        guard editorBundleIDs.contains(bundleID) else { return false }
        return [focus.elementRole, focus.elementDescription].contains { $0?.lowercased().contains("terminal") == true }
    }

    /// At most 80 characters on one line, for a question that shows what is about to run.
    static func capped(_ text: String) -> String {
        let line = text.split(whereSeparator: { $0.isWhitespace }).joined(separator: " ")
        return line.count > 80 ? String(line.prefix(80)) + "…" : line
    }

    /// Whether the executor refuses the command outright. `elementRole` is the role of the element a `set` targets;
    /// `text` goes to the focused element, so its role comes from `focus`. An agent chat input takes only the lines a
    /// `handoff` plans (`fromPlan`): a `set` aimed at one (`elementIsAgentChat`), and `text` or Enter while it holds the
    /// keyboard focus, are refused for every line the model wrote. `focusIsAgentChat` is what the live focus read cannot
    /// say (it can come back empty): the run's own `focus` or the observation's `focused:` element is a chat input.
    public static func refusal(for command: Command, elementRole: String?, frontmostBundleID: String?,
                               focus: FocusSnapshot, elementIsAgentChat: Bool = false, focusIsAgentChat: Bool = false,
                               fromPlan: Bool = false) -> ActionRefusal? {
        switch command {
        case .press, .focus, .set, .text, .key, .hotkey, .scroll, .menu:
            if isSystemPrompt(bundleID: frontmostBundleID) { return .systemPrompt }
            if isWithheld(bundleID: frontmostBundleID, windowTitle: focus.windowTitle) { return .withheld }
        default: return nil
        }
        switch command {
        case .set where elementRole == "AXSecureTextField": return .secureField
        case .text where focus.elementRole == "AXSecureTextField": return .secureField
        case _ where fromPlan: return nil
        case .set where elementIsAgentChat: return .agentChatInput
        case .text where focus.isAgentChatInput || focusIsAgentChat: return .agentChatInput
        case .key(let combo) where isEnterKey(combo) && (focus.isAgentChatInput || focusIsAgentChat):
            return .agentChatInput
        default: return nil
        }
    }

    /// Menu items that end a session, erase or power down, matched on the folded start of the title
    /// (`Quit Safari`, `Завершить Safari`).
    private static let systemMenuPrefixes = [
        "move to trash", "empty trash", "erase", "quit", "log out", "shut down", "restart", "sleep", "force quit",
        "переместить в корзину", "очистить корзину", "стереть", "завершить", "выйти", "выключить", "перезагрузить",
        "режим сна",
    ]

    static func isSystemMenuItem(_ title: String) -> Bool {
        let folded = MenuPath.fold(title)
        return systemMenuPrefixes.contains { folded.hasPrefix($0) }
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

    /// Swift's `"\r\n"` is one Character, so line breaks are matched per scalar.
    private static let lineBreaks: Set<Unicode.Scalar> = ["\n", "\r", "\u{85}", "\u{2028}", "\u{2029}"]

    /// What a shell reads as a finished line: Return or keypad Enter with any modifier, ctrl+m (CR), ctrl+j (LF)
    /// and ctrl+o (readline accept-line).
    private static func runsLine(_ combo: KeyCombo) -> Bool {
        if isEnterKey(combo) { return true }
        return combo.modifiers.contains(.control) && [46, 38, 31].contains(combo.keyCode)
    }

    /// Return or keypad Enter, with any modifier.
    private static func isEnterKey(_ combo: KeyCombo) -> Bool { combo.keyCode == 36 || combo.keyCode == 76 }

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
    ///   - focus: the focused window and element; a `hotkey` is judged as the `key` it resolves to.
    public static func reason(for command: Command, elementLabel: String?, frontmostBundleID: String?,
                              focusedIsComposer: Bool, focus: FocusSnapshot = FocusSnapshot()) -> ConfirmReason? {
        switch command {
        case .press:
            if let elementLabel, isRiskyLabel(elementLabel) { return .riskyLabel }
        case .open(let name):
            if isRiskyLabel(name) { return .openRisky }
        case .menu(let path):
            if let last = path.last, isRiskyLabel(last) || isSystemMenuItem(last) { return .riskyLabel }
        case .openTarget(let target, _):
            // A file may be a script, an app or an installer: every path asks, links and plain folders do not.
            if let url = OpenTarget.url(for: target), url.isFileURL, !OpenTarget.isPlainFolder(url) { return .openFile }
        case .key(let combo):
            if isTerminal(bundleID: frontmostBundleID, focus: focus),
               runsLine(combo) { return .terminalCommand }
            let chat = frontmostBundleID.map(chatBundleIDs.contains) ?? false
            if (chat || focusedIsComposer), isSendKey(combo) { return .sendKey }
            if focus.documentEdited, combo.modifiers == .command, combo.keyCode == 12 || combo.keyCode == 13 {
                return .unsavedDocument
            }
        case .text(let text):
            if isTerminal(bundleID: frontmostBundleID, focus: focus), text.unicodeScalars.contains(where: { lineBreaks.contains($0) }) {
                return .terminalCommand
            }
            if containsCardNumber(text) { return .cardNumber }
        case .set(_, let text):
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
        case (.terminalCommand, .ru): return label.map { "Выполнить в терминале: \(capped($0))?" } ?? "Нажать Enter в терминале?"
        case (.terminalCommand, .en): return label.map { "Run in the terminal: \(capped($0))?" } ?? "Press Enter in the terminal?"
        case (.unsavedDocument, .ru): return "Закрыть, в документе есть несохранённые изменения?"
        case (.unsavedDocument, .en): return "Close? The document has unsaved changes."
        case (.openRisky, .ru): return "Открыть «\(label ?? "")»?"
        case (.openRisky, .en): return "Open \"\(label ?? "")\"?"
        case (.openFile, .ru): return "Открыть файл «\(label ?? "")»?"
        case (.openFile, .en): return "Open the file \"\(label ?? "")\"?"
        }
    }
}
