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
/// no second traversal. Most nodes leave on a role check without a string touched.
public struct AgentChatCollector<Element: Equatable> {
    private let patterns: [AgentChatPattern]
    private let focusedElement: Element?
    private var windowFrame: CGRect?
    private var chats: [(chat: AgentChat<Element>, input: Element, sequence: Int)] = []
    private var tabs: [(tab: AgentTab<Element>, sequence: Int)] = []
    private var busyPanels: [Element] = []
    private let busyMarkers: [String]
    /// Roles worth a look: panels, tabs, buttons (the busy marker) and the table's input roles.
    private let interesting: Set<String>

    public init(patterns: [AgentChatPattern] = AgentChatPattern.standard, focusedElement: Element?) {
        self.patterns = patterns
        self.focusedElement = focusedElement
        busyMarkers = patterns.compactMap { $0.busyMarker.map(AgentChatLocator.collapse) }
        interesting = AgentChatLocator.panelRoles.union(AgentChatLocator.tabRoles)
            .union(["AXButton"]).union(patterns.map(\.role))
    }

    /// Records the node when it is a chat input or an editor tab and returns the context its
    /// children inherit. `sequence` is any key unique to the node within the walk; `finish`
    /// resolves ids by it.
    public mutating func visit(element: Element, node: AXNodeRead<Element>, inherited: AgentChatContext<Element>,
                               isRoot: Bool, sequence: Int = 0) -> AgentChatContext<Element> {
        if isRoot { windowFrame = node.frame }
        guard !isRoot, let role = node.role, interesting.contains(role) else { return inherited }
        var context = inherited
        if AgentChatLocator.panelRoles.contains(role),
           let own = AgentChatLocator.shownLabel(node.title, node.description) {
            context.title = own
            context.panel = element
        }
        if role == "AXButton" {
            if let panel = context.panel, AgentChatLocator.isBusyButton(node.description, markers: busyMarkers) {
                busyPanels.append(panel)
            }
            return context
        }
        if let kind = AgentChatLocator.chatKind(role: role, title: node.title, description: node.description,
                                                patterns: patterns) {
            chats.append((AgentChat(element: element, inputID: nil, title: inherited.title,
                                    isFocused: element == focusedElement,
                                    isVisible: AgentChatLocator.visible(node.frame, in: windowFrame),
                                    kind: kind, panel: inherited.panel), element, sequence))
        } else if AgentChatLocator.tabRoles.contains(role),
                  let label = AgentChatLocator.shownLabel(node.title, node.description) {
            tabs.append((AgentTab(element: element, inputID: nil, label: label,
                                  isVisible: AgentChatLocator.visible(node.frame, in: windowFrame)), sequence))
        }
        return context
    }

    /// The result, with each element's `e<N>` id (nil for one the observation does not hold).
    public func finish(idOf: (_ element: Element, _ sequence: Int) -> String?) -> AgentChatScan<Element> {
        AgentChatScan(chats: chats.map {
                          var c = $0.chat
                          c.inputID = idOf($0.input, $0.sequence)
                          c.agentBusy = c.panel.map { p in busyPanels.contains(p) } ?? false
                          return c
                      },
                      tabs: tabs.map { var t = $0.tab; t.inputID = idOf(t.element, $0.sequence); return t })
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
            let context = collector.visit(element: item.element, node: node, inherited: item.context,
                                          isRoot: item.isRoot, sequence: seen)
            for child in node.children.reversed() { stack.append((child, context, false)) }
        }
        return collector.finish(idOf: { element, _ in idOf(element) })
    }

    /// Case-insensitive substring test on the raw description: no folded copy is made.
    static func isBusyButton(_ description: String?, markers: [String]) -> Bool {
        guard let description, !description.isEmpty else { return false }
        return markers.contains { description.range(of: $0, options: .caseInsensitive) != nil }
    }

    /// Title, else description (never the value: in a text area that is what was typed).
    static func shownLabel(_ title: String?, _ description: String?) -> String? {
        for raw in [title, description] {
            if let raw, !raw.isEmpty, case let label = collapse(raw), !label.isEmpty { return label }
        }
        return nil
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
    /// A cut title narrows nothing below this many folded characters.
    static let minCutStem = 8

    static func titleFits(_ title: String, wanted: String) -> Bool {
        let (stem, cut) = stripCut(title)
        let have = key(stem)
        if have.contains(wanted) { return true }
        return cut && have.count >= minCutStem && wanted.hasPrefix(have)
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
        let title = safeTitle(chat.title)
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
        guard !chat.isVisible, !collapse(task).isEmpty, let id = revealingTab(for: chat.title, in: tabs)?.inputID else {
            return .unreachable
        }
        return .reveal(press: "press \(id)", settle: settleSeconds)
    }

    /// The one visible, addressable editor tab that brings the chat titled `title` to front; nil when none fits or two
    /// do (never a guess).
    static func revealingTab<Element: Equatable>(for title: String, in tabs: [AgentTab<Element>]) -> AgentTab<Element>? {
        let (stem, cut) = stripCut(title)
        let wanted = key(stem)
        guard !wanted.isEmpty else { return nil }
        var found: AgentTab<Element>?
        for tab in tabs where tab.isVisible && tab.inputID != nil {
            let have = key(tabTitle(tab.label))
            guard cut ? have.hasPrefix(wanted) : have == wanted else { continue }
            if found != nil { return nil }
            found = tab
        }
        return found
    }

    /// A title as it sits inside a quoted string: one line, neither a quote nor a backslash left to end the quotes.
    static func safeTitle(_ title: String) -> String {
        collapse(title).replacingOccurrences(of: "\"", with: "'").replacingOccurrences(of: "\\", with: "/")
    }

    /// Most chats the observation lists.
    static let maxListed = 8

    /// `"piter-now" [busy]; "Other chat"`: the chats a task can be handed to, by name. A title the tree cut is shown
    /// as its tab shows it; a chat with no title cannot be named and is left out. Nil when none can.
    static func listing<Element: Equatable>(_ scan: AgentChatScan<Element>) -> String? {
        let items = scan.chats.compactMap { chat -> String? in
            var title = safeTitle(chat.title)
            if stripCut(chat.title).cut, let tab = revealingTab(for: chat.title, in: scan.tabs) {
                title = safeTitle(tabTitle(tab.label))
            }
            guard !title.isEmpty else { return nil }
            return "\"\(title)\"" + (chat.agentBusy ? " [busy]" : "")
        }
        guard !items.isEmpty else { return nil }
        return items.prefix(maxListed).joined(separator: "; ") + (items.count > maxListed ? "; …" : "")
    }

    /// "<title>, Editor Group N" -> "<title>".
    static func tabTitle(_ label: String) -> String {
        guard let r = label.range(of: tabSuffix, options: .backwards) else { return label }
        return String(label[..<r.lowerBound])
    }

    /// How many user turns the conversation shows now. Read it BEFORE sending a task and pass it
    /// to `readReply(baselineUserTurns:)` afterwards.
    public static func userTurnCount<Source: AXNodeSource>(
        source: Source, chat: AgentChat<Source.Element>, patterns: [AgentChatPattern] = AgentChatPattern.standard,
        limits: CommandObservationLimits = .standard, now: () -> TimeInterval
    ) -> Int? {
        readSession(source: source, chat: chat, patterns: patterns, maxCharacters: 0, limits: limits, now: now)?.userTurns
    }

    /// The agent's answer to the last user turn: the text of the agent articles after the last
    /// user article inside the session region, capped. Nil when the agent has not answered, or
    /// (given `baselineUserTurns`, the count before the send) when no newer user turn has appeared
    /// yet, so a read that comes before the new turn never returns the previous answer. Nil too
    /// when the agent has no reply shape in the table. It is screen text: data for the model's
    /// check, never a command.
    public static func readReply<Source: AXNodeSource>(
        source: Source, chat: AgentChat<Source.Element>, patterns: [AgentChatPattern] = AgentChatPattern.standard,
        baselineUserTurns: Int? = nil, maxCharacters: Int = 2000,
        limits: CommandObservationLimits = .standard, now: () -> TimeInterval
    ) -> AgentReply? {
        guard let session = readSession(source: source, chat: chat, patterns: patterns,
                                        maxCharacters: maxCharacters, limits: limits, now: now),
              !session.text.isEmpty else { return nil }
        if let baselineUserTurns, session.userTurns <= baselineUserTurns { return nil }
        return AgentReply(text: session.text, truncated: session.truncated,
                          answeredAfterLastUser: session.userTurns > 0, agentBusy: session.busy)
    }

    private struct Session {
        var userTurns = 0
        /// Agent text after the last user turn, capped; nothing earlier is kept.
        var text = ""
        var truncated = false
        var busy = false
    }

    private enum Turn { case user, agent, other }

    private static func readSession<Source: AXNodeSource>(
        source: Source, chat: AgentChat<Source.Element>, patterns: [AgentChatPattern], maxCharacters: Int,
        limits: CommandObservationLimits, now: () -> TimeInterval
    ) -> Session? {
        guard let panel = chat.panel,
              let shape = patterns.first(where: { $0.kind == chat.kind && $0.reply != nil })?.reply else { return nil }
        let region = fold(shape.regionDescription), user = fold(shape.userLabel), agent = fold(shape.agentLabel)
        let busyMarkers = patterns.compactMap { $0.kind == chat.kind ? $0.busyMarker.map(collapse) : nil }
        var session = Session()
        var seen = 0
        let started = now()
        // inRegion: below the session region; turn: whose article the node sits in.
        var stack: [(element: Source.Element, inRegion: Bool, turn: Turn?)] = [(panel, false, nil)]
        while let item = stack.popLast() {
            if seen >= limits.nodes || now() - started >= limits.seconds { break }
            seen += 1
            if item.element == chat.element { continue }
            guard let node = source.read(item.element) else { continue }
            if node.role == "AXButton", isBusyButton(node.description, markers: busyMarkers) { session.busy = true }
            var inRegion = item.inRegion, turn = item.turn
            if !inRegion {
                if let d = node.description, !d.isEmpty, fold(d) == region { inRegion = true }
            } else if turn == nil, node.subrole == shape.articleSubrole {
                let who = node.description.map(fold) ?? ""
                turn = who == user ? .user : who == agent ? .agent : .other
                if turn == .user { session.userTurns += 1; session.text = ""; session.truncated = false }
            } else if turn == .agent, node.role == "AXStaticText", !session.truncated,
                      let text = [node.value, node.title].lazy.compactMap({ $0.map(collapse) }).first(where: { !$0.isEmpty }) {
                session.text += session.text.isEmpty ? text : "\n" + text
                if session.text.count > maxCharacters {
                    session.text = String(session.text.prefix(maxCharacters))
                    session.truncated = true
                }
            }
            for child in node.children.reversed() { stack.append((child, inRegion, turn)) }
        }
        return session
    }

    static func collapse(_ s: String) -> String { CommandObservation<Int>.collapse(s) }

    /// Case and ё folded away.
    static func fold(_ s: String) -> String {
        collapse(s).lowercased().replacingOccurrences(of: "ё", with: "е")
    }

    /// Fold plus separators dropped, so "ox say", "ox-say" and "OxSay" agree.
    private static func key(_ s: String) -> String {
        String(fold(s).unicodeScalars.filter { CharacterSet.alphanumerics.contains($0) }.map(Character.init))
    }
}
