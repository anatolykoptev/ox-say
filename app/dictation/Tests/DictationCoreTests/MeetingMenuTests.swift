import Foundation
import XCTest
@testable import DictationCore

final class MeetingMenuTests: XCTestCase {
    private func rows(_ s: MeetingMenuState) -> [MenuRow] {
        MeetingMenu.rows(s, text: { $0 == .menuMeetingStop ? "Stop (%@)" : $0.rawValue })
    }
    private func state(recording: TimeInterval? = nil, notes: NotesStatus = NotesStatus(available: true),
                       callMode: CallGlobalMode = .ask) -> MeetingMenuState {
        MeetingMenuState(recordingElapsed: recording, notes: notes, callMode: callMode, retention: .month)
    }
    private func actions(_ rows: [MenuRow]) -> [MenuAction] {
        rows.compactMap { if case .item(_, _, _, let a) = $0 { return a } else { return nil } }
    }

    func testIdleOffersRecordAndRecordingOffersStop() {
        XCTAssertTrue(actions(rows(state())).contains(.startMeeting))
        XCTAssertFalse(actions(rows(state())).contains(.stopMeeting))
        XCTAssertTrue(actions(rows(state(recording: 65))).contains(.stopMeeting))
        XCTAssertFalse(actions(rows(state(recording: 65))).contains(.startMeeting))
    }

    /// The stop row is always there while recording — the owner's always-visible stop.
    /// Mutation: MeetingMenu.rows, swap the two branches' actions -> RED.
    func testTheStopRowShowsTheClock() {
        let r = rows(state(recording: 754))
        guard case .item(let title, _, _, .stopMeeting)? = r.first else { return XCTFail("first row = \(String(describing: r.first))") }
        XCTAssertEqual(title, "Stop (12:34)")
    }

    func testTheDownloadRowFollowsTheDaemon() {
        XCTAssertTrue(actions(rows(state(notes: NotesStatus(reasonCode: "model_missing")))).contains(.installNotesModel))
        XCTAssertFalse(actions(rows(state(notes: NotesStatus(available: true)))).contains(.installNotesModel))
        XCTAssertFalse(actions(rows(state(notes: NotesStatus(reasonCode: "unsupported")))).contains(.installNotesModel))
        let busy = rows(state(notes: NotesStatus(reasonCode: "model_missing", installing: true, progressPercent: 40)))
        XCTAssertFalse(actions(busy).contains(.installNotesModel))
    }

    /// Notes keep working on an installed legacy engine, and the daemon offers the move to the MLX one: the menu shows the
    /// upgrade with the size the daemon reports, as a row that is picked, not a download that starts by itself. Neither
    /// the plain Download row nor the upgrade shows for a Mac without a legacy engine in play.
    /// Mutation: MeetingMenu.rows, drop the `upgradeWouldHelp` branch -> RED; NotesStatus.upgradeWouldHelp, ignore the
    /// fallback code -> the "disk" and "none" rows RED.
    func testTheUpgradeRowFollowsTheLegacyEngineFallback() {
        let text: (L10nKey) -> String = { $0 == .menuMeetingUpgradeEngine ? "Upgrade notes engine (%@ GB)" : $0.rawValue }
        func upgradeRows(_ notes: NotesStatus) -> [(String, MenuAction?)] {
            MeetingMenu.rows(state(notes: notes), text: text).compactMap { row in
                if case .item(let title, _, _, let action) = row, title.hasPrefix("Upgrade notes engine") { return (title, action) }
                return nil
            }
        }
        let legacy = NotesStatus(available: true, fallback: "legacy_engine", installBytes: 2_700_000_000)
        let shown = upgradeRows(legacy)
        XCTAssertEqual(shown.count, 1, "one Upgrade row")
        XCTAssertTrue(shown.first?.0.contains("7 GB") == true && shown.first?.0.contains("(2") == true,
                      "the row carries the daemon's size: \(shown.first?.0 ?? "none")")
        XCTAssertEqual(shown.first?.1, .installNotesModel)
        // The Upgrade row IS the install action: exactly one such row, and it is the Upgrade one, not the plain Download title.
        let installTitles = MeetingMenu.rows(state(notes: legacy), text: text).compactMap { row -> String? in
            if case .item(let title, _, _, .installNotesModel) = row { return title }
            return nil
        }
        XCTAssertEqual(installTitles.count, 1, "one install row: \(installTitles)")
        XCTAssertTrue(installTitles.first?.hasPrefix("Upgrade notes engine") == true, "and it is the Upgrade row: \(installTitles)")
        XCTAssertFalse(installTitles.contains(L10nKey.menuMeetingInstallModel.rawValue), "the plain Download title is not shown with it")
        XCTAssertTrue(upgradeRows(NotesStatus(available: true, fallback: "disk", installBytes: 2_700_000_000)).isEmpty, "a disk fallback is not an engine upgrade")
        XCTAssertTrue(upgradeRows(NotesStatus(available: true)).isEmpty, "nothing to upgrade")
        XCTAssertTrue(upgradeRows(NotesStatus(available: true, fallback: "legacy_engine")).isEmpty, "no size from the daemon, no row")
        XCTAssertTrue(upgradeRows(NotesStatus(available: false, reasonCode: "unsupported_os", fallback: "legacy_engine", installBytes: 1)).isEmpty,
                      "a Mac that cannot run notes is offered no upgrade")
        XCTAssertTrue(upgradeRows(NotesStatus(available: true, installing: true, progressPercent: 10, fallback: "legacy_engine", installBytes: 1)).isEmpty,
                      "while it downloads, progress shows instead")
    }

    /// A fresh Apple Silicon install has neither the model nor the engine pack and the daemon says "download": the Download
    /// row shows, once, and no Upgrade row (there is no legacy engine to upgrade from).
    /// Mutation: NotesStatus.upgradeWouldHelp, true without the fallback code -> RED.
    func testAFreshInstallOffersTheDownloadRow() {
        let fresh = NotesStatus(reasonCode: "model_missing", installBytes: 3_000_000_000)
        let titles = MeetingMenu.rows(state(notes: fresh), text: { $0.rawValue }).compactMap { row -> String? in
            if case .item(let title, _, _, .installNotesModel) = row { return title }
            return nil
        }
        XCTAssertEqual(titles, [L10nKey.menuMeetingInstallModel.rawValue])
    }

    /// A Mac whose macOS is too old for notes: the daemon says unsupported_os and the menu says why, in a row that cannot
    /// be clicked, instead of showing nothing. The row names no version — the floor is the daemon's to derive (the host's
    /// and the model's), and its own reason text carries the number.
    /// Mutation: MeetingMenu.unavailableKey, drop the "unsupported_os" case -> RED.
    func testUnsupportedOSShowsAnExplainingRow() {
        let r = MeetingMenu.rows(state(notes: NotesStatus(available: false, reasonCode: "unsupported_os")), text: { $0.rawValue })
        let shown = r.compactMap { row -> (String, Bool)? in
            if case .item(let title, _, let enabled, _) = row, title == L10nKey.menuMeetingNotesNeedNewerMacOS.rawValue { return (title, enabled) }
            return nil
        }
        XCTAssertEqual(shown.count, 1, "one row saying macOS must be newer")
        XCTAssertEqual(shown.first?.1, false, "it is not clickable")
        XCTAssertFalse(actions(r).contains(.installNotesModel), "no install action for a Mac that cannot run notes")
    }

    /// The daemon's /status carries the fallback code and the upgrade size; an older daemon carries neither.
    /// Mutation: NotesStatus.decode, drop the `fallback`/`install_bytes` reads -> RED.
    func testNotesStatusDecodesTheFallbackAndTheUpgradeSize() {
        let s = NotesStatus.decode(["available": true, "fallback": "legacy_engine", "install_bytes": 2_700_000_000])
        XCTAssertEqual(s.fallback, "legacy_engine")
        XCTAssertEqual(s.installBytes, 2_700_000_000)
        XCTAssertTrue(s.upgradeWouldHelp)
        let old = NotesStatus.decode(["available": true])
        XCTAssertNil(old.fallback)
        XCTAssertNil(old.installBytes)
        XCTAssertFalse(old.upgradeWouldHelp)
    }

    /// The global mode is three rows under one header, and the pick is marked.
    /// Mutation: MeetingMenu.rows, drop the `for mode in CallGlobalMode.allCases` loop (only the header stays) -> RED.
    func testTheCallModeRowsMarkTheGlobalPick() {
        for mode in CallGlobalMode.allCases {
            let r = rows(state(callMode: mode))
            let on = r.compactMap { row -> CallGlobalMode? in
                if case .item(_, true, _, .pickMeetingCallMode(let m)) = row { return m } else { return nil }
            }
            XCTAssertEqual(on, [mode])
        }
        XCTAssertEqual(actions(rows(state())).filter { if case .pickMeetingCallMode = $0 { return true } else { return false } },
                     [.pickMeetingCallMode(.ask), .pickMeetingCallMode(.auto), .pickMeetingCallMode(.off)])
        XCTAssertTrue(rows(state()).contains(.header("settings.when_call")))
    }

    func testRetentionRowsMarkTheCurrentPick() {
        let r = rows(state())
        let on = r.compactMap { row -> Int? in
            if case .item(_, true, _, .pickMeetingRetention(let d)) = row { return d } else { return nil }
        }
        XCTAssertEqual(on, [30])
        XCTAssertEqual(actions(r).filter { if case .pickMeetingRetention = $0 { return true } else { return false } }.count, 4)
    }

    private func titles(_ rows: [MenuRow], text: (L10nKey) -> String) -> [(String, Bool)] {
        rows.compactMap { if case .item(let t, _, let enabled, _) = $0 { return (t, enabled) } else { return nil } }
    }

    /// A failed download says why in a disabled row, in the app's own short sentence for the daemon's code (the window has
    /// the long ones), and still offers the retry. The daemon's English text is never put in the menu.
    /// Mutation: MeetingMenu.rows, delete the `if s.notes.installError != nil` block -> RED; or title the row with
    /// `installError` instead of the sentence -> RED.
    func testAFailedDownloadShowsItsSentenceAndTheRetry() {
        let text: (L10nKey) -> String = { $0.rawValue }
        let cases: [(String?, L10nKey)] = [
            ("network", .menuMeetingInstallFailedNetwork), ("disk_full", .menuMeetingInstallFailedDisk),
            ("checksum", .menuMeetingInstallFailedChecksum), ("server", .menuMeetingInstallFailedServer),
            ("other", .menuMeetingInstallFailedOther),
            ("from_the_future", .menuMeetingInstallFailedOther), (nil, .menuMeetingInstallFailedOther),
        ]
        for (code, key) in cases {
            let r = MeetingMenu.rows(state(notes: NotesStatus(reasonCode: "model_missing", installError: "The download failed: curl: (6) Could not resolve host",
                                                              installErrorCode: code)), text: text)
            let t = titles(r, text: text)
            guard let failed = t.firstIndex(where: { $0.0 == key.rawValue }) else { return XCTFail("\(code ?? "nil"): no sentence row: \(t)") }
            XCTAssertFalse(t[failed].1, "the error row is not clickable")
            XCTAssertFalse(t.contains { $0.0.contains("curl") }, "no daemon text in the menu")
            XCTAssertTrue(actions(r).contains(.installNotesModel), "the Download row is still there")
            let install = t.firstIndex { $0.0 == L10nKey.menuMeetingInstallModel.rawValue }
            XCTAssertNotNil(install)
            XCTAssertGreaterThan(install ?? 0, failed, "error first, then the retry")
        }
        // A download in flight shows progress, not the old error.
        let busy = MeetingMenu.rows(state(notes: NotesStatus(reasonCode: "model_missing", installing: true, progressPercent: 3,
                                                             installError: "disk full", installErrorCode: "disk_full")), text: text)
        XCTAssertFalse(titles(busy, text: text).contains { $0.0 == L10nKey.menuMeetingInstallFailedDisk.rawValue })
    }

    /// An engine that is missing or a Mac that cannot run notes says so, greyed.
    /// Mutation: MeetingMenu.unavailableKey, return nil for "engine_missing" -> RED.
    func testAnUnavailableNotesEngineGetsAnExplanatoryRow() {
        for (code, key) in [("engine_missing", L10nKey.menuMeetingNotesNeedUpdate), ("unsupported", .menuMeetingNotesUnsupported)] {
            let r = rows(state(notes: NotesStatus(reasonCode: code)))
            let t = titles(r, text: { $0.rawValue })
            guard let row = t.first(where: { $0.0 == key.rawValue }) else { return XCTFail("\(code): no row in \(t)") }
            XCTAssertFalse(row.1)
            XCTAssertFalse(actions(r).contains(.installNotesModel))
        }
        let ok = titles(rows(state(notes: NotesStatus(available: true))), text: { $0.rawValue })
        XCTAssertFalse(ok.contains { $0.0 == L10nKey.menuMeetingNotesNeedUpdate.rawValue || $0.0 == L10nKey.menuMeetingNotesUnsupported.rawValue })
    }

    func testBadgeClock() {
        XCTAssertEqual(MeetingBadgeModel.clock(0), "0:00")
        XCTAssertEqual(MeetingBadgeModel.clock(754), "12:34")
        XCTAssertEqual(MeetingBadgeModel.clock(3723), "1:02:03")
        XCTAssertEqual(MeetingBadgeModel.recText(elapsed: 65, format: "REC %@"), "REC 1:05")
        XCTAssertTrue(MeetingBadgeModel.showsConsentHint(elapsed: 5))
        XCTAssertFalse(MeetingBadgeModel.showsConsentHint(elapsed: 25))
    }
}
