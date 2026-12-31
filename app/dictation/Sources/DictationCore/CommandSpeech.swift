import Foundation

/// Speaks one line of a command run aloud. The app's implementation is `CommandSpeaker` (the speak feature's client and
/// player); a test supplies a fake. `speak` replaces whatever the speaker is saying and returns at once (synthesis and
/// playback run behind it); `stop` silences it and drops a request still in flight.
@MainActor
public protocol CommandSpeaking: AnyObject {
    func speak(_ text: String)
    func stop()
}

/// Decides which session states are spoken, and when speech must end. The run never waits on it: every call returns
/// before any audio exists.
///
/// Spoken: a `say` line, an `ask` question and a `confirm` question (`.said`, `.asking`, `.confirming`). Not spoken: the
/// run's own actions (`.running`, so a key press or a click is silent) and `.done`, whose text is the pill's summary.
/// Silenced: `.paused` (the person took the mouse or keyboard) and every end of a run except `.done`, which lets the
/// last `say` finish. A line that is not spoken (setting off, secure context) still ends the older one, so a skipped
/// line never leaves a stale answer playing.
@MainActor
public final class CommandSpeechRouter {
    private let speaker: CommandSpeaking
    private let enabled: () -> Bool
    private let secure: () -> Bool

    /// - Parameters:
    ///   - enabled: the "Speak command answers" setting, read per line (no observer).
    ///   - secure: the frontmost context is one whose text must not be read aloud (`CommandSpeechGate`), read per line.
    public init(speaker: CommandSpeaking, enabled: @escaping () -> Bool, secure: @escaping () -> Bool) {
        self.speaker = speaker
        self.enabled = enabled
        self.secure = secure
    }

    public func route(_ state: SessionState) {
        switch state {
        case .said(let text), .asking(let text), .confirming(let text):
            guard let line = Self.line(text) else { return }
            guard enabled(), !secure() else { speaker.stop(); return }
            speaker.speak(line)
        case .paused, .stopped, .failed, .modelUnavailable, .disabled, .limit:
            speaker.stop()
        case .idle, .observing, .thinking, .running, .busy, .done:
            break
        }
    }

    /// The person acted (the command key, a typed line, an answer, a stop, a new run, a dictation): speech ends now.
    public func interrupt() { speaker.stop() }

    /// What the speak feature accepts as text: trimmed, never empty.
    static func line(_ text: String) -> String? {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }
}

/// When a line must stay silent because of where the person is working.
public enum CommandSpeechGate {
    /// Whether the speaker may start or sound a clip now: not while a meeting is recorded (the recorder captures the
    /// output, so the answer would end up in the recording: the same gate voice samples use) and not while an update
    /// installs (the daemon restarts).
    public static func mayPlay(recordingRunning: Bool, updating: Bool) -> Bool {
        VoicePreviewGate.allows(recordingRunning: recordingRunning) && !updating
    }

    /// The model's line is not read aloud when the front context is one the observation withholds (`ConfirmPolicy`: a
    /// secrets app, the system's permission UI, a private-browsing window), when macOS secure event input is on (a
    /// password field has the keyboard), or when the focused element is a secure text field. Read when the line
    /// arrives, not when the model saw the screen: the model's line carries no marking of its own.
    public static func isSecure(bundleID: String?, windowTitle: String?, secureInput: Bool, focusRole: String?) -> Bool {
        secureInput || focusRole == "AXSecureTextField" || ConfirmPolicy.isWithheld(bundleID: bundleID, windowTitle: windowTitle)
    }
}
