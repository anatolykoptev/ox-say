import Foundation

/// The daemon's answer to the speech language routes (docs/http-api.md, "Speech language"). Every language is read by
/// these fields alone: whether it has a download, how large, and whether it is in place.
public struct SpeechLanguageStatus: Equatable, Decodable {
    public struct Pack: Equatable, Decodable {
        public enum State: String, Equatable {
            case installed, missing, downloading, failed
            /// A state a newer daemon adds.
            case unknown
        }

        public var id: String
        public var state: State
        public var doneBytes: Int64
        public var totalBytes: Int64
        /// Why the download failed: `checksum`, `disk_full`, `network`, `server`, `other`.
        public var code: String?

        enum CodingKeys: String, CodingKey { case id, state, doneBytes, totalBytes, code }

        public init(id: String, state: State, doneBytes: Int64 = 0, totalBytes: Int64 = 0, code: String? = nil) {
            self.id = id
            self.state = state
            self.doneBytes = doneBytes
            self.totalBytes = totalBytes
            self.code = code
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            state = State(rawValue: try c.decode(String.self, forKey: .state)) ?? .unknown
            doneBytes = try c.decodeIfPresent(Int64.self, forKey: .doneBytes) ?? 0
            totalBytes = try c.decodeIfPresent(Int64.self, forKey: .totalBytes) ?? 0
            code = try c.decodeIfPresent(String.self, forKey: .code)
        }
    }

    public struct Language: Equatable, Decodable, Identifiable {
        public var code: String
        public var nativeName: String
        public var englishName: String
        public var pack: String?
        public var downloadBytes: Int64
        public var installed: Bool
        public var id: String { code }

        public init(code: String, nativeName: String, englishName: String, pack: String? = nil, downloadBytes: Int64 = 0,
                    installed: Bool = true) {
            self.code = code
            self.nativeName = nativeName
            self.englishName = englishName
            self.pack = pack
            self.downloadBytes = downloadBytes
            self.installed = installed
        }
    }

    public var language: String
    public var locked: Bool
    /// What recognizes the language right now.
    public var recognizer: String?
    public var pack: Pack?
    public var languages: [Language]

    public init(language: String, locked: Bool = false, recognizer: String? = nil, pack: Pack? = nil,
                languages: [Language]) {
        self.language = language
        self.recognizer = recognizer
        self.locked = locked
        self.pack = pack
        self.languages = languages
    }

    public static func decode(_ data: Data) -> SpeechLanguageStatus? {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try? decoder.decode(SpeechLanguageStatus.self, from: data)
    }
}

/// A row of `GET /v1/models`, as far as removing a downloaded language needs it.
public struct SpeechModelRow: Equatable, Decodable {
    public var id: String
    public var bytes: Int64
    public var installed: Bool
    public var removable: Bool
    public var isDefault: Bool

    enum CodingKeys: String, CodingKey {
        case id, bytes, installed, removable
        case isDefault = "default"
    }

    public init(id: String, bytes: Int64, installed: Bool = true, removable: Bool = true, isDefault: Bool = false) {
        self.id = id
        self.bytes = bytes
        self.installed = installed
        self.removable = removable
        self.isDefault = isDefault
    }

    private struct List: Decodable { var models: [SpeechModelRow] }

    public static func decodeList(_ data: Data) -> [SpeechModelRow]? {
        (try? JSONDecoder().decode(List.self, from: data))?.models
    }
}

/// A downloaded language download that nothing uses now and may be removed.
public struct SpeechDownloadedLanguage: Equatable, Identifiable {
    /// The `/v1/models` id the removal names.
    public var id: String
    /// The languages it serves.
    public var codes: [String]
    public var bytes: Int64

    public init(id: String, codes: [String], bytes: Int64) {
        self.id = id
        self.codes = codes
        self.bytes = bytes
    }

    /// The language downloads among the models that are installed, removable and not the selected language's.
    public static func of(_ rows: [SpeechModelRow], status: SpeechLanguageStatus) -> [SpeechDownloadedLanguage] {
        let prefix = "tinyasr-"
        return rows.compactMap { row in
            guard row.installed, row.removable, !row.isDefault, row.id.hasPrefix(prefix) else { return nil }
            let pack = String(row.id.dropFirst(prefix.count))
            guard pack != status.pack?.id else { return nil }
            let codes = status.languages.filter { $0.pack == pack }.map(\.code)
            return SpeechDownloadedLanguage(id: row.id, codes: codes, bytes: row.bytes)
        }
    }
}

/// What the Settings section holds.
public struct SpeechLanguageValues: Equatable {
    public enum Availability: Equatable {
        /// Not asked yet, or a daemon without the route: no section.
        case hidden
        case ready
        /// The daemon did not answer: what was read last stays, and nothing can be changed.
        case unreachable
    }

    public var availability: Availability
    public var status: SpeechLanguageStatus?
    public var downloaded: [SpeechDownloadedLanguage]
    /// A change is on its way to the daemon.
    public var busy: Bool
    /// Why the last change did not go through, in the app's language.
    public var problem: String?

    public init(availability: Availability = .hidden, status: SpeechLanguageStatus? = nil,
                downloaded: [SpeechDownloadedLanguage] = [], busy: Bool = false, problem: String? = nil) {
        self.availability = availability
        self.status = status
        self.downloaded = downloaded
        self.busy = busy
        self.problem = problem
    }

    public var canChange: Bool { availability == .ready && !busy }
}

/// What the selected language's download asks of the person.
public enum SpeechDownloadPhase: Equatable {
    /// Nothing to fetch.
    case ready
    /// The daemon says something the app does not know: nothing to press, ask again.
    case checking
    case missing(bytes: Int64)
    case downloading(done: Int64, total: Int64)
    case failed(L10nKey)

    public static func of(_ pack: SpeechLanguageStatus.Pack?) -> SpeechDownloadPhase {
        guard let pack else { return .ready }
        switch pack.state {
        case .installed: return .ready
        case .unknown: return .checking
        case .missing: return .missing(bytes: pack.totalBytes)
        case .downloading: return .downloading(done: pack.doneBytes, total: pack.totalBytes)
        case .failed:
            switch pack.code {
            case "checksum": return .failed(.speechFailedChecksum)
            case "disk_full": return .failed(.speechFailedDisk)
            case "network": return .failed(.speechFailedNetwork)
            case "server": return .failed(.speechFailedServer)
            default: return .failed(.speechFailedOther)
            }
        }
    }
}

/// One line of the language picker.
public struct SpeechLanguageChoice: Equatable, Identifiable {
    public var code: String
    public var nativeName: String
    /// The name in the app's language.
    public var localName: String
    /// What choosing it downloads first; 0 when nothing.
    public var downloadBytes: Int64
    public var isCurrent: Bool
    public var id: String { code }
}

/// The open picker: what is searched and which line is marked.
public struct SpeechPickerState: Equatable {
    public private(set) var query = ""
    public var selection: String?

    public init() {}

    public mutating func open(current: String) {
        query = ""
        selection = current
    }

    /// A new search marks its first match, so Return has something to choose.
    public mutating func search(_ new: String, in status: SpeechLanguageStatus, locale: Locale,
                                text: (L10nKey) -> String = { $0.text }) {
        guard new != query else { return }
        query = new
        selection = new.isEmpty ? status.language
            : SpeechLanguageText.choices(status, query: new, locale: locale, text: text).first?.code
    }

    /// The lines the search leaves. A view asks here when an action fires and keeps no list of its own: SwiftUI
    /// leaves an older closure on the default button, and a captured list would answer for an older search.
    public func lines(in status: SpeechLanguageStatus, locale: Locale,
                      text: (L10nKey) -> String = { $0.text }) -> [SpeechLanguageChoice] {
        SpeechLanguageText.choices(status, query: query, locale: locale, text: text)
    }

    /// What Return and the picker's button choose.
    public func picked(in status: SpeechLanguageStatus, locale: Locale,
                       text: (L10nKey) -> String = { $0.text }) -> SpeechLanguageChoice? {
        SpeechLanguageText.picked(selection, in: lines(in: status, locale: locale, text: text))
    }

    /// Up and Down from the search field.
    public mutating func move(_ step: Int, in status: SpeechLanguageStatus, locale: Locale,
                              text: (L10nKey) -> String = { $0.text }) {
        let choices = lines(in: status, locale: locale, text: text)
        guard !choices.isEmpty else { return }
        let next = choices.firstIndex { $0.code == selection }.map { min(max($0 + step, 0), choices.count - 1) }
        selection = choices[next ?? (step > 0 ? 0 : choices.count - 1)].code
    }
}

/// The section's words and lists, from the daemon's answer.
public enum SpeechLanguageText {
    /// The variants macOS has no name for.
    private static let variantNames: [String: L10nKey] = [
        "ar-Gulf": .speechNameArabicGulf, "ar-Levantine": .speechNameArabicLevant,
        "ku-Kurmanji": .speechNameKurdishKurmanji, "ku-Sorani": .speechNameKurdishSorani,
        "no-Bokmål": .speechNameNorwegianBokmal, "no-Nynorsk": .speechNameNorwegianNynorsk,
        "uz-Latin-Russian": .speechNameUzbekRussian,
    ]

    private static func capitalized(_ name: String, _ locale: Locale) -> String {
        // Georgian is written without capitals: uppercasing gives letters of a heading style.
        if let first = name.unicodeScalars.first?.value,
           (0x10A0...0x10FF).contains(first) || (0x1C90...0x1CBF).contains(first) {
            return name
        }
        return name.prefix(1).uppercased(with: locale) + name.dropFirst()
    }

    /// The language's name in the app's language. A code with a variant the system cannot name keeps the variant beside
    /// the language's name, so two lines never read the same; an unknown code takes the daemon's English.
    public static func name(_ code: String, in status: SpeechLanguageStatus, locale: Locale,
                            text: (L10nKey) -> String = { $0.text }) -> String {
        if let key = variantNames[code] { return text(key) }
        if let full = locale.localizedString(forIdentifier: code) { return capitalized(full, locale) }
        let variant = code.split { $0 == "-" || $0 == "_" }.dropFirst().joined(separator: "-")
        if !variant.isEmpty, let base = locale.localizedString(forLanguageCode: code) {
            return "\(capitalized(base, locale)) (\(variant))"
        }
        return capitalized(status.languages.first { $0.code == code }?.englishName ?? code, locale)
    }

    /// The languages one download serves, each once and without variants: «Турецкий и азербайджанский».
    public static func downloadedName(_ item: SpeechDownloadedLanguage, in status: SpeechLanguageStatus, locale: Locale,
                                      text: (L10nKey) -> String = { $0.text }) -> String {
        var seen = Set<String>()
        var names = item.codes.map { String($0.prefix { $0 != "-" && $0 != "_" }) }
            .filter { seen.insert($0).inserted }
            .map { name($0, in: status, locale: locale, text: text) }
        // Russian writes language names in lower case inside a phrase.
        if locale.identifier.hasPrefix("ru") {
            names = names.enumerated().map { $0.offset == 0 ? $0.element : $0.element.prefix(1).lowercased() + $0.element.dropFirst() }
        }
        return names.isEmpty ? item.id : names.formatted(.list(type: .and).locale(locale))
    }

    /// The picker's lines: sorted by the name in the app's language, narrowed by a search over every name and the code.
    public static func choices(_ status: SpeechLanguageStatus, query: String = "", locale: Locale,
                               text: (L10nKey) -> String = { $0.text }) -> [SpeechLanguageChoice] {
        let needle = query.trimmingCharacters(in: .whitespaces)
        return status.languages.compactMap { language -> SpeechLanguageChoice? in
            let choice = SpeechLanguageChoice(
                code: language.code, nativeName: capitalized(language.nativeName, Locale(identifier: language.code)),
                localName: name(language.code, in: status, locale: locale, text: text),
                downloadBytes: language.installed ? 0 : language.downloadBytes, isCurrent: language.code == status.language)
            let names = [choice.nativeName, choice.localName, language.englishName, language.code]
            guard needle.isEmpty || names.contains(where: {
                $0.range(of: needle, options: [.caseInsensitive, .diacriticInsensitive], locale: locale) != nil
            }) else { return nil }
            return choice
        }
        .sorted { $0.localName.compare($1.localName, locale: locale) == .orderedAscending }
    }

    /// The line the picker's button would choose: the marked one, unless it is already the language.
    public static func picked(_ code: String?, in choices: [SpeechLanguageChoice]) -> SpeechLanguageChoice? {
        choices.first { $0.code == code && !$0.isCurrent }
    }

    /// Whether choosing `code` ends the download that is running now.
    public static func stopsDownload(_ code: String, in status: SpeechLanguageStatus) -> Bool {
        guard let pack = status.pack, pack.state == .downloading else { return false }
        return status.languages.first { $0.code == code }?.pack != pack.id
    }

    /// Parakeet is recognizing Russian (a Mac that also lists Ukrainian or German, a pinned model, or no GigaAM file):
    /// GigaAM is then a switch on offer, not a download the language waits for. A download that runs or failed is an
    /// explicit choice's and keeps its own words.
    public static func russianOnParakeet(_ status: SpeechLanguageStatus) -> Bool {
        guard status.language == "ru", status.recognizer == "parakeet" else { return false }
        switch SpeechDownloadPhase.of(status.pack) {
        case .ready, .missing: return true
        case .checking, .downloading, .failed: return false
        }
    }

    /// The one sentence under the language's name.
    public static func summary(_ status: SpeechLanguageStatus, locale: Locale, text: (L10nKey) -> String = { $0.text }) -> String {
        if status.language == "en" { return text(.speechEnglishOnly) }
        let phase = SpeechDownloadPhase.of(status.pack)
        if phase == .checking { return text(.speechChecking) }
        if status.language == "ru", status.recognizer == "parakeet" { return text(.speechRussianNow) }
        let key: L10nKey = phase == .ready ? .speechTogether : .speechTogetherAfter
        return String(format: text(key), name(status.language, in: status, locale: locale, text: text))
    }

    public static func size(_ bytes: Int64, locale: Locale) -> String {
        bytes.formatted(.byteCount(style: .file).locale(locale))
    }

    /// Why a change did not go through. The daemon's own sentences speak of its internals, so the app words them.
    public static func problem(_ error: Error, change: Change, text: (L10nKey) -> String = { $0.text }) -> String {
        switch error as? StudioError {
        case .daemonUnreachable?, .timedOut?: return StudioError.plain(error, text: text)
        case .refused(507, _)?: return text(.speechNoSpace)
        case .refused(409, _)?: return text(change == .remove ? .speechInUse : .speechLocked)
        default:
            switch change {
            case .choose: return text(.speechChooseFailed)
            case .cancel: return text(.speechCancelFailed)
            case .remove: return text(.speechRemoveFailed)
            }
        }
    }

    public enum Change: Equatable { case choose, cancel, remove }
}

extension StudioClient {
    /// GET /v1/speech/language. Nil from a daemon without the route.
    public func speechLanguage() async throws -> SpeechLanguageStatus? {
        let (data, status) = try await perform(get("v1/speech/language"))
        if status == 404 { return nil }
        guard (200..<300).contains(status) else { throw Self.refusal(status: status, body: data) }
        guard let decoded = SpeechLanguageStatus.decode(data) else { throw StudioError.badResponse }
        return decoded
    }

    /// PUT /v1/speech/language: 200 when in effect, 202 while its download runs.
    public func setSpeechLanguage(_ code: String) async throws -> SpeechLanguageStatus {
        let body = try JSONSerialization.data(withJSONObject: ["language": code])
        var request = post("v1/speech/language", body: body, timeout: Self.startTimeout)
        request.httpMethod = "PUT"
        guard let decoded = SpeechLanguageStatus.decode(try await succeed(request)) else { throw StudioError.badResponse }
        return decoded
    }

    /// DELETE /v1/speech/language/download. 404 means there is nothing left to cancel.
    public func cancelSpeechDownload() async throws {
        var request = get("v1/speech/language/download", timeout: Self.startTimeout)
        request.httpMethod = "DELETE"
        let (data, status) = try await perform(request)
        guard (200..<300).contains(status) || status == 404 else { throw Self.refusal(status: status, body: data) }
    }

    /// GET /v1/models.
    public func speechModels() async throws -> [SpeechModelRow] {
        guard let rows = SpeechModelRow.decodeList(try await succeed(get("v1/models"))) else { throw StudioError.badResponse }
        return rows
    }

    /// DELETE /v1/models/{id}. 404 means it is already gone.
    public func removeSpeechModel(id: String) async throws {
        guard MeetingID.isSafe(id) else { throw StudioError.badResponse }
        var request = get("v1/models/\(id)", timeout: Self.startTimeout)
        request.httpMethod = "DELETE"
        let (data, status) = try await perform(request)
        guard (200..<300).contains(status) || status == 404 else { throw Self.refusal(status: status, body: data) }
    }
}
