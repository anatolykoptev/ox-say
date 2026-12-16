import Foundation

/// A running app as the resolver sees it.
public struct RunningAppRef: Equatable {
    public var name: String
    public var url: URL
    public init(name: String, url: URL) { self.name = name; self.url = url }
}

/// Which app bundle a spoken or model-written app name means. Pure: the system lookups come in as values and closures.
public enum AppResolver {
    /// Where an app named `Foo` may live as `Foo.app`, in order. Finder and a few other system apps sit under
    /// CoreServices, not under /System/Applications.
    public static func searchFolders(home: String = NSHomeDirectory()) -> [String] {
        ["/Applications", "/System/Applications", "/System/Applications/Utilities", "/Applications/Utilities",
         "/System/Library/CoreServices", "\(home)/Applications"]
    }

    /// A name or a bundle id, never a path: the model must not open an arbitrary file.
    public static func isPlainName(_ text: String) -> Bool {
        !text.isEmpty && !text.contains("/") && !text.contains("..")
    }

    /// Order: a running app with this name (what the user sees in the Dock), a bundle id, then `Name.app` in the folders.
    /// nil: nothing matches, or `name` is a path.
    public static func resolve(_ name: String, running: [RunningAppRef], bundleIDURL: (String) -> URL?,
                               folders: [String], exists: (URL) -> Bool) -> URL? {
        guard isPlainName(name) else { return nil }
        if let hit = running.first(where: { $0.name.caseInsensitiveCompare(name) == .orderedSame }) { return hit.url }
        if let url = bundleIDURL(name) { return url }
        return folders.map { URL(fileURLWithPath: "\($0)/\(name).app") }.first(where: exists)
    }
}
