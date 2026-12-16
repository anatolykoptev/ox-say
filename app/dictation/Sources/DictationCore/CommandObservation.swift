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

    public init(role: String?, title: String?, description: String?, value: String?,
                frame: CGRect?, children: [Element]) {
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

/// A compact text view of the frontmost window plus the map from its ids and labels
/// back to elements. Labels and text are never logged: only counts leave this type.
public struct CommandObservation<Element: Equatable> {
    /// At most this many nodes reach the text (VS Code alone is 143k tokens).
    public static var nodeBudget: Int { 300 }
    static var maxLabel: Int { 80 }
    static var maxIndent: Int { 12 }
    static var maxWindows: Int { 5 }
    static var maxSelected: Int { 200 }

    public let text: String
    /// Nodes in the text.
    public let keptCount: Int
    /// Nodes read during the walk, kept or not.
    public let seenCount: Int
    /// Set when a limit stopped the walk; the tree is then partial.
    public let cut: CommandObservationCut?
    /// A hash of what survives a cut walk (window title, top-level child count, the focused element's role, label and
    /// value); nil when the walk ran to its end. The stuck check compares it where the full hash proves nothing.
    public let skeleton: Int?
    private let elements: [Element]
    private let labels: [String]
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

    /// The `e<N>` of the one kept node whose label is exactly `label`; a clash or a miss is a result the executor reports.
    public func id(forLabel label: String) -> LabelLookup<String> {
        let key = Self.clean(label)
        guard !key.isEmpty, let hits = byLabel[key] else { return .missing }
        return hits.count == 1 ? .found("e\(hits[0] + 1)") : .ambiguous(hits.count)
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
        /// The nearest ancestor that is also a candidate.
        var parent: Int?
    }

    private struct Pending {
        var element: Element
        var parent: Int?
        var inFocus: Bool
        var isRoot: Bool
    }

    /// Reads the walked window (the focused one, else the first) and builds the text.
    /// - Parameters:
    ///   - appName: the frontmost app's name.
    ///   - windows: the app's windows, for the header (at most five are listed).
    ///   - focusedElement: marks its subtree as first in line when the budget cuts.
    ///   - now: a monotonic clock in seconds; the time limit is measured on it.
    public static func build<Source: AXNodeSource>(
        source: Source, appName: String, windows: [Element], focusedWindow: Element?,
        focusedElement: Element?, selectedText: String?,
        limits: CommandObservationLimits = .standard, now: () -> TimeInterval
    ) -> CommandObservation where Source.Element == Element {
        let rootElement = focusedWindow ?? windows.first
        // The walked window is read once: the header and the walk share it.
        let rootRead = rootElement.flatMap { source.read($0) }
        let titles = windows.prefix(maxWindows).map { w in
            quoted(clean((w == rootElement ? rootRead : source.read(w)).map(labelOf) ?? ""))
        }
        var seen = 0
        var cut: CommandObservationCut?
        var candidates: [Candidate] = []
        var windowFrame: CGRect?
        let started = now()
        var stack: [Pending] = []
        if let root = focusedWindow ?? windows.first {
            stack.append(Pending(element: root, parent: nil, inFocus: false, isRoot: true))
        }
        while let item = stack.popLast() {
            if seen >= limits.nodes { cut = .nodeLimit; break }
            if now() - started >= limits.seconds { cut = .time; break }
            seen += 1
            guard let node = item.isRoot ? rootRead : source.read(item.element) else { continue }
            let inFocus = item.inFocus || item.element == focusedElement
            var parent = item.parent
            if item.isRoot {
                windowFrame = node.frame
            } else if let candidate = candidate(of: node, element: item.element, inFocus: inFocus,
                                                parent: item.parent, window: windowFrame) {
                candidates.append(candidate)
                parent = candidates.count - 1
            }
            // A container wholly outside the window (scrolled away) has nothing to show: its children are not read.
            if !item.isRoot, !inFocus, let window = windowFrame, window.width > 0, window.height > 0,
               let frame = node.frame, frame.width > 0, frame.height > 0 {
                let overlap = window.intersection(frame)
                if overlap.isNull || overlap.width <= 0 || overlap.height <= 0 { continue }
            }
            for child in node.children.reversed() {
                stack.append(Pending(element: child, parent: parent, inFocus: inFocus, isRoot: false))
            }
        }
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
        var byLabel: [String: [Int]] = [:]
        var focusedID = "none"
        for index in kept {
            let c = candidates[index]
            var ancestor = c.parent
            while let a = ancestor, depth[a] == nil { ancestor = candidates[a].parent }
            let d = ancestor.map { depth[$0]! + 1 } ?? 0
            depth[index] = d
            elements.append(c.element)
            labels.append(c.label)
            let id = "e\(elements.count)"
            if let f = focusedElement, c.element == f { focusedID = id }
            if !c.label.isEmpty { byLabel[c.label, default: []].append(elements.count - 1) }
            lines.append(String(repeating: "  ", count: min(d, maxIndent)) + "\(id) \(c.role) \(quoted(c.label))")
        }
        let selected = selectedText.map { String(collapse($0).prefix(maxSelected)) } ?? ""
        let header = [
            "frontmost: \(collapse(appName))",
            "windows: " + (titles.isEmpty ? "none" : titles.joined(separator: "; ")),
            "focused: \(focusedID)",
            "selected text: " + (selected.isEmpty ? "none" : selected),
            "tree:",
        ]
        return CommandObservation(text: (header + lines).joined(separator: "\n"), keptCount: lines.count,
                                  seenCount: seen, cut: cut, skeleton: skeleton, elements: elements, labels: labels, byLabel: byLabel)
    }

    /// The label the observation prints for a node, to compare a live element with what the model saw.
    public static func printedLabel(of node: AXNodeRead<Element>) -> String { labelOf(node) }

    private static func labelOf(_ node: AXNodeRead<Element>) -> String {
        for text in [node.title, node.description, node.value] {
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
                         inFocus: inFocus, parent: parent)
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
