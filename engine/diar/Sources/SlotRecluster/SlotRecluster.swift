// SPDX-License-Identifier: Apache-2.0
//
// SlotRecluster: give the speakers of a slot-limited end-to-end diarizer back their identities.
//
// An end-to-end diarizer with a fixed number of output slots (NVIDIA's Nemotron 3 Diarization has 8) shares a slot between
// several people on a meeting with more people than slots. This module takes the diarizer's timeline (who-speaks-when per
// slot) and a way to embed time ranges of the recording, and splits each slot into the voices its segments fall into.
//
// The split rules are eDIAR's (arXiv 2611.18529; code Apache-2.0, github.com/KyuDan1/eDIAR), which puts WeSpeaker
// ResNet34-LM embeddings and spherical e-means on the same Nemotron head, with no retraining:
//  - slots are split only when the head is saturated. eDIAR's definition (SlotEMeansDiarizer.fit_predict in its
//    emeans_diar/clustering.py): the number of slots with at least 2 s of activity in its 90 s window is the number of slots
//    (`sat_slots = 8`). Here the window is the whole meeting, where 2 s says nothing (one stray slot of a few seconds would
//    switch splitting on for a two-hour meeting), so a slot counts as in use at `minClusterSeconds` AND `minClusterShare`
//    of the meeting's speech, the same bar a cluster must clear (2 s of eDIAR's 90 s window is 2.2 %, its sub-cluster bar 3 %);
//  - an unsaturated meeting's slots are therefore never split: the head's own labelling stands, whatever the embeddings say;
//  - a saturated head's slot is split by spherical k-means into k = 2, 3, ... clusters, as many as satisfy: pairwise cosine
//    between the clusters' centroids below `maxCosine` (eDIAR: 0.6), and every cluster holding at least `minClusterSeconds`
//    (eDIAR: 2 s) and `minClusterShare` (eDIAR: 3 %) of the slot's speech.
// Not in eDIAR: after the split, clusters whose centroids have a cosine of `mergeCosine` or more are one voice, whatever their
// slots. A person the head gave two slots (a false split of one speaker, which eDIAR leaves) comes back together. This runs on
// EVERY meeting, saturated or not, so an unsaturated meeting keeps its slots as voices only where the embeddings say they are
// different people; it can merge, never split.
// Other differences from eDIAR: it runs once over the whole finished meeting instead of in a 90 s streaming window (whose
// slot-anchored ids drift on long meetings with short turns), so one slot can hold more people than eDIAR's limit of 4 clusters
// (`maxClusters`, default 8); a segment too short to embed takes the label of the nearest embedded segment of its slot; a long
// segment is cut into pieces of at most `maxUnitSeconds`, each embedded on its own.
//
// No model, file or network is touched here: embeddings come from the caller's `Embed` closure, so the whole step runs
// on made-up vectors in a unit test. Foundation and Accelerate only.

import Accelerate
import Foundation

public enum SlotRecluster {
    public struct Settings: Equatable, Sendable {
        /// Clusters of one slot must have pairwise centroid cosine below this for the split to be accepted (eDIAR: 0.6).
        public var maxCosine: Float
        /// Every cluster of an accepted split holds at least this many seconds of the slot's speech (eDIAR: 2 s) ...
        public var minClusterSeconds: Double
        /// ... and at least this share of it (eDIAR: 3 %).
        public var minClusterShare: Double
        /// The most clusters one slot is split into (eDIAR: 4, for its 90 s window).
        public var maxClusters: Int
        /// Clusters whose duration-weighted centroids have a cosine of at least this are merged into one voice (not eDIAR).
        /// Measured on 27 labelled recordings (the ox-diar-eval tool's `slotcos` script re-runs it): centroids of different
        /// speakers on different slots reach 0.585 (188 pairs of slots of 20 s or more), the same speaker on two slots is at
        /// 0.75 and 0.96; 0.7 sits in the gap and the results do not move between 0.6 and 0.8.
        public var mergeCosine: Float
        /// A segment shorter than this has no embedding of its own.
        public var minUnitSeconds: Double
        /// A longer segment is cut into equal pieces of at most this long.
        public var maxUnitSeconds: Double

        public init(maxCosine: Float = 0.6, minClusterSeconds: Double = 2, minClusterShare: Double = 0.03,
                    maxClusters: Int = 8, mergeCosine: Float = 0.7, minUnitSeconds: Double = 1.5, maxUnitSeconds: Double = 10) {
            self.maxCosine = maxCosine
            self.minClusterSeconds = minClusterSeconds
            self.minClusterShare = minClusterShare
            self.maxClusters = maxClusters
            self.mergeCosine = mergeCosine
            self.minUnitSeconds = minUnitSeconds
            self.maxUnitSeconds = maxUnitSeconds
        }
    }

    /// One segment of the diarizer's timeline: a slot speaking from `start` to `end` seconds. Spans must not overlap.
    public struct Span: Equatable, Sendable {
        public var slot: Int
        public var start: Double
        public var end: Double
        public init(slot: Int, start: Double, end: Double) { self.slot = slot; self.start = start; self.end = end }
    }

    /// A segment of the answer: `speaker` numbers the voices 0..<speakers by first appearance; `embedding` is that voice's
    /// centroid (a unit vector), empty for a slot with nothing long enough to embed.
    public struct Segment: Equatable, Sendable {
        public var start: Double
        public var end: Double
        public var speaker: Int
        public var embedding: [Float]
    }

    /// One piece of one segment that gets an embedding.
    public struct Unit: Equatable {
        public var slot: Int
        public var start: Double
        public var end: Double
        public var seconds: Double { end - start }
    }

    /// Embeds time ranges of the recording, one raw vector per range, in order.
    public typealias Embed = ([Range<Double>]) async throws -> [[Float]]

    public struct Outcome {
        public var segments: [Segment]
        /// Units embedded, whether the head was saturated (every slot in use, the gate of the split), and the voices found.
        public var units: Int
        public var saturated: Bool
        public var speakers: Int
    }

    public enum SplitError: Error, Equatable {
        case embeddingCount(asked: Int, got: Int)
        /// A vector with a NaN or infinite value, or of another length than the first: the embedder is broken, and
        /// clustering it would give a confident wrong answer.
        case badEmbedding(index: Int)
    }

    /// The pieces to embed: every segment of `minUnitSeconds` or more, cut into equal pieces of at most `maxUnitSeconds`.
    public static func units(for spans: [Span], settings: Settings) -> [Unit] {
        var out: [Unit] = []
        for span in spans {
            let start = span.start
            let end = span.end
            guard end - start >= settings.minUnitSeconds else { continue }
            let n = max(1, Int(((end - start) / settings.maxUnitSeconds).rounded(.up)))
            for k in 0..<n {
                out.append(Unit(slot: span.slot, start: start + (end - start) * Double(k) / Double(n),
                                end: start + (end - start) * Double(k + 1) / Double(n)))
            }
        }
        return out
    }

    /// The whole step: the timeline in, the same timeline with speakers as clusters of voice (and a centroid embedding
    /// on every segment of an embedded slot) out. A timeline with nothing long enough to embed comes back with one
    /// speaker per slot and no embeddings.
    /// `slotCount` is the diarizer's number of output slots (8 for Nemotron 3): the head is saturated when that many are in use.
    public static func run(spans: [Span], slotCount: Int, settings: Settings, embed: Embed) async throws -> Outcome {
        let units = units(for: spans, settings: settings)
        var vectors: [[Float]] = []
        let batch = 256
        var from = 0
        while from < units.count {
            let part = units[from..<min(from + batch, units.count)]
            let got = try await embed(part.map { $0.start..<$0.end })
            guard got.count == part.count else { throw SplitError.embeddingCount(asked: part.count, got: got.count) }
            vectors += got
            from += batch
        }
        for (i, v) in vectors.enumerated() where v.count != vectors[0].count || v.isEmpty || !v.allSatisfy(\.isFinite) {
            throw SplitError.badEmbedding(index: i)
        }
        let (labels, saturated) = cluster(units: units, vectors: vectors, slotCount: slotCount, settings: settings)
        let segments = assemble(spans: spans, units: units, vectors: vectors, labels: labels)
        return Outcome(segments: segments, units: units.count, saturated: saturated, speakers: Set(segments.map(\.speaker)).count)
    }

    /// A cluster label per unit, and whether the head was saturated. Without saturation a slot is one cluster.
    static func cluster(units: [Unit], vectors: [[Float]], slotCount: Int, settings: Settings) -> (labels: [Int], saturated: Bool) {
        let unit = vectors.map(normalized)
        var bySlot: [Int: [Int]] = [:]
        for (i, u) in units.enumerated() { bySlot[u.slot, default: []].append(i) }
        let total = units.reduce(0.0) { $0 + $1.seconds }
        let inUse = bySlot.filter {
            let seconds = $0.value.reduce(0.0) { $0 + units[$1].seconds }
            return seconds >= settings.minClusterSeconds && seconds >= settings.minClusterShare * total
        }.count
        let saturated = inUse >= slotCount
        var labels = [Int](repeating: 0, count: units.count)
        var next = 0
        for slot in bySlot.keys.sorted() {
            let members = bySlot[slot]!
            var best = [Int](repeating: 0, count: members.count)
            var bestK = 1
            if saturated {
                (best, bestK) = split(members.map { unit[$0] }, seconds: members.map { units[$0].seconds }, settings: settings)
            }
            for (m, l) in zip(members, best) { labels[m] = next + l }
            next += bestK
        }
        return (merge(labels, unit: unit, units: units, cosine: settings.mergeCosine), saturated)
    }

    /// Merges the two clusters whose duration-weighted centroids have the highest cosine while it is `cosine` or more,
    /// re-computing the merged centroid each time; the labels come back dense, by first appearance.
    static func merge(_ labels: [Int], unit: [[Float]], units: [Unit], cosine: Float) -> [Int] {
        var labels = labels
        while true {
            let ids = Set(labels).sorted()
            guard ids.count > 1 else { break }
            let centres = ids.map { id -> [Float] in
                let idx = labels.indices.filter { labels[$0] == id }
                return centroid(of: idx.map { unit[$0] }, weights: idx.map { units[$0].seconds })
            }
            var best: Float = -.infinity
            var pair = (0, 0)
            for a in 0..<ids.count { for b in (a + 1)..<ids.count {
                let c = dot(centres[a], centres[b])
                if c > best { best = c; pair = (ids[a], ids[b]) }
            } }
            guard best >= cosine else { break }
            labels = labels.map { $0 == pair.1 ? pair.0 : $0 }
        }
        var dense: [Int: Int] = [:]
        return labels.map { l in
            if dense[l] == nil { dense[l] = dense.count }
            return dense[l]!
        }
    }

    /// The largest k (2...maxClusters) whose spherical k-means clusters are all distinct and big enough; 1 when k = 2 is
    /// not. k grows while the split holds and stops at the first k that breaks a rule, like eDIAR's e-means.
    static func split(_ x: [[Float]], seconds: [Double], settings: Settings) -> (labels: [Int], k: Int) {
        var best = [Int](repeating: 0, count: x.count)
        var bestK = 1
        let total = seconds.reduce(0, +)
        var k = 2
        while k <= min(settings.maxClusters, x.count) {
            let (labels, centres) = sphericalKMeans(x, k: k)
            var secs = [Double](repeating: 0, count: k)
            for (l, s) in zip(labels, seconds) { secs[l] += s }
            guard secs.allSatisfy({ $0 >= settings.minClusterSeconds && $0 >= settings.minClusterShare * total }) else { break }
            var distinct = true
            for a in 0..<k { for b in (a + 1)..<k where dot(centres[a], centres[b]) >= settings.maxCosine { distinct = false } }
            guard distinct else { break }
            (best, bestK) = (labels, k)
            k += 1
        }
        return (best, bestK)
    }

    /// Spherical k-means on unit vectors, deterministic: the first centre is the vector nearest the mean direction, each
    /// next one the vector farthest from the chosen ones; a tie goes to the lower index; an empty cluster keeps its centre.
    static func sphericalKMeans(_ x: [[Float]], k: Int, iterations: Int = 30) -> (labels: [Int], centres: [[Float]]) {
        let mean = normalized(columnSum(x))
        var chosen = [argmax(x.indices) { dot(x[$0], mean) }]
        while chosen.count < k {
            let pool = chosen.map { x[$0] }
            chosen.append(argmax(x.indices.filter { !chosen.contains($0) }) { -nearest(x[$0], pool) })
        }
        var centres = chosen.map { x[$0] }
        var labels = [Int](repeating: 0, count: x.count)
        for round in 0..<iterations {
            let assigned = x.map { v in argmax(centres.indices) { dot(v, centres[$0]) } }
            if round > 0 && assigned == labels { break }
            labels = assigned
            for j in 0..<k {
                let members = x.indices.filter { labels[$0] == j }.map { x[$0] }
                if !members.isEmpty { centres[j] = normalized(columnSum(members)) }
            }
        }
        return (labels, centres)
    }

    /// Segments of the timeline with their speakers. A span is cut where its pieces change label; a span with no embedded
    /// piece takes the nearest embedded unit of its slot; a slot with no embedded unit stays one speaker.
    static func assemble(spans: [Span], units: [Unit], vectors: [[Float]], labels: [Int]) -> [Segment] {
        var members: [Int: [Int]] = [:]
        for (i, l) in labels.enumerated() { members[l, default: []].append(i) }
        var centroids: [Int: [Float]] = [:]
        for (l, idx) in members {
            centroids[l] = centroid(of: idx.map { vectors[$0] }, weights: idx.map { units[$0].seconds })
        }
        var raw: [(start: Double, end: Double, label: Int)] = []
        var spare: [Int: Int] = [:]   // slot -> label for a slot with no embedded unit
        let spareBase = (labels.max() ?? -1) + 1
        for span in spans {
            let inside = units.indices.filter { units[$0].slot == span.slot && units[$0].start >= span.start - 1e-9 && units[$0].end <= span.end + 1e-9 }
            if inside.isEmpty {
                let probe = Unit(slot: span.slot, start: span.start, end: span.end)
                let near = units.indices.filter { units[$0].slot == span.slot }
                    .min(by: { gap(units[$0], probe) < gap(units[$1], probe) })
                if let j = near {
                    raw.append((span.start, span.end, labels[j]))
                } else {
                    let id = spare[span.slot] ?? spareBase + spare.count
                    spare[span.slot] = id
                    raw.append((span.start, span.end, id))
                }
                continue
            }
            var runStart = span.start
            for (k, i) in inside.enumerated() {
                let last = k == inside.count - 1
                if last || labels[inside[k + 1]] != labels[i] {
                    raw.append((runStart, last ? span.end : units[i].end, labels[i]))
                    runStart = last ? span.end : units[i].end
                }
            }
        }
        var number: [Int: Int] = [:]   // label -> speaker, by first appearance
        return raw.map { r in
            if number[r.label] == nil { number[r.label] = number.count }
            return Segment(start: r.start, end: r.end, speaker: number[r.label]!, embedding: centroids[r.label] ?? [])
        }
    }

    /// Seconds between two ranges, 0 when they touch or overlap.
    static func gap(_ a: Unit, _ b: Unit) -> Double { max(0, max(a.start - b.end, b.start - a.end)) }

    static func dot(_ a: [Float], _ b: [Float]) -> Float {
        var d: Float = 0
        vDSP_dotpr(a, 1, b, 1, &d, vDSP_Length(min(a.count, b.count)))
        return d
    }

    /// The first index with the greatest score (a tie goes to the lower index).
    static func argmax<S: Sequence>(_ indices: S, _ score: (Int) -> Float) -> Int where S.Element == Int {
        var best = -1
        var bestScore = -Float.infinity
        for i in indices {
            let s = score(i)
            if best < 0 || s > bestScore { best = i; bestScore = s }
        }
        return best
    }

    /// The largest cosine similarity between `v` and any of `others`.
    static func nearest(_ v: [Float], _ others: [[Float]]) -> Float { others.map { dot(v, $0) }.max() ?? -1 }

    static func columnSum(_ x: [[Float]]) -> [Float] {
        guard let width = x.first?.count else { return [] }
        var sum = [Float](repeating: 0, count: width)
        for v in x { for i in 0..<width { sum[i] += v[i] } }
        return sum
    }

    /// `v` scaled to unit length; a zero vector stays zero.
    static func normalized(_ v: [Float]) -> [Float] {
        let norm = dot(v, v).squareRoot()
        return norm > 0 ? v.map { $0 / norm } : v
    }

    /// The mean of the unit-length vectors weighted by seconds, as a unit-length vector.
    static func centroid(of vectors: [[Float]], weights: [Double]) -> [Float] {
        guard let width = vectors.first?.count, width > 0 else { return [] }
        var sum = [Double](repeating: 0, count: width)
        for (n, v) in vectors.enumerated() {
            let u = normalized(v)
            for i in 0..<width { sum[i] += Double(u[i]) * weights[n] }
        }
        var total = 0.0
        for x in sum { total += x * x }
        total = total.squareRoot()
        return total > 0 ? sum.map { Float($0 / total) } : sum.map { Float($0) }
    }
}
