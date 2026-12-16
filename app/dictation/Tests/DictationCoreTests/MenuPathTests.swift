import XCTest
@testable import DictationCore

final class MenuPathTests: XCTestCase {
    private final class Item: Equatable {
        static func == (a: Item, b: Item) -> Bool { a === b }
        let title: String
        let children: [Item]
        init(_ title: String, _ children: [Item] = []) { self.title = title; self.children = children }
    }

    private let bar = [
        Item("Apple"),
        Item("Файл", [Item("Новое окно"), Item(""), Item("Настройки…"), Item("Ещё", [Item("Экспорт")])]),
        Item("Edit", [Item("Undo"), Item("Settings…")]),
    ]

    private func resolve(_ path: [String]) -> MenuPathResolution<Item> {
        MenuPath.resolve(path, roots: bar, title: { $0.title }, children: { $0.children })
    }

    func testFindsTopLevelAndNestedItemsFoldingCaseAndYo() {
        guard case .found(let top) = resolve(["EDIT"]) else { return XCTFail("top level") }
        XCTAssertEqual(top.title, "Edit")
        guard case .found(let nested) = resolve(["файл", "еще", "экспорт"]) else { return XCTFail("nested") }
        XCTAssertEqual(nested.title, "Экспорт")
    }

    func testTheTrailingEllipsisDoesNotHaveToBeSpoken() {
        guard case .found(let item) = resolve(["Edit", "settings"]) else { return XCTFail("ellipsis") }
        XCTAssertEqual(item.title, "Settings…")
        guard case .found = resolve(["Edit", "Settings..."]) else { return XCTFail("three dots") }
    }

    func testAMissingItemNamesTheLevelAndListsWhatIsThereWithoutSeparators() {
        XCTAssertEqual(resolve(["Файл", "Nope"]), .missing(level: 1, available: ["Новое окно", "Настройки…", "Ещё"]))
        XCTAssertEqual(resolve(["Nope"]), .missing(level: 0, available: ["Apple", "Файл", "Edit"]))
    }

    func testTheFirstTopLevelItemIsFoundByPosition() {
        XCTAssertTrue(MenuPath.startsAtFirstItem("apple", roots: bar, title: { $0.title }))
        XCTAssertFalse(MenuPath.startsAtFirstItem("Edit", roots: bar, title: { $0.title }))
        XCTAssertFalse(MenuPath.startsAtFirstItem("", roots: [Item("")], title: { $0.title }))
    }

    func testAPathThroughAnItemWithoutASubmenuFailsAtThatLevel() {
        XCTAssertEqual(resolve(["Edit", "Undo", "Deeper"]), .missing(level: 2, available: []))
    }
}

final class OpenTargetTests: XCTestCase {
    func testOnlyWebMailAndPathsAreTargets() {
        for text in ["https://a.co/x?y=1", "HTTP://a.co", "mailto:a@b.co", "/tmp/a b.txt", "~/Docs/a.pdf"] {
            XCTAssertTrue(OpenTarget.isTarget(text), text)
        }
        for text in ["Safari", "com.apple.Notes", "file:///etc/passwd", "ftp://a.co", "tel:123", "relative/x.txt", ""] {
            XCTAssertFalse(OpenTarget.isTarget(text), text)
        }
    }

    func testURLResolution() {
        XCTAssertEqual(OpenTarget.url(for: "https://a.co/x y")?.absoluteString, "https://a.co/x%20y")
        XCTAssertEqual(OpenTarget.url(for: "mailto:a@b.co")?.absoluteString, "mailto:a@b.co")
        XCTAssertEqual(OpenTarget.url(for: "/tmp/a b.txt")?.path, "/tmp/a b.txt")
        XCTAssertEqual(OpenTarget.url(for: "~/a.pdf", home: "/Users/me")?.path, "/Users/me/a.pdf")
        XCTAssertNil(OpenTarget.url(for: "file:///etc/passwd"))
    }
}
