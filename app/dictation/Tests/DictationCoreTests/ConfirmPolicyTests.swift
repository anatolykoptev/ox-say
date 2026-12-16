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
}
