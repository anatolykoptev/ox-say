import Foundation
import XCTest
@testable import DictationCore

/// The dictation language section: the daemon's answer, what the person is shown for each state, and what is asked back.
final class SpeechLanguageTests: XCTestCase {
    static func json(language: String = "tr", locked: Bool = false, pack: String? = nil,
                     recognizer: String? = nil) -> String {
        """
        {"language":"\(language)","source":"saved","locked":\(locked),"recognizer":"\(recognizer ?? (language == "ru" ? "gigaam" : "parakeet"))","english_recognizer":"parakeet",
         \(pack.map { "\"pack\":\($0)," } ?? "")
         "languages":[
          {"code":"tr","native_name":"Türkçe","english_name":"Turkish","recognizer":"tinyasr","pack":"tr-az","download_bytes":35191492,"installed":false},
          {"code":"ru","native_name":"русский","english_name":"Russian","recognizer":"gigaam","pack":"gigaam","download_bytes":255076352,"installed":false},
          {"code":"en","native_name":"English","english_name":"English","recognizer":"parakeet","download_bytes":0,"installed":true}]}
        """
    }

    static func pack(_ state: String, id: String = "tr-az", code: String? = nil) -> String {
        """
        {"id":"\(id)","state":"\(state)","done_bytes":12582912,"total_bytes":35191492\(code.map { ",\"code\":\"\($0)\",\"error\":\"x\"" } ?? "")}
        """
    }

    private func status(_ language: String = "tr", locked: Bool = false, pack: String? = nil,
                        recognizer: String? = nil) throws -> SpeechLanguageStatus {
        try XCTUnwrap(SpeechLanguageStatus.decode(Data(Self.json(language: language, locked: locked, pack: pack,
                                                                 recognizer: recognizer).utf8)))
    }

    private let en = Locale(identifier: "en")
    private let ru = Locale(identifier: "ru")
    private func text(_ locale: String) -> (L10nKey) -> String {
        { ShippedStrings.table(locale)[$0.rawValue] ?? "" }
    }

    func testEveryStateIsDecodedAndAsksItsOwnThing() throws {
        XCTAssertEqual(SpeechDownloadPhase.of(try status().pack), .ready)
        XCTAssertEqual(SpeechDownloadPhase.of(try status(pack: Self.pack("installed")).pack), .ready)
        XCTAssertEqual(SpeechDownloadPhase.of(try status(pack: Self.pack("missing")).pack), .missing(bytes: 35_191_492))
        XCTAssertEqual(SpeechDownloadPhase.of(try status(pack: Self.pack("downloading")).pack),
                       .downloading(done: 12_582_912, total: 35_191_492))
        let reasons: [(String, L10nKey)] = [("checksum", .speechFailedChecksum), ("disk_full", .speechFailedDisk),
                                            ("network", .speechFailedNetwork), ("server", .speechFailedServer),
                                            ("other", .speechFailedOther), ("something_new", .speechFailedOther)]
        for (code, key) in reasons {
            XCTAssertEqual(SpeechDownloadPhase.of(try status(pack: Self.pack("failed", code: code)).pack), .failed(key))
        }
        // A state the app does not know offers nothing to press and is asked about again.
        let unknown = try status(pack: Self.pack("a_new_state"))
        XCTAssertEqual(SpeechDownloadPhase.of(unknown.pack), .checking)
        XCTAssertEqual(SpeechLanguageText.summary(unknown, locale: en, text: text("en")), "Checking the language…")
        XCTAssertEqual(SpeechLanguageController.pollDelay(.init(availability: .ready, status: unknown)), 5)
        XCTAssertTrue(try status(locked: true).locked)
    }

    func testTheSentenceSaysWhatIsRecognizedNowOrAfterTheDownload() throws {
        XCTAssertEqual(SpeechLanguageText.summary(try status("ru"), locale: en, text: text("en")),
                       "Russian and English are recognized together.")
        XCTAssertEqual(SpeechLanguageText.summary(try status("tr"), locale: ru, text: text("ru")),
                       "Турецкий и английский распознаются вместе.")
        XCTAssertEqual(SpeechLanguageText.summary(try status("en"), locale: en, text: text("en")), "English is recognized.")
        for state in ["missing", "downloading", "failed"] {
            XCTAssertEqual(SpeechLanguageText.summary(try status("tr", pack: Self.pack(state)), locale: en, text: text("en")),
                           "Turkish and English will be recognized together after the download.", state)
        }
    }

    func testRussianThatParakeetRecognizesIsNotSaidToWaitForADownload() throws {
        let now = "Russian is recognized now, together with English and other European languages."
        for state in [nil, "missing", "installed"] {
            let s = try status("ru", pack: state.map { Self.pack($0, id: "gigaam") }, recognizer: "parakeet")
            XCTAssertTrue(SpeechLanguageText.russianOnParakeet(s), state ?? "no pack")
            XCTAssertEqual(SpeechLanguageText.summary(s, locale: en, text: text("en")), now, state ?? "no pack")
            XCTAssertEqual(SpeechLanguageText.summary(s, locale: ru, text: text("ru")),
                           "Русский уже распознаётся — вместе с английским и другими европейскими языками.")
        }
        // A download asked for, and its failure, keep their own row; Russian is recognized meanwhile.
        for state in ["downloading", "failed", "a_new_state"] {
            let s = try status("ru", pack: Self.pack(state, id: "gigaam"), recognizer: "parakeet")
            XCTAssertFalse(SpeechLanguageText.russianOnParakeet(s), state)
            XCTAssertEqual(SpeechLanguageText.summary(s, locale: en, text: text("en")),
                           state == "a_new_state" ? text("en")(.speechChecking) : now, state)
        }
        XCTAssertFalse(SpeechLanguageText.russianOnParakeet(try status("ru", recognizer: "gigaam")))
        XCTAssertFalse(SpeechLanguageText.russianOnParakeet(try status("en", recognizer: "parakeet")))
        XCTAssertFalse(SpeechLanguageText.russianOnParakeet(try status("tr", recognizer: "parakeet")))
    }

    func testThePickerSortsSearchesAndShowsWhatWouldDownload() throws {
        let s = try status("tr")
        let all = SpeechLanguageText.choices(s, locale: ru, text: text("ru"))
        XCTAssertEqual(all.map(\.localName), ["Английский", "Русский", "Турецкий"])
        XCTAssertEqual(all.map(\.nativeName), ["English", "Русский", "Türkçe"])
        XCTAssertEqual(all.map(\.downloadBytes), [0, 255_076_352, 35_191_492])
        XCTAssertEqual(all.map(\.isCurrent), [false, false, true])
        // The native name, the name in the app's language, the English name and the code all find it.
        for query in ["turk", "ТУРЕЦ", "Turkish", " tr "] {
            XCTAssertEqual(SpeechLanguageText.choices(s, query: query, locale: ru).map(\.code), ["tr"], query)
        }
        XCTAssertEqual(SpeechLanguageText.choices(s, query: "zzz", locale: ru), [])
        // A language already in place downloads nothing, whatever size the daemon names.
        var own = s
        own.languages[1].installed = true
        XCTAssertEqual(SpeechLanguageText.choices(own, query: "ru", locale: en).map(\.downloadBytes), [0])
    }

    /// Every language the daemon can list: its shipped catalog, and the main recognizer's own languages.
    private func catalog() throws -> SpeechLanguageStatus {
        struct Catalog: Decodable {
            struct Pack: Decodable {
                struct Language: Decodable { var code: String; var name: String }
                var id: String; var languages: [Language]
            }
            var packs: [Pack]
        }
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<5 { root.deleteLastPathComponent() }
        let data = try Data(contentsOf: root.appendingPathComponent("internal/speechpacks/catalog.json"))
        var seen = Set<String>()
        var languages: [SpeechLanguageStatus.Language] = []
        for pack in try JSONDecoder().decode(Catalog.self, from: data).packs {
            for l in pack.languages where seen.insert(l.code).inserted {
                languages.append(.init(code: l.code, nativeName: l.name, englishName: "English name", pack: pack.id))
            }
        }
        for code in "bg cs da de el en es et fi fr hr hu it lt lv mt nl pl pt ro ru sk sl sv uk".split(separator: " ")
        where seen.insert(String(code)).inserted {
            languages.append(.init(code: String(code), nativeName: "x", englishName: "English name"))
        }
        return SpeechLanguageStatus(language: "en", languages: languages)
    }

    func testEveryListedLanguageHasItsOwnNameInTheAppsLanguage() throws {
        let status = try catalog()
        XCTAssertGreaterThan(status.languages.count, 90)
        for (locale, table) in [(en, "en"), (ru, "ru")] {
            let names = status.languages.map { SpeechLanguageText.name($0.code, in: status, locale: locale, text: text(table)) }
            for (language, name) in zip(status.languages, names) {
                XCTAssertFalse(name.isEmpty || name == language.code || name == "English name", "\(table) \(language.code): \(name)")
                if table == "ru" {
                    XCTAssertNil(name.range(of: "[A-Za-z]", options: .regularExpression), "\(language.code): \(name)")
                }
            }
            XCTAssertEqual(Set(names).count, names.count, "\(table): two languages read the same")
        }
    }

    func testOneDownloadNamesEachBaseLanguageOnce() throws {
        let status = try catalog()
        func named(_ codes: [String], _ locale: Locale, _ table: String) -> String {
            SpeechLanguageText.downloadedName(.init(id: "tinyasr-x", codes: codes, bytes: 1), in: status, locale: locale,
                                              text: text(table))
        }
        let arabic = status.languages.map(\.code).filter { $0.hasPrefix("ar") }
        XCTAssertGreaterThan(arabic.count, 10)
        XCTAssertEqual(named(arabic, en, "en"), "Arabic")
        XCTAssertEqual(named(arabic, ru, "ru"), "Арабский")
        XCTAssertEqual(named(["tr", "az"], ru, "ru"), "Турецкий и азербайджанский")
        XCTAssertEqual(named(["tr", "az"], en, "en"), "Turkish and Azerbaijani")
        XCTAssertEqual(named([], en, "en"), "tinyasr-x")
    }

    func testGeorgianIsNotCapitalized() throws {
        let status = SpeechLanguageStatus(language: "en", languages: [
            .init(code: "ka", nativeName: "ქართული", englishName: "Georgian")])
        XCTAssertEqual(SpeechLanguageText.choices(status, locale: en).map(\.nativeName), ["ქართული"])
    }

    func testASearchMarksItsFirstMatchAndTheArrowsMoveTheMark() throws {
        let s = try status("en")
        var picker = SpeechPickerState()
        picker.open(current: "en")
        func lines() -> [SpeechLanguageChoice] { SpeechLanguageText.choices(s, query: picker.query, locale: en) }
        XCTAssertNil(SpeechLanguageText.picked(picker.selection, in: lines()), "the current language is no choice")
        picker.search("tur", in: s, locale: en)
        XCTAssertEqual(SpeechLanguageText.picked(picker.selection, in: lines())?.code, "tr")
        picker.search("zzz", in: s, locale: en)
        XCTAssertNil(picker.selection)
        // An emptied field goes back to the current language.
        picker.search("", in: s, locale: en)
        XCTAssertEqual(picker.selection, "en")
        picker.move(1, in: s, locale: en)
        XCTAssertEqual(picker.selection, "ru")
        picker.move(1, in: s, locale: en)
        picker.move(1, in: s, locale: en)
        XCTAssertEqual(picker.selection, "tr", "the mark stops at the last line")
        picker.move(-1, in: s, locale: en)
        XCTAssertEqual(picker.selection, "ru")
        picker.selection = nil
        picker.move(-1, in: s, locale: en)
        XCTAssertEqual(picker.selection, "tr")
    }

    func testOnlyAnotherDownloadStopsTheRunningOne() throws {
        let running = try status("tr", pack: Self.pack("downloading"))
        XCTAssertTrue(SpeechLanguageText.stopsDownload("ru", in: running))
        XCTAssertTrue(SpeechLanguageText.stopsDownload("en", in: running))
        XCTAssertFalse(SpeechLanguageText.stopsDownload("tr", in: running))
        XCTAssertFalse(SpeechLanguageText.stopsDownload("ru", in: try status("tr", pack: Self.pack("failed"))))
    }

    func testSizesAreWrittenInTheAppsLanguage() {
        XCTAssertEqual(SpeechLanguageText.size(255_076_352, locale: en).replacingOccurrences(of: "\u{a0}", with: " "), "255.1 MB")
        XCTAssertEqual(SpeechLanguageText.size(35_191_492, locale: ru).replacingOccurrences(of: "\u{a0}", with: " "), "35,2 МБ")
    }

    func testOnlyUnusedRemovableDownloadsAreOffered() throws {
        let rows = try XCTUnwrap(SpeechModelRow.decodeList(Data("""
        {"models":[
          {"id":"gigaam","bytes":1,"installed":true,"removable":false,"default":false},
          {"id":"whisper","bytes":2,"installed":true,"removable":true,"default":false},
          {"id":"tinyasr-tr-az","bytes":3,"installed":true,"removable":true,"default":false},
          {"id":"tinyasr-ka","bytes":4,"installed":false,"removable":false,"default":false},
          {"id":"tinyasr-hy","bytes":5,"installed":true,"removable":false,"default":false},
          {"id":"tinyasr-he","bytes":6,"installed":true,"removable":true,"default":true},
          {"id":"tinyasr-gd","bytes":7,"installed":true,"removable":true,"default":false}]}
        """.utf8)))
        XCTAssertEqual(SpeechDownloadedLanguage.of(rows, status: try status("en")),
                       [SpeechDownloadedLanguage(id: "tinyasr-tr-az", codes: ["tr"], bytes: 3),
                        SpeechDownloadedLanguage(id: "tinyasr-gd", codes: [], bytes: 7)])
        // The selected language's own download stays, also while the choice is still pending.
        XCTAssertEqual(SpeechDownloadedLanguage.of(rows, status: try status("tr", pack: Self.pack("downloading"))).map(\.id),
                       ["tinyasr-gd"])
    }

    func testRefusalsAreSaidInTheAppsWords() {
        let say = text("en")
        func refused(_ status: Int) -> StudioError { .refused(status: status, message: "This pack serves the selected speech language.") }
        XCTAssertEqual(SpeechLanguageText.problem(refused(507), change: .choose, text: say), say(.speechNoSpace))
        XCTAssertEqual(SpeechLanguageText.problem(refused(409), change: .choose, text: say), say(.speechLocked))
        XCTAssertEqual(SpeechLanguageText.problem(refused(409), change: .remove, text: say), say(.speechInUse))
        XCTAssertEqual(SpeechLanguageText.problem(refused(500), change: .cancel, text: say), say(.speechCancelFailed))
        XCTAssertEqual(SpeechLanguageText.problem(StudioError.daemonUnreachable, change: .remove, text: say), say(.studioErrorUnreachable))
    }

    func testTheSettingsLinesNameNoModelOrJargon() {
        for locale in ["en", "ru"] {
            for (key, value) in ShippedStrings.table(locale) where key.hasPrefix("settings.speech.") {
                for word in ["pack", "ASR", "GigaAM", "Parakeet", "model", "модел", "пакет"] {
                    XCTAssertFalse(value.localizedCaseInsensitiveContains(word), "\(locale) \(key): \(word)")
                }
            }
        }
    }
}

/// The controller's timer waits here until the test turns the clock.
@MainActor private final class TestClock {
    private var sleepers: [UUID: (delay: TimeInterval, wake: CheckedContinuation<Void, Error>)] = [:]
    var delays: [TimeInterval] { sleepers.values.map(\.delay) }

    func sleep(_ delay: TimeInterval) async throws {
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (wake: CheckedContinuation<Void, Error>) in
                if Task.isCancelled { wake.resume(throwing: CancellationError()) } else { sleepers[id] = (delay, wake) }
            }
        } onCancel: {
            Task { @MainActor in self.sleepers.removeValue(forKey: id)?.wake.resume(throwing: CancellationError()) }
        }
    }

    func tick() {
        let due = sleepers
        sleepers = [:]
        due.values.forEach { $0.wake.resume() }
    }
}

/// An answer the test holds back until `open()`.
private actor SpeechGate {
    private var waiter: CheckedContinuation<Void, Never>?
    private var opened = false
    var isHolding: Bool { waiter != nil }

    func wait() async {
        if opened { return }
        await withCheckedContinuation { waiter = $0 }
    }

    func open() {
        opened = true
        waiter?.resume()
        waiter = nil
    }
}

/// The calls and the one timer, against a daemon double that answers by route.
final class SpeechLanguageControllerTests: XCTestCase {
    private final class Daemon: @unchecked Sendable {
        private let lock = NSLock()
        private var log: [String] = []
        private var pack: String?
        private var languageStatus = 200
        private var down = false
        private var writeStatus = 200
        private var held: (line: String, gate: SpeechGate)?

        /// The next request starting with `line` gets its answer, as of now, only when the gate opens.
        func hold(_ line: String) -> SpeechGate {
            let gate = SpeechGate()
            lock.withLock { held = (line, gate) }
            return gate
        }

        func set(pack: String? = nil, status: Int = 200, down: Bool = false, write: Int = 200) {
            lock.withLock { self.pack = pack; languageStatus = status; self.down = down; writeStatus = write }
        }

        var requests: [String] { lock.withLock { log } }
        var reads: Int { requests.filter { $0 == "GET /v1/speech/language" }.count }

        func client() -> StudioClient {
            StudioClient(send: { request in
                let path = request.url!.path
                var line = "\(request.httpMethod ?? "GET") \(path)"
                if let body = request.httpBody { line += " " + String(decoding: body, as: UTF8.self) }
                let (status, body, gate): (Int, String, SpeechGate?) = try self.lock.withLock {
                    self.log.append(line)
                    var gate: SpeechGate?
                    if let held = self.held, line.hasPrefix(held.line) {
                        gate = held.gate
                        self.held = nil
                    }
                    // Unanswered, as of now: -1 is thrown once the gate lets it through.
                    if self.down { return (-1, "", gate) }
                    switch line.prefix(3) {
                    case "GET" where path == "/v1/models":
                        return (200, #"{"models":[{"id":"tinyasr-gd","bytes":7,"installed":true,"removable":true,"default":false}]}"#, gate)
                    case "GET":
                        return (self.languageStatus, SpeechLanguageTests.json(pack: self.pack), gate)
                    default:
                        return (self.writeStatus, SpeechLanguageTests.json(pack: self.pack), gate)
                    }
                }
                await gate?.wait()
                if status == -1 { throw URLError(.cannotConnectToHost) }
                let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
                return (Data(body.utf8), response)
            })
        }
    }

    @MainActor private func controller(_ daemon: Daemon, _ clock: TestClock? = nil) -> SpeechLanguageController {
        let clock = clock ?? TestClock()
        return SpeechLanguageController(client: daemon.client(), sleep: { try await clock.sleep($0) }, changed: { _ in })
    }

    /// Waits for what the controller's own tasks bring about.
    @MainActor private func until(_ what: String, _ done: () async -> Bool, file: StaticString = #filePath,
                                  line: UInt = #line) async {
        let deadline = Date().addingTimeInterval(5)
        while !(await done()) {
            if Date() > deadline { return XCTFail("never: \(what)", file: file, line: line) }
            try? await Task.sleep(nanoseconds: 1_000_000)
        }
    }

    @MainActor func testAnOlderDaemonHasNoSection() async {
        let daemon = Daemon()
        daemon.set(status: 404)
        let c = controller(daemon)
        await c.reload()
        XCTAssertEqual(c.values, SpeechLanguageValues())
        XCTAssertEqual(c.values.availability, .hidden)
        XCTAssertEqual(daemon.requests, ["GET /v1/speech/language"])
    }

    @MainActor func testADaemonThatDoesNotAnswerKeepsTheLastValuesAndChangesNothing() async {
        let daemon = Daemon()
        let c = controller(daemon)
        await c.reload()
        XCTAssertTrue(c.values.canChange)
        XCTAssertEqual(c.values.downloaded.map(\.id), ["tinyasr-gd"])
        daemon.set(down: true)
        await c.reload()
        XCTAssertEqual(c.values.availability, .unreachable)
        XCTAssertEqual(c.values.status?.language, "tr")
        XCTAssertFalse(c.values.canChange)
    }

    @MainActor func testTheButtonsSendTheirRequestsAndReadAgain() async {
        let daemon = Daemon()
        let c = controller(daemon)
        await c.choose("ru")
        await c.cancelDownload()
        await c.remove("tinyasr-gd")
        XCTAssertEqual(daemon.requests.filter { !$0.hasPrefix("GET") },
                       [#"PUT /v1/speech/language {"language":"ru"}"#, "DELETE /v1/speech/language/download",
                        "DELETE /v1/models/tinyasr-gd"])
        XCTAssertEqual(daemon.reads, 3)
        XCTAssertNil(c.values.problem)
        XCTAssertFalse(c.values.busy)
        // An id that is not one plain segment is never put into an address.
        await c.remove("../speech/language")
        XCTAssertEqual(daemon.requests.filter { $0.hasPrefix("DELETE") }.count, 2)
    }

    @MainActor func testARefusedChoiceIsSaid() async {
        let daemon = Daemon()
        daemon.set(write: 507)
        let c = controller(daemon)
        await c.choose("ru")
        XCTAssertEqual(c.values.problem, SpeechLanguageText.problem(StudioError.refused(status: 507, message: ""), change: .choose))
        XCTAssertEqual(c.values.availability, .ready)
    }

    @MainActor func testItPollsOnlyWhileADownloadRunsAndTheSectionIsInView() async {
        let daemon = Daemon()
        daemon.set(pack: SpeechLanguageTests.pack("downloading"))
        let clock = TestClock()
        let c = controller(daemon, clock)
        // Not in view: a read starts no timer.
        await c.reload()
        XCTAssertFalse(c.isPolling)
        // In view (also after the window was closed during the download): it reads at once and keeps reading.
        c.setActive(true)
        await until("the first timer") { clock.delays == [1] }
        XCTAssertEqual(daemon.reads, 2)
        clock.tick()
        await until("the next timer") { clock.delays == [1] }
        XCTAssertEqual(daemon.reads, 3)
        // Out of view: it stops.
        c.setActive(false)
        XCTAssertFalse(c.isPolling)
        await until("the timer is dropped") { clock.delays.isEmpty }
        XCTAssertEqual(daemon.reads, 3)
        // The download ends while in view: it stops by itself.
        c.setActive(true)
        await until("the timer again") { clock.delays == [1] }
        daemon.set(pack: SpeechLanguageTests.pack("installed"))
        clock.tick()
        await until("the last read") { c.values.status?.pack?.state == .installed }
        XCTAssertFalse(c.isPolling)
        XCTAssertEqual(clock.delays, [])
        XCTAssertEqual(daemon.reads, 5)
    }

    @MainActor func testADaemonThatDoesNotAnswerIsAskedAgainWhileInView() async {
        let daemon = Daemon()
        daemon.set(down: true)
        let clock = TestClock()
        let c = controller(daemon, clock)
        c.setActive(true)
        await until("a retry is planned") { clock.delays == [5] }
        XCTAssertEqual(c.values.availability, .unreachable)
        daemon.set()
        clock.tick()
        await until("the answer") { c.values.availability == .ready }
        XCTAssertFalse(c.isPolling)
    }

    @MainActor func testAnOlderAnswerThatArrivesLateIsDropped() async {
        for (status, down) in [(200, false), (404, false), (200, true)] {
            let daemon = Daemon()
            daemon.set(pack: SpeechLanguageTests.pack("downloading"), status: status, down: down)
            let c = controller(daemon)
            let gate = daemon.hold("GET /v1/speech/language")
            let slow = Task { await c.reload() }
            await until("the slow read is out") { await gate.isHolding }
            daemon.set(pack: SpeechLanguageTests.pack("installed"))
            await c.reload()
            await gate.open()
            // Stale in each way: an old state, "no such route", and no answer.
            await slow.value
            XCTAssertEqual(c.values.availability, .ready, "\(status)")
            XCTAssertEqual(c.values.status?.pack?.state, .installed, "\(status)")
        }
    }

    @MainActor func testWhileAChangeIsOutNothingElseIsSentOrRead() async {
        let daemon = Daemon()
        let c = controller(daemon)
        let gate = daemon.hold("PUT")
        let first = Task { await c.choose("ru") }
        await until("the change is out") { await gate.isHolding }
        XCTAssertFalse(c.values.canChange)
        await c.reload()
        XCTAssertEqual(daemon.reads, 0)
        await c.choose("tr")
        await c.cancelDownload()
        XCTAssertEqual(daemon.requests, [#"PUT /v1/speech/language {"language":"ru"}"#])
        // The buttons stay off until the read after the change is in.
        let read = daemon.hold("GET /v1/speech/language")
        await gate.open()
        await until("the read after the change") { await read.isHolding }
        XCTAssertTrue(c.values.busy)
        await read.open()
        await first.value
        XCTAssertEqual(daemon.reads, 1)
        XCTAssertFalse(c.values.busy)
    }

    func testTheDelayBeforeTheNextRead() throws {
        let status = try XCTUnwrap(SpeechLanguageStatus.decode(Data(SpeechLanguageTests.json(pack: SpeechLanguageTests.pack("downloading")).utf8)))
        XCTAssertEqual(SpeechLanguageController.pollDelay(SpeechLanguageValues(availability: .ready, status: status)), 1)
        XCTAssertEqual(SpeechLanguageController.pollDelay(SpeechLanguageValues(availability: .unreachable, status: status)), 5)
        XCTAssertEqual(SpeechLanguageController.pollDelay(SpeechLanguageValues(availability: .unreachable)), 5)
        XCTAssertNil(SpeechLanguageController.pollDelay(SpeechLanguageValues()))
    }
}

/// The window glue is AppKit and not compiled into the tests: read as text, like `MainWindowWiringTests`.
final class SpeechLanguageWiringTests: XCTestCase {
    private func source(_ relative: String) throws -> String {
        let root = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return MeetingWiringTests.stripComments(try String(contentsOf: root.appendingPathComponent("Sources/\(relative)"), encoding: .utf8))
    }

    /// Mutation: delete any one of these lines in MainWindowSource -> RED.
    func testTheWindowReadsActsAndStopsThroughTheController() throws {
        let w = try source("OxSayDictation/MainWindowSource.swift")
        for line in ["self?.model.data.speechLanguage = $0",
                     "Task { await speechLanguage.reload() }",
                     "speechLanguage.setActive(visible && model.section == .settings)",
                     "speechLanguage.setActive(false)",
                     "a.chooseSpeechLanguage = { [weak self] code in Task { await self?.speechLanguage.choose(code) } }",
                     "a.cancelSpeechDownload = { [weak self] in Task { await self?.speechLanguage.cancelDownload() } }",
                     "a.removeSpeechDownload = { [weak self] id in Task { await self?.speechLanguage.remove(id) } }"] {
            XCTAssertTrue(w.contains(line), line)
        }
    }

    /// Mutation: drop the section from SettingsPage, or point a button elsewhere -> RED.
    func testTheSectionsButtonsCallTheirActions() throws {
        XCTAssertTrue(try source("MainWindowUI/SettingsPage.swift").contains("SpeechLanguageSection(model: model)"))
        let v = try source("MainWindowUI/SpeechLanguageSection.swift")
        XCTAssertTrue(v.contains("if let picked { model.actions.chooseSpeechLanguage(picked) }"))
        XCTAssertEqual(v.components(separatedBy: "model.actions.chooseSpeechLanguage(status.language)").count - 1, 3,
                       "«Download», «Try Again» and the offer of the recognizer made for Russian")
        XCTAssertEqual(v.components(separatedBy: "model.actions.cancelSpeechDownload()").count - 1, 2,
                       "during the download and after a failed one")
        XCTAssertTrue(v.contains("model.actions.removeSpeechDownload(item.id)"))
        // «Change…» opens the sheet on the current language; the picker tests start from the opened sheet.
        XCTAssertTrue(v.split(whereSeparator: \.isWhitespace).joined(separator: " ").contains(
            "Button(L10nKey.speechChange.text) { model.speechPicker.open(current: status.language) model.speechPickerOpen = true }"))
        XCTAssertTrue(v.contains(".disabled(!values.canChange || status.locked)"))
        XCTAssertTrue(v.contains("if values.availability == .ready { Text(SpeechLanguageText.summary(status, locale: locale)) }"))
    }
}
