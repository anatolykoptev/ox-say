import Foundation
import CoreGraphics

/// One element as the accessibility tree reports it, read in a single batched call.
public struct AXNodeRead<Element> {
    public var role: String?
    public var title: String?
    public var description: String?
    /// The value when it is a string; any other type is nil.
    public var value: String?
    /// Screen frame; nil when position or size is missing.
    public var frame: CGRect?
    public var children: [Element]
    /// AXPlaceholderValue of a text field; nil when absent.
    public var placeholder: String?
    /// AXEnabled; nil when the element does not say.
    public var enabled: Bool?
    /// AXSelected; nil when the element does not say.
    public var selected: Bool?
    /// AXValue when it is a number (checkbox 0/1/2, switch, radio, slider); nil otherwise.
    public var number: Double?
    /// AXSubrole (e.g. AXSecureTextField, AXSwitch); nil when absent.
    public var subrole: String?

    public init(role: String?, title: String?, description: String?, value: String?,
                frame: CGRect?, children: [Element], placeholder: String? = nil, enabled: Bool? = nil,
                selected: Bool? = nil, number: Double? = nil, subrole: String? = nil) {
        self.placeholder = placeholder
        self.enabled = enabled
        self.selected = selected
        self.number = number
        self.subrole = subrole
        self.role = role
        self.title = title
        self.description = description
        self.value = value
        self.frame = frame
        self.children = children
    }
}

/// The accessibility seam of command mode: one batched read per element. The real
/// one is `AXUIElementNodeSource`; tests use a fake tree and never touch an app.
public protocol AXNodeSource {
    associatedtype Element: Equatable
    /// nil when the element could not be read at all (it is skipped, its children with it).
    func read(_ element: Element) -> AXNodeRead<Element>?
}

/// How much of a tree one observation may read.
public struct CommandObservationLimits: Equatable {
    public var seconds: TimeInterval
    public var nodes: Int

    public init(seconds: TimeInterval, nodes: Int) {
        self.seconds = seconds
        self.nodes = nodes
    }

    /// Measured: VS Code reports 11,948 nodes (about 143k tokens) for one window.
    public static let standard = CommandObservationLimits(seconds: 1.0, nodes: 20_000)
}

/// Why a walk stopped before the tree ran out.
public enum CommandObservationCut: Equatable {
    case nodeLimit, time
}

/// What `element(forLabel:)` found.
public enum LabelLookup<Element> {
    case found(Element)
    case ambiguous(Int)
    case missing
}

extension LabelLookup: Equatable where Element: Equatable {}

private let commandActionableRoles: Set<String> = [
    "AXButton", "AXTextField", "AXTextArea", "AXSearchField", "AXRow", "AXCell", "AXLink",
    "AXCheckBox", "AXRadioButton", "AXPopUpButton", "AXMenuButton", "AXComboBox", "AXSlider",
    "AXIncrementor", "AXDisclosureTriangle", "AXTab", "AXMenuItem", "AXMenuBarItem",
]

private let commandTextRoles: Set<String> = [
    "AXTextField", "AXTextArea", "AXSearchField", "AXComboBox", "AXSecureTextField",
]
private let commandToggleRoles: Set<String> = ["AXCheckBox", "AXRadioButton", "AXSwitch"]

/// A compact text view of the frontmost window plus the map from its ids and labels
/// back to elements. Labels and text are never logged: only counts leave this type.
public struct CommandObservation<Element: Equatable> {
    /// At most this many nodes reach the text (VS Code alone is 143k tokens).
    public static var nodeBudget: Int { 300 }
    static var maxLabel: Int { 80 }
    static var maxIndent: Int { 12 }
    static var maxWindows: Int { 5 }
    static var maxSelected: Int { 200 }
    /// A text field's current value is shown cut to this many characters (full text is a later `read`).
    static var maxValue: Int { 60 }
    /// A placeholder hint on an empty text field is cut shorter: it is a hint, not content.
    static var maxPlaceholder: Int { 30 }
    static var maxMenus: Int { 12 }

    public let text: String
    /// Nodes in the text.
    public let keptCount: Int
    /// Nodes read during the walk, kept or not.
    public let seenCount: Int
    /// Set when a limit stopped the walk; the tree is then partial.
    public let cut: CommandObservationCut?
    /// Agent chats and editor tabs seen by the same walk (no second traversal).
    public let agent: AgentChatScan<Element>
    /// A hash of what survives a cut walk (window title, top-level child count, the focused element's role, label and
    /// value); nil when the walk ran to its end. The stuck check compares it where the full hash proves nothing.
    public let skeleton: Int?
    private let elements: [Element]
    private let labels: [String]
    private let roles: [String]
    private let byLabel: [String: [Int]]

    /// `e<N>` as printed in the text; nil for an unknown id.
    public func element(forID id: String) -> Element? {
        guard id.hasPrefix("e"), let n = Int(id.dropFirst()), n >= 1, n <= elements.count else { return nil }
        return elements[n - 1]
    }

    /// The label printed for `e<N>` (empty when the node has none); nil for an unknown id.
    public func label(forID id: String) -> String? {
        element(forID: id).map { _ in labels[Int(id.dropFirst())! - 1] }
    }

    /// The AX role printed for `e<N>`; nil for an unknown id.
    public func role(forID id: String) -> String? {
        element(forID: id).map { _ in roles[Int(id.dropFirst())! - 1] }
    }

    /// The `e<N>` of the one kept node whose label is exactly `label`; a clash or a miss is a result the executor reports.
    public func id(forLabel label: String) -> LabelLookup<String> {
        let key = Self.clean(label)
        guard !key.isEmpty, let hits = byLabel[key] else { return .missing }
        return hits.count == 1 ? .found("e\(hits[0] + 1)") : .ambiguous(hits.count)
    }

    /// The `e<N>` id an element has in the text; nil when it was not kept.
    public func id(of element: Element) -> String? {
        elements.firstIndex(of: element).map { "e\($0 + 1)" }
    }

    /// The element whose label is exactly `label` (after the same whitespace collapse),
    /// when one kept node has it; a clash or a miss is a result the executor reports.
    public func element(forLabel label: String) -> LabelLookup<Element> {
        switch id(forLabel: label) {
        case .found(let id): return element(forID: id).map { .found($0) } ?? .missing
        case .ambiguous(let count): return .ambiguous(count)
        case .missing: return .missing
        }
    }

    /// Up to `limit` labels on screen closest to `label`: a prefix or containment match first, then the smallest edit
    /// distance within a third of the length (at least 2). Case, accents and ё are folded. For the error of a `press`
    /// whose label is not there.
    public func nearLabels(to label: String, limit: Int) -> [String] {
        let key = Self.fold(label)
        guard !key.isEmpty, limit > 0 else { return [] }
        let tolerance = max(2, key.count / 3)
        var scored: [(rank: Int, distance: Int, label: String)] = []
        for candidate in byLabel.keys {
            let folded = Self.fold(candidate)
            // A one-letter label is a prefix of almost anything: it matches only itself.
            if folded.count < 2 && folded != key { continue }
            if folded.hasPrefix(key) || key.hasPrefix(folded) || folded.contains(key) {
                scored.append((0, abs(folded.count - key.count), candidate))
            } else if abs(folded.count - key.count) <= tolerance {
                let distance = Self.editDistance(Array(folded), Array(key))
                if distance <= tolerance { scored.append((1, distance, candidate)) }
            }
        }
        scored.sort { ($0.rank, $0.distance, $0.label) < ($1.rank, $1.distance, $1.label) }
        return scored.prefix(limit).map(\.label)
    }

    private static func fold(_ s: String) -> String {
        clean(s).folding(options: [.caseInsensitive, .diacriticInsensitive], locale: nil)
    }

    private static func editDistance(_ a: [Character], _ b: [Character]) -> Int {
        var row = Array(0...b.count)
        for (i, x) in a.enumerated() {
            var diagonal = row[0]
            row[0] = i + 1
            for (j, y) in b.enumerated() {
                let above = row[j + 1]
                row[j + 1] = min(above + 1, row[j] + 1, diagonal + (x == y ? 0 : 1))
                diagonal = above
            }
        }
        return row[b.count]
    }

    /// Whitespace runs (newlines, tabs, no-break spaces) become one space; the ends are trimmed.
    static func collapse(_ s: String) -> String {
        s.components(separatedBy: .whitespacesAndNewlines).filter { !$0.isEmpty }.joined(separator: " ")
    }

    /// A label as shown to the model and matched by `press "<label>"`. Cut first, then collapsed: a text area whose
    /// value is a whole document must not be collapsed in full.
    static func clean(_ s: String) -> String {
        collapse(String(s.prefix(maxLabel)))
    }

    private static func quoted(_ s: String) -> String {
        "\"" + s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"") + "\""
    }

    private struct Candidate {
        var element: Element
        var role: String
        var label: String
        var actionable: Bool
        var inFocus: Bool
        /// Printed after the label: ` = "value"` and the `[on] [disabled] [selected]` markers; empty for most nodes.
        var state: String
        /// The walk's read counter when the node was read: the key agent chats are resolved by.
        var sequence = 0
        /// The nearest ancestor that is also a candidate.
        var parent: Int?
    }

    private struct Pending {
        var element: Element
        var parent: Int?
        var inFocus: Bool
        var isRoot: Bool
        var agent: AgentChatContext<Element>
    }

    /// Reads the walked window (the focused one, else the first) and builds the text.
    /// - Parameters:
    ///   - appName: the frontmost app's name.
    ///   - windows: the app's windows, for the header (at most five are listed).
    ///   - focusedElement: marks its subtree as first in line when the budget cuts.
    ///   - now: a monotonic clock in seconds; the time limit is measured on it.
    public static func build<Source: AXNodeSource>(
        source: Source, appName: String, windows: [Element], focusedWindow: Element?,
        focusedElement: Element?, selectedText: String?, menuBar: Element? = nil, mainWindow: Element? = nil,
        bundleID: String? = nil,
        limits: CommandObservationLimits = .standard, now: () -> TimeInterval
    ) -> CommandObservation where Source.Element == Element {
        // A secrets app is not read at all; a private window is read only for its title.
        if ConfirmPolicy.isWithheld(bundleID: bundleID, windowTitle: nil) { return withheld(bundleID: bundleID) }
        // Only real windows are listed or walked: Finder also lists an untitled AXScrollArea pseudo-window, and
        // during an inline rename the focused "window" can be that one.
        func isRealWindow(_ read: AXNodeRead<Element>?) -> Bool { read?.role == nil || read?.role == "AXWindow" }
        let started = now()
        var rootElement = focusedWindow ?? windows.first
        var rootRead = rootElement.flatMap { source.read($0) }
        if ConfirmPolicy.isWithheld(bundleID: bundleID, windowTitle: rootRead.map(labelOf)) { return withheld() }
        var seen = 0
        var cut: CommandObservationCut?
        var candidates: [Candidate] = []
        var collector = AgentChatCollector<Element>(focusedElement: focusedElement)
        var windowFrame: CGRect?
        for attempt in 0..<2 {
            seen = 0
            cut = nil
            candidates = []
            collector = AgentChatCollector<Element>(focusedElement: focusedElement)
            windowFrame = nil
            var stack: [Pending] = []
            if let root = rootElement {
                stack.append(Pending(element: root, parent: nil, inFocus: false, isRoot: true, agent: .init()))
            }
            while let item = stack.popLast() {
                if seen >= limits.nodes { cut = .nodeLimit; break }
                if now() - started >= limits.seconds { cut = .time; break }
                seen += 1
                guard let node = item.isRoot ? rootRead : source.read(item.element) else { continue }
                let inFocus = item.inFocus || item.element == focusedElement
                let agent = collector.visit(element: item.element, node: node, inherited: item.agent,
                                            isRoot: item.isRoot, sequence: seen)
                var parent = item.parent
                if item.isRoot {
                    windowFrame = node.frame
                } else if let candidate = candidate(of: node, element: item.element, inFocus: inFocus,
                                                    parent: item.parent, window: windowFrame) {
                    candidates.append(candidate)
                    candidates[candidates.count - 1].sequence = seen
                    parent = candidates.count - 1
                }
                // A container wholly outside the window (scrolled away) has nothing to show: its children are not read.
                // Inside a titled chat panel the walk goes on: a background chat is off-window and still has to be found.
                if !item.isRoot, !inFocus, agent.panel == nil, let window = windowFrame, window.width > 0, window.height > 0,
                   let frame = node.frame, frame.width > 0, frame.height > 0 {
                    let overlap = window.intersection(frame)
                    if overlap.isNull || overlap.width <= 0 || overlap.height <= 0 { continue }
                }
                for child in node.children.reversed() {
                    stack.append(Pending(element: child, parent: parent, inFocus: inFocus, isRoot: false, agent: agent))
                }
            }
            // A focused pseudo-window (not an AXWindow, or untitled with nothing in it) is not the screen: walk the
            // app's main window, else its first real window, once.
            let pseudo = !isRealWindow(rootRead) || (rootRead.map(labelOf)?.isEmpty != false && candidates.isEmpty)
            guard attempt == 0, pseudo else { break }
            let alternate = [mainWindow].compactMap { $0 }.first { $0 != rootElement && isRealWindow(source.read($0)) }
                ?? windows.first { $0 != rootElement && source.read($0)?.role == "AXWindow" }
            guard let alternate, let read = source.read(alternate) else { break }
            if ConfirmPolicy.isWithheld(bundleID: bundleID, windowTitle: labelOf(read)) { return withheld() }
            rootElement = alternate
            rootRead = read
        }
        let titles = windows.lazy.compactMap { w -> String? in
            let read = w == rootElement ? rootRead : source.read(w)
            guard w == rootElement || isRealWindow(read) else { return nil }
            let title = clean(read.map(labelOf) ?? "")
            return ConfirmPolicy.isWithheld(bundleID: nil, windowTitle: title) ? "\"[private]\"" : quoted(title)
        }.prefix(maxWindows).map { $0 }
        var skeleton: Int?
        if cut != nil {
            var hasher = Hasher()
            hasher.combine(rootRead.map(labelOf) ?? "")
            hasher.combine(rootRead?.children.count ?? 0)
            if let focused = focusedElement, let node = source.read(focused) {
                hasher.combine(node.role)
                hasher.combine(labelOf(node))
                hasher.combine(node.value)
            }
            skeleton = hasher.finalize()
        }
        let kept = select(candidates)
        var depth: [Int: Int] = [:]
        var lines: [String] = []
        var elements: [Element] = []
        var labels: [String] = []
        var roles: [String] = []
        var byLabel: [String: [Int]] = [:]
        var focusedID = "none"
        var idBySequence: [Int: String] = [:]
        for index in kept {
            let c = candidates[index]
            var ancestor = c.parent
            while let a = ancestor, depth[a] == nil { ancestor = candidates[a].parent }
            let d = ancestor.map { depth[$0]! + 1 } ?? 0
            depth[index] = d
            elements.append(c.element)
            labels.append(c.label)
            roles.append(c.role)
            let id = "e\(elements.count)"
            idBySequence[c.sequence] = id
            if let f = focusedElement, c.element == f { focusedID = id }
            if !c.label.isEmpty { byLabel[c.label, default: []].append(elements.count - 1) }
            lines.append(String(repeating: "  ", count: min(d, maxIndent)) + "\(id) \(c.role) \(quoted(c.label))" + c.state)
        }
        // A text field with keyboard focus outside the walked window (Finder's rename editor) is printed last so the
        // model can type into it.
        if focusedID == "none", let field = focusedElement, let node = source.read(field),
           let role = node.role, commandTextRoles.contains(role) {
            let label = labelOf(node)
            elements.append(field)
            labels.append(label)
            roles.append(role)
            focusedID = "e\(elements.count)"
            if !label.isEmpty { byLabel[label, default: []].append(elements.count - 1) }
            lines.append("\(focusedID) \(role) \(quoted(label))" + stateOf(node, role: role) + " [editing]")
        }
        let selected = selectedText.map { String(collapse($0).prefix(maxSelected)) } ?? ""
        let agent = collector.finish(idOf: { _, sequence in idBySequence[sequence] })
        let header = [
            "frontmost: \(collapse(appName))",
            "windows: " + (titles.isEmpty ? "none" : titles.joined(separator: "; ")),
            "focused: \(focusedID)",
            "selected text: " + (selected.isEmpty ? "none" : selected),
        ] + menuLine(source: source, menuBar: menuBar) + (AgentChatLocator.listing(agent).map { ["chats: " + $0] } ?? [])
            + ["tree:"]
        return CommandObservation(text: (header + lines).joined(separator: "\n"), keptCount: lines.count,
                                  seenCount: seen, cut: cut, agent: agent, skeleton: skeleton,
                                  elements: elements, labels: labels, roles: roles, byLabel: byLabel)
    }

    /// `menus: File, Edit, ...`: the top-level menu titles only (no submenu is read), so the model knows menus
    /// exist. At most `1 + maxMenus` reads, outside the node budget; nothing when the app has no titled menu.
    private static func menuLine<Source: AXNodeSource>(source: Source, menuBar: Element?) -> [String]
        where Source.Element == Element {
        guard let bar = menuBar, let read = source.read(bar) else { return [] }
        var titles: [String] = []
        for child in read.children.prefix(maxMenus) {
            // A failed read (a hung app times out at ~1 s) ends the line: the rest would only time out too.
            guard let item = source.read(child) else { break }
            if case let t = clean(item.title ?? item.description ?? ""), !t.isEmpty { titles.append(t) }
        }
        return titles.isEmpty ? [] : ["menus: " + titles.joined(separator: ", ")]
    }

    /// The whole observation of a window that must not be read: one line, no elements.
    private static func withheld(bundleID: String? = nil) -> CommandObservation {
        CommandObservation(text: ConfirmPolicy.withheldText(bundleID: bundleID), keptCount: 0, seenCount: 0, cut: nil, agent: AgentChatScan(), skeleton: nil,
                           elements: [], labels: [], roles: [], byLabel: [:])
    }

    private static func isSecure(_ node: AXNodeRead<Element>) -> Bool {
        node.role == "AXSecureTextField" || node.subrole == "AXSecureTextField"
    }

    /// The label the observation prints for a node, to compare a live element with what the model saw.
    public static func printedLabel(of node: AXNodeRead<Element>) -> String { labelOf(node) }

    /// A text field is named by its title, description or placeholder, never by what the user typed;
    /// everything else keeps title, else description, else value.
    private static func labelOf(_ node: AXNodeRead<Element>) -> String {
        let sources = node.role.map(commandTextRoles.contains) == true || isSecure(node)
            ? [node.title, node.description, node.placeholder]
            : [node.title, node.description, node.value]
        for text in sources {
            if let text, case let label = clean(text), !label.isEmpty { return label }
        }
        return ""
    }

    /// The node as a candidate, or nil when it is invisible or neither actionable nor labelled.
    private static func candidate(of node: AXNodeRead<Element>, element: Element, inFocus: Bool,
                                  parent: Int?, window: CGRect?) -> Candidate? {
        guard let frame = node.frame, frame.width > 0, frame.height > 0 else { return nil }
        if let window, window.width > 0, window.height > 0 {
            let overlap = window.intersection(frame)
            guard !overlap.isNull, overlap.width > 0, overlap.height > 0 else { return nil }
        }
        let role = node.role ?? "AXUnknown"
        let label = labelOf(node)
        let actionable = commandActionableRoles.contains(role)
        guard actionable || !label.isEmpty else { return nil }
        return Candidate(element: element, role: role, label: label, actionable: actionable,
                         inFocus: inFocus, state: stateOf(node, role: role), parent: parent)
    }

    /// The text after a node's label. A secure field's value is never read into the text.
    private static func stateOf(_ node: AXNodeRead<Element>, role: String) -> String {
        var out = ""
        if commandTextRoles.contains(role) {
            let value = node.value ?? ""
            let hint = node.placeholder.map(collapse) ?? ""
            if isSecure(node) {
                if !value.isEmpty { out += " = ***" }
            } else if value.isEmpty || (!hint.isEmpty && collapse(value) == hint) {
                // A placeholder is not typed text: a field showing it (or nothing) is empty.
                if !hint.isEmpty {
                    // The label already carries the placeholder when the field has no title or description.
                    let cut = String(hint.prefix(maxPlaceholder)).trimmingCharacters(in: .whitespaces)
                    if labelOf(node) != clean(hint) {
                        out += " (empty; placeholder " + quoted(cut + (hint.count > maxPlaceholder ? "…" : "")) + ")"
                    } else if !value.isEmpty {
                        out += " (empty)"
                    }
                }
            } else if case let shown = collapse(String(value.prefix(maxValue * 4))), !shown.isEmpty {
                // Cut by characters (Cyrillic-safe), after a bounded pre-cut so a whole document is not collapsed.
                out += " = " + quoted(String(shown.prefix(maxValue)).trimmingCharacters(in: .whitespaces)
                                     + (shown.count > maxValue ? "…" : ""))
            }
        }
        if commandToggleRoles.contains(role) || node.subrole == "AXSwitch", let n = node.number {
            out += n == 0 ? " [off]" : n == 2 ? " [mixed]" : " [on]"
        }
        if node.enabled == false { out += " [disabled]" }
        if node.selected == true { out += " [selected]" }
        return out
    }

    /// Candidate indexes to print, in document order: all of them up to the budget, else
    /// the focused element's subtree first, then actionable, then labelled-only.
    private static func select(_ candidates: [Candidate]) -> [Int] {
        let all = Array(candidates.indices)
        guard all.count > nodeBudget else { return all }
        func tier(_ i: Int) -> Int { candidates[i].inFocus ? 0 : candidates[i].actionable ? 1 : 2 }
        let ranked = all.sorted { (tier($0), $0) < (tier($1), $1) }
        return ranked.prefix(nodeBudget).sorted()
    }
}
