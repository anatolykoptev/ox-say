import Foundation

/// When the folded plate shows a hint under its row (plan 2026-12-09-plate-card-merge, S2): the newest hint that arrives
/// while the plate is watching is shown for `duration` seconds, then the plate folds back. Pure: the clock is passed in
/// and must be monotonic (the same one that schedules the deadline).
struct HintPeek {
    /// A hint's identity: the daemon numbers hints from 1 within a session, so a new session may reuse a number.
    struct Key: Equatable {
        var session: String
        var seq: Int
    }

    /// How long one hint stays under the row.
    static let duration: TimeInterval = 12

    private var started = false
    private var last: Key?
    private(set) var since: TimeInterval?

    /// The newest hint as the plate sees it now. The first look after the plate begins to watch only sets the baseline:
    /// hints that were already there (a fold from the card, a recording that was already running) are not new.
    mutating func observe(wants: Bool, newest: Key?, now: TimeInterval) {
        guard wants else {
            self = HintPeek()
            return
        }
        guard started else {
            started = true
            last = newest
            return
        }
        if let newest, newest != last {
            last = newest
            since = now
        }
    }

    func isActive(now: TimeInterval) -> Bool { since.map { now - $0 < Self.duration } ?? false }

    /// Seconds until the peek ends, nil when none is showing.
    func remaining(now: TimeInterval) -> TimeInterval? {
        guard let since, isActive(now: now) else { return nil }
        return Self.duration - (now - since)
    }
}
