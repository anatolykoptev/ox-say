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

    /// "Speak command answers": `say`, `ask` and `confirm` lines are also read aloud. On until the person turns it off.
    public static let speakAnswersKey = "commandModeSpeakAnswers"
    public static func speakAnswers(_ d: UserDefaults) -> Bool { d.object(forKey: speakAnswersKey) as? Bool ?? true }
    public static func setSpeakAnswers(_ on: Bool, _ d: UserDefaults) { d.set(on, forKey: speakAnswersKey) }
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

/// `/bin/sh -c <command>` in its own process group, stdin closed and output discarded; on timeout the whole group is
/// killed, so a hook's children do not outlive it.
public struct ShellHookRunner: HookRunner {
    public init() {}

    public func run(_ command: String, timeout: TimeInterval) async -> HookResult {
        await withCheckedContinuation { continuation in
            DispatchQueue.global().async { continuation.resume(returning: Self.spawn(command, timeout: timeout)) }
        }
    }

    private static func spawn(_ command: String, timeout: TimeInterval) -> HookResult {
        var attributes: posix_spawnattr_t?
        var actions: posix_spawn_file_actions_t?
        posix_spawnattr_init(&attributes)
        posix_spawn_file_actions_init(&actions)
        defer { posix_spawnattr_destroy(&attributes); posix_spawn_file_actions_destroy(&actions) }
        posix_spawnattr_setflags(&attributes, Int16(POSIX_SPAWN_SETPGROUP))
        posix_spawnattr_setpgroup(&attributes, 0)
        posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0)
        posix_spawn_file_actions_addopen(&actions, 1, "/dev/null", O_WRONLY, 0)
        posix_spawn_file_actions_addopen(&actions, 2, "/dev/null", O_WRONLY, 0)
        var pid: pid_t = 0
        let argv: [UnsafeMutablePointer<CChar>?] = [strdup("sh"), strdup("-c"), strdup(command), nil]
        defer { argv.forEach { free($0) } }
        guard posix_spawn(&pid, "/bin/sh", &actions, &attributes, argv, environ) == 0 else { return .failedToStart }
        let deadline = Date().addingTimeInterval(timeout)
        var status: Int32 = 0
        while true {
            let done = waitpid(pid, &status, WNOHANG)
            if done == pid {
                return .exited(status & 0x7f == 0 ? (status >> 8) & 0xff : 128 + (status & 0x7f))
            }
            if done < 0 { return .failedToStart }
            if Date() >= deadline { break }
            usleep(20_000)
        }
        kill(-pid, SIGTERM)
        usleep(200_000)
        kill(-pid, SIGKILL)
        waitpid(pid, &status, 0)
        return .timedOut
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

    /// A turn starts or ends: opens the window and pushes the end back. One timer lives at a time: a new turn cancels the
    /// old one. Returns at once; the task is done when the start hook has finished (a caller that needs the model to
    /// itself waits on it).
    @discardableResult
    public func turn() -> Task<Void, Never> {
        expiry?.cancel()
        let ready = Task { await self.enqueue { await self.openIfClosed() } }
        expiry = Task { [sleep] in
            await sleep(Self.hold)
            if Task.isCancelled { return }
            await self.expire()
        }
        return ready
    }

    /// Ends the window now (the app is quitting, or command mode was turned off): the end hook runs unless the window
    /// is already closed.
    public func closeNow() async {
        expiry?.cancel()
        expiry = nil
        await expire()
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
