import AppKit
import DictationCore

// Headless command-mode driver: the production session (CommandBackendFactory.make: same executor, confirm policy,
// focus gate and takeover detector) without the menu bar, the pill or a microphone. One JSON line per session state
// goes to stdout; the exit code is 0 done, 1 stopped/failed/refused, 2 usage, 3 timeout. It acts on the real screen,
// and a real person's input stops the run, as in the app. Usage and trace shape: DictationCore/CommandDriveArgs.swift.
//   OxSayDictation --command-drive [--daemon http://127.0.0.1:8195] [--timeout 120] [--confirm no|yes] [--trace] [--speak] "<request>"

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
        // Silent unless --speak: the same router and speaker the app uses, with its own player.
        let voice = args.speak ? await Self.makeSpeech(daemon: args.daemon) : nil
        let speech = voice?.router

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
                if let speech { await MainActor.run { speech.route(state) } }
                if case .confirming = state { await session.answerConfirm(args.confirm) }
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
        // The process ends with the run: let the last line finish (bounded) before it does.
        if let voice { await Self.drain(voice.speaker, upTo: 30) }
        if flags.timedOut { return CommandDriveTrace.exitTimeout }
        if flags.unanswered { return CommandDriveTrace.exitFailed }
        return CommandDriveTrace.exitCode(for: final)
    }

    @MainActor
    private static func makeSpeech(daemon: URL?) -> (router: CommandSpeechRouter, speaker: CommandSpeaker) {
        let base = daemon ?? DaemonAddress.url(agentPlist: try? Data(contentsOf: DaemonAddress.agentPlist))
        let speaker = CommandSpeaker(client: SpeechClient(baseURL: base), player: AudioPlayer(), voice: { text in
            let defaults = UserDefaults.standard
            return VoicePick.voice(for: text, russian: defaults.string(forKey: DictationSettings.speakVoiceRUKey),
                                   english: defaults.string(forKey: DictationSettings.speakVoiceENKey))
        })
        return (CommandSpeechRouter(speaker: speaker, enabled: { true }, secure: { CommandWorld().speechIsSecure }), speaker)
    }

    private static func drain(_ speaker: CommandSpeaker, upTo seconds: Int) async {
        for _ in 0..<(seconds * 10) {
            if await !speaker.isBusy { return }
            try? await Task.sleep(nanoseconds: 100_000_000)
        }
        await MainActor.run { speaker.stop() }
    }

    private final class Flags: @unchecked Sendable { var timedOut = false, unanswered = false }
}
