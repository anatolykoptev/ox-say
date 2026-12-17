import CoreGraphics
import Foundation

/// The command-mode key: ⌃⇧Space. Carbon registers it (`HotKey`); the stop layer exempts the same chord from
/// "the person took control", since pressing it during a run only opens the correction field. The two APIs spell
/// the modifiers differently, so both forms live here, side by side.
public enum CommandShortcut {
    public static let keyCode: UInt32 = 49 // kVK_Space
    /// Carbon's `controlKey | shiftKey`.
    public static let carbonModifiers: UInt32 = 0x1000 | 0x0200
    /// CGEventFlags raw: `maskControl | maskShift`.
    public static let chord = CommandChord(keyCode: Int64(keyCode),
                                           modifiers: CGEventFlags.maskControl.rawValue | CGEventFlags.maskShift.rawValue)
    /// The key caps the Settings section shows.
    public static let title = "⌃⇧Space"
}

/// Which of the session's two shell hooks a Settings field edits (`CommandModeSettings` keeps them).
public enum CommandHook: Equatable {
    /// Runs when a command session starts.
    case start
    /// Runs 10 minutes after the last turn of a session.
    case end
}

public enum CommandSettings {
    /// The app's last copy of the daemon's `command_mode_enabled`, so the key works at launch before the daemon answers.
    public static let enabledCopyKey = "commandModeEnabledCopy"

    public static func enabledCopy(_ d: UserDefaults) -> Bool { d.bool(forKey: enabledCopyKey) }

    public static func setEnabledCopy(_ on: Bool, _ d: UserDefaults) { d.set(on, forKey: enabledCopyKey) }

    /// Saves the daemon's flag. nil when saved; else the sentence for the user (nothing changed).
    public static func setEnabled(_ on: Bool, client: StudioClient, ownerToken: () -> String?,
                                  text: (L10nKey) -> String = { $0.text }) async -> String? {
        do {
            try await client.setCommandMode(on: on, ownerToken: ownerToken())
        } catch {
            return MeetingErrorText.sentence(error, action: .settings, text: text)
        }
        return nil
    }
}

/// What the Command mode section of Settings shows. The switch is the daemon's: until it has answered, it is unverified
/// and stays disabled.
public struct CommandSettingsValues: Equatable {
    public var enabled: Bool
    public var verified: Bool
    public var startHook: String
    public var endHook: String
    public var speakAnswers: Bool

    public init(enabled: Bool = false, verified: Bool = false, startHook: String = "", endHook: String = "",
                speakAnswers: Bool = true) {
        self.enabled = enabled
        self.verified = verified
        self.startHook = startHook
        self.endHook = endHook
        self.speakAnswers = speakAnswers
    }

    public static func load(defaults d: UserDefaults, daemon: MeetingDaemonSettings?) -> CommandSettingsValues {
        CommandSettingsValues(enabled: daemon?.commandModeEnabled ?? false, verified: daemon?.commandModeEnabled != nil,
                              startHook: CommandModeSettings.startHook(d), endHook: CommandModeSettings.endHook(d),
                              speakAnswers: CommandModeSettings.speakAnswers(d))
    }
}
