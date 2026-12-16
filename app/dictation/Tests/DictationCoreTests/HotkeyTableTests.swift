import XCTest
@testable import DictationCore

private struct FakeHotkeys: SymbolicHotKeySource {
    var table: [String: Any]?
    func symbolicHotKeys() -> [String: Any]? { table }
}

final class HotkeyTableTests: XCTestCase {
    private func entry(enabled: Bool, params: [Int]) -> [String: Any] {
        ["enabled": enabled, "value": ["parameters": params, "type": "standard"] as [String: Any]]
    }

    private func resolve(_ name: String, _ table: [String: Any]?) -> Result<KeyCombo, HotkeyError> {
        HotkeyTable(source: FakeHotkeys(table: table)).resolve(name)
    }

    /// Measured on the owner's Mac: Spotlight is Ctrl+F (id 64 = [102, 3, ctrl]) and Cmd+Space belongs to
    /// the input source switch. Spotlight must never come out as Cmd+Space.
    func testSpotlightIsDecodedFromThePlistNotAssumedToBeCmdSpace() {
        let table: [String: Any] = ["64": entry(enabled: true, params: [102, 3, 262144]),
                                    "60": entry(enabled: true, params: [32, 49, 1048576])]
        XCTAssertEqual(try resolve("spotlight_window", table).get(), KeyCombo(modifiers: .control, keyCode: 3))
        XCTAssertEqual(try resolve("input_source_prev", table).get(), KeyCombo(modifiers: .command, keyCode: 49))
    }

    func testModifierBits() {
        let mask = (1 << 17) | (1 << 18) | (1 << 19) | (1 << 20) | (1 << 23)
        let table: [String: Any] = ["32": entry(enabled: true, params: [65535, 126, mask])]
        XCTAssertEqual(try resolve("mission_control", table).get(),
                       KeyCombo(modifiers: [.shift, .control, .option, .command, .fn], keyCode: 126))
    }

    func testMissingIdsFallBackToMacOSDefaults() {
        XCTAssertEqual(try resolve("spotlight_window", [:]).get(), KeyCombo(modifiers: .command, keyCode: 49))
        XCTAssertEqual(try resolve("spotlight_window", nil).get(), KeyCombo(modifiers: .command, keyCode: 49))
        XCTAssertEqual(try resolve("screenshot_toolbar", [:]).get(), KeyCombo(modifiers: [.shift, .command], keyCode: 23))
        for name in HotkeyTable.ids.keys { XCTAssertNoThrow(try resolve(name, nil).get(), name) }
    }

    func testDisabledHotkeyIsOffEvenWithDefaults() {
        let table: [String: Any] = ["64": entry(enabled: false, params: [102, 3, 262144])]
        XCTAssertEqual(resolve("spotlight_window", table), .failure(HotkeyError(message: "hotkey spotlight_window is off on this Mac")))
        XCTAssertEqual(resolve("spotlight_window", ["64": ["enabled": false]]),
                       .failure(HotkeyError(message: "hotkey spotlight_window is off on this Mac")))
    }

    func testUnknownNameListsTheKnownOnes() {
        guard case .failure(let error) = resolve("teleport", nil) else { return XCTFail("expected failure") }
        XCTAssertTrue(error.message.hasPrefix("unknown hotkey teleport; known: "))
        XCTAssertTrue(error.message.contains("spotlight_window"))
        XCTAssertTrue(error.message.contains("space_right"))
    }

    func testIdsMatchTheSpec() {
        XCTAssertEqual(HotkeyTable.ids["spotlight_window"], 64)
        XCTAssertEqual(HotkeyTable.ids["finder_search_window"], 65)
        XCTAssertEqual(HotkeyTable.ids["mission_control"], 32)
        XCTAssertEqual(HotkeyTable.ids["app_windows"], 33)
        XCTAssertEqual(HotkeyTable.ids["show_desktop"], 36)
        XCTAssertEqual(HotkeyTable.ids["input_source_prev"], 60)
        XCTAssertEqual(HotkeyTable.ids["input_source_next"], 61)
        XCTAssertEqual(HotkeyTable.ids["space_left"], 79)
        XCTAssertEqual(HotkeyTable.ids["space_right"], 81)
        XCTAssertEqual(HotkeyTable.ids["screenshot_toolbar"], 184)
        XCTAssertEqual(HotkeyTable.ids["show_notification_center"], 162)
    }
}
