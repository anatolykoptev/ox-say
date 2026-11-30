import Foundation
import SlotRecluster

/// ox-diar's use of the SlotRecluster module (the eDIAR rules, see its header): Nemotron's exclusive timeline in, the same
/// timeline with speakers and voiceprints out. The module knows no ox-diar types; this is the whole seam.
///
/// The step is an improvement over a timeline that is already an answer, so its failure never costs the answer: an embedder
/// that throws, or returns an unusable vector, leaves Nemotron's own labels (one speaker per slot, no embeddings), says why
/// in `skipped`, and is not retried (a retry of a failing embedder fails again after a full second run of the model).
public enum SlotSplit {
    public struct Outcome {
        public var segments: [RawSegment]
        public var units: Int
        public var saturated: Bool
        /// Why the split was skipped (the error), nil when it ran.
        public var skipped: String?
    }

    public static func run(spans: [Timeline.Span], settings: SlotRecluster.Settings, embed: SlotRecluster.Embed) async -> Outcome {
        let timeline = spans.map { SlotRecluster.Span(slot: $0.slot, start: Double($0.startFrame) / 100, end: Double($0.endFrame) / 100) }
        do {
            let out = try await SlotRecluster.run(spans: timeline, slotCount: Timeline.slots, settings: settings, embed: embed)
            return Outcome(
                segments: out.segments.map { RawSegment(start: $0.start, end: $0.end, speaker: "V\($0.speaker)", embedding: $0.embedding) },
                units: out.units, saturated: out.saturated, skipped: nil)
        } catch {
            return Outcome(segments: Timeline.raw(spans), units: 0, saturated: false, skipped: error.localizedDescription)
        }
    }
}
