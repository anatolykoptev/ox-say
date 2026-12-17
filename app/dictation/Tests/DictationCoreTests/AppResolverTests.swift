import XCTest
@testable import DictationCore

final class AppResolverTests: XCTestCase {
    private func resolve(_ name: String, running: [RunningAppRef] = [], bundle: [String: URL] = [:],
                         existing: Set<String>) -> URL? {
        AppResolver.resolve(name, running: running, bundleIDURL: { bundle[$0] },
                            folders: AppResolver.searchFolders(home: "/Users/u"),
                            exists: { existing.contains($0.path) })
    }

    /// Mutation: dropping /System/Library/CoreServices from searchFolders -> RED.
    func testFinderResolvesThroughCoreServices() {
        let url = resolve("Finder", existing: ["/System/Library/CoreServices/Finder.app"])
        XCTAssertEqual(url?.path, "/System/Library/CoreServices/Finder.app")
    }

    /// Mutation: dropping ~/Applications from searchFolders -> RED.
    func testUserApplicationsFolderIsSearched() {
        XCTAssertEqual(resolve("Tool", existing: ["/Users/u/Applications/Tool.app"])?.path, "/Users/u/Applications/Tool.app")
    }

    /// Mutation: checking the folders before the running apps -> RED.
    func testRunningAppWinsOverFolderMatchCaseInsensitively() {
        let running = [RunningAppRef(name: "Safari", url: URL(fileURLWithPath: "/Volumes/X/Safari.app"))]
        let url = resolve("safari", running: running, existing: ["/Applications/safari.app"])
        XCTAssertEqual(url?.path, "/Volumes/X/Safari.app")
    }

    func testBundleIDBeatsFolders() {
        let id = "com.apple.finder"
        XCTAssertEqual(resolve(id, bundle: [id: URL(fileURLWithPath: "/B/F.app")], existing: ["/Applications/\(id).app"])?.path, "/B/F.app")
    }

    /// Mutation: removing the path guard -> RED.
    func testPathsAndEmptyAreRefusedEvenWhenTheyWouldMatch() {
        let running = [RunningAppRef(name: "/Applications/Safari", url: URL(fileURLWithPath: "/Applications/Safari.app"))]
        for name in ["/Applications/Safari", "../Safari", "~/Applications/Tool", ""] {
            XCTAssertNil(resolve(name, running: running, bundle: [name: URL(fileURLWithPath: "/x")], existing: ["/Applications//Applications/Safari.app"]), name)
        }
    }

    func testUnknownNameIsNil() {
        XCTAssertNil(resolve("Nope", existing: []))
    }
}
