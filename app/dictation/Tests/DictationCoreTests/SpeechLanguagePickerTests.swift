// The suite shim builds DictationCore alone; the views are only there under `swift test`.
#if canImport(MainWindowUI)
import AppKit
import SwiftUI
import XCTest
@testable import DictationCore
@testable import MainWindowUI

/// The Settings section and its real picker sheet in a window off screen. Key and mouse events go to that sheet alone.
@MainActor
final class SpeechLanguagePickerTests: XCTestCase {
    private final class Window: NSWindow {
        override var canBecomeKey: Bool { true }
        override var isKeyWindow: Bool { true }
        override var isMainWindow: Bool { true }
        override func constrainFrameRect(_ rect: NSRect, to screen: NSScreen?) -> NSRect { rect }
    }

    private static let codes = """
    af sq am ar hy as az ba be bn bs bg my yue ca hr cs da nl en et fi fr ka de el gu he hi hu is id it ja kn kk km ko \
    ky lo lv lt mk ms ml mr mn no fa pl pt pa ro ru sr si sk sl es sv tg ta tt te th tr tk uk ur uz vi
    """

    private let english = Locale(identifier: "en")
    private var savedLocale: Locale!
    private var window: NSWindow!
    private var model: MainWindowModel!
    private var chosen: [String] = []
    private var status: SpeechLanguageStatus!

    override func setUp() async throws {
        _ = NSApplication.shared
        NSApp.setActivationPolicy(.accessory)
        savedLocale = L10nBundle.locale
        L10nBundle.locale = english
        chosen = []
        status = SpeechLanguageStatus(language: "ru", languages: Self.codes.split(separator: " ").map {
            let name = english.localizedString(forIdentifier: String($0)) ?? String($0)
            return .init(code: String($0), nativeName: name, englishName: name)
        })
        var data = MainWindowData(
            meetings: [], details: [:],
            meetingSettings: MeetingSettingsValues(enabled: false, callMode: .off, apps: [], folderPath: "",
                                                   retention: .forever, yourName: "", yourNameFallback: "",
                                                   notesWriter: .ready),
            permissions: [],
            dictation: DictationValues(keyTitle: nil, mode: .hold, sound: .lowerAllSound, pillShown: false, recent: []),
            voices: VoicesValues(voices: [], russianVoice: nil, englishVoice: nil),
            about: AboutValues(version: "", engineRunning: true, startAtLogin: false), hintsOn: false)
        data.speechLanguage = SpeechLanguageValues(availability: .ready, status: status)
        model = MainWindowModel(data: data)
        model.actions.chooseSpeechLanguage = { [unowned self] in chosen.append($0) }
        window = Window(contentRect: NSRect(x: -20000, y: -20000, width: 600, height: 600), styleMask: [.titled],
                        backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: Form { SpeechLanguageSection(model: model) }.formStyle(.grouped))
        window.makeKeyAndOrderFront(nil)
        spin(0.3)
    }

    override func tearDown() async throws {
        model.speechPickerOpen = false
        spin(until: { window.attachedSheet == nil })
        window.orderOut(nil)
        window.close()
        L10nBundle.locale = savedLocale
    }

    // MARK: driving

    private func spin(_ seconds: TimeInterval) {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            if let event = NSApp.nextEvent(matching: .any, until: Date().addingTimeInterval(0.02), inMode: .default,
                                           dequeue: true) { NSApp.sendEvent(event) }
        }
    }

    /// Runs the loop until `done`, then a little longer so the views catch up.
    private func spin(until done: () -> Bool, timeout: TimeInterval = 5) {
        let end = Date().addingTimeInterval(timeout)
        while !done(), Date() < end { spin(0.02) }
        spin(0.15)
    }

    private func find<T: NSView>(_ view: NSView, _ type: T.Type) -> T? {
        if let match = view as? T { return match }
        for child in view.subviews { if let match = find(child, type) { return match } }
        return nil
    }

    private var sheet: NSWindow { window.attachedSheet! }
    private var table: NSTableView { find(sheet.contentView!, NSTableView.self)! }
    private var lines: [String] {
        SpeechLanguageText.choices(status, query: model.speechPicker.query, locale: english).map(\.code)
    }

    private func isVisible(_ code: String) -> Bool {
        guard let row = lines.firstIndex(of: code), table.numberOfRows > row else { return false }
        return NSLocationInRange(row, table.rows(in: table.visibleRect))
    }

    private func open() throws {
        model.speechPicker.open(current: status.language)
        model.speechPickerOpen = true
        spin(until: { window.attachedSheet.flatMap { find($0.contentView!, NSTableView.self) }?.numberOfRows ?? 0 > 0 })
        // Not a skip: a section that lost its sheet has to fail here.
        _ = try XCTUnwrap(window.attachedSheet, "the section presented no sheet")
        spin(0.3)
    }

    private func press(_ characters: String, _ keyCode: UInt16, _ flags: NSEvent.ModifierFlags = []) {
        let event = NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: flags,
                                     timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: sheet.windowNumber,
                                     context: nil, characters: characters, charactersIgnoringModifiers: characters,
                                     isARepeat: false, keyCode: keyCode)!
        if !sheet.performKeyEquivalent(with: event) { sheet.sendEvent(event) }
        spin(0.15)
    }

    private func type(_ text: String) {
        let keys: [Character: UInt16] = ["a": 0, "n": 45, "g": 5, "e": 14, "r": 15, "t": 17, "u": 32]
        for character in text {
            let before = model.speechPicker.query
            press(String(character), keys[character]!)
            spin(until: { model.speechPicker.query != before })
        }
    }

    private func delete(_ count: Int) {
        for _ in 0..<count {
            let before = model.speechPicker.query
            press("\u{7f}", 51)
            spin(until: { model.speechPicker.query != before })
        }
    }

    private func arrow(down: Bool) {
        let before = model.speechPicker.selection
        press(String(UnicodeScalar(down ? NSDownArrowFunctionKey : NSUpArrowFunctionKey)!), down ? 125 : 126,
              [.function, .numericPad])
        spin(until: { model.speechPicker.selection != before }, timeout: 1)
    }

    private func pressReturn() {
        press("\r", 36)
        spin(until: { !model.speechPickerOpen })
    }

    private func click(at point: NSPoint, count: Int = 1, in target: NSWindow? = nil) {
        let sheet = target ?? self.sheet
        func mouse(_ type: NSEvent.EventType) -> NSEvent {
            NSEvent.mouseEvent(with: type, location: point, modifierFlags: [],
                               timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: sheet.windowNumber,
                               context: nil, eventNumber: count, clickCount: count, pressure: 1)!
        }
        // The release is queued first: a control tracks the mouse until it sees one.
        NSApp.postEvent(mouse(.leftMouseUp), atStart: false)
        sheet.sendEvent(mouse(.leftMouseDown))
        spin(target == nil ? 0.2 : 0.05)
    }

    // MARK: tests

    func testReturnChoosesTheMatchOfWhatWasTyped() throws {
        try open()
        type("ger")
        XCTAssertEqual(model.speechPicker.selection, "de")
        pressReturn()
        XCTAssertEqual(chosen, ["de"])
    }

    func testReturnChoosesTheMatchOfASearchTypedAgain() throws {
        try open()
        type("ger")
        delete(3)
        type("tur")
        pressReturn()
        XCTAssertEqual(chosen, ["tr"])
    }

    func testReturnChoosesTheLineTheArrowsMarked() throws {
        try open()
        let wanted = lines[lines.firstIndex(of: "ru")! + 2]
        arrow(down: true)
        arrow(down: true)
        XCTAssertEqual(model.speechPicker.selection, wanted)
        pressReturn()
        XCTAssertEqual(chosen, [wanted])
    }

    func testADoubleClickInASearchedListChoosesThatLine() throws {
        try open()
        type("an")
        let wanted = lines[2]
        spin(until: { table.numberOfRows == lines.count })
        let row = table.rect(ofRow: 2)
        let point = table.convert(NSPoint(x: row.midX, y: row.midY), to: nil)
        click(at: point)
        // A list can ignore a click (macOS 15 and 26 do) while the app is in the background. Activating takes the focus
        // from whoever works on this Mac, so only when the click was not taken.
        if model.speechPicker.selection != wanted {
            NSApp.activate(ignoringOtherApps: true)
            sheet.makeKey()
            spin(until: { NSApp.isActive })
            click(at: point)
        }
        XCTAssertEqual(model.speechPicker.selection, wanted)
        XCTAssertEqual(chosen, [], "one click only marks the line")
        click(at: point, count: 2)
        spin(until: { !model.speechPickerOpen })
        XCTAssertEqual(chosen, [wanted])
    }

    func testEscapeClosesAndChoosesNothing() throws {
        try open()
        type("ger")
        press("\u{1b}", 53)
        spin(until: { !model.speechPickerOpen })
        XCTAssertFalse(model.speechPickerOpen)
        XCTAssertEqual(chosen, [])
    }

    func testAClickOnTheConfirmButtonChoosesTheMarkedLanguage() throws {
        try open()
        type("ger")
        // The bottom right corner, inside the picker's padding: the default button's place.
        click(at: NSPoint(x: sheet.contentView!.bounds.width - 32, y: 31))
        spin(until: { !model.speechPickerOpen })
        XCTAssertEqual(chosen, ["de"])
    }

    /// Russian on Parakeet: the recognizer made for Russian is offered with a button, to download or, when it is here,
    /// to switch to. The picker cannot do it, since Russian is the current line there. SwiftUI draws a form's buttons
    /// itself, so the button is found by clicking up the buttons' column until one answers; the offer is the lowest.
    func testRussianOnParakeetOffersASwitchWhetherItIsDownloadedOrNot() throws {
        // A language set by the environment still gets its missing file here.
        for (state, locked) in [(SpeechLanguageStatus.Pack.State.missing, false), (.installed, false), (.missing, true)] {
            chosen = []
            var shown = status!
            shown.locked = locked
            shown.recognizer = "parakeet"
            shown.pack = .init(id: "gigaam", state: state, totalBytes: 255_076_352)
            model.data.speechLanguage = SpeechLanguageValues(availability: .ready, status: shown)
            spin(0.5)
            for y in stride(from: CGFloat(6), to: window.contentView!.bounds.height, by: 8) {
                click(at: NSPoint(x: window.contentView!.bounds.width - 60, y: y), in: window)
                if !chosen.isEmpty || model.speechPickerOpen { break }
            }
            XCTAssertEqual(chosen, ["ru"], "\(state), locked: \(locked)")
            XCTAssertFalse(model.speechPickerOpen, "\(state): no button below «Change…»")
        }
    }

    func testLeavingSettingsClosesThePicker() throws {
        model.section = .settings
        try open()
        model.section = .meetings
        XCTAssertFalse(model.speechPickerOpen)
    }

    func testTheCurrentLanguageIsInViewWhenTheListOpens() throws {
        try open()
        XCTAssertGreaterThan(lines.firstIndex(of: "ru")!, 40, "far enough down that the list has to scroll")
        spin(until: { isVisible("ru") }, timeout: 2)
        XCTAssertTrue(isVisible("ru"), "rows in view: \(table.rows(in: table.visibleRect))")
    }

    func testTheMarkedLineStaysInViewUnderTheArrows() throws {
        try open()
        for step in 1...13 {
            arrow(down: true)
            spin(until: { isVisible(model.speechPicker.selection!) }, timeout: 1)
            XCTAssertTrue(isVisible(model.speechPicker.selection!), "after \(step) down")
        }
        for step in 1...16 {
            arrow(down: false)
            spin(until: { isVisible(model.speechPicker.selection!) }, timeout: 1)
            XCTAssertTrue(isVisible(model.speechPicker.selection!), "after \(step) up")
        }
    }
}
#endif
