import Foundation

/// Brings the app a run started in back to the front before keys are posted, and
/// fails closed if it will not come: never type into the wrong app.
public struct FocusApp: Equatable {
    public var pid: Int32
    public var bundleID: String?
    public var name: String
    public init(pid: Int32, bundleID: String?, name: String) {
        self.pid = pid
        self.bundleID = bundleID
        self.name = name
    }
}

public struct FocusError: Error, Equatable, CustomStringConvertible {
    public var app: String
    public var description: String { "could not return focus to \(app)" }
}

/// Seam over NSWorkspace.
public protocol FocusSystem {
    func frontmost() -> FocusApp?
    func activate(_ app: FocusApp)
}

public final class FocusRestore {
    public static let pollInterval: TimeInterval = 0.02
    public static let timeout: TimeInterval = 2.0

    private let system: FocusSystem
    private let clock: () -> TimeInterval
    private let sleep: (TimeInterval) async -> Void
    public private(set) var remembered: FocusApp?

    public init(system: FocusSystem,
                clock: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1e9)) }) {
        self.system = system
        self.clock = clock
        self.sleep = sleep
    }

    /// Call when a run starts.
    public func remember() { remembered = system.frontmost() }

    /// Throws `FocusError` unless the remembered app is frontmost afterwards.
    /// Nothing remembered: fail closed too.
    public func ensureFocus() async throws {
        guard let app = remembered else { throw FocusError(app: "the original app") }
        if system.frontmost()?.pid == app.pid { return }
        system.activate(app)
        let start = clock()
        while clock() - start < Self.timeout, !Task.isCancelled {
            await sleep(Self.pollInterval)
            if system.frontmost()?.pid == app.pid { return }
        }
        throw FocusError(app: app.name)
    }
}
