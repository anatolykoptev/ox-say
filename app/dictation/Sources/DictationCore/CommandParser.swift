import Foundation

/// A physical key plus modifiers, as `key` and `hotkey` post it. `keyCode` is a
/// virtual (physical) key code, so the same combo works on any keyboard layout.
public struct KeyCombo: Equatable {
    public struct Modifiers: OptionSet, Equatable {
        public let rawValue: Int
        public init(rawValue: Int) { self.rawValue = rawValue }
        public static let shift = Modifiers(rawValue: 1)
        public static let control = Modifiers(rawValue: 2)
        public static let option = Modifiers(rawValue: 4)
        public static let command = Modifiers(rawValue: 8)
        public static let fn = Modifiers(rawValue: 16)
    }

    public var modifiers: Modifiers
    public var keyCode: UInt16

    public init(modifiers: Modifiers = [], keyCode: UInt16) {
        self.modifiers = modifiers
        self.keyCode = keyCode
    }

    /// Key names the grammar accepts, to ANSI virtual key codes.
    static let names: [String: UInt16] = {
        var table: [String: UInt16] = [
            "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12,
            "w": 13, "e": 14, "r": 15, "y": 16, "t": 17, "o": 31, "u": 32, "i": 34, "p": 35, "l": 37, "j": 38,
            "k": 40, "n": 45, "m": 46,
            "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "9": 25, "7": 26, "8": 28, "0": 29,
            "enter": 36, "return": 36, "tab": 48, "space": 49, "delete": 51, "backspace": 51, "esc": 53,
            "escape": 53, "forwarddelete": 117, "home": 115, "end": 119, "pageup": 116, "pagedown": 121,
            "comma": 43, ",": 43, "period": 47, ".": 47, "slash": 44, "/": 44, "semicolon": 41, ";": 41,
            "quote": 39, "'": 39, "leftbracket": 33, "[": 33, "rightbracket": 30, "]": 30, "minus": 27, "-": 27,
            "equal": 24, "=": 24, "backslash": 42, "\\": 42, "grave": 50, "`": 50,
            "left": 123, "right": 124, "down": 125, "up": 126,
        ]
        let fKeys: [UInt16] = [122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111]
        for (index, code) in fKeys.enumerated() { table["f\(index + 1)"] = code }
        return table
    }()

    static let modifierNames: [String: Modifiers] = [
        "cmd": .command, "command": .command, "shift": .shift, "ctrl": .control, "control": .control,
        "opt": .option, "option": .option, "alt": .option, "fn": .fn,
    ]

    /// `cmd+shift+n`, `enter`, `f5`; nil when a part is not a known modifier or key.
    static func parse(_ text: String) -> KeyCombo? {
        let parts = text.lowercased().split(separator: "+", omittingEmptySubsequences: false).map(String.init)
        guard let last = parts.last, let code = names[last] else { return nil }
        var modifiers: Modifiers = []
        for part in parts.dropLast() {
            guard let modifier = modifierNames[part] else { return nil }
            modifiers.insert(modifier)
        }
        return KeyCombo(modifiers: modifiers, keyCode: code)
    }
}

/// What a `press` or `focus` points at: an element id from the element map, or an exact label.
public enum ElementRef: Equatable {
    case id(String)
    case label(String)
}

public enum WaitSpec: Equatable {
    case milliseconds(Int)
    case settle
    /// Poll the screen until `text` is on it (or, with `gone`, no longer is). `seconds` is already capped.
    case until(text: String, gone: Bool, seconds: Int)

    public static let untilDefaultSeconds = 30
    public static let untilMaxSeconds = 120
}

/// One parsed line of the command grammar.
public indirect enum Command: Equatable {
    case open(String)
    /// A URL (http, https, mailto) or a file path, optionally in a named app.
    case openTarget(String, app: String?)
    /// A menu bar item by its title path, `["File", "New Window"]`.
    case menu([String])
    case hotkey(String)
    case press(ElementRef)
    case focus(String)
    case set(id: String, text: String)
    case text(String)
    case key(KeyCombo)
    case scroll(id: String, dy: Int)
    /// Ask the app for a screenshot of the frontmost window with the next turn.
    case look
    case wait(WaitSpec)
    case confirm(question: String, then: Command)
    case say(String)
    case ask(String)
    case done(String?)
    /// Hand `task` to the agent chat whose title fits `chat`, then wait for its reply.
    case handoff(chat: String, task: String)
}

/// A line that is not a command, with the message the session sends back to the model.
public struct CommandParseError: Error, Equatable {
    public let message: String
}

/// One line of model output to a typed command. Tolerant where the reading is
/// unambiguous (bullets, numbering, quoted app names, a missing `;`); everything else
/// is an error naming what is wrong.
public enum CommandParser {
    /// Verbs the daemon's prompt teaches; the daemon pins the same list in its own test.
    public static let verbs = ["open", "hotkey", "press", "focus", "set", "text", "key", "scroll", "look", "menu",
                               "wait", "confirm", "say", "ask", "done", "handoff"]

    public static func parse(_ raw: String) -> Result<Command, CommandParseError> {
        do { return .success(try parseLine(raw)) } catch let error as CommandParseError { return .failure(error) } catch {
            return .failure(CommandParseError(message: "not a command"))
        }
    }

    private static func fail(_ message: String) -> CommandParseError { CommandParseError(message: message) }

    private static func parseLine(_ raw: String) throws -> Command {
        let line = stripListMarker(raw.trimmingCharacters(in: .whitespacesAndNewlines))
        let verbEnd = line.firstIndex(where: { $0 == " " || $0 == ":" || $0 == "\t" }) ?? line.endIndex
        let verb = line[..<verbEnd].lowercased()
        let rest = String(line[verbEnd...]).trimmingCharacters(in: .whitespaces)
        if verb == "click" { throw fail("unsupported: click is not a command; use press") }
        guard verbs.contains(verb) else { throw fail("not a command") }

        switch verb {
        case "open":
            if let target = try openTarget(rest) { return target }
            var name = rest
            if name.hasPrefix("-a ") { name = String(name.dropFirst(3)).trimmingCharacters(in: .whitespaces) }
            name = unquote(name)
            guard !name.isEmpty else { throw fail("open needs an app name or bundle id") }
            return .open(name)
        case "hotkey":
            guard !rest.isEmpty, !rest.contains(" ") else { throw fail("hotkey needs one symbolic name") }
            return .hotkey(rest.lowercased())
        case "press":
            if let quoted = try quotedPrefix(rest) {
                guard quoted.after.isEmpty else { throw fail("press takes one label, nothing after it") }
                return .press(.label(quoted.text))
            }
            guard isElementID(rest) else { throw fail("press needs \"label\" or an element id like e12") }
            return .press(.id(rest))
        case "focus":
            guard isElementID(rest) else { throw fail("focus needs an element id like e12") }
            return .focus(rest)
        case "set":
            guard let colon = rest.firstIndex(of: ":") else { throw fail("set needs: set eN : text") }
            let id = rest[..<colon].trimmingCharacters(in: .whitespaces)
            guard isElementID(id) else { throw fail("set needs an element id like e12 before ':'") }
            return .set(id: id, text: String(rest[rest.index(after: colon)...]).trimmingCharacters(in: .whitespaces))
        case "text", "say", "ask":
            let body = try colonBody(rest, verb: verb)
            return verb == "text" ? .text(body) : verb == "say" ? .say(body) : .ask(body)
        case "done":
            if rest.isEmpty { return .done(nil) }
            return .done(try colonBody(rest, verb: verb))
        case "handoff":
            let usage = "handoff needs: handoff \"chat title\" : task"
            var title = "", after = ""
            if let quoted = try quotedPrefix(rest) {
                (title, after) = (quoted.text, quoted.after)
            } else if let colon = rest.firstIndex(of: ":") {
                (title, after) = (unquote(String(rest[..<colon]).trimmingCharacters(in: .whitespaces)), String(rest[colon...]))
            }
            guard after.hasPrefix(":") else { throw fail(usage) }
            title = oneLine(title)
            let task = oneLine(String(after.dropFirst()))
            guard !title.isEmpty, !task.isEmpty else { throw fail(usage) }
            return .handoff(chat: title, task: task)
        case "key":
            guard let combo = KeyCombo.parse(rest) else { throw fail("key needs a combo like cmd+shift+n, enter, esc, f5") }
            return .key(combo)
        case "scroll":
            let parts = rest.split(separator: " ").map(String.init)
            guard parts.count == 2, isElementID(parts[0]), let dy = Int(parts[1]) else {
                throw fail("scroll needs: scroll eN <dy>")
            }
            return .scroll(id: parts[0], dy: dy)
        case "look":
            guard rest.isEmpty else { throw fail("look takes no arguments") }
            return .look
        case "menu":
            let usage = "menu needs: menu \"File > New Window\""
            var body = rest
            if let quoted = try quotedPrefix(rest) {
                guard quoted.after.isEmpty else { throw fail(usage) }
                body = quoted.text
            }
            let path = body.split(separator: ">", omittingEmptySubsequences: false)
                .map { $0.trimmingCharacters(in: .whitespaces) }
            guard !path.isEmpty, !path.contains(where: \.isEmpty) else { throw fail(usage) }
            return .menu(path)
        case "wait":
            if rest.lowercased() == "until" || rest.lowercased().hasPrefix("until ") { return try waitUntil(rest) }
            if rest.lowercased() == "settle" { return .wait(.settle) }
            guard let ms = Int(rest), ms >= 0 else { throw fail("wait needs milliseconds or settle") }
            return .wait(.milliseconds(ms))
        default: // confirm
            guard let quoted = try quotedPrefix(rest) else { throw fail("confirm needs: confirm \"question\" ; command") }
            var inner = quoted.after
            if inner.hasPrefix(";") { inner = String(inner.dropFirst()).trimmingCharacters(in: .whitespaces) }
            guard !inner.isEmpty else { throw fail("confirm needs a command after the question") }
            return .confirm(question: quoted.text, then: try parseLine(inner))
        }
    }

    /// `open "<url or path>" [in "<app>"]`. nil when the line opens an app by name (the plain form).
    private static func openTarget(_ rest: String) throws -> Command? {
        var target = rest
        var after = ""
        if let quoted = try quotedPrefix(rest) {
            target = quoted.text
            after = quoted.after
        } else if let split = rest.range(of: " in ") {
            target = String(rest[..<split.lowerBound])
            after = "in " + rest[split.upperBound...].trimmingCharacters(in: .whitespaces)
        }
        guard OpenTarget.isTarget(target) else {
            if after.isEmpty { return nil }
            throw fail("open ... in <app> needs a URL or a path before `in`")
        }
        if after.isEmpty { return .openTarget(target, app: nil) }
        guard after == "in" || after.hasPrefix("in ") else { throw fail("open takes a URL or path, then optionally: in <app>") }
        let app = unquote(String(after.dropFirst(2)).trimmingCharacters(in: .whitespaces))
        guard !app.isEmpty else { throw fail("open ... in <app> needs an app name after `in`") }
        return .openTarget(target, app: app)
    }

    /// `wait until "<text>" [gone] [<= N s]`.
    private static func waitUntil(_ rest: String) throws -> Command {
        let usage = "wait until needs: wait until \"text\" [gone] [<= N s]"
        guard let quoted = try quotedPrefix(String(rest.dropFirst(5)).trimmingCharacters(in: .whitespaces)),
              !MenuPath.fold(quoted.text).isEmpty else { throw fail(usage) }
        var gone = false
        var seconds = WaitSpec.untilDefaultSeconds
        var tokens = quoted.after.lowercased().replacingOccurrences(of: "<=", with: " <= ")
            .split(separator: " ").map(String.init)[...]
        while let token = tokens.popFirst() {
            switch token {
            case "gone": gone = true
            case "<=":
                // `45 s`, `45s`: the number, then an optional separate `s`.
                guard var number = tokens.popFirst() else { throw fail(usage) }
                if number.hasSuffix("s") { number.removeLast() } else if tokens.first == "s" { tokens.removeFirst() } else {
                    throw fail(usage)
                }
                guard let value = Int(number), value >= 1 else { throw fail(usage) }
                seconds = min(value, WaitSpec.untilMaxSeconds)
            default: throw fail(usage)
            }
        }
        return .wait(.until(text: quoted.text, gone: gone, seconds: seconds))
    }

    /// `- x`, `* x`, `1. x`, `2) x` -> `x`.
    private static func stripListMarker(_ line: String) -> String {
        var text = Substring(line)
        if let first = text.first, first == "-" || first == "*" || first == "•", text.dropFirst().first == " " {
            text = text.dropFirst().drop(while: { $0 == " " })
        } else {
            let digits = text.prefix(while: { $0.isASCII && $0.isNumber })
            let after = text.dropFirst(digits.count)
            if !digits.isEmpty, let mark = after.first, mark == "." || mark == ")", after.dropFirst().first == " " {
                text = after.dropFirst().drop(while: { $0 == " " })
            }
        }
        return String(text)
    }

    private static func isElementID(_ text: String) -> Bool {
        text.count >= 2 && text.first == "e" && text.dropFirst().allSatisfy { $0.isASCII && $0.isNumber }
    }

    private static func oneLine(_ text: String) -> String {
        text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    /// `: body` -> `body`; a missing colon is an error.
    private static func colonBody(_ rest: String, verb: String) throws -> String {
        guard rest.hasPrefix(":") else { throw fail("\(verb) needs: \(verb) : <text>") }
        return String(rest.dropFirst()).trimmingCharacters(in: .whitespaces)
    }

    private static let quotePairs: [Character: Character] = ["\"": "\"", "\u{201C}": "\u{201D}", "\u{00AB}": "\u{00BB}", "'": "'"]

    private static func unquote(_ text: String) -> String {
        guard let open = text.first, let close = quotePairs[open], text.count >= 2, text.last == close else { return text }
        return String(text.dropFirst().dropLast())
    }

    /// A quoted string at the start of `text` (`\"` escapes a quote) and what follows it.
    /// nil when `text` does not start with a quote.
    private static func quotedPrefix(_ text: String) throws -> (text: String, after: String)? {
        guard let open = text.first, open != "'", let close = quotePairs[open] else { return nil }
        var body = ""
        var index = text.index(after: text.startIndex)
        while index < text.endIndex {
            let character = text[index]
            if character == "\\", text.index(after: index) < text.endIndex, text[text.index(after: index)] == close {
                body.append(close)
                index = text.index(index, offsetBy: 2)
                continue
            }
            if character == close {
                let after = String(text[text.index(after: index)...]).trimmingCharacters(in: .whitespaces)
                return (body, after)
            }
            body.append(character)
            index = text.index(after: index)
        }
        throw fail("unclosed quote")
    }
}
