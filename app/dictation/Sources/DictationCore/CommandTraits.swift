/// How the executor, the confirm policy and the session treat a verb. The one place that decides it: the `switch` has no
/// `default`, so a new verb does not compile until it is placed here.
public struct CommandTraits: Equatable {
    /// Posts input or presses, opens or scrolls: the desktop is different afterwards.
    public let acts: Bool
    /// Judged against the focused window and element (a withheld app, a secure field) before it runs.
    public let readsFocus: Bool
    /// Runs through `ConfirmPolicy.reason`; a model `confirm` around it is folded into that one gate.
    public let gated: Bool
    /// Posts keys, so the app the run started in must be frontmost first.
    public let needsRunFocus: Bool
}

extension Command {
    public var traits: CommandTraits {
        switch self {
        case .open, .openTarget:
            return CommandTraits(acts: true, readsFocus: false, gated: true, needsRunFocus: false)
        case .menu, .hotkey, .text, .key:
            return CommandTraits(acts: true, readsFocus: true, gated: true, needsRunFocus: true)
        case .press, .set:
            return CommandTraits(acts: true, readsFocus: true, gated: true, needsRunFocus: false)
        case .focus, .scroll:
            return CommandTraits(acts: true, readsFocus: true, gated: false, needsRunFocus: false)
        case .look, .wait, .say, .ask, .done:
            return CommandTraits(acts: false, readsFocus: false, gated: false, needsRunFocus: false)
        case .confirm(_, let inner):
            // The inner verb is judged when it runs; the wrapper only inherits whether it acts.
            return CommandTraits(acts: inner.traits.acts, readsFocus: false, gated: false, needsRunFocus: false)
        }
    }
}
