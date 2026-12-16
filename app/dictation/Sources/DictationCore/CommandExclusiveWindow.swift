import Foundation
import os

private let windowLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "command")

/// The two shell commands a user may set to make the local model theirs while command mode works (for example to
/// pause and resume another job that shares it). Empty by default; not shown in the UI yet.
public enum CommandModeSettings {
    public static let startHookKey = "commandModeStartHook"
    public static let endHookKey = "commandModeEndHook"

    public static func startHook(_ d: UserDefaults) -> String { d.string(forKey: startHookKey) ?? "" }
    public static func endHook(_ d: UserDefaults) -> String { d.string(forKey: endHookKey) ?? "" }
    public static func setStartHook(_ command: String, _ d: UserDefaults) { d.set(command, forKey: startHookKey) }
    public static func setEndHook(_ command: String, _ d: UserDefaults) { d.set(command, forKey: endHookKey) }
}

public enum HookResult: Equatable {
    case exited(Int32)
    case timedOut
    case failedToStart
}

/// Runs one hook. The real one is `ShellHookRunner`.
public protocol HookRunner {
    func run(_ command: String, timeout: TimeInterval) async -> HookResult
}

/// `/bin/sh -c <command>` with stdin closed and output discarded; killed when `timeout` runs out.
public struct ShellHookRunner: HookRunner {
    public init() {}

    public func run(_ command: String, timeout: TimeInterval) async -> HookResult {
        await withCheckedContinuation { continuation in
            DispatchQueue.global().async {
                let process = Process()
                process.executableURL = URL(fileURLWithPath: "/bin/sh")
                process.arguments = ["-c", command]
                process.standardInput = FileHandle.nullDevice
                process.standardOutput = FileHandle.nullDevice
                process.standardError = FileHandle.nullDevice
                let exited = DispatchSemaphore(value: 0)
                process.terminationHandler = { _ in exited.signal() }
                do { try process.run() } catch {
                    continuation.resume(returning: .failedToStart)
                    return
                }
                if exited.wait(timeout: .now() + timeout) == .timedOut {
                    process.terminate()
                    if exited.wait(timeout: .now() + 1) == .timedOut { kill(process.processIdentifier, SIGKILL) }
                    continuation.resume(returning: .timedOut)
                } else {
                    continuation.resume(returning: .exited(process.terminationStatus))
                }
            }
        }
    }
}

/// One window of exclusive model use around a run of command turns. The start hook runs at the first turn; the end
/// hook runs `hold` seconds after the last one, and every new turn inside the window pushes it back (no second start
/// hook). Hooks run one at a time, in order. Only exit statuses are logged, never the commands.
public actor CommandExclusiveWindow {
    public static let hold: TimeInterval = 600
    public static let hookTimeout: TimeInterval = 10

    private let hooks: () -> (start: String, end: String)
    private let runner: HookRunner
    private let sleep: (TimeInterval) async -> Void
    private let log: (String) -> Void
    private var open = false
    private var expiry: Task<Void, Never>?
    private var tail: Task<Void, Never>?

    public init(hooks: @escaping () -> (start: String, end: String), runner: HookRunner = ShellHookRunner(),
                sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1e9)) },
                log: ((String) -> Void)? = nil) {
        self.hooks = hooks
        self.runner = runner
        self.sleep = sleep
        self.log = log ?? { windowLog.info("\($0, privacy: .public)") }
    }

    /// A turn starts or ends: opens the window (start hook, awaited) and pushes the end back. One timer lives at a
    /// time: a new turn cancels the old one.
    public func turn() async {
        expiry?.cancel()
        await enqueue { await self.openIfClosed() }
        expiry = Task { [sleep] in
            await sleep(Self.hold)
            if Task.isCancelled { return }
            await self.expire()
        }
    }

    private func expire() async {
        await enqueue {
            guard await self.open else { return }
            await self.close()
        }
    }

    private func enqueue(_ op: @escaping @Sendable () async -> Void) async {
        let previous = tail
        let next = Task { await previous?.value; await op() }
        tail = next
        await next.value
    }

    private func openIfClosed() async {
        guard !open else { return }
        open = true
        await run("start", hooks().start)
    }

    private func close() async {
        open = false
        await run("end", hooks().end)
    }

    private func run(_ name: String, _ command: String) async {
        guard !command.isEmpty else { return }
        switch await runner.run(command, timeout: Self.hookTimeout) {
        case .exited(let status): log("command hook \(name): exit \(status)")
        case .timedOut: log("command hook \(name): timed out")
        case .failedToStart: log("command hook \(name): did not start")
        }
    }
}
