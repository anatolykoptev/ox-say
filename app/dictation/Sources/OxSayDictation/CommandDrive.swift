import AppKit
import DictationCore

// Headless command-mode driver: the production session (CommandBackendFactory.make: same executor, confirm policy,
// focus gate and takeover detector) without the menu bar, the pill or a microphone. One JSON line per session state
// goes to stdout; the exit code is 0 done, 1 stopped/failed/refused, 2 usage, 3 timeout. It acts on the real screen,
// and a real person's input stops the run, as in the app. Usage and trace shape: DictationCore/CommandDriveArgs.swift.
//   OxSayDictation --command-drive [--daemon http://127.0.0.1:8195] [--timeout 120] [--confirm no|yes | --confirm-match TEXT] [--trace] "<request>"

enum CommandDrive {
    /// Never returns: runs the session on the main run loop (AX observers and timers need it) and exits with its status.
    static func main(_ arguments: [String]) -> Never {
        switch CommandDriveArgs.parse(arguments) {
        case .failure(let error):
            FileHandle.standardError.write(Data("\(error.message)\n\(CommandDriveArgs.usage)\n".utf8))
            exit(CommandDriveTrace.exitUsage)
        case .success(let args):
            let app = NSApplication.shared
            app.setActivationPolicy(.prohibited)
            Task { exit(await drive(args)) }
            app.run()
            exit(CommandDriveTrace.exitFailed)
        }
    }

    private static func drive(_ args: CommandDriveArgs) async -> Int32 {
        let started = DispatchTime.now().uptimeNanoseconds
        let elapsed: @Sendable () -> Int = { Int((DispatchTime.now().uptimeNanoseconds - started) / 1_000_000) }
        let emit: @Sendable (String) -> Void = { FileHandle.standardOutput.write(Data(($0 + "\n").utf8)) }
        // --trace (dev only): the model's lines, each runner outcome and every observation.
        let wrap: (CommandRunner) -> CommandRunner = { runner in
            guard args.trace else { return runner }
            return TracingRunner(inner: runner,
                                 onLine: { n, text in emit(CommandDriveTrace.modelLine(text, n: n, tMs: elapsed())) },
                                 onOutcome: { emit(CommandDriveTrace.outcome($0, tMs: elapsed())) })
        }
        var observe: (@Sendable (CommandObserved) -> Void)?
        if args.trace {
            observe = { (seen: CommandObserved) in emit(CommandDriveTrace.observation(seen.text, tMs: elapsed())) }
        }

        let client = args.daemon.map { CommandClient(baseURL: $0) } ?? .current()
        let onObserve = observe
        let session = CommandBackendFactory.make(client: client, wrapRunner: wrap, onObserve: onObserve)
        let flags = Flags()

        let consumer = Task {
            for await state in session.states {
                if case .asking(let question) = state {
                    // Nobody answers a question here: end the run, say so.
                    emit(CommandDriveTrace.event("ask_unanswered", tMs: elapsed(), ["question": question]))
                    flags.unanswered = true
                    await session.stop(.userStopped)
                    continue
                }
                emit(CommandDriveTrace.line(state, tMs: elapsed()))
                if case .confirming(let question) = state {
                    let approved = args.answers(confirm: question)
                    emit(CommandDriveTrace.confirmDecision(question: question, approved: approved, tMs: elapsed()))
                    await session.answerConfirm(approved)
                }
            }
        }
        let timer = Task {
            try await Task.sleep(nanoseconds: UInt64(args.timeout * 1_000_000_000))
            flags.timedOut = true
            emit(CommandDriveTrace.event("timeout", tMs: elapsed(), ["seconds": args.timeout]))
            await session.stop(.userStopped)
        }

        let final = await session.run(request: args.request)
        timer.cancel()
        // Let the consumer print what the run queued before the process exits.
        try? await Task.sleep(nanoseconds: 100_000_000)
        consumer.cancel()
        if flags.timedOut { return CommandDriveTrace.exitTimeout }
        if flags.unanswered { return CommandDriveTrace.exitFailed }
        return CommandDriveTrace.exitCode(for: final)
    }

    private final class Flags: @unchecked Sendable { var timedOut = false, unanswered = false }
}
