/// Where the symbolic-hotkey dictionary comes from: the `AppleSymbolicHotKeys` value of
/// `com.apple.symbolichotkeys`. A seam, so tests feed a decoded plist.
public protocol SymbolicHotKeySource {
    func symbolicHotKeys() -> [String: Any]?
}

public struct HotkeyError: Error, Equatable {
    public let message: String
}

/// Names a command can use (`hotkey spotlight_window`) mapped to the combo this Mac has
/// for it. The user's own plist wins; an id the plist lacks falls back to the macOS default.
/// Never assume ⌘Space: on a Mac where Spotlight was moved, ⌘Space may be something else.
public struct HotkeyTable {
    static let ids: [String: Int] = [
        "spotlight_window": 64, "finder_search_window": 65, "mission_control": 32, "app_windows": 33,
        "show_desktop": 36, "input_source_prev": 60, "input_source_next": 61, "space_left": 79,
        "space_right": 81, "screenshot_toolbar": 184, "show_notification_center": 162,
    ]

    /// macOS defaults, used only when the plist has no entry for the id.
    static let defaults: [Int: KeyCombo] = [
        64: KeyCombo(modifiers: .command, keyCode: 49),
        65: KeyCombo(modifiers: [.command, .option], keyCode: 49),
        32: KeyCombo(modifiers: [.control, .fn], keyCode: 126),
        33: KeyCombo(modifiers: [.control, .fn], keyCode: 125),
        36: KeyCombo(modifiers: .fn, keyCode: 103),
        60: KeyCombo(modifiers: .control, keyCode: 49),
        61: KeyCombo(modifiers: [.control, .option], keyCode: 49),
        79: KeyCombo(modifiers: [.control, .fn], keyCode: 123),
        81: KeyCombo(modifiers: [.control, .fn], keyCode: 124),
        184: KeyCombo(modifiers: [.shift, .command], keyCode: 23),
        162: KeyCombo(modifiers: .fn, keyCode: 45),
    ]

    private let source: SymbolicHotKeySource

    public init(source: SymbolicHotKeySource) { self.source = source }

    public func resolve(_ name: String) -> Result<KeyCombo, HotkeyError> {
        guard let id = Self.ids[name] else {
            return .failure(HotkeyError(message: "unknown hotkey \(name); known: \(Self.ids.keys.sorted().joined(separator: ", "))"))
        }
        let entry = source.symbolicHotKeys()?[String(id)] as? [String: Any]
        if let entry, let combo = Self.decode(entry) {
            return combo.map { .success($0) } ?? .failure(HotkeyError(message: "hotkey \(name) is off on this Mac"))
        }
        return .success(Self.defaults[id]!)
    }

    /// nil: the entry is unusable (fall back to the default). `.some(nil)`: the hotkey is off.
    private static func decode(_ entry: [String: Any]) -> KeyCombo?? {
        // A missing `enabled` is read as on.
        if (entry["enabled"] as? Bool) == false { return .some(nil) }
        guard let value = entry["value"] as? [String: Any],
              let parameters = value["parameters"] as? [Any], parameters.count >= 3,
              let keyCode = parameters[1] as? Int, let mask = parameters[2] as? Int else { return nil }
        // 65535 is the plist's "no key assigned".
        if keyCode == 65535 { return .some(nil) }
        var modifiers: KeyCombo.Modifiers = []
        if mask & (1 << 17) != 0 { modifiers.insert(.shift) }
        if mask & (1 << 18) != 0 { modifiers.insert(.control) }
        if mask & (1 << 19) != 0 { modifiers.insert(.option) }
        if mask & (1 << 20) != 0 { modifiers.insert(.command) }
        if mask & (1 << 23) != 0 { modifiers.insert(.fn) }
        return .some(KeyCombo(modifiers: modifiers, keyCode: UInt16(keyCode)))
    }
}
