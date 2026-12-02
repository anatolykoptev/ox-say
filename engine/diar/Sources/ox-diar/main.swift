import CoreML
import FluidAudio
import Foundation
import OxDiarCore

// ox-diar <pcm16k-mono-s16le> <out.json> --models DIR   one diarization, then exit
// ox-diar --version
// DIR holds the model sets scripts/fetch-models.sh downloads: nemotron-3-diarization/ and speaker-diarization/. Nothing here touches the
// network: ModelHub.offlineMode makes every download path throw, so a missing model is exit 3, never a fetch.
// Exit codes: OxDiarCore.ExitCode.

func die(_ code: ExitCode, _ message: String) -> Never {
    FileHandle.standardError.write(Data("ox-diar: \(message)\n".utf8))
    exit(code.rawValue)
}

let command = Arguments.parse(Array(CommandLine.arguments.dropFirst()))
switch command {
case .version:
    print(Pins.versionLine)
    exit(ExitCode.ok.rawValue)
case .usage(let message):
    die(.usage, message)
case .diarize(let pcmPath, let outPath, let modelsPath):
    await diarize(pcmPath: pcmPath, outPath: outPath, modelsPath: modelsPath)
}

/// The platform and output gates, then the pipeline, then the JSON answer on disk.
func diarize(pcmPath: String, outPath: String, modelsPath: String) async {
    // Before anything of FluidAudio runs: its BNNS crash on macOS 14 is a crash, not an error.
    let version = Platform.effectiveVersion(
        real: ProcessInfo.processInfo.operatingSystemVersion,
        assume: ProcessInfo.processInfo.environment["OX_DIAR_ASSUME_MACOS"])
    if let why = Platform.refusal(version: version) { die(.unsupportedOS, why) }

    // A missing output directory is a failure now, not after the diarization.
    let outDir = URL(fileURLWithPath: outPath).deletingLastPathComponent().path
    var isDirectory: ObjCBool = false
    guard FileManager.default.fileExists(atPath: outDir, isDirectory: &isDirectory), isDirectory.boolValue else {
        die(.failure, "output directory \(outDir) does not exist")
    }

    // Every download path throws; the models are the files scripts/fetch-models.sh laid out.
    ModelHub.offlineMode = true

    let modelsDir = URL(fileURLWithPath: modelsPath, isDirectory: true)
    let (duration, segments, timing) = await diarizeNemotron(pcmPath: pcmPath, modelsDir: modelsDir)

    let answer = Diarization.make(duration: duration, segments: segments, timing: timing)
    let encoded: Data
    do {
        encoded = try answer.encoded()
    } catch {
        die(.failure, "cannot encode the answer: \(error.localizedDescription)")
    }
    do {
        try encoded.write(to: URL(fileURLWithPath: outPath), options: .atomic)
    } catch {
        die(.failure, "cannot write \(outPath): \(error.localizedDescription)")
    }
}

/// Nemotron 3 fast128 on the Neural Engine over the mapped file, then the speaker-embedding step (SlotSplit) that gives
/// the slots' segments speakers of their own, each with a centroid `embedding`. Each model set has its own marker
/// (`nemotron-3-diarization/.ox-say-revision`; `speaker-diarization/.fluidaudio-revision`, checked by FluidAudio's loader).
func diarizeNemotron(pcmPath: String, modelsDir: URL) async -> (Double, [RawSegment], [String: Double]) {
    let source: MappedPCM16Source
    do {
        source = try MappedPCM16Source(contentsOf: URL(fileURLWithPath: pcmPath))
    } catch PCMError.empty {
        die(.input, "\(pcmPath) holds no audio")
    } catch {
        die(.input, "cannot read \(pcmPath)")
    }
    let duration = Double(source.sampleCount) / 16_000

    // fetch-models.sh writes the revision it fetched into the marker, ours: no loader outside this repo reads it.
    let nemDir = modelsDir.appendingPathComponent("nemotron-3-diarization", isDirectory: true)
    let marker = try? String(contentsOf: nemDir.appendingPathComponent(Pins.nemotronMarker), encoding: .utf8)
    guard marker?.trimmingCharacters(in: .whitespacesAndNewlines) == Pins.nemotronModelsRevision else {
        die(.models, "the Nemotron models in \(nemDir.path) are missing or from another revision (fetch them with scripts/fetch-models.sh)")
    }

    // The load AND the stream sit inside one retry attempt (Pinned.withNemotronUnits): an ANE failure at the
    // first prediction falls back to the CPU, not to exit 1. The phase tag on the error keeps the exit-code
    // contract — a models problem is exit 3, a stream that broke after it exit 1 — and the timings are the
    // successful attempt's own. The stream is Nemotron's timeline, then the speaker-embedding step over it
    // (SlotSplit): both model sets load first, so a Mac missing the embedding set is exit 3 like one missing Nemotron.
    var loadSeconds = 0.0
    var diarizeSeconds = 0.0
    var embedSeconds = 0.0
    let outcome: (value: SlotSplit.Outcome, fellBack: Bool)
    do {
        outcome = try await Pinned.withNemotronUnits(env: ProcessInfo.processInfo.environment) { units in
            let t = Date()
            let models = try await Pinned.loadNemotron(from: nemDir, computeUnits: units)
            let embedder = try await Pinned.loadEmbedding(from: modelsDir, computeUnits: units)
            loadSeconds = Date().timeIntervalSince(t)
            return (models, embedder)
        } stream: { (models, embedder) in
            let t = Date()
            let r = try NemotronEngine.probabilities(source: source, models: models)
            diarizeSeconds = Date().timeIntervalSince(t)
            let spans = Timeline.mergeGaps(Timeline.exclusive(probabilities: r.p, frameCount: r.frames))
            let t2 = Date()
            let split = await SlotSplit.run(spans: spans, settings: Pinned.slotSplit,
                                            embed: Pinned.embedder(embedder, over: source))
            embedSeconds = Date().timeIntervalSince(t2)
            return split
        }
    } catch let phase as NemotronPhaseError {
        switch phase {
        case .load(let error):
            die(phase.exitCode, "cannot load the diarization models from \(modelsDir.path): \(error.localizedDescription)")
        case .stream(let error):
            die(phase.exitCode, "diarization failed: \(error.localizedDescription)")
        }
    } catch {
        die(.failure, "diarization failed: \(error.localizedDescription)")
    }

    var timing = ["load": loadSeconds, "diarize": diarizeSeconds, "embed": embedSeconds,
                  "units": Double(outcome.value.units)]
    if let why = outcome.value.skipped {
        // the answer is Nemotron's own labels, without voiceprints: timing_s is the only record that outlives stderr
        FileHandle.standardError.write(Data("ox-diar: speaker split skipped, keeping Nemotron's labels: \(why)\n".utf8))
        timing["split_skipped"] = 1
    }
    if outcome.fellBack { timing["cpu_fallback"] = 1 }   // ~4x slower; timing_s is the only record that outlives stderr
    let segments = outcome.value.segments
    return (duration, segments, timing)
}
