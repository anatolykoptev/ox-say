import Foundation
import os

private let speakerLog = Logger(subsystem: "io.github.anatolykoptev.ox-say.dictation", category: "command")

/// The sound side of the speak feature as the speaker uses it: the app's `AudioPlayer` conforms.
public protocol CommandClipPlayer: AnyObject {
    /// Counts the clips started, so a speaker can tell whether the clip that sounds is still its own.
    var serial: Int { get }
    var isActivelyPlaying: Bool { get }
    /// Stops what plays and starts the clip; throws when it cannot sound.
    func play(wav: Data) throws
    func stop()
}

/// Reads command-mode lines aloud through the speak feature's own pieces: `SpeechClient.speak` for the audio and the
/// app's `AudioPlayer` (a `CommandClipPlayer`) for the sound, the same two calls `AppDelegate.speakRequest` makes. It has no pill and raises no
/// notice (the command pill is the run's face, and a daemon that is down must not nag on every line); a failure is one
/// log line with no text in it.
///
/// One line at a time: a new one cancels the request of the last and stops its clip. Nothing is kept: the task and the
/// clip's id are dropped when speech ends, the audio bytes live only in the player until the clip finishes, and an idle
/// speaker holds no task, timer or observer.
@MainActor
public final class CommandSpeaker: CommandSpeaking {
    private let client: SpeechClient
    private let player: CommandClipPlayer
    private let voice: (String) -> String?
    private let allowed: () -> Bool
    private let beforePlay: () -> Void
    private var task: Task<Void, Never>?
    /// Moves on every speak and stop: the answer of a request that was left behind is dropped.
    private var generation = 0
    /// The player's `serial` of the clip this speaker started; another feature's clip never matches it.
    private var clip: Int?

    /// - Parameters:
    ///   - voice: the stored pick for the text's script (the speak feature's `VoicePick`).
    ///   - allowed: false while the daemon must not get new work (an update installing).
    ///   - beforePlay: ends what else sounds or waits on the shared player, as a new speak request does.
    public init(client: SpeechClient, player: CommandClipPlayer, voice: @escaping (String) -> String?,
         allowed: @escaping () -> Bool = { true }, beforePlay: @escaping () -> Void = {}) {
        self.client = client
        self.player = player
        self.voice = voice
        self.allowed = allowed
        self.beforePlay = beforePlay
    }

    public func speak(_ text: String) {
        stop()
        guard allowed() else { return }
        let mine = generation
        let voice = voice(text)
        task = Task { [client] in
            let wav: Data
            do {
                wav = try await client.speak(text, voice: voice)
            } catch {
                guard mine == generation, !Task.isCancelled else { return }
                task = nil
                speakerLog.error("command speech failed: \(LogDetail.publicText(error), privacy: .public)")
                return
            }
            guard mine == generation, !Task.isCancelled else { return }
            task = nil
            guard allowed() else { return } // a meeting recording may have started while the audio was made
            beforePlay()
            do {
                try player.play(wav: wav)
                clip = player.serial
            } catch {
                speakerLog.error("command speech playback failed")
            }
        }
    }

    /// A request is in flight or this speaker's clip is sounding.
    public var isBusy: Bool { task != nil || (clip.map { player.serial == $0 } == true && player.isActivelyPlaying) }

    public func stop() {
        generation += 1
        task?.cancel()
        task = nil
        if let clip, player.serial == clip { player.stop() }
        clip = nil
    }
}
