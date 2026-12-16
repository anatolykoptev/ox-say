import XCTest
@testable import DictationCore

final class CommandParserTests: XCTestCase {
    private func ok(_ line: String, file: StaticString = #filePath, line l: UInt = #line) -> Command? {
        switch CommandParser.parse(line) {
        case .success(let command): return command
        case .failure(let error):
            XCTFail("\(line) -> \(error.message)", file: file, line: l)
            return nil
        }
    }

    private func error(_ line: String) -> String? {
        if case .failure(let e) = CommandParser.parse(line) { return e.message }
        return nil
    }

    func testEveryGrammarForm() {
        XCTAssertEqual(ok("open Safari"), .open("Safari"))
        XCTAssertEqual(ok("open com.apple.Notes"), .open("com.apple.Notes"))
        XCTAssertEqual(ok("hotkey spotlight_window"), .hotkey("spotlight_window"))
        XCTAssertEqual(ok("press \"Отправить\""), .press(.label("Отправить")))
        XCTAssertEqual(ok("press e12"), .press(.id("e12")))
        XCTAssertEqual(ok("focus e3"), .focus("e3"))
        XCTAssertEqual(ok("set e4 : hello: world"), .set(id: "e4", text: "hello: world"))
        XCTAssertEqual(ok("text : привет"), .text("привет"))
        XCTAssertEqual(ok("key cmd+shift+n"), .key(KeyCombo(modifiers: [.command, .shift], keyCode: 45)))
        XCTAssertEqual(ok("key enter"), .key(KeyCombo(keyCode: 36)))
        XCTAssertEqual(ok("key esc"), .key(KeyCombo(keyCode: 53)))
        XCTAssertEqual(ok("key f5"), .key(KeyCombo(keyCode: 96)))
        XCTAssertEqual(ok("key space"), .key(KeyCombo(keyCode: 49)))
        XCTAssertEqual(ok("key delete"), .key(KeyCombo(keyCode: 51)))
        XCTAssertEqual(ok("key ctrl+left"), .key(KeyCombo(modifiers: .control, keyCode: 123)))
        XCTAssertEqual(ok("scroll e7 -300"), .scroll(id: "e7", dy: -300))
        XCTAssertEqual(ok("wait 250"), .wait(.milliseconds(250)))
        XCTAssertEqual(ok("wait settle"), .wait(.settle))
        XCTAssertEqual(ok("say : готово"), .say("готово"))
        XCTAssertEqual(ok("ask : which one?"), .ask("which one?"))
        XCTAssertEqual(ok("done : sent"), .done("sent"))
        XCTAssertEqual(ok("done"), .done(nil))
    }

    func testConfirmWithAndWithoutSemicolon() {
        let expected = Command.confirm(question: "Send it?", then: .press(.id("e5")))
        XCTAssertEqual(ok("confirm \"Send it?\" ; press e5"), expected)
        XCTAssertEqual(ok("confirm \"Send it?\" press e5"), expected, "the model sometimes omits the ;")
        XCTAssertEqual(ok("confirm \"Удалить?\" ; press \"Удалить\""),
                       .confirm(question: "Удалить?", then: .press(.label("Удалить"))))
        XCTAssertEqual(error("confirm \"Sure?\" ;"), "confirm needs a command after the question")
        XCTAssertEqual(error("confirm Sure? ; press e1"), "confirm needs: confirm \"question\" ; command")
    }

    func testToleratedVariants() {
        XCTAssertEqual(ok("  press e1  "), .press(.id("e1")))
        XCTAssertEqual(ok("- press e1"), .press(.id("e1")))
        XCTAssertEqual(ok("3. press e1"), .press(.id("e1")))
        XCTAssertEqual(ok("2) focus e9"), .focus("e9"))
        XCTAssertEqual(ok("open \"Google Chrome\""), .open("Google Chrome"))
        XCTAssertEqual(ok("open -a Safari"), .open("Safari"))
        XCTAssertEqual(ok("open -a \"Visual Studio Code\""), .open("Visual Studio Code"))
        XCTAssertEqual(ok("OPEN Safari"), .open("Safari"))
        XCTAssertEqual(ok("text: no space"), .text("no space"))
        XCTAssertEqual(ok("press «Отправить»"), .press(.label("Отправить")))
        XCTAssertEqual(ok("press \"say \\\"hi\\\"\""), .press(.label("say \"hi\"")))
    }

    func testProseIsNotACommand() {
        XCTAssertEqual(error("Sure, I will open Safari now."), "not a command")
        XCTAssertEqual(error("Хорошо, открываю"), "not a command")
        XCTAssertEqual(error(""), "not a command")
        XCTAssertEqual(error("opening Safari"), "not a command", "a verb must be the whole first word")
    }

    func testClickIsUnsupported() {
        XCTAssertTrue(error("click e3")?.hasPrefix("unsupported") == true)
    }

    func testPreciseErrors() {
        XCTAssertEqual(error("press Отправить"), "press needs \"label\" or an element id like e12")
        XCTAssertEqual(error("press \"A\" e3"), "press takes one label, nothing after it")
        XCTAssertEqual(error("press \"A"), "unclosed quote")
        XCTAssertEqual(error("focus"), "focus needs an element id like e12")
        XCTAssertEqual(error("set e1 hello"), "set needs: set eN : text")
        XCTAssertEqual(error("set hello : x"), "set needs an element id like e12 before ':'")
        XCTAssertEqual(error("text hello"), "text needs: text : <text>")
        XCTAssertEqual(error("key hyper+x"), "key needs a combo like cmd+shift+n, enter, esc, f5")
        XCTAssertEqual(error("scroll e1"), "scroll needs: scroll eN <dy>")
        XCTAssertEqual(error("wait soon"), "wait needs milliseconds or settle")
        XCTAssertEqual(error("wait -5"), "wait needs milliseconds or settle")
        XCTAssertEqual(error("open"), "open needs an app name or bundle id")
        XCTAssertEqual(error("hotkey a b"), "hotkey needs one symbolic name")
    }

    /// The daemon pins this list in its own test; both must change together.
    func testVerbListIsPinned() {
        XCTAssertEqual(CommandParser.verbs,
                       ["open", "hotkey", "press", "focus", "set", "text", "key", "scroll", "wait", "confirm", "say", "ask", "done"])
    }
}
