import AppKit
import XCTest
@testable import DictationCore

/// H1b (plan 2026-12-10-settings-hig): the card's hints control, the overlays' tooltips, the Settings footer and the
/// notes writer's wording. Each test names the mutation that turns it RED.
@MainActor
final class HintsButtonTests: XCTestCase {
    private func source(_ relative: String) throws -> String {
        let root = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return MeetingWiringTests.stripComments(try String(contentsOf: root.appendingPathComponent("Sources/\(relative)"), encoding: .utf8))
    }

    /// The control has words, is pushed in and yellow when on, and follows the key through `setHints`.
    /// Mutation: `CueCardView.setHints`, drop the `PlateControls.render` call -> RED; `render`, the same image for both
    /// states -> RED; the title not `hints.button` -> RED.
    func testTheHintsButtonHasWordsAndFollowsTheKey() {
        let view = CueCardView(frame: NSRect(x: 0, y: 0, width: 400, height: 260), row: NSView())
        let button = view.hintsToggle!
        XCTAssertEqual(button.attributedTitle.string, L10nKey.hintsButton.text)
        XCTAssertEqual(button.imagePosition, .imageLeading)
        XCTAssertEqual(button.toolTip, L10nKey.hintsTitle.text)
        XCTAssertEqual(button.accessibilityLabel(), L10nKey.hintsTitle.text)
        view.setHints(.empty, size: 13, on: false)
        XCTAssertEqual(button.state, .off)
        XCTAssertNil(button.contentTintColor)
        let off = button.image
        view.setHints(.empty, size: 13, on: true)
        XCTAssertEqual(button.state, .on)
        XCTAssertEqual(button.contentTintColor, .systemYellow)
        XCTAssertNotEqual(button.image?.tiffRepresentation, off?.tiffRepresentation, "filled when on")
        var color: NSColor?
        button.attributedTitle.enumerateAttribute(.foregroundColor, in: NSRange(location: 0, length: button.attributedTitle.length)) { value, _, _ in color = value as? NSColor }
        XCTAssertEqual(color, .labelColor)
        view.setHints(.empty, size: 13, on: false)
        button.attributedTitle.enumerateAttribute(.foregroundColor, in: NSRange(location: 0, length: button.attributedTitle.length)) { value, _, _ in color = value as? NSColor }
        XCTAssertEqual(color, .secondaryLabelColor)
    }

    /// The word is the first thing to go in a narrow card: the button stays.
    /// Mutation: `CueCardView.layout`, never switch to `.imageOnly` -> RED.
    func testTheWordGoesBeforeTheButtonInANarrowCard() {
        let panel = CueCardPanel(row: PlateRow())
        let view = panel.card
        panel.setContentSize(NSSize(width: 290, height: 260))
        view.layoutSubtreeIfNeeded()
        XCTAssertEqual(view.hintsToggle.imagePosition, .imageOnly)
        panel.setContentSize(NSSize(width: 400, height: 260))
        view.layoutSubtreeIfNeeded()
        XCTAssertEqual(view.hintsToggle.imagePosition, .imageLeading)
    }

    /// Overlay panels are used while another app is in front: their tooltips must work then.
    /// Mutation: `PlateWindowSpec.apply`, delete the `allowsToolTipsWhenApplicationIsInactive` line -> RED.
    func testOverlayPanelsShowTooltipsWhileInactive() {
        let panel = NSPanel(contentRect: .zero, styleMask: [.borderless], backing: .buffered, defer: true)
        XCTAssertFalse(panel.allowsToolTipsWhenApplicationIsInactive)
        PlateWindowSpec.apply(to: panel)
        XCTAssertTrue(panel.allowsToolTipsWhenApplicationIsInactive)
    }

    /// An external server writes the notes: Settings does not say a model is downloaded.
    /// Mutation: `MeetingSettingsValues.notesWriterFooter`, ignore `notesExternal` -> RED; the sentence missing in one
    /// language, or claiming the server is running -> RED.
    func testTheNotesWriterFooterNamesTheExternalServer() throws {
        var values = MeetingSettingsValues(enabled: true, callMode: .ask, apps: [], folderPath: "", retention: .month,
                                           yourName: "", yourNameFallback: "", notesWriter: .ready)
        XCTAssertEqual(values.notesWriterFooter, .settingsNotesWriterFooter)
        values.notesExternal = true
        XCTAssertEqual(values.notesWriterFooter, .settingsNotesWriterFooterExternal)
        // Each language's own table carries the sentence, and it does not claim the server runs.
        for (lang, word, claim) in [("en", "separate", "already running"), ("ru", "отдельный", "уже запущен")] {
            let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            let table = try XCTUnwrap(Bundle(path: root.appendingPathComponent("Resources/\(lang).lproj").path), lang)
            let text = table.localizedString(forKey: L10nKey.settingsNotesWriterFooterExternal.rawValue, value: "MISSING", table: nil)
            XCTAssertNotEqual(text, "MISSING", "\(lang): the key resolves")
            XCTAssertTrue(text.contains(word), "\(lang): \(text)")
            XCTAssertFalse(text.contains(claim), "\(lang): the server may be stopped; do not say it runs")
        }
    }

    /// The hints section's footer is a normal leading footer, and the notes writer row reads its sentence from the model.
    /// Mutation: drop `.sectionFooterStyle()` from the hints footer -> RED; the style, remove the leading alignment -> RED;
    /// `SettingsPage`, the literal footer key back -> RED.
    func testTheHintsFooterIsLeadingAndTheNotesWriterReadsTheModel() throws {
        let page = try source("MainWindowUI/SettingsPage.swift")
        XCTAssertTrue(page.contains("Text(L10nKey.hintsFooterLocal.text).sectionFooterStyle()"))
        XCTAssertTrue(page.contains("Text(s.wrappedValue.notesWriterFooter.text)"))
        XCTAssertFalse(page.contains("Text(L10nKey.settingsNotesWriterFooter.text)"))
        let components = try source("MainWindowUI/Components.swift")
        let style = try XCTUnwrap(components.range(of: "func sectionFooterStyle()").map { String(components[$0.lowerBound...]) })
        XCTAssertTrue(style.contains(".frame(maxWidth: .infinity, alignment: .leading)"))
        XCTAssertTrue(style.contains(".foregroundStyle(.secondary)"))
        XCTAssertTrue(style.contains("font(.callout)"))
    }

    /// The old icon-only key is gone from the code and both languages (one source: `hints.title`).
    /// Mutation: restore `cuecard.hints` in either strings file -> RED.
    func testTheOldLightbulbKeyIsDeleted() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        for lang in ["en", "ru"] {
            let text = try String(contentsOf: root.appendingPathComponent("Resources/\(lang).lproj/Localizable.strings"), encoding: .utf8)
            XCTAssertFalse(text.contains("\"cuecard.hints\""), lang)
        }
    }
}
