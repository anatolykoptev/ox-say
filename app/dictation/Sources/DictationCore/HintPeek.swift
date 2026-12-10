import Foundation

/// When the folded plate shows a hint under its row (plan 2026-12-09-plate-card-merge, S2): the newest hint that arrives
/// while the plate is watching is shown for `duration` seconds, then the plate folds back. Pure: the clock is passed in.
struct HintPeek {
    /// How long one hint stays under the row.
    static let duration: TimeInterval = 12

    private var started = false
    private var lastSeq: Int?
    private(set) var since: Date?

    /// The newest hint's `seq` as the plate sees it now. The first look only sets the baseline: hints that were already
    /// there when the plate began to watch (a fold from the card, a recording that was already running) are not new.
    mutating func observe(wants: Bool, newest: Int?, now: Date) {
        guard wants else {
            self = HintPeek()
            return
        }
        guard started else {
            started = true
            lastSeq = newest
            return
        }
        if let newest, newest != lastSeq {
            lastSeq = newest
            since = now
        }
    }

    func isActive(now: Date) -> Bool { since.map { now.timeIntervalSince($0) < Self.duration } ?? false }

    /// Seconds until the peek ends, nil when none is showing.
    func remaining(now: Date) -> TimeInterval? {
        guard let since, isActive(now: now) else { return nil }
        return Self.duration - now.timeIntervalSince(since)
    }
}
