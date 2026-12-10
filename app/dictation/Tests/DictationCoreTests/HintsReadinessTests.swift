import Foundation
import XCTest
@testable import DictationCore

/// Settings' «Подсказки во время звонка» section: the status line (one pure function), its action, the deep-link anchor
/// and the page's wiring. Each test names the call site whose revert turns it RED.
final class HintsReadinessTests: XCTestCase {
    private func resolve(on: Bool = true, meetings: Bool = true, captions: Bool = true, verified: Bool = true,
                         saving: Bool = false, writer: NotesWriterState = .ready, external: Bool = false) -> HintsReadiness {
        HintsReadiness.resolve(on: on, meetingsEnabled: meetings, captionsOn: captions, captionsVerified: verified,
                               captionsSaving: saving, notesWriter: writer, notesExternal: external)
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

    func testRow9ReadyOnlyForTheDaemonsOwnHealthyModel() {
        let r = resolve(writer: .ready)
        XCTAssertEqual(r, .ready)
        XCTAssertEqual(r.symbol, "checkmark.circle.fill")
        XCTAssertEqual(r.tone, .green)
        XCTAssertEqual(r.message, .hintsStatusReady)
        XCTAssertNil(r.action)
    }

    /// The last start of the notes model was refused: a warning, not a green line.
    func testAFailedEngineStartIsAWarningNotReady() {
        let r = resolve(writer: .engineFailed(.settingsNotesWriterEngineFailed))
        XCTAssertEqual(r, .modelEngineFailed)
        XCTAssertEqual(r.tone, .orange)
        XCTAssertEqual(r.symbol, "exclamationmark.triangle.fill")
        XCTAssertEqual(r.message, .settingsNotesWriterEngineFailed)
        XCTAssertNil(r.action)
    }

    /// A model server that is configured or discovered is "available" by /status without being asked: neutral, never green.
    func testAnExternalModelServerIsNeutralUntilConfirmed() {
        let r = resolve(writer: .ready, external: true)
        XCTAssertEqual(r, .modelUnconfirmed)
        XCTAssertEqual(r.tone, .secondary)
        XCTAssertEqual(r.message, .hintsStatusModelUnconfirmed)
        XCTAssertNil(r.action)
        XCTAssertEqual(resolve(writer: .missing, external: true), .modelMissing, "a missing model is still said first")
    }

    /// While a captions save runs the status is neutral; it is neither ready nor "captions off".
    func testWhileCaptionsAreSavingTheStatusWaits() {
        for captions in [true, false] {
            let r = resolve(captions: captions, saving: true)
            XCTAssertEqual(r, .checkingCaptions)
            XCTAssertEqual(r.tone, .secondary)
            XCTAssertEqual(r.message, .hintsStatusCheckingCaptions)
            XCTAssertNil(r.action)
        }
        XCTAssertEqual(resolve(meetings: false, saving: true), .needsMeetings, "Meetings off still wins")
        XCTAssertEqual(resolve(on: false, saving: true), .off)
    }

    func testPrecedenceIsTheTableOrder() {
        XCTAssertEqual(resolve(meetings: false, captions: false), .needsMeetings, "Meetings off wins over captions off")
        XCTAssertEqual(resolve(captions: false, verified: false, writer: .missing), .captionsUnknown)
        XCTAssertEqual(resolve(captions: false, writer: .missing), .needsCaptions, "captions before the model")
    }

    func testNoRowCarriesMoreThanOneActionAndEveryStateHasWords() {
        let all: [HintsReadiness] = [.off, .needsMeetings, .captionsUnknown, .needsCaptions, .modelMissing,
                                     .modelDownloading(percent: 1), .modelDownloadFailed(.settingsNotesWriterDownloadNetwork),
                                     .modelUnavailable(.settingsNotesWriterDownloadOther), .checkingCaptions, .modelEngineFailed,
                                     .modelUnconfirmed, .modelNotAnswering, .modelNotServed(model: "m"), .modelKeyUnreadable, .ready]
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
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = true; $0.notesExternal = true }), .modelUnconfirmed)
        XCTAssertEqual(HintsReadiness.resolve(on: true, values { $0.liveCaptions = true }, captionsSaving: true), .checkingCaptions)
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

    /// A fresh install: nothing written, the observable value Settings and the card start from AND the key read both say on.
    /// Call site: `LiveHints.init` and `LiveHints.preference`. Reverting `enabled = Self.preference(defaults)` to
    /// `defaults.bool(forKey:)` makes the first assertion RED.
    @MainActor func testHintsAreOnWhenTheKeyWasNeverWritten() {
        let hints = makeHints(UserDefaults(suiteName: "hints-default-\(UUID().uuidString)")!)
        XCTAssertTrue(hints.enabled, "the observable value starts on")
        XCTAssertTrue(hints.isOn, "the key read says on")
    }

    @MainActor func testAnExplicitOffStaysOff() {
        let d = UserDefaults(suiteName: "hints-default-\(UUID().uuidString)")!
        d.set(false, forKey: LiveHints.defaultsKey)
        let hints = makeHints(d)
        XCTAssertFalse(hints.enabled)
        XCTAssertFalse(hints.isOn)
        d.set(true, forKey: LiveHints.defaultsKey)
        XCTAssertTrue(makeHints(d).enabled)
    }

    @MainActor private func makeHints(_ defaults: UserDefaults) -> LiveHints {
        let source = LiveCaptionsSource(read: { _, _, _ in throw URLError(.cancelled) }, pause: { _ in })
        return LiveHints(defaults: defaults, source: source, put: { _, _, _, _ in "" }, delete: { _ in },
                         notes: { "" }, language: { "" }, recordingID: { nil })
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
        XCTAssertTrue(text.contains("HintsReadiness.resolve(on: on, model.data.meetingSettings, captionsSaving: model.captionsSaving)"))
        XCTAssertTrue(text.contains("LabeledContent(L10nKey.hintsStatus.text) { hintsStatus(readiness) }.disabled(!on)"),
                      "the whole status row dims with the hints off")
    }

    private func windowSource() throws -> String {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try String(contentsOf: root.appendingPathComponent("Sources/OxSayDictation/MainWindowSource.swift"), encoding: .utf8)
    }

    /// Mutation: MainWindowSource.apply, drop the anchor line -> RED.
    func testTheWindowPassesTheRouteAnchorToThePage() throws {
        XCTAssertTrue(try windowSource().contains("if let anchor = route.settingsAnchor { model.settingsAnchor = anchor }"))
    }

    /// The captions save marks the status as waiting and always lets go; a refused save leaves the value unverified.
    /// Mutations: drop `model.captionsSaving = true`, or the `= false` in liveSaveFinished, or the unverified line -> RED.
    func testACaptionsSaveHoldsTheStatusUntilTheDaemonAnswers() throws {
        let source = try windowSource()
        XCTAssertTrue(source.contains("model.captionsSaving = true\n            liveSaves.submit(on)"))
        let finished = try XCTUnwrap(source.range(of: "private func liveSaveFinished("))
        let body = String(source[finished.upperBound...].prefix(700))
        XCTAssertTrue(body.contains("model.captionsSaving = false"))
        XCTAssertTrue(body.contains("model.data.meetingSettings.liveCaptionsVerified = false"), "a failed save leaves no green status")
    }

    /// The writer row follows the /status of the same pass (the settings read can finish first).
    /// Mutations: drop either `applyNotesStatus` call, or `notesExternal = ...` -> RED.
    func testTheNotesRowFollowsTheStatusOfThePass() throws {
        let source = try windowSource()
        XCTAssertTrue(source.contains("await status.value\n                // The settings read may have finished before /status: the writer row follows the status of this pass.\n                applyNotesStatus(host.daemonStatus()?.notes)"))
        XCTAssertTrue(source.contains("applyNotesStatus(notes)"), "the settings read applies it too")
        XCTAssertTrue(source.contains("let external = notes?.engine == \"external\"\n        model.data.meetingSettings.notesExternal = external"))
    }

    /// The daemon names an external model server in /status; the app reads it. Mutation: NotesStatus.decode drops `engine` -> RED.
    func testNotesStatusCarriesTheEngine() {
        XCTAssertEqual(NotesStatus.decode(["available": true, "engine": "external"]).engine, "external")
        XCTAssertNil(NotesStatus.decode(["available": true]).engine)
    }

    /// The window data has no second default of the hints preference, and no card-mode copy.
    /// Mutations: restore `hintsOn: Bool = true`, or `cueCardMode` in WindowData -> RED.
    func testTheWindowDataHoldsNoOwnDefaultAndNoCardMode() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try String(contentsOf: root.appendingPathComponent("Sources/MainWindowUI/WindowData.swift"), encoding: .utf8)
        XCTAssertTrue(data.contains("hintsOn: Bool) {"))
        XCTAssertFalse(data.contains("cueCardMode"))
        let source = try windowSource()
        XCTAssertTrue(source.contains("hintsOn: host.liveHints.isOn)"), "the first values come from the one preference")
        XCTAssertFalse(source.contains("cueCardMode"))
    }
}
