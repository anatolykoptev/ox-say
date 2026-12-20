import XCTest
@testable import DictationCore

final class ConfirmPolicyTests: XCTestCase {
    private func reason(_ command: Command, label: String? = nil, app: String? = nil, composer: Bool = false) -> ConfirmReason? {
        ConfirmPolicy.reason(for: command, elementLabel: label, frontmostBundleID: app, focusedIsComposer: composer)
    }

    func testRiskyLabelsRussianAndEnglish() {
        for label in ["Отправить", "отправить сообщение", "Удалить", "Удалить навсегда", "Оплатить заказ", "Купить",
                      "Заказать", "Опубликовать", "Запостить", "Подтвердить", "Send", "Send message", "Delete",
                      "Remove", "Pay now", "Buy", "Order", "Publish", "Post", "Submit", "Отправлено", "Оплата"] {
            XCTAssertEqual(reason(.press(.label(label)), label: label), .riskyLabel, label)
        }
    }

    func testInflectionsMatchByStem() {
        for label in ["Удаление", "Удалим", "Оплачу", "Опубликуем", "Подтверждаю", "Deleting", "Removed", "Sending"] {
            XCTAssertEqual(reason(.press(.id("e1")), label: label), .riskyLabel, label)
        }
    }

    /// Stems match at word START only, and the same noun-vs-verb split holds in both languages.
    func testNoFalsePositiveInsideOtherWordsOrNouns() {
        for label in ["Отправитель", "Sender", "Postal code", "Backend", "Resend", "Spending", "Назад", "Открыть",
                      "Купон", "Сохранить", "Cancel", "Inbox", "Compose", "Заказчик"] {
            XCTAssertNil(reason(.press(.id("e1")), label: label), label)
        }
    }

    /// Documented over-ask: a Russian stem matches any ending, so a label that merely CONTAINS the word
    /// `Удалённая` asks for a yes. One extra confirm is the cheaper mistake.
    func testRussianStemOverAsksOnRelatedWords() {
        XCTAssertEqual(reason(.press(.id("e1")), label: "Удалённая работа"), .riskyLabel)
        XCTAssertEqual(reason(.press(.id("e1")), label: "Группа: Подтверждение"), .riskyLabel, "a later word in the label counts")
    }

    func testPressWithoutALabelOrWithASafeLabelNeedsNoConfirm() {
        XCTAssertNil(reason(.press(.id("e1")), label: nil))
        XCTAssertNil(reason(.press(.id("e1")), label: "Open"))
    }

    func testEnterInAChatAppNeedsConfirmButNotInNotes() {
        let enter = Command.key(KeyCombo(keyCode: 36))
        XCTAssertEqual(reason(enter, app: "ru.keepcoder.Telegram"), .sendKey)
        XCTAssertEqual(reason(.key(KeyCombo(modifiers: .command, keyCode: 36)), app: "com.tinyspeck.slackmacgap"), .sendKey)
        XCTAssertEqual(reason(.key(KeyCombo(modifiers: .command, keyCode: 51)), app: "com.apple.mail"), .sendKey)
        XCTAssertNil(reason(enter, app: "com.apple.Notes"))
        XCTAssertNil(reason(enter, app: nil))
        XCTAssertNil(reason(.key(KeyCombo(keyCode: 48)), app: "ru.keepcoder.Telegram"), "tab is not a send")
        XCTAssertNil(reason(.key(KeyCombo(modifiers: .shift, keyCode: 36)), app: "ru.keepcoder.Telegram"), "shift+enter is a newline")
    }

    func testEnterInAnyAppWithAMessageComposerFocused() {
        XCTAssertEqual(reason(.key(KeyCombo(keyCode: 36)), app: "com.apple.Notes", composer: true), .sendKey)
    }

    func testLuhnPositiveAndNegative() {
        XCTAssertTrue(ConfirmPolicy.containsCardNumber("4111111111111111"))
        XCTAssertTrue(ConfirmPolicy.containsCardNumber("card 4111 1111 1111 1111 exp"))
        XCTAssertTrue(ConfirmPolicy.containsCardNumber("5500-0000-0000-0004"))
        XCTAssertTrue(ConfirmPolicy.containsCardNumber("378282246310005"), "15 digits")
        XCTAssertFalse(ConfirmPolicy.containsCardNumber("4111111111111112"), "fails Luhn")
        XCTAssertFalse(ConfirmPolicy.containsCardNumber("order 12345678"), "too short")
        XCTAssertFalse(ConfirmPolicy.containsCardNumber("call +7 999 123 45 67"))
        XCTAssertFalse(ConfirmPolicy.containsCardNumber("no digits"))
    }

    func testCardNumberInSetAndTextNeedsConfirm() {
        XCTAssertEqual(reason(.text("pay with 4111 1111 1111 1111")), .cardNumber)
        XCTAssertEqual(reason(.set(id: "e1", text: "4111111111111111")), .cardNumber)
        XCTAssertNil(reason(.text("4111111111111112")))
    }

    func testGeneratedQuestionFollowsTheLanguage() {
        XCTAssertEqual(ConfirmPolicy.question(for: .riskyLabel, label: "Отправить", language: .ru), "Нажать «Отправить»?")
        XCTAssertEqual(ConfirmPolicy.question(for: .riskyLabel, label: "Send", language: .en), "Press \"Send\"?")
        XCTAssertEqual(ConfirmPolicy.question(for: .sendKey, label: nil, language: .ru), "Отправить сообщение?")
        XCTAssertEqual(ConfirmPolicy.question(for: .cardNumber, label: nil, language: .en), "Enter a card number?")
    }

    // MARK: Safety v2

    private func reason(_ command: Command, app: String?, focus: FocusSnapshot) -> ConfirmReason? {
        ConfirmPolicy.reason(for: command, elementLabel: nil, frontmostBundleID: app, focusedIsComposer: false, focus: focus)
    }

    func testWiderRiskStemsEnglishAndRussian() {
        for label in ["Discard", "Erase Disk", "Empty Trash", "Transfer", "Transferring funds", "Install", "Uninstall",
                      "Checkout", "Check out", "Purchase", "Subscribe", "Payment", "Payments", "Format Disk", "Reset",
                      "Revoke access", "Sign Out", "Log out", "Logout", "Delete and archive",
                      "Удалить", "Стереть", "Стёр данные", "Очистить кэш", "Очистка", "Корзина", "Перевод средств",
                      "Перевести", "Оплатить", "Купить", "Покупка", "Подписка", "Установить", "Установка", "Сбросить",
                      "Сброс настроек", "Отозвать", "Выйти из аккаунта", "Выход из аккаунта", "Выйти из учётной записи"] {
            XCTAssertEqual(reason(.press(.id("e1")), label: label), .riskyLabel, label)
        }
    }

    func testHarmlessWordsAreNotOverMatched() {
        for label in ["Format", "Formatting options", "Installer notes", "Eraser", "Resettable",
                      "Transformer", "Orderly", "Subscriber list", "Archive", "Log in", "Sign in", "Login", "Stereo",
                      "Стерео", "Переводчик", "Покупатель", "Подписать", "Выйти из полноэкранного режима", "Выход",
                      "Выйти на улицу", "Настройки", "Записать", "Открыть корень"] {
            XCTAssertNil(reason(.press(.id("e1")), label: label), label)
        }
    }

    /// Mutation: dropping an id from `systemPromptBundleIDs` -> RED.
    func testSystemPermissionUIIsWithheldAndSaysToAskThePerson() {
        for id in ["com.apple.UserNotificationCenter", "com.apple.SecurityAgent", "com.apple.coreservices.uiagent",
                   "com.apple.accessibility.universalAccessAuthWarn", "com.apple.LocalAuthentication.UIAgent"] {
            XCTAssertTrue(ConfirmPolicy.isWithheld(bundleID: id, windowTitle: nil), id)
            XCTAssertEqual(ConfirmPolicy.withheldText(bundleID: id), ConfirmPolicy.systemPromptLine, id)
            XCTAssertEqual(ConfirmPolicy.refusal(for: .press(.id("e1")), elementRole: nil, frontmostBundleID: id, focus: FocusSnapshot()),
                           .systemPrompt, id)
        }
        XCTAssertEqual(ConfirmPolicy.withheldText(bundleID: "com.1password.1password"), ConfirmPolicy.withheldLine)
    }

    func testWithheldAppsAndPrivateWindows() {
        for id in ["com.1password.1password", "com.agilebits.onepassword7", "com.bitwarden.desktop", "org.keepassxc.keepassxc",
                   "com.dashlane.dashlane", "com.lastpass.lastpassmacdesktop", "com.apple.Passwords",
                   "com.apple.keychainaccess", "com.apple.SecurityAgent", "com.apple.coreautha",
                   "com.apple.LocalAuthentication.UIAgent"] {
            XCTAssertTrue(ConfirmPolicy.isWithheld(bundleID: id, windowTitle: nil), id)
        }
        for title in ["Google - Private Browsing", "New Incognito Tab", "Частный доступ — Safari", "Новая вкладка — Инкогнито",
                      "Mozilla Firefox Private Window", "Bing - InPrivate"] {
            XCTAssertTrue(ConfirmPolicy.isWithheld(bundleID: "com.apple.Safari", windowTitle: title), title)
        }
        XCTAssertFalse(ConfirmPolicy.isWithheld(bundleID: "com.apple.Notes", windowTitle: "Shopping list"))
        XCTAssertFalse(ConfirmPolicy.isWithheld(bundleID: nil, windowTitle: nil))
    }

    func testRefusalInAWithheldWindowCoversEveryActingCommand() {
        let focus = FocusSnapshot(windowTitle: "Secret - Private Browsing")
        let acting: [Command] = [.press(.id("e1")), .focus("e1"), .set(id: "e1", text: "x"), .text("x"),
                                 .key(KeyCombo(keyCode: 0)), .hotkey("spotlight"), .scroll(id: "e1", dy: 1)]
        for command in acting {
            XCTAssertEqual(ConfirmPolicy.refusal(for: command, elementRole: nil, frontmostBundleID: "com.apple.Safari", focus: focus),
                           .withheld, "\(command)")
        }
        XCTAssertNil(ConfirmPolicy.refusal(for: .say("hi"), elementRole: nil, frontmostBundleID: "com.apple.Safari", focus: focus))
        XCTAssertNil(ConfirmPolicy.refusal(for: .open("Notes"), elementRole: nil, frontmostBundleID: "com.apple.Safari", focus: focus))
        XCTAssertEqual(ConfirmPolicy.refusal(for: .press(.id("e1")), elementRole: nil,
                                             frontmostBundleID: "com.1password.1password", focus: FocusSnapshot()), .withheld)
    }

    func testSecureFieldIsRefusedByRole() {
        let secure = FocusSnapshot(elementRole: "AXSecureTextField")
        XCTAssertEqual(ConfirmPolicy.refusal(for: .set(id: "e1", text: "x"), elementRole: "AXSecureTextField",
                                             frontmostBundleID: "com.apple.Safari", focus: FocusSnapshot()), .secureField)
        XCTAssertEqual(ConfirmPolicy.refusal(for: .text("x"), elementRole: nil, frontmostBundleID: "com.apple.Safari",
                                             focus: secure), .secureField)
        XCTAssertNil(ConfirmPolicy.refusal(for: .set(id: "e1", text: "x"), elementRole: "AXTextField",
                                           frontmostBundleID: "com.apple.Safari", focus: FocusSnapshot()))
        XCTAssertNil(ConfirmPolicy.refusal(for: .key(KeyCombo(keyCode: 36)), elementRole: nil,
                                           frontmostBundleID: "com.apple.Safari", focus: secure), "keys are not text")
    }

    func testTerminalEnterAndNewlineTextAlwaysConfirm() {
        let enter = Command.key(KeyCombo(keyCode: 36))
        for app in ["com.apple.Terminal", "com.googlecode.iterm2", "dev.warp.Warp-Stable", "com.mitchellh.ghostty"] {
            XCTAssertEqual(reason(enter, app: app, focus: FocusSnapshot()), .terminalCommand, app)
            XCTAssertEqual(reason(.key(KeyCombo(keyCode: 76)), app: app, focus: FocusSnapshot()), .terminalCommand, app)
            XCTAssertEqual(reason(.text("ls -la\n"), app: app, focus: FocusSnapshot()), .terminalCommand, app)
            XCTAssertNil(reason(.text("ls -la"), app: app, focus: FocusSnapshot()), "typing without Enter is not a run")
            XCTAssertNil(reason(.key(KeyCombo(keyCode: 48)), app: app, focus: FocusSnapshot()), "tab")
        }
        XCTAssertNil(reason(enter, app: "com.apple.Notes", focus: FocusSnapshot()))
    }

    func testVSCodeTerminalOnlyWhenTheFocusedElementIsATerminal() {
        let enter = Command.key(KeyCombo(keyCode: 36))
        XCTAssertEqual(reason(enter, app: "com.microsoft.VSCode",
                              focus: FocusSnapshot(elementRole: "AXTextArea", elementDescription: "Terminal 1, bash")),
                       .terminalCommand)
        XCTAssertNil(reason(enter, app: "com.microsoft.VSCode",
                            focus: FocusSnapshot(elementRole: "AXTextArea", elementDescription: "main.swift")))
    }

    func testTerminalQuestionShowsTheCappedCommand() {
        let long = String(repeating: "x", count: 300)
        let en = ConfirmPolicy.question(for: .terminalCommand, label: "rm -rf build", language: .en)
        XCTAssertEqual(en, "Run in the terminal: rm -rf build?")
        XCTAssertEqual(ConfirmPolicy.question(for: .terminalCommand, label: nil, language: .en), "Press Enter in the terminal?")
        let capped = ConfirmPolicy.question(for: .terminalCommand, label: long, language: .ru)
        XCTAssertEqual(capped, "Выполнить в терминале: " + String(repeating: "x", count: 80) + "…?")
    }

    func testQuitAndCloseWithUnsavedChangesConfirm() {
        let edited = FocusSnapshot(documentEdited: true)
        XCTAssertEqual(reason(.key(KeyCombo(modifiers: .command, keyCode: 12)), app: "com.apple.TextEdit", focus: edited), .unsavedDocument)
        XCTAssertEqual(reason(.key(KeyCombo(modifiers: .command, keyCode: 13)), app: "com.apple.TextEdit", focus: edited), .unsavedDocument)
        XCTAssertNil(reason(.key(KeyCombo(modifiers: .command, keyCode: 12)), app: "com.apple.TextEdit", focus: FocusSnapshot()))
        XCTAssertNil(reason(.key(KeyCombo(modifiers: .command, keyCode: 0)), app: "com.apple.TextEdit", focus: edited), "cmd+a")
        XCTAssertNil(reason(.key(KeyCombo(modifiers: [.command, .shift], keyCode: 13)), app: "com.apple.TextEdit", focus: edited))
    }

    func testOpenOfARiskyNameConfirms() {
        XCTAssertEqual(reason(.open("Uninstall Tool")), .openRisky)
        XCTAssertNil(reason(.open("Notes")))
    }

    func testTerminalLineBreaksInAnyForm() {
        for text in ["ls\r\n", "ls\r", "ls\n", "ls\u{85}", "ls\u{2028}", "ls\u{2029}"] {
            XCTAssertEqual(reason(.text(text), app: "com.apple.Terminal", focus: FocusSnapshot()), .terminalCommand,
                           text.unicodeScalars.map { String($0.value) }.joined(separator: ","))
        }
    }

    func testTerminalKeysThatRunALine() {
        let runs: [KeyCombo] = [KeyCombo(modifiers: .shift, keyCode: 36), KeyCombo(modifiers: .control, keyCode: 36),
                                KeyCombo(modifiers: .option, keyCode: 76), KeyCombo(modifiers: .control, keyCode: 46),
                                KeyCombo(modifiers: .control, keyCode: 38), KeyCombo(modifiers: .control, keyCode: 31),
                                KeyCombo(modifiers: [.control, .shift], keyCode: 46), KeyCombo(modifiers: [.control, .option], keyCode: 38),
                                KeyCombo(modifiers: [.command, .control], keyCode: 31)]
        for combo in runs {
            XCTAssertEqual(reason(.key(combo), app: "com.googlecode.iterm2", focus: FocusSnapshot()), .terminalCommand, "\(combo)")
        }
        XCTAssertNil(reason(.key(KeyCombo(modifiers: .control, keyCode: 8)), app: "com.apple.Terminal", focus: FocusSnapshot()), "ctrl+c")
        XCTAssertNil(reason(.key(KeyCombo(modifiers: .command, keyCode: 46)), app: "com.apple.Terminal", focus: FocusSnapshot()), "cmd+m")
    }

    /// Mutation: removing `.click` from the `.press` case of `reason` -> RED.
    func testAClickCarriesThePressRiskyLabelRule() {
        XCTAssertEqual(reason(.click(x: 1, y: 2), label: "Send"), .riskyLabel)
        XCTAssertNil(reason(.click(x: 1, y: 2), label: "Cancel"))
        XCTAssertNil(reason(.click(x: 1, y: 2)))
    }

    func testClickRefusalsReadTheHitAndItsAncestors() {
        func hit(_ label: String?, _ role: String) -> ResolvedElement { ResolvedElement(id: "", label: label, role: role) }
        XCTAssertEqual(ConfirmPolicy.refusal(forClickOn: [hit("Message input", "AXTextArea")]), .agentChatInput)
        XCTAssertEqual(ConfirmPolicy.refusal(forClickOn: [hit(nil, "AXImage"), hit("message input", "AXTextArea")]), .agentChatInput)
        XCTAssertEqual(ConfirmPolicy.refusal(forClickOn: [hit("Password", "AXSecureTextField")]), .secureField)
        XCTAssertNil(ConfirmPolicy.refusal(forClickOn: [hit("Message input", "AXButton")]), "the chat input is a text area")
        // Mutation: passing `description: nil` again in `refusal(forClickOn:)` -> RED.
        XCTAssertEqual(ConfirmPolicy.refusal(forClickOn: [ResolvedElement(id: "", label: nil, role: "AXTextArea", description: "Message input")]),
                       .agentChatInput)
        XCTAssertNil(ConfirmPolicy.refusal(forClickOn: [hit("Search", "AXTextField")]))
        XCTAssertNil(ConfirmPolicy.refusal(forClickOn: []))
    }

    func testTheRiskyLabelUnderAPointIsFoundOnAnAncestor() {
        let hits = [ResolvedElement(id: "", label: "arrow.up", role: "AXImage"),
                    ResolvedElement(id: "", label: "Отправить", role: "AXButton")]
        XCTAssertEqual(ConfirmPolicy.riskyLabel(under: hits), "Отправить")
        XCTAssertNil(ConfirmPolicy.riskyLabel(under: [hits[0]]))
    }
}
