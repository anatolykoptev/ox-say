import Foundation
import CoreGraphics

public enum AgentChatKind: Equatable {
    case claudeCode
    case generic
}

/// How one agent's chat input looks in the accessibility tree. Another agent's input is
/// added as a row of `AgentChatPattern.standard`, not as code.
public struct AgentChatPattern: Equatable {
    public var role: String
    /// The input's title or description, compared whole and case-insensitively.
    public var label: String
    public var kind: AgentChatKind

    public init(role: String, label: String, kind: AgentChatKind) {
        self.role = role
        self.label = label
        self.kind = kind
    }

    public static let standard: [AgentChatPattern] = [
        AgentChatPattern(role: "AXTextArea", label: "Message input", kind: .claudeCode),
    ]
}

/// One chat input found in a window.
public struct AgentChat<Element: Equatable>: Equatable {
    public var element: Element
    /// `e<N>` in the observation text; nil when the observation does not hold the input
    /// (hidden or cut), so the executor could not address it.
    public var inputID: String?
    /// The nearest enclosing panel's title; empty when none has one.
    public var title: String
    public var isFocused: Bool
    public var isVisible: Bool
    public var kind: AgentChatKind

    public init(element: Element, inputID: String?, title: String, isFocused: Bool, isVisible: Bool,
                kind: AgentChatKind) {
        self.element = element
        self.inputID = inputID
        self.title = title
        self.isFocused = isFocused
        self.isVisible = isVisible
        self.kind = kind
    }
}

public enum AgentChatMatch<Element: Equatable>: Equatable {
    case found(AgentChat<Element>)
    /// The titles of every chat the name fits.
    case ambiguous([String])
    case missing
}

/// Finds the agent chats in one window and builds the commands that hand a task to one.
/// Reads the same `AXNodeRead` tree as the observation, in one pass, keeping only the chats.
public enum AgentChatLocator {
    /// Ancestors whose title names the chat they hold (a webview, a tab panel, a group).
    static let panelRoles: Set<String> = ["AXWebArea", "AXTabPanel", "AXGroup", "AXSplitGroup"]

    /// Walks the window under `root` and returns its chat inputs in document order.
    /// Hidden ones are kept (`isVisible` false): they exist, but cannot be driven now.
    public static func locate<Source: AXNodeSource>(
        source: Source, root: Source.Element, focusedElement: Source.Element?,
        patterns: [AgentChatPattern] = AgentChatPattern.standard,
        limits: CommandObservationLimits = .standard,
        idOf: (Source.Element) -> String?, now: () -> TimeInterval
    ) -> [AgentChat<Source.Element>] {
        var chats: [AgentChat<Source.Element>] = []
        var windowFrame: CGRect?
        var seen = 0
        let started = now()
        var stack: [(element: Source.Element, title: String, isRoot: Bool)] = [(root, "", true)]
        while let item = stack.popLast() {
            if seen >= limits.nodes || now() - started >= limits.seconds { break }
            seen += 1
            guard let node = source.read(item.element) else { continue }
            if item.isRoot { windowFrame = node.frame }
            var title = item.title
            if !item.isRoot, let role = node.role {
                if panelRoles.contains(role), let own = shownLabel(node.title, node.description) { title = own }
                if let kind = chatKind(role: role, title: node.title, description: node.description, patterns: patterns) {
                    chats.append(AgentChat(
                        element: item.element, inputID: idOf(item.element), title: item.title,
                        isFocused: item.element == focusedElement,
                        isVisible: visible(node.frame, in: windowFrame), kind: kind))
                }
            }
            for child in node.children.reversed() {
                stack.append((child, title, false))
            }
        }
        return chats
    }

    /// Title, else description (never the value: in a text area that is what was typed).
    private static func shownLabel(_ title: String?, _ description: String?) -> String? {
        [title, description].lazy.compactMap { $0.map(collapse) }.first { !$0.isEmpty }
    }

    private static func chatKind(role: String, title: String?, description: String?, patterns: [AgentChatPattern]) -> AgentChatKind? {
        guard patterns.contains(where: { $0.role == role }), let label = shownLabel(title, description) else { return nil }
        let folded = fold(label)
        return patterns.first { $0.role == role && fold($0.label) == folded }?.kind
    }

    private static func visible(_ frame: CGRect?, in window: CGRect?) -> Bool {
        guard let frame, frame.width > 0, frame.height > 0 else { return false }
        guard let window, window.width > 0, window.height > 0 else { return true }
        let overlap = window.intersection(frame)
        return !overlap.isNull && overlap.width > 0 && overlap.height > 0
    }

    /// The chat whose title contains the spoken name.
    public static func match<Element: Equatable>(name: String, in chats: [AgentChat<Element>]) -> AgentChatMatch<Element> {
        let wanted = key(name)
        let hits = chats.filter { key($0.title).contains(wanted) }
        switch hits.count {
        case 0: return .missing
        case 1: return .found(hits[0])
        default: return .ambiguous(hits.map(\.title))
        }
    }

    /// The commands that put `task` into the chat and send it. The send is always behind a
    /// confirm; nil when the input cannot be addressed or the task is empty.
    public static func handoffPlan<Element: Equatable>(chat: AgentChat<Element>, task: String) -> [String]? {
        let line = collapse(task)
        guard let id = chat.inputID, chat.isVisible, !line.isEmpty else { return nil }
        let title = collapse(chat.title).replacingOccurrences(of: "\"", with: "'")
        let shown = title.isEmpty ? "без названия" : title
        return [
            "focus \(id)",
            "text : \(line)",
            "confirm \"Отправить задачу агенту «\(shown)»?\" ; key enter",
        ]
    }

    private static func collapse(_ s: String) -> String { CommandObservation<Int>.collapse(s) }

    /// Case and ё folded away.
    private static func fold(_ s: String) -> String {
        collapse(s).lowercased().replacingOccurrences(of: "ё", with: "е")
    }

    /// Fold plus separators dropped, so "ox say", "ox-say" and "OxSay" agree.
    private static func key(_ s: String) -> String {
        String(fold(s).unicodeScalars.filter { CharacterSet.alphanumerics.contains($0) }.map(Character.init))
    }
}
