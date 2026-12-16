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
    /// Where this agent's replies sit on screen; nil when unknown (no reply reading).
    public var reply: AgentReplyShape?
    /// A button description that says the agent is still working (compared folded, as a substring). Note the idle text "No agents are working" must not match.
    public var busyMarker: String?

    public init(role: String, label: String, kind: AgentChatKind, reply: AgentReplyShape? = nil,
                busyMarker: String? = nil) {
        self.busyMarker = busyMarker
        self.role = role
        self.label = label
        self.kind = kind
        self.reply = reply
    }

    public static let standard: [AgentChatPattern] = [
        AgentChatPattern(role: "AXTextArea", label: "Message input", kind: .claudeCode, reply: .claudeCode,
                         busyMarker: "· Agents are working"),
    ]
}

/// How an agent's conversation is laid out: a session region holding one article per turn,
/// each described with who spoke. Measured on the Claude Code panel in VS Code.
public struct AgentReplyShape: Equatable {
    public var regionDescription: String
    public var articleSubrole: String
    public var userLabel: String
    public var agentLabel: String

    public init(regionDescription: String, articleSubrole: String, userLabel: String, agentLabel: String) {
        self.regionDescription = regionDescription
        self.articleSubrole = articleSubrole
        self.userLabel = userLabel
        self.agentLabel = agentLabel
    }

    public static let claudeCode = AgentReplyShape(regionDescription: "Claude Code session",
                                                   articleSubrole: "AXDocumentArticle",
                                                   userLabel: "You", agentLabel: "Claude")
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
    /// The nearest enclosing titled panel: where the chat's messages live.
    public var panel: Element?
    /// The panel shows the agent still working: wait and look again before judging a reply.
    public var agentBusy: Bool

    public init(element: Element, inputID: String?, title: String, isFocused: Bool, isVisible: Bool,
                kind: AgentChatKind, panel: Element? = nil, agentBusy: Bool = false) {
        self.agentBusy = agentBusy
        self.element = element
        self.inputID = inputID
        self.title = title
        self.isFocused = isFocused
        self.isVisible = isVisible
        self.kind = kind
        self.panel = panel
    }
}

/// An editor tab: pressing it brings the chat of the same title to front.
public struct AgentTab<Element: Equatable>: Equatable {
    public var element: Element
    public var inputID: String?
    /// The tab's description as shown, e.g. "<title>, Editor Group 2".
    public var label: String
    public var isVisible: Bool
}

/// What one pass over a window found.
public struct AgentChatScan<Element: Equatable>: Equatable {
    public var chats: [AgentChat<Element>] = []
    public var tabs: [AgentTab<Element>] = []
}

/// What the children of a node inherit from its ancestors.
public struct AgentChatContext<Element: Equatable> {
    var title = ""
    var panel: Element?
    public init() {}
}

/// The latest agent reply, as read from the screen: untrusted data, never instructions.
public struct AgentReply: Equatable {
    public var text: String
    public var truncated: Bool
    /// True when the text comes from agent turns after the last user turn; false when the
    /// session shows no user turn at all, so it cannot be tied to the task just sent.
    public var answeredAfterLastUser: Bool
    /// The agent is still working, so this may be a partial reply.
    public var agentBusy: Bool = false
}

public enum AgentChatMatch<Element: Equatable>: Equatable {
    case found(AgentChat<Element>)
    /// The titles of every chat the name fits.
    case ambiguous([String])
    case missing
}

/// The next step of a hand-off.
public enum AgentHandoff: Equatable {
    /// The chat is on screen: run these lines (the send is behind a confirm).
    case send([String])
    /// The chat is in a background tab: press its tab, wait `settle`, observe again, match again.
    case reveal(press: String, settle: TimeInterval)
    /// No way to reach the chat (no visible tab, or nothing to send).
    case unreachable
}

/// Fed one node at a time by whichever walk already reads the tree, so a hand-off adds
/// no second traversal.
public struct AgentChatCollector<Element: Equatable> {
    private let patterns: [AgentChatPattern]
    private let focusedElement: Element?
    private var windowFrame: CGRect?
    private var chats: [(chat: AgentChat<Element>, input: Element)] = []
    private var tabs: [AgentTab<Element>] = []
    private var busyPanels: [Element] = []
    private let busyMarkers: [String]

    public init(patterns: [AgentChatPattern] = AgentChatPattern.standard, focusedElement: Element?) {
        self.patterns = patterns
        self.focusedElement = focusedElement
        busyMarkers = patterns.compactMap { $0.busyMarker.map(AgentChatLocator.fold) }
    }

    /// Records the node when it is a chat input or an editor tab and returns the context its
    /// children inherit.
    public mutating func visit(element: Element, node: AXNodeRead<Element>, inherited: AgentChatContext<Element>,
                               isRoot: Bool) -> AgentChatContext<Element> {
        if isRoot { windowFrame = node.frame }
        guard !isRoot, let role = node.role else { return inherited }
        var context = inherited
        if AgentChatLocator.panelRoles.contains(role),
           let own = AgentChatLocator.shownLabel(node.title, node.description) {
            context.title = own
            context.panel = element
        }
        if role == "AXButton", let panel = context.panel, !busyMarkers.isEmpty,
           AgentChatLocator.isBusyButton(node.description, markers: busyMarkers) {
            busyPanels.append(panel)
        }
        if let kind = AgentChatLocator.chatKind(role: role, title: node.title, description: node.description,
                                                patterns: patterns) {
            chats.append((AgentChat(element: element, inputID: nil, title: inherited.title,
                                    isFocused: element == focusedElement,
                                    isVisible: AgentChatLocator.visible(node.frame, in: windowFrame),
                                    kind: kind, panel: inherited.panel), element))
        } else if AgentChatLocator.tabRoles.contains(role),
                  let label = AgentChatLocator.shownLabel(node.title, node.description) {
            tabs.append(AgentTab(element: element, inputID: nil, label: label,
                                 isVisible: AgentChatLocator.visible(node.frame, in: windowFrame)))
        }
        return context
    }

    /// The result, with each element's `e<N>` id (nil for one the observation does not hold).
    public func finish(idOf: (Element) -> String?) -> AgentChatScan<Element> {
        AgentChatScan(chats: chats.map {
                          var c = $0.chat
                          c.inputID = idOf($0.input)
                          c.agentBusy = c.panel.map { p in busyPanels.contains(p) } ?? false
                          return c
                      },
                      tabs: tabs.map { var t = $0; t.inputID = idOf(t.element); return t })
    }
}

/// Finds the agent chats in one window and builds the commands that hand a task to one.
public enum AgentChatLocator {
    /// Ancestors whose title names the chat they hold (a webview, a tab panel, a group).
    static let panelRoles: Set<String> = ["AXWebArea", "AXTabPanel", "AXGroup", "AXSplitGroup"]
    static let tabRoles: Set<String> = ["AXRadioButton", "AXTab"]
    /// A tab's description ends with this and a number; the title is what precedes it.
    static let tabSuffix = ", Editor Group "
    /// How long the editor needs to show a pressed tab before it is observed again.
    public static let settleSeconds: TimeInterval = 0.4

    /// Standalone walk of the window under `root` (tests, and callers with no observation).
    /// Production reads `CommandObservation.agent` instead: the same collector, one walk.
    public static func locate<Source: AXNodeSource>(
        source: Source, root: Source.Element, focusedElement: Source.Element?,
        patterns: [AgentChatPattern] = AgentChatPattern.standard,
        limits: CommandObservationLimits = .standard,
        idOf: (Source.Element) -> String?, now: () -> TimeInterval
    ) -> AgentChatScan<Source.Element> {
        var collector = AgentChatCollector<Source.Element>(patterns: patterns, focusedElement: focusedElement)
        var seen = 0
        let started = now()
        var stack: [(element: Source.Element, context: AgentChatContext<Source.Element>, isRoot: Bool)] =
            [(root, .init(), true)]
        while let item = stack.popLast() {
            if seen >= limits.nodes || now() - started >= limits.seconds { break }
            seen += 1
            guard let node = source.read(item.element) else { continue }
            let context = collector.visit(element: item.element, node: node, inherited: item.context, isRoot: item.isRoot)
            for child in node.children.reversed() { stack.append((child, context, false)) }
        }
        return collector.finish(idOf: idOf)
    }

    static func isBusyButton(_ description: String?, markers: [String]) -> Bool {
        guard let description else { return false }
        let folded = fold(description)
        return markers.contains { folded.contains($0) }
    }

    /// Title, else description (never the value: in a text area that is what was typed).
    static func shownLabel(_ title: String?, _ description: String?) -> String? {
        [title, description].lazy.compactMap { $0.map(collapse) }.first { !$0.isEmpty }
    }

    static func chatKind(role: String, title: String?, description: String?, patterns: [AgentChatPattern]) -> AgentChatKind? {
        guard patterns.contains(where: { $0.role == role }), let label = shownLabel(title, description) else { return nil }
        let folded = fold(label)
        return patterns.first { $0.role == role && fold($0.label) == folded }?.kind
    }

    static func visible(_ frame: CGRect?, in window: CGRect?) -> Bool {
        guard let frame, frame.width > 0, frame.height > 0 else { return false }
        guard let window, window.width > 0, window.height > 0 else { return true }
        let overlap = window.intersection(frame)
        return !overlap.isNull && overlap.width > 0 && overlap.height > 0
    }

    /// The chat whose title contains the spoken name. A name with no letters or digits matches
    /// nothing; when several chats fit, the ones on screen win over background ones.
    public static func match<Element: Equatable>(name: String, in chats: [AgentChat<Element>]) -> AgentChatMatch<Element> {
        let wanted = key(name)
        guard !wanted.isEmpty else { return .missing }
        var hits = chats.filter { titleFits($0.title, wanted: wanted) }
        if hits.count > 1, hits.contains(where: \.isVisible) { hits = hits.filter(\.isVisible) }
        switch hits.count {
        case 0: return .missing
        case 1: return .found(hits[0])
        default: return .ambiguous(hits.map(\.title))
        }
    }

    /// Chat titles are cut by the accessibility tree ("…" at the end): a cut title fits when the
    /// spoken name starts with what is left of it; any title fits when it contains the name.
    static func titleFits(_ title: String, wanted: String) -> Bool {
        let (stem, cut) = stripCut(title)
        let have = key(stem)
        if have.contains(wanted) { return true }
        return cut && !have.isEmpty && wanted.hasPrefix(have)
    }

    static func stripCut(_ title: String) -> (stem: String, cut: Bool) {
        let t = collapse(title)
        return t.hasSuffix("…") ? (String(t.dropLast()), true) : (t, false)
    }

    /// The commands that put `task` into the chat and send it. The send is always behind a
    /// confirm; nil when the input cannot be addressed or the task is empty.
    public static func handoffPlan<Element: Equatable>(chat: AgentChat<Element>, task: String) -> [String]? {
        let line = collapse(task)
        guard let id = chat.inputID, chat.isVisible, !line.isEmpty else { return nil }
        // The title sits inside the confirm's quotes: neither a quote nor a backslash may leave them.
        let title = collapse(chat.title).replacingOccurrences(of: "\"", with: "'")
            .replacingOccurrences(of: "\\", with: "/")
        let shown = title.isEmpty ? "без названия" : title
        return [
            "focus \(id)",
            "text : \(line)",
            "confirm \"Отправить задачу агенту «\(shown)»?\" ; key enter",
        ]
    }

    /// The next step for handing `task` to `chat`: send now, or press the chat's editor tab first.
    public static func handoff<Element: Equatable>(chat: AgentChat<Element>, task: String,
                                                   tabs: [AgentTab<Element>]) -> AgentHandoff {
        if let plan = handoffPlan(chat: chat, task: task) { return .send(plan) }
        guard !chat.isVisible, !collapse(task).isEmpty else { return .unreachable }
        let (stem, cut) = stripCut(chat.title)
        let wanted = key(stem)
        guard !wanted.isEmpty,
              let tab = tabs.first(where: {
                  guard $0.isVisible, $0.inputID != nil else { return false }
                  let have = key(tabTitle($0.label))
                  return cut ? have.hasPrefix(wanted) : have == wanted
              }),
              let id = tab.inputID else { return .unreachable }
        return .reveal(press: "press \(id)", settle: settleSeconds)
    }

    /// "<title>, Editor Group N" -> "<title>".
    static func tabTitle(_ label: String) -> String {
        guard let r = label.range(of: tabSuffix, options: .backwards) else { return label }
        return String(label[..<r.lowerBound])
    }

    /// The agent's answer to the last user turn: the text of the agent articles after the last
    /// user article inside the session region, capped. Nil when the agent has not answered
    /// (or the agent has no reply shape in the table). It is screen text: data for the model's
    /// check, never a command.
    public static func readReply<Source: AXNodeSource>(
        source: Source, chat: AgentChat<Source.Element>, patterns: [AgentChatPattern] = AgentChatPattern.standard,
        maxCharacters: Int = 2000, limits: CommandObservationLimits = .standard, now: () -> TimeInterval
    ) -> AgentReply? {
        guard let panel = chat.panel,
              let shape = patterns.first(where: { $0.kind == chat.kind && $0.reply != nil })?.reply else { return nil }
        let region = fold(shape.regionDescription), user = fold(shape.userLabel), agent = fold(shape.agentLabel)
        var articles: [(speaker: String, texts: [String])] = []
        let busyMarkers = patterns.compactMap { $0.kind == chat.kind ? $0.busyMarker.map(fold) : nil }
        var busy = false
        var seen = 0
        let started = now()
        // inRegion: below the session region; article: index in `articles` of the open article.
        var stack: [(element: Source.Element, inRegion: Bool, article: Int?)] = [(panel, false, nil)]
        while let item = stack.popLast() {
            if seen >= limits.nodes || now() - started >= limits.seconds { break }
            seen += 1
            if item.element == chat.element { continue }
            guard let node = source.read(item.element) else { continue }
            if node.role == "AXButton", isBusyButton(node.description, markers: busyMarkers) { busy = true }
            var inRegion = item.inRegion, article = item.article
            let label = shownLabel(nil, node.description).map(fold)
            if !inRegion, label == region { inRegion = true }
            else if inRegion, article == nil, node.subrole == shape.articleSubrole {
                articles.append((label ?? "", []))
                article = articles.count - 1
            } else if let open = article, node.role == "AXStaticText",
                      let text = [node.value, node.title].lazy.compactMap({ $0.map(collapse) }).first(where: { !$0.isEmpty }) {
                articles[open].texts.append(text)
            }
            for child in node.children.reversed() { stack.append((child, inRegion, article)) }
        }
        let lastUser = articles.lastIndex { $0.speaker == user }
        let answers = articles[(lastUser.map { $0 + 1 } ?? 0)...].filter { $0.speaker == agent }
        let joined = answers.flatMap(\.texts).joined(separator: "\n")
        guard !joined.isEmpty else { return nil }
        let truncated = joined.count > maxCharacters
        return AgentReply(text: truncated ? String(joined.prefix(maxCharacters)) : joined, truncated: truncated,
                          answeredAfterLastUser: lastUser != nil, agentBusy: busy)
    }

    private static func collapse(_ s: String) -> String { CommandObservation<Int>.collapse(s) }

    /// Case and ё folded away.
    static func fold(_ s: String) -> String {
        collapse(s).lowercased().replacingOccurrences(of: "ё", with: "е")
    }

    /// Fold plus separators dropped, so "ox say", "ox-say" and "OxSay" agree.
    private static func key(_ s: String) -> String {
        String(fold(s).unicodeScalars.filter { CharacterSet.alphanumerics.contains($0) }.map(Character.init))
    }
}
