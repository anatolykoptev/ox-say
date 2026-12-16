import XCTest
@testable import DictationCore

/// The spoken stop / yes / no word tables: one test per row class, each row a column of RU and EN words.
final class CommandVoiceWordsTests: XCTestCase {
    private func check(_ row: CommandVoiceWords.Row, _ matches: (String) -> Bool, _ what: String, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(row.ru.isEmpty, "\(what): RU column", file: file, line: line)
        XCTAssertFalse(row.en.isEmpty, "\(what): EN column", file: file, line: line)
        for word in row.ru + row.en {
            XCTAssertTrue(matches(word), "\(what): \(word)", file: file, line: line)
            XCTAssertTrue(matches(word.uppercased()), "\(what): \(word) upper", file: file, line: line)
            XCTAssertTrue(matches(" \(word)! "), "\(what): \(word) punctuated", file: file, line: line)
            XCTAssertTrue(matches("«\(word).»"), "\(what): \(word) quoted", file: file, line: line)
        }
    }

    func testStopRowMatchesEveryWordWithCaseAndPunctuation() {
        check(CommandVoiceWords.stop, CommandVoiceWords.isStop, "stop")
        XCTAssertEqual(CommandVoiceWords.stop.ru, ["стоп", "хватит", "остановись", "отмена", "отмени"])
        XCTAssertEqual(CommandVoiceWords.stop.en, ["stop", "cancel", "abort"])
    }

    func testYoFoldsInBothDirections() {
        XCTAssertTrue(CommandVoiceWords.isStop("Остановись"))
        XCTAssertEqual(CommandVoiceWords.answer("ЕЩЁ"), nil)
        // A table word spelled with ё or е is the same word.
        XCTAssertEqual(CommandVoiceWords.fold("Ёжик"), CommandVoiceWords.fold("ежик"))
    }

    func testStopNeedsTheWholeUtterance() {
        for text in ["стоп-кран", "не останавливайся", "stop it", "please stop", "стоп стоп", "хватит болтать", "", "   ", "!!!"] {
            XCTAssertFalse(CommandVoiceWords.isStop(text), text)
        }
    }

    func testYesRow() {
        check(CommandVoiceWords.yes, { CommandVoiceWords.answer($0) == true }, "yes")
        XCTAssertEqual(CommandVoiceWords.yes.ru, ["да", "давай", "подтверждаю", "отправляй", "ок", "окей"])
        XCTAssertEqual(CommandVoiceWords.yes.en, ["yes", "yep", "confirm", "go ahead"])
    }

    func testNoRow() {
        check(CommandVoiceWords.no, { CommandVoiceWords.answer($0) == false }, "no")
        XCTAssertEqual(CommandVoiceWords.no.ru, ["нет", "не надо", "отмена", "стоп"])
        XCTAssertEqual(CommandVoiceWords.no.en, ["no", "cancel", "don't"])
    }

    func testTypographicApostropheMatches() {
        XCTAssertEqual(CommandVoiceWords.answer("don’t"), false)
    }

    func testAnythingElseIsNotAnAnswer() {
        for text in ["может быть", "да нет", "yes please", "не знаю", "да, но потом", "okay", "давай нет", "go", ""] {
            XCTAssertNil(CommandVoiceWords.answer(text), text)
        }
    }
}
