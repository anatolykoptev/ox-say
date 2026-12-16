import Foundation

public enum MenuPathResolution<Node> {
    case found(Node)
    /// No item at `level` (0 is the menu bar) matches the path; `available` are that level's titles.
    case missing(level: Int, available: [String])
}

extension MenuPathResolution: Equatable where Node: Equatable {}

/// Walks a menu tree by title path. The tree is read through closures, so the AX walk and the tests share this.
public enum MenuPath {
    /// Case, `ё` and a trailing ellipsis do not matter: `Settings` finds `Settings…`.
    static func fold(_ title: String) -> String {
        var text = title.lowercased().replacingOccurrences(of: "ё", with: "е")
            .trimmingCharacters(in: .whitespaces)
        for ellipsis in ["…", "..."] where text.hasSuffix(ellipsis) {
            text = String(text.dropLast(ellipsis.count)).trimmingCharacters(in: .whitespaces)
        }
        return text
    }

    /// Whether `wanted` names the first top-level item (the Apple menu), found by the same matching as `resolve`.
    public static func startsAtFirstItem<Node>(_ wanted: String, roots: [Node], title: (Node) -> String) -> Bool {
        guard let first = roots.first else { return false }
        let key = fold(wanted)
        return !key.isEmpty && fold(title(first)) == key
    }

    public static func resolve<Node>(_ path: [String], roots: [Node], title: (Node) -> String,
                                     children: (Node) -> [Node]) -> MenuPathResolution<Node> {
        var level = roots.map { (node: $0, title: title($0)) }
        var found: Node?
        for (depth, wanted) in path.enumerated() {
            let key = fold(wanted)
            guard let match = level.first(where: { !fold($0.title).isEmpty && fold($0.title) == key }) else {
                return .missing(level: depth, available: level.map(\.title).filter { !$0.isEmpty })
            }
            found = match.node
            level = children(match.node).map { (node: $0, title: title($0)) }
        }
        return found.map { .found($0) } ?? .missing(level: 0, available: roots.map(title).filter { !$0.isEmpty })
    }
}

/// What `open` accepts besides an app name: web and mail links, and file paths. Other URL schemes
/// (`file:`, custom app schemes) are not targets.
public enum OpenTarget {
    public static func isTarget(_ text: String) -> Bool {
        let lower = text.lowercased()
        if lower.hasPrefix("/") || lower == "~" || lower.hasPrefix("~/") { return true }
        return ["http://", "https://", "mailto:"].contains { lower.hasPrefix($0) } && url(for: text) != nil
    }

    public static func url(for text: String, home: String = NSHomeDirectory()) -> URL? {
        if text.hasPrefix("/") { return URL(fileURLWithPath: text) }
        if text == "~" || text.hasPrefix("~/") { return URL(fileURLWithPath: home + String(text.dropFirst())) }
        guard isSchemeAllowed(text) else { return nil }
        return URL(string: text) ?? text.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed.union(.urlPathAllowed)).flatMap(URL.init(string:))
    }

    /// The path a file target really points at (symlinks resolved), for the question the user answers; nil for a link.
    public static func resolvedFilePath(_ text: String) -> String? {
        guard let url = url(for: text), url.isFileURL else { return nil }
        return url.resolvingSymlinksInPath().path
    }

    /// An existing directory that is not a package (`.app`, `.bundle`, …): opening it only shows it in Finder. A package
    /// opens as a program or document, so it is not one. Symlinks are followed.
    public static func isPlainFolder(_ url: URL) -> Bool {
        guard url.isFileURL else { return false }
        let real = url.resolvingSymlinksInPath()
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: real.path, isDirectory: &isDir), isDir.boolValue else { return false }
        return (try? real.resourceValues(forKeys: [.isPackageKey]))?.isPackage != true
    }

    private static func isSchemeAllowed(_ text: String) -> Bool {
        let lower = text.lowercased()
        return ["http://", "https://", "mailto:"].contains { lower.hasPrefix($0) }
    }
}
