import Foundation
import XCTest
@testable import DictationCore

/// Settings' «Подсказки во время звонка» section: the status line (one pure function), its action, the deep-link anchor
/// and the page's wiring. Each test names the call site whose revert turns it RED.
final class HintsReadinessTests: XCTestCase {
    private func resolve(on: Bool = true, meetings: Bool = true, captions: Bool = true, verified: Bool = true,
                         writer: NotesWriterState = .ready) -> HintsReadiness {
        HintsReadiness.resolve(on: on, meetingsEnabled: meetings, captionsOn: captions, captionsVerified: verified, notesWriter: writer)
    }

    private func values(_ configure: (inout MeetingSettingsValues) -> Void = { _ in }) -> MeetingSettingsValues {
        var v = MeetingSettingsValues(enabled: true, callMode: .ask, apps: [], folderPath: "/tmp", retention: .month,
                                      liveCaptions: false, yourName: "", yourNameFallback: "", notesWriter: .ready)
        configure(&v)
        return v
    }

    // MARK: one test per row of the table (call site: HintsReadiness.resolve)

    func testRow1HintsOffSaysOffWhateverElseIsWrong() {
        let r = resolve(on: false, meetings: false, captions: false, writer: .missing)
        XCTAssertEqual(r, .off)
        XCTAssertEqual(r.symbol, "lightbulb.slash")
        XCTAssertEqual(r.tone, .secondary)
        XCTAssertEqual(r.message, .hintsStatusOff)
        XCTAssertNil(r.action)
    }

    func testRow2MeetingsOffJumpsToMeetingsAndNeverFlipsTheSwitch() {
        let r = resolve(meetings: false)
        XCTAssertEqual(r, .needsMeetings)
        XCTAssertEqual(r.symbol, "exclamationmark.triangle.fill")
        XCTAssertEqual(r.tone, .orange)
        XCTAssertEqual(r.message, .hintsStatusNeedsMeetings)
        XCTAssertEqual(r.action, .goToMeetings)
        XCTAssertEqual(r.action.flatMap(HintsReadiness.anchor(of:)), .meetings)
        XCTAssertEqual(r.action?.title, .hintsStatusGoMeetings)
    }

    func testRow3CaptionsNotVerifiedHasNoAction() {
        let r = resolve(captions: false, verified: false)
        XCTAssertEqual(r, .captionsUnknown)
        XCTAssertEqual(r.symbol, "questionmark.circle")
        XCTAssertEqual(r.tone, .secondary)
        XCTAssertEqual(r.message, .hintsStatusCaptionsUnknown)
        XCTAssertNil(r.action)
    }

    func testRow4CaptionsOffOffersTheCaptionsSwitch() {
        let r = resolve(captions: false)
        XCTAssertEqual(r, .needsCaptions)
        XCTAssertEqual(r.tone, .orange)
        XCTAssertEqual(r.message, .hintsNeedCaptions)
        XCTAssertEqual(r.action, .turnOnCaptions)
        XCTAssertEqual(r.action?.title, .hintsStatusTurnOnCaptions)
        XCTAssertNil(HintsReadiness.anchor(of: .turnOnCaptions))
    }

    func testRow5ModelMissingOffersTheDownload() {
        let r = resolve(writer: .missing)
        XCTAssertEqual(r, .modelMissing)
        XCTAssertEqual(r.symbol, "arrow.down.circle")
        XCTAssertEqual(r.tone, .secondary)
        XCTAssertEqual(r.message, .hintsStatusModelMissing)
        XCTAssertEqual(r.action, .downloadModel)
        XCTAssertEqual(r.action?.title, .settingsNotesWriterDownload)
    }

    func testRow6DownloadingShowsProgressNotASentence() {
        let r = resolve(writer: .downloading(percent: 42))
        XCTAssertEqual(r, .modelDownloading(percent: 42))
        XCTAssertNil(r.symbol)
        XCTAssertNil(r.message)
        XCTAssertNil(r.action)
    }

    func testRow7FailedDownloadNamesTheReasonAndCanRetryButUnavailableCannot() {
        let failed = resolve(writer: .downloadFailed(.settingsNotesWriterDownloadDisk))
        XCTAssertEqual(failed.message, .settingsNotesWriterDownloadDisk)
        XCTAssertEqual(failed.tone, .orange)
        XCTAssertEqual(failed.action, .downloadModel)
        let unavailable = resolve(writer: .unavailable(.settingsNotesWriterDownloadOther))
        XCTAssertEqual(unavailable.message, .settingsNotesWriterDownloadOther)
        XCTAssertEqual(unavailable.tone, .orange)
        XCTAssertNil(unavailable.action)
    }

    func testRow9ReadyIncludingAFailedEngineThatStillWritesNotes() {
        for writer in [NotesWriterState.ready, .engineFailed(.settingsNotesWriterEngineFailed)] {
            let r = resolve(writer: writer)
            XCTAssertEqual(r, .ready)
            XCTAssertEqual(r.symbol, "checkmark.circle.fill")
            XCTAssertEqual(r.tone, .green)
            XCTAssertEqual(r.message, .hintsStatusReady)
            XCTAssertNil(r.action)
        }
    }

    func testPrecedenceIsTheTableOrder() {
        XCTAssertEqual(resolve(meetings: false, captions: false), .needsMeetings, "Meetings off wins over captions off")
        XCTAssertEqual(resolve(captions: false, verified: false, writer: .missing), .captionsUnknown)
        XCTAssertEqual(resolve(captions: false, writer: .missing), .needsCaptions, "captions before the model")
    }

    func testNoRowCarriesMoreThanOneActionAndEveryStateHasWords() {
        let all: [HintsReadiness] = [.off, .needsMeetings, .captionsUnknown, .needsCaptions, .modelMissing,
                                     .modelDownloading(percent: 1), .modelDownloadFailed(.settingsNotesWriterDownloadNetwork),
                                     .modelUnavailable(.settingsNotesWriterDownloadOther), .ready]
        for state in all where state != .modelDownloading(percent: 1) {
            let key = state.message
            XCTAssertNotNil(key, "\(state)")
            for lang in ["en", "ru"] {
                let text = ShippedStrings.localizer(lang)(try! XCTUnwrap(key))
                XCTAssertFalse(text.hasPrefix("MISSING"), "\(lang) \(state)")
            }
        }
    }

    /// The values overload feeds the table from what the page holds. Call site: `resolve(on:_:)`.
    func testTheValuesOverloadReadsTheSettingsValues() {
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.enabled = false }), .needsMeetings)
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = false }), .needsCaptions)
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = false; $0.liveCaptionsVerified = false }), .captionsUnknown)
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = true; $0.notesWriter = .missing }), .modelMissing)
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = true }), .ready)
    }

    // MARK: the captions action

    /// The status action and the Meetings row's switch end on the same `liveCaptions` value and the same daemon change.
    /// Call site: `HintsReadiness.turningOnCaptions`.
    func testTheCaptionsActionWritesTheOneCaptionsValue() {
        let before = values { $0.liveCaptions = false }
        let viaAction = HintsReadiness.turningOnCaptions(before)
        var viaRow = before
        viaRow.liveCaptions = true
        XCTAssertEqual(viaAction, viaRow, "same values as flipping the Meetings row")
        XCTAssertEqual(MeetingSettingsModel.changes(from: before, to: viaAction), [.liveCaptions(true)])
        XCTAssertEqual(HintsReadiness.resolve(on: true, viaAction), .ready, "the status follows at once")
    }

    // MARK: anchors and the route

    func testAnAnchorSurvivesRouteEqualityAndIsClearedAfterUse() {
        let route = MainRoute(section: .settings, settingsAnchor: .hints)
        XCTAssertNotEqual(route, MainRoute(section: .settings))
        XCTAssertEqual(route, MainRoute(section: .settings, settingsAnchor: .hints))
        XCTAssertEqual(route.resolved().settingsAnchor, .hints, "resolving keeps the anchor on Settings")
        XCTAssertEqual(route.pruned(knownMeetingIDs: ["a"]).settingsAnchor, .hints)
        XCTAssertEqual(route.pruned(knownSpeakIDs: ["a"]).settingsAnchor, .hints)
        XCTAssertNil(route.withoutAnchor().settingsAnchor)
        XCTAssertEqual(route.withoutAnchor(), MainRoute(section: .settings))
    }

    func testAnAnchorOnAnotherSectionIsDropped() {
        XCTAssertNil(MainRoute(section: .meetings, settingsAnchor: .hints).resolved().settingsAnchor)
    }

    func testARestoredRouteNeverCarriesAnAnchor() {
        let d = UserDefaults(suiteName: "hints-anchor-\(UUID().uuidString)")!
        WindowRestoration.save(MainRoute(section: .settings, settingsAnchor: .cueCard), to: d)
        XCTAssertNil(WindowRestoration.load(d, advanced: true).settingsAnchor)
    }

    // MARK: the default

    /// Call site: `LiveHints.preference`. Reverting it to `defaults.bool(forKey:)` makes the first assertion RED.
    @MainActor func testHintsAreOnWhenTheKeyWasNeverWritten() {
        let d = UserDefaults(suiteName: "hints-default-\(UUID().uuidString)")!
        XCTAssertTrue(LiveHints.preference(d))
    }

    @MainActor func testAnExplicitOffStaysOff() {
        let d = UserDefaults(suiteName: "hints-default-\(UUID().uuidString)")!
        d.set(false, forKey: LiveHints.defaultsKey)
        XCTAssertFalse(LiveHints.preference(d))
        d.set(true, forKey: LiveHints.defaultsKey)
        XCTAssertTrue(LiveHints.preference(d))
    }

    // MARK: the page (source pins; update with the page)

    private func page() throws -> String {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try String(contentsOf: root.appendingPathComponent("Sources/MainWindowUI/SettingsPage.swift"), encoding: .utf8)
    }

    /// Mutation: SettingsPage, drop any `.id(SettingsAnchor.x)` or the `scrollTo` -> RED.
    func testEveryAnchorHasASectionAndThePageScrollsToIt() throws {
        let text = try page()
        for anchor in SettingsAnchor.allCases {
            XCTAssertTrue(text.contains(".id(SettingsAnchor.\(anchor.rawValue))"), "no section carries \(anchor)")
        }
        XCTAssertTrue(text.contains("proxy.scrollTo(anchor, anchor: .top)"))
        XCTAssertTrue(text.contains("model.settingsAnchor = nil"), "the anchor is one-shot")
        XCTAssertTrue(text.contains(".onChange(of: model.settingsAnchor)"), "a route while the page is open scrolls too")
    }

    /// Mutation: SettingsPage.body, put `hints` after `cueCard` or behind the Meetings `if` -> RED.
    func testTheHintsSectionIsAlwaysShownRightAfterMeetings() throws {
        let text = try page()
        let body = try XCTUnwrap(text.range(of: "                meetings\n"))
        let order = String(text[body.lowerBound...].prefix(400))
        XCTAssertTrue(order.contains("meetings\n                if model.data.meetingSettings.enabled { callApps }\n                hints\n                cueCard\n                permissions\n                codeVocabulary\n                llmEndpoint\n                general"), order)
    }

    /// Mutation: SettingsPage, restore the hints switch or the «Карточка показывает» picker in the cue-card section -> RED.
    func testTheCueCardSectionHoldsNoHintsSwitchAndNoModePicker() throws {
        let text = try page()
        let start = try XCTUnwrap(text.range(of: "private var cueCard: some View {"))
        let end = try XCTUnwrap(text.range(of: "// MARK: Model for other apps"))
        let section = String(text[start.upperBound..<end.lowerBound])
        XCTAssertFalse(section.contains("model.hintsOn"))
        XCTAssertFalse(section.contains("cueCardMode"))
        XCTAssertFalse(text.contains("HintedRow"), "native LabeledContent rows")
        XCTAssertFalse(text.contains("ToggleRow"), "native Toggle rows")
        XCTAssertFalse(text.contains("labelsHidden().fixedSize()"), "pickers carry their label")
    }

    /// Mutation: SettingsPage.perform, `.turnOnCaptions` writes anything but `HintsReadiness.turningOnCaptions` -> RED.
    func testTheStatusActionsAreWiredToTheirEffects() throws {
        let text = try page()
        XCTAssertTrue(text.contains("case .turnOnCaptions: model.setMeetingSettings(HintsReadiness.turningOnCaptions(model.data.meetingSettings))"))
        XCTAssertTrue(text.contains("case .downloadModel: model.actions.downloadNotesWriter()"))
        XCTAssertTrue(text.contains("case .goToMeetings: model.settingsAnchor = HintsReadiness.anchor(of: action)"))
        XCTAssertTrue(text.contains("HintsReadiness.resolve(on: on, model.data.meetingSettings)"))
    }

    /// Mutation: MainWindowSource.apply, drop the anchor line -> RED.
    func testTheWindowPassesTheRouteAnchorToThePage() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: root.appendingPathComponent("Sources/OxSayDictation/MainWindowSource.swift"), encoding: .utf8)
        XCTAssertTrue(source.contains("if let anchor = route.settingsAnchor { model.settingsAnchor = anchor }"))
    }
}
