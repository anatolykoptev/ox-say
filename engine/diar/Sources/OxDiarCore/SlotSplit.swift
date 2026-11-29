import Foundation
import SlotRecluster

/// ox-diar's use of the SlotRecluster module (the eDIAR rules, see its header): Nemotron's exclusive timeline in, the same
/// timeline with speakers and voiceprints out. The module knows no ox-diar types; this is the whole seam.
public enum SlotSplit {
    public struct Outcome {
        public var segments: [RawSegment]
        public var units: Int
        public var saturated: Bool
    }

    public static func run(spans: [Timeline.Span], settings: SlotRecluster.Settings, embed: SlotRecluster.Embed) async throws -> Outcome {
        let timeline = spans.map { SlotRecluster.Span(slot: $0.slot, start: Double($0.startFrame) / 100, end: Double($0.endFrame) / 100) }
        let out = try await SlotRecluster.run(spans: timeline, slotCount: Timeline.slots, settings: settings, embed: embed)
        return Outcome(
            segments: out.segments.map { RawSegment(start: $0.start, end: $0.end, speaker: "V\($0.speaker)", embedding: $0.embedding) },
            units: out.units, saturated: out.saturated)
    }
}
