import Foundation
import XCTest
@testable import DictationCore

/// The Settings page's values: loaded from the stores, diffed into changes, and saved the way each setting needs.
final class MeetingSettingsModelTests: XCTestCase {
    private func suite() -> UserDefaults { UserDefaults(suiteName: "mw2-settings-\(UUID().uuidString)")! }
    private let home = URL(fileURLWithPath: "/Users/test", isDirectory: true)

    private func values(_ d: UserDefaults, daemon: MeetingRetention? = nil) -> MeetingSettingsValues {
        MeetingSettingsModel.load(defaults: d, daemonRetention: daemon, notesWriter: .ready, fullName: "Alex Morgan", home: home)
    }

    private func client(_ answer: String = "{}", status: Int = 200, record: ((URLRequest) -> Void)? = nil) -> StudioClient {
        StudioClient(baseURL: URL(string: "http://127.0.0.1:8094")!) { request in
            record?(request)
            return (Data(answer.utf8), HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!)
        }
    }

    // MARK: load

    func testFreshInstallLoadsTheDefaults() {
        let v = values(suite())
        XCTAssertTrue(v.enabled, "meetings ship on")
        XCTAssertEqual(v.callMode, .ask, "and nothing records by itself")
        XCTAssertEqual(v.retention, .month)
        XCTAssertEqual(v.folderPath, "~/Documents/ox-say Meetings".replacingOccurrences(of: "~", with: "/Users/test"))
        XCTAssertEqual(v.yourName, "")
        XCTAssertEqual(v.yourNameFallback, "Alex Morgan")
        XCTAssertEqual(v.apps.map(\.id), CallPolicy.sources)
    }

    func testStoredValuesAreLoaded() {
        let d = suite()
        d.set(true, forKey: MeetingSettings.enabledKey)
        MeetingSettings.setCallMode(.off, d)
        MeetingSettings.setRetention(.quarter, d)
        MeetingSettings.setFolder(URL(fileURLWithPath: "/Volumes/Notes"), d)
        MeetingSettings.setDisplayName("Alex", d)
        CallPolicy.setMode(.never, for: "discord", d)
        let v = values(d)
        XCTAssertTrue(v.enabled)
        XCTAssertEqual(v.callMode, .off)
        XCTAssertEqual(v.retention, .quarter)
        XCTAssertEqual(v.folderPath, "/Volumes/Notes")
        XCTAssertEqual(v.yourName, "Alex")
        XCTAssertEqual(v.apps.first { $0.id == "discord" }?.mode, .never)
    }

    /// The daemon deletes the audio, so what it says wins over the app's copy of the pick.
    /// Mutation: MeetingSettingsModel.load, `daemonRetention ??` -> `retention(d)` only -> RED.
    func testTheDaemonsRetentionWinsOverTheLocalCopy() {
        let d = suite()
        MeetingSettings.setRetention(.week, d)
        XCTAssertEqual(values(d, daemon: .forever).retention, .forever)
        XCTAssertEqual(values(d, daemon: nil).retention, .week, "daemon unreachable: the last pick is shown")
    }

    // MARK: diff

    func testTheDaemonNotBeingAskedIsMarked() {
        XCTAssertTrue(values(suite(), daemon: .week).retentionVerified)
        XCTAssertFalse(values(suite(), daemon: nil).retentionVerified, "the page must not present the app's copy as fact")
    }

    /// A name is typed letter by letter; saving it must not read the whole page again.
    /// Mutation: Change.needsRefresh, `.name` returns true -> RED.
    func testOnlyTheMeetingsSwitchNeedsAFullRefresh() {
        XCTAssertTrue(MeetingSettingsModel.Change.enabled(true).needsRefresh)
        XCTAssertFalse(MeetingSettingsModel.Change.name("Anna ").needsRefresh)
        XCTAssertFalse(MeetingSettingsModel.Change.retention(.week).needsRefresh)
        XCTAssertFalse(MeetingSettingsModel.Change.callMode(.off).needsRefresh)
        XCTAssertFalse(MeetingSettingsModel.Change.mode(source: "zoom", mode: .ask).needsRefresh)
    }

    func testNothingChangedIsNoChange() {
        let v = values(suite())
        XCTAssertEqual(MeetingSettingsModel.changes(from: v, to: v), [])
    }

    func testEachEditedFieldIsOneChange() {
        let old = values(suite())
        var new = old
        new.enabled = false
        new.callMode = .auto
        new.retention = .week
        new.yourName = "Alex"
        new.apps[new.apps.firstIndex { $0.id == "zoom" }!].mode = .never
        let changes = MeetingSettingsModel.changes(from: old, to: new)
        XCTAssertEqual(changes, [.enabled(false), .callMode(.auto), .retention(.week), .name("Alex"), .mode(source: "zoom", mode: .never)])
    }

    // MARK: save

    func testEnablingAndModeAndNameAndAppModeAreStored() async {
        let d = suite()
        let applier = MeetingSettingsApplier(defaults: d, client: client())
        let results = [await applier.apply(.enabled(true)), await applier.apply(.callMode(.auto)), await applier.apply(.name("  Alex  ")),
                       await applier.apply(.mode(source: "slack", mode: .auto))]
        XCTAssertEqual(results.compactMap { $0 }, [])
        XCTAssertTrue(MeetingSettings.enabled(d))
        XCTAssertEqual(MeetingSettings.callMode(d), .auto)
        XCTAssertEqual(MeetingSettings.displayName(d, fallback: "x"), "Alex")
        XCTAssertEqual(CallPolicy.pickedMode(for: "slack", d), .auto)
        // "As set above" is stored as a removal.
        let cleared = await applier.apply(.mode(source: "slack", mode: nil))
        XCTAssertNil(cleared)
        XCTAssertNil(CallPolicy.pickedMode(for: "slack", d))
    }

    /// The pick reaches the daemon (which deletes the audio) before the app remembers it.
    /// Mutation: MeetingSettingsApplier.apply, delete the `client.setMeetingRetention(days:` call -> RED.
    func testRetentionIsSentToTheDaemonThenStored() async throws {
        let d = suite()
        var seen: URLRequest?
        let failure = await MeetingSettingsApplier(defaults: d, client: client(record: { seen = $0 })).apply(.retention(.week))
        XCTAssertNil(failure)
        XCTAssertEqual(seen?.httpMethod, "PUT")
        XCTAssertEqual(seen?.url?.path, "/v1/meetings/settings")
        let body = try JSONSerialization.jsonObject(with: XCTUnwrap(seen?.httpBody)) as? [String: Any]
        XCTAssertEqual(body?["retention_days"] as? Int, 7)
        XCTAssertEqual(MeetingSettings.retention(d), .week)
    }

    /// A pick the daemon did not take is not remembered, and the user is told why.
    /// Mutation: MeetingSettingsApplier.apply, store the retention before the request -> RED.
    func testRetentionTheDaemonRefusedIsNotStoredAndIsSaid() async {
        let d = suite()
        MeetingSettings.setRetention(.month, d)
        let failure = await MeetingSettingsApplier(defaults: d, client: client(status: 500)).apply(.retention(.forever))
        XCTAssertNotNil(failure)
        XCTAssertEqual(MeetingSettings.retention(d), .month)
        let down = StudioClient(baseURL: URL(string: "http://127.0.0.1:8094")!) { _ in throw URLError(.cannotConnectToHost) }
        let unreachable = await MeetingSettingsApplier(defaults: d, client: down).apply(.retention(.forever), text: { $0.rawValue })
        XCTAssertEqual(unreachable, "meeting.error.daemon_down", "the sentence alone: no second wrapper around it")
        XCTAssertEqual(MeetingSettings.retention(d), .month)
    }
}

/// The dictation sound pick.
final class DictationSettingsTests: XCTestCase {
    private func suite() -> UserDefaults { UserDefaults(suiteName: "mw2-dictation-\(UUID().uuidString)")! }

    /// Pause Music must survive the read-back: only `choose` marks it as a real pick. A direct write of the raw value
    /// is migrated to Lower All Sound on the next read.
    /// Mutation: DictationSettings.setSound, `SoundWhileDictatingSetting.choose(mode, in: defaults)` ->
    /// `defaults.set(mode.rawValue, forKey: SoundWhileDictatingSetting.defaultsKey)` -> RED.
    func testAPauseMusicPickSticks() {
        let d = suite()
        DictationSettings.setSound(.pauseMusic, d)
        XCTAssertEqual(SoundWhileDictatingSetting.mode(d), .pauseMusic)
        XCTAssertEqual(DictationSettings.sound(d), .pauseMusic)
        DictationSettings.setSound(.dontTouch, d)
        XCTAssertEqual(DictationSettings.sound(d), .dontTouch)
    }

    func testTheDefaultIsLowerAllSound() {
        XCTAssertEqual(DictationSettings.sound(suite()), .lowerAllSound)
    }

    func testTheHoldOrToggleModeIsTheStoredOne() {
        let d = suite()
        XCTAssertEqual(DictationSettings.mode(d), .hold)
        DictationSettings.setMode(.toggle, d)
        XCTAssertEqual(DictationSettings.mode(d), .toggle)
        XCTAssertEqual(d.string(forKey: DictationSettings.modeKey), "toggle")
    }

    /// «Показывать пилюлю при диктовке» defaults to on — a missing key (an
    /// install that never opened Settings) still shows the pill — and the
    /// switch round-trips through the ordinary Bool store.
    /// Mutation: MeetingSettingsModel.showPill, `?? true` -> `?? false` -> RED.
    func testThePillSwitchRoundTripsAndDefaultsToOn() {
        let d = suite()
        XCTAssertTrue(DictationSettings.showPill(d), "missing key must read as on")
        DictationSettings.setShowPill(false, d)
        XCTAssertFalse(DictationSettings.showPill(d))
        XCTAssertEqual(d.object(forKey: DictationSettings.showPillKey) as? Bool, false)
        DictationSettings.setShowPill(true, d)
        XCTAssertTrue(DictationSettings.showPill(d))
    }
}

/// The permission rows.
final class PermissionModelTests: XCTestCase {
    private func state(_ items: [PermissionItem], _ id: String) -> PermissionState? { items.first { $0.id == id }?.state }

    func testThePermissionsWithTheirPanes() {
        let items = PermissionModel.items(microphone: .authorized, accessibility: true, screenRecording: true, notifications: .authorized)
        XCTAssertEqual(items.map(\.id), ["mic", "audio", "ax", "screen", "notifications"])
        XCTAssertEqual(items.map(\.pane), [.microphone, .systemAudio, .accessibility, .screenRecording, .notifications])
    }

    /// Before the first notification answer the row is absent, not "needs attention".
    /// Mutation: PermissionModel.items, append the notifications row for a nil answer too (`?? .notDetermined`) -> RED.
    func testNoNotificationRowBeforeItsFirstAnswer() {
        let items = PermissionModel.items(microphone: .authorized, accessibility: true, screenRecording: true, notifications: nil)
        XCTAssertEqual(items.map(\.id), ["mic", "audio", "ax", "screen"])
        XCTAssertEqual(state(items, "mic"), .allowed)
    }

    func testMicrophoneAndNotificationsFollowTheirStatus() {
        func at(_ mic: PermissionAuth, _ ax: Bool, _ n: PermissionAuth) -> [PermissionItem] {
            PermissionModel.items(microphone: mic, accessibility: ax, screenRecording: true, notifications: n)
        }
        XCTAssertEqual(state(at(.authorized, true, .authorized), "mic"), .allowed)
        XCTAssertEqual(state(at(.denied, true, .authorized), "mic"), .needsAttention)
        XCTAssertEqual(state(at(.notDetermined, true, .authorized), "mic"), .needsAttention)
        XCTAssertEqual(state(at(.authorized, false, .authorized), "ax"), .needsAttention)
        XCTAssertEqual(state(at(.authorized, true, .denied), "notifications"), .needsAttention)
        XCTAssertEqual(state(at(.authorized, true, .notDetermined), "notifications"), .needsAttention)
    }

    /// macOS gives no way to ask whether System Audio Recording is allowed without showing a prompt: the row says so
    /// and never claims "Allowed".
    /// Mutation: PermissionModel.items, make the audio row `.allowed` -> RED.
    func testSystemAudioIsNeverClaimedAllowed() {
        for mic in [PermissionAuth.authorized, .denied] {
            XCTAssertEqual(state(PermissionModel.items(microphone: mic, accessibility: true, screenRecording: true, notifications: .authorized), "audio"), .unknown)
        }
    }

    /// Mutation: PermissionModel.items, map the screen row to `.allowed` always -> RED.
    func testScreenRecordingFollowsItsPreflight() {
        func at(_ granted: Bool) -> [PermissionItem] {
            PermissionModel.items(microphone: .authorized, accessibility: true, screenRecording: granted, notifications: .authorized)
        }
        XCTAssertEqual(state(at(true), "screen"), .allowed)
        XCTAssertEqual(state(at(false), "screen"), .needsAttention)
    }

    func testPanesOpenTheirOwnPage() {
        XCTAssertEqual(PermissionPane.systemAudio.settingsURL, SystemAudioGuard.settingsURL)
        XCTAssertTrue(PermissionPane.microphone.settingsURL.hasSuffix("Privacy_Microphone"))
        XCTAssertTrue(PermissionPane.accessibility.settingsURL.hasSuffix("Privacy_Accessibility"))
        XCTAssertTrue(PermissionPane.screenRecording.settingsURL.hasSuffix("Privacy_ScreenCapture"))
        XCTAssertEqual(PermissionPane.notifications.settingsURL, "x-apple.systempreferences:com.apple.Notifications-Settings.extension")
    }
}
