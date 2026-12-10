import AppKit
@testable import DictationCore

/// What every test that builds the surface shares: one fixed display (so placement needs no real screen), a presenter
/// that records instead of ordering a window in, and a frame animation that jumps to its end frame.
@MainActor
enum PlateCardRig {
    /// A 1512×945 usable area at the origin, filed under this key.
    static let display = BadgePlacement.Screen(id: 1, minX: 0, maxX: 1512, maxY: 945, minY: 0, key: "test-display")
    static let key = display.key

    /// Records every call the surface makes on its window.
    @MainActor final class Spy {
        var presented: [NSPanel] = []
        var dismissed = 0
        var animated: [(frame: NSRect, reduceMotion: Bool)] = []
        var reduceMotion = false
        var probes: [PlateProbeState] = []
        /// What the presenter saw on the panel at the moment it was ordered in, and which panel the probe was asked about.
        var presentedLevels: [NSWindow.Level] = []
        var presentedBehaviors: [NSWindow.CollectionBehavior] = []
        var probed: [NSPanel] = []
        /// With this on, a frame animation moves the frame but its completion waits in `held` until a test delivers it.
        var holdCompletions = false
        var held: [() -> Void] = []
        /// The monotonic clock the surface reads and the deadlines it asked for (a test advances the first and fires
        /// the second; a cancelled deadline never fires).
        var clock: TimeInterval = 1000
        final class Timer {
            let due: TimeInterval
            let work: @MainActor () -> Void
            var cancelled = false
            init(due: TimeInterval, work: @escaping @MainActor () -> Void) { self.due = due; self.work = work }
        }
        var timers: [Timer] = []
        var liveTimers: [Timer] { timers.filter { !$0.cancelled } }
        func advance(_ seconds: TimeInterval) { clock += seconds }
        /// Runs the deadlines whose time has come on the test clock, as a real timer would; the rest wait.
        func fireTimers() {
            let ready = timers.filter { !$0.cancelled && $0.due <= clock }
            timers.removeAll { $0.cancelled || $0.due <= clock }
            for timer in ready { timer.work() }
        }
        var distinctPresented: Int { presented.reduce(into: [ObjectIdentifier]()) { if !$0.contains(ObjectIdentifier($1)) { $0.append(ObjectIdentifier($1)) } }.count }
    }

    static func card(defaults: UserDefaults, spy spyArg: Spy? = nil, plate: PlateRow? = nil,
                     screens: @escaping () -> [BadgePlacement.Screen] = { [PlateCardRig.display] },
                     probe: @escaping (NSPanel) -> PlateProbeState = { _ in (true, 1, true) },
                     captions: LiveCaptionsSource? = nil, recordingID: @escaping () -> String? = { nil },
                     hints: LiveHints? = nil) -> CueCard {
        let spy = spyArg ?? Spy()
        let now = { spy.clock }
        return CueCard(defaults: defaults, plate: plate ?? PlateRow(), present: {
            spy.presented.append($0)
            spy.presentedLevels.append($0.level)
            spy.presentedBehaviors.append($0.collectionBehavior)
        }, dismiss: { _ in spy.dismissed += 1 },
                screens: screens, mainScreen: { screens().first?.id },
                animateFrame: { panel, frame, reduce, done in
                    spy.animated.append((frame, reduce))
                    panel.setFrame(frame, display: false)
                    if spy.holdCompletions { spy.held.append(done) } else { done() }
                },
                reduceMotion: { spy.reduceMotion }, probe: { panel in
                    spy.probed.append(panel)
                    let state = probe(panel)
                    spy.probes.append(state)
                    return state
                }, verifyEvery: 0, captions: captions, recordingID: recordingID, hints: hints,
                now: now, schedule: { seconds, work in
                    let timer = Spy.Timer(due: spy.clock + seconds, work: work)
                    spy.timers.append(timer)
                    return { timer.cancelled = true }
                })
    }
}

extension NSView {
    /// Every button under this view, in depth-first order.
    var allButtons: [NSButton] {
        var found: [NSButton] = []
        for sub in subviews {
            if let b = sub as? NSButton { found.append(b) }
            found += sub.allButtons
        }
        return found
    }

    func button(titled title: String) -> NSButton? { allButtons.first { $0.title == title || $0.toolTip == title } }
}

extension PlateCardRig {
    @MainActor
    static func fire(_ button: NSButton) {
        guard let target = button.target as? NSObject, let action = button.action else { return }
        target.perform(action, with: button)
    }
}
