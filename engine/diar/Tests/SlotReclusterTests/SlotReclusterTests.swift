import Foundation
import Testing
@testable import SlotRecluster

/// A made-up recording: segments of known speakers on known slots, and an embedder that returns the speaker's own
/// direction (plus a little deterministic noise) for any range inside one of the segments. No model is involved, so
/// what these tests see is the rule, not an engine.
private struct Meeting {
    struct Seg { var slot: Int; var start: Double; var end: Double; var speaker: Int }
    var segs: [Seg]
    let dim = 24

    var spans: [SlotRecluster.Span] {
        segs.map { .init(slot: $0.slot, start: $0.start, end: $0.end) }
    }

    func direction(_ speaker: Int) -> [Float] {
        var v = [Float](repeating: 0, count: dim)
        v[speaker % dim] = 1
        return v
    }

    func speaker(at t: Double) -> Int? { segs.first { $0.start <= t && t < $0.end }?.speaker }

    var embed: SlotRecluster.Embed {
        { ranges in
            ranges.enumerated().map { n, r in
                var v = direction(speaker(at: (r.lowerBound + r.upperBound) / 2)!)
                for i in 0..<dim { v[i] += 0.03 * Float(sin(Double(n * 31 + i * 7))) }   // reproducible noise
                return v
            }
        }
    }

    /// The true speakers of the segments an output segment lies in (midpoint).
    func truth(of s: SlotRecluster.Segment) -> Int { speaker(at: (s.start + s.end) / 2)! }
}

/// `n` back-to-back 6 s segments for speaker `who` on `slot`, from `start`.
private func turns(_ slot: Int, _ who: Int, from start: Double, count n: Int = 4) -> [Meeting.Seg] {
    (0..<n).map { .init(slot: slot, start: start + Double($0) * 7, end: start + Double($0) * 7 + 6, speaker: who) }
}

/// What a diarization says about a meeting: the speakers it found, and how many of the true speakers each of them mixes.
private func report(_ m: Meeting, _ out: SlotRecluster.Outcome) -> (speakers: Int, mixed: Int) {
    var truths: [Int: Set<Int>] = [:]
    for s in out.segments { truths[s.speaker, default: []].insert(m.truth(of: s)) }
    return (truths.count, truths.values.filter { $0.count > 1 }.count)
}

@Suite struct SlotReclusterTests {
    /// Twelve voices on eight slots: slots 0-3 are shared by two people each, slots 4-7 hold one. The head is saturated
    /// (all eight slots in use), so the shared slots are split and no output speaker mixes two people. This is the
    /// "more than 8 voices are not collapsed into 8" case, the one a unit test of the timeline cannot see.
    /// Mutation: SlotRecluster.split, `while k <= ...` -> `while false` (or SlotRecluster.Settings() with maxClusters 1) -> RED (8 speakers, 4 mixed).
    @Test func moreThanEightVoicesAreNotCollapsedIntoEight() async throws {
        var segs: [Meeting.Seg] = []
        for slot in 0..<4 {
            segs += turns(slot, slot, from: Double(slot) * 40)
            segs += turns(slot, 8 + slot, from: 400 + Double(slot) * 40)
        }
        for slot in 4..<8 { segs += turns(slot, slot, from: Double(slot) * 40) }
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(out.saturated)
        let r = report(m, out)
        #expect(r.speakers == 12)
        #expect(r.mixed == 0)
    }

    /// A slot with five people in it (a 14-speaker council meeting has one): the split goes past eDIAR's 4 clusters.
    @Test func aSlotSharedByFivePeopleIsSplitIntoFive() async throws {
        var segs: [Meeting.Seg] = []
        for who in 0..<5 { segs += turns(0, who, from: Double(who) * 40) }
        for slot in 1..<8 { segs += turns(slot, 10 + slot, from: 300 + Double(slot) * 40) }
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        let r = report(m, out)
        #expect(r.speakers == 12)
        #expect(r.mixed == 0)
    }

    /// The head is not saturated (six slots): a slot is never split, even one that holds two clearly different voices.
    /// That is eDIAR's gate and the no-regression guarantee for meetings that fit the slots (AMI-sized ones). Labels can
    /// still change in such a meeting, but only by merging (see the merge tests below), never by splitting.
    /// Mutation: SlotRecluster.cluster, `if saturated {` -> `if true {` -> RED (the shared slot is split, 7 speakers).
    @Test func aMeetingThatFitsTheSlotsIsNotSplit() async throws {
        var segs = turns(0, 0, from: 0) + turns(0, 1, from: 40)   // two people share slot 0
        for slot in 1..<6 { segs += turns(slot, 10 + slot, from: 100 + Double(slot) * 40) }
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(!out.saturated)
        #expect(report(m, out).speakers == 6)
    }

    /// One person on a slot of a saturated head: k-means still finds two clusters in the noise, their centroids are
    /// nearly the same direction (cosine well above 0.6), so the split is refused.
    /// Mutation: SlotRecluster.split, delete the `distinct` guard -> RED (the lone speaker is cut in two).
    @Test func aSlotOfOnePersonIsNotSplit() async throws {
        var segs: [Meeting.Seg] = []
        for slot in 0..<8 { segs += turns(slot, slot, from: Double(slot) * 40, count: 6) }
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(out.saturated)
        #expect(report(m, out).speakers == 8)
    }

    /// A voice that holds under 3 % of its slot (or under 2 s) is not a cluster of its own, whatever its embedding says.
    /// Mutation: SlotRecluster.split, delete the `minClusterShare` clause of the guard -> RED (the 3-segment voice is split off).
    @Test func aVoiceUnderThreePercentOfItsSlotStaysInIt() async throws {
        var segs = turns(0, 0, from: 0, count: 40)            // 240 s
        segs += turns(0, 1, from: 300, count: 1)              // 6 s = 2.4 % of the slot
        for slot in 1..<8 { segs += turns(slot, 10 + slot, from: 400 + Double(slot) * 40) }
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(out.saturated)
        #expect(report(m, out).speakers == 8)
    }

    /// A segment under 1.5 s is not embedded; it takes the label of the nearest embedded unit of its own slot in time,
    /// not of a unit of another slot that happens to be closer.
    @Test func aShortSegmentTakesTheNearestUnitOfItsOwnSlot() async throws {
        var segs = turns(0, 0, from: 0, count: 3) + turns(0, 1, from: 40, count: 3)   // slot 0: person 0, then person 1
        segs.append(.init(slot: 0, start: 24.5, end: 25.3, speaker: 0))               // 0.8 s: after person 0's last turn
        segs.append(.init(slot: 5, start: 25.4, end: 30, speaker: 5))                 // another slot, closer in time
        for slot in 1..<8 where slot != 5 { segs += turns(slot, 10 + slot, from: 100 + Double(slot) * 40) }
        segs += turns(5, 5, from: 400)
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        let short = try #require(out.segments.first { abs($0.start - 24.5) < 1e-6 })
        let before = try #require(out.segments.first { abs($0.end - 6) < 1e-6 })   // person 0's first turn
        #expect(short.speaker == before.speaker)
    }

    /// Every output segment of an embedded slot carries its speaker's centroid embedding, a unit vector, and the
    /// same one on every segment of the speaker: ParseDiarization's Decide reads it for the cosine join. It must not
    /// vanish on a meeting that fits the slots (the 2026-10-30 probe judged an embedding join on such files).
    @Test func everySegmentCarriesItsSpeakersCentroidEvenWhenNothingIsSplit() async throws {
        let m = Meeting(segs: (0..<3).flatMap { turns($0, $0, from: Double($0) * 40) })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(!out.saturated)
        var bySpeaker: [Int: [Float]] = [:]
        for s in out.segments {
            #expect(s.embedding.count == m.dim)
            #expect(abs(SlotRecluster.dot(s.embedding, s.embedding) - 1) < 1e-4)
            if let seen = bySpeaker[s.speaker] { #expect(seen == s.embedding) }
            bySpeaker[s.speaker] = s.embedding
        }
        #expect(bySpeaker.count == 3)
    }

    /// Spans with nothing long enough to embed come back as one speaker per slot, with no embedding and no call to the
    /// embedder.
    @Test func nothingLongEnoughToEmbedIsOneSpeakerPerSlot() async throws {
        let spans: [SlotRecluster.Span] = [.init(slot: 2, start: 0, end: 1), .init(slot: 5, start: 2, end: 2.9), .init(slot: 2, start: 4, end: 4.8)]
        let out = try await SlotRecluster.run(spans: spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: { _ in Issue.record("embedder called"); return [] })
        #expect(out.units == 0)
        #expect(out.speakers == 2)
        #expect(out.segments.allSatisfy { $0.embedding.isEmpty })
        #expect(out.segments.map { [$0.start, $0.end] } == [[0, 1], [2, 2.9], [4, 4.8]])
    }

    @Test func anEmbedderThatAnswersWithTheWrongCountIsAnError() async {
        let spans: [SlotRecluster.Span] = [.init(slot: 0, start: 0, end: 10)]
        await #expect(throws: SlotRecluster.SplitError.embeddingCount(asked: 1, got: 0)) {
            _ = try await SlotRecluster.run(spans: spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: { _ in [] })
        }
    }

    @Test func aLongSegmentIsEmbeddedInPiecesOfAtMostTenSeconds() {
        let units = SlotRecluster.units(for: [.init(slot: 3, start: 0, end: 25), .init(slot: 3, start: 30, end: 31.49)],
                                    settings: SlotRecluster.Settings())
        #expect(units.count == 3)   // 25 s -> 3 pieces of 8.33 s; 1.49 s is too short
        #expect(units.allSatisfy { $0.seconds <= 10 && $0.slot == 3 })
        #expect(abs(units[0].end - units[1].start) < 1e-9 && abs(units[2].end - 25) < 1e-9)
    }

    /// The k-means primitive on a hand-checkable case: three vectors near 0 degrees and three near 90 degrees.
    @Test func sphericalKMeansSeparatesTwoDirections() {
        let x: [[Float]] = [[1, 0.1], [1, -0.1], [1, 0.05], [0.05, 1], [-0.1, 1], [0.1, 1]].map { SlotRecluster.normalized($0) }
        let (labels, centres) = SlotRecluster.sphericalKMeans(x, k: 2)
        #expect(labels == [0, 0, 0, 1, 1, 1])
        #expect(SlotRecluster.dot(centres[0], centres[1]) < 0.2)
    }

    /// One person the head gave two slots (a false split, like the 319 s second slot of a three-person podcast) is one
    /// voice again, while two different people on two slots stay two. The head is NOT saturated here (five slots): the
    /// merge does not depend on the split's gate.
    /// Mutation: SlotRecluster.cluster, return `labels` instead of `merge(labels, ...)` -> RED (4 speakers).
    @Test func aPersonWithTwoSlotsIsOneVoiceAgain() async throws {
        var segs = turns(0, 0, from: 0, count: 8) + turns(1, 0, from: 100, count: 3)   // person 0 on slots 0 and 1
        segs += turns(2, 1, from: 200) + turns(3, 2, from: 300) + turns(4, 3, from: 400)
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(!out.saturated)
        let r = report(m, out)
        #expect(r.speakers == 4)
        #expect(r.mixed == 0)
        let first = try #require(out.segments.first { abs($0.start - 0) < 1e-6 })
        let second = try #require(out.segments.first { abs($0.start - 100) < 1e-6 })
        #expect(first.speaker == second.speaker)
    }

    /// The merge is by cosine of the centroids: orthogonal voices are never merged, however many slots they share out.
    @Test func differentPeopleOnDifferentSlotsAreNeverMerged() async throws {
        let m = Meeting(segs: (0..<7).flatMap { turns($0, $0, from: Double($0) * 40) })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(report(m, out).speakers == 7)
    }

    /// Two DIFFERENT real people on two slots of a meeting that fits the slots are not merged, even when their voices
    /// are alike (cosine 0.5, the high end of what different speakers reach): the merge is by cosine of the centroids and
    /// stops at 0.7. Mutation: Settings.mergeCosine default 0.7 -> 0.4 -> RED (the two alike voices become one).
    @Test func twoAlikeButDifferentPeopleOnTwoSlotsStayTwo() async throws {
        struct Alike {
            let segs: [Meeting.Seg]
            func embed(_ ranges: [Range<Double>]) -> [[Float]] {
                ranges.map { r in
                    let who = segs.first { $0.start <= (r.lowerBound + r.upperBound) / 2 && (r.lowerBound + r.upperBound) / 2 < $0.end }!.speaker
                    // person 0 = (1, 0); person 1 = (0.5, 0.866): unit vectors, cosine 0.5
                    return who == 0 ? [1, 0, 0] : [0.5, 0.866, 0]
                }
            }
        }
        let segs = turns(0, 0, from: 0) + turns(1, 1, from: 100)
        let a = Alike(segs: segs)
        let out = try await SlotRecluster.run(spans: segs.map { .init(slot: $0.slot, start: $0.start, end: $0.end) }, slotCount: 8,
                                              settings: SlotRecluster.Settings(), embed: { a.embed($0) })
        #expect(!out.saturated)
        #expect(out.speakers == 2)
    }

    /// One stray slot of a few seconds on a long meeting does not saturate the head: eDIAR counts a slot in use at 2 s of
    /// its 90 s window; over a whole meeting the same bar is 3 % of the speech as well. Seven real slots plus a 6 s one
    /// on a long recording: not saturated, so the slot that holds two people is not split.
    /// Mutation: SlotRecluster.cluster, drop `&& seconds >= settings.minClusterShare * total` -> RED (saturated, 9 speakers).
    @Test func aStraySlotOfFewSecondsDoesNotSaturateTheHead() async throws {
        var segs = turns(0, 0, from: 0, count: 30) + turns(0, 1, from: 300, count: 30)   // two people on slot 0
        for slot in 1..<7 { segs += turns(slot, 10 + slot, from: 600 + Double(slot) * 200, count: 30) }
        segs += turns(7, 20, from: 2000, count: 1)                                       // 6 s on the eighth slot
        let m = Meeting(segs: segs.sorted { $0.start < $1.start })
        let out = try await SlotRecluster.run(spans: m.spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: m.embed)
        #expect(!out.saturated)
        #expect(report(m, out).speakers == 8)   // slot 0 stays one voice: 6 slots of one person + slot 0 + the stray one
    }

    /// An embedder that returns a NaN, an infinity or a vector of another length is an error, not an input: clustering it
    /// would give a confident wrong answer.
    @Test func unusableEmbeddingsAreRefused() async {
        let spans: [SlotRecluster.Span] = [.init(slot: 0, start: 0, end: 10), .init(slot: 0, start: 20, end: 30)]
        for bad in [[[1, 0], [.nan, 0]], [[1, 0], [.infinity, 0]], [[1, 0], [1, 0, 0]], [[1, 0], []]] as [[[Float]]] {
            await #expect(throws: SlotRecluster.SplitError.badEmbedding(index: 1)) {
                _ = try await SlotRecluster.run(spans: spans, slotCount: 8, settings: SlotRecluster.Settings(), embed: { _ in bad })
            }
        }
    }
}
