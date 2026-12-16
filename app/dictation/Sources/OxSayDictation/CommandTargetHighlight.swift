import AppKit
import DictationCore

/// Outlines the element command mode is about to act on. The executor calls `show` from its own thread and does not
/// wait: the outline goes up on the main queue, a hop behind the action it announces, and goes away on its own.
/// The panel is made on first use and kept until `close`.
@MainActor
final class CommandTargetHighlight {
    private var panel: TargetOutlinePanel?
    /// A newer show or a hide makes an older fade-out do nothing.
    private var generation = 0

    /// `halted` is read on the main queue, when the outline would go up: a run that stopped or paused since the call
    /// was queued shows nothing.
    nonisolated func show(_ axFrame: CGRect, halted: @escaping @Sendable () -> Bool) {
        DispatchQueue.main.async { MainActor.assumeIsolated { self.place(axFrame, halted: halted) } }
    }

    nonisolated func hide() {
        DispatchQueue.main.async { MainActor.assumeIsolated { self.dismiss() } }
    }

    /// The mode went off: the window goes with it.
    func close() {
        dismiss()
        panel = nil
    }

    private func place(_ axFrame: CGRect, halted: () -> Bool) {
        guard !halted(), let primary = NSScreen.screens.first,
              let frame = TargetOutline.panelFrame(forAXFrame: axFrame, primaryHeight: primary.frame.height,
                                                   screens: NSScreen.screens.map(\.frame)) else { return }
        generation += 1
        let mine = generation
        let panel = self.panel ?? TargetOutlinePanel()
        self.panel = panel
        panel.setFrame(frame, display: false)
        // A fade that is still running is overridden, not raced: a show right after one must not end invisible.
        NSAnimationContext.runAnimationGroup { context in
            context.duration = 0
            panel.animator().alphaValue = 1
        }
        PlateWindowSpec.apply(to: panel)
        panel.orderFrontRegardless()
        DispatchQueue.main.asyncAfter(deadline: .now() + TargetOutline.visibleSeconds) { [weak self] in
            MainActor.assumeIsolated { self?.fade(mine) }
        }
    }

    private func fade(_ mine: Int) {
        guard mine == generation, let panel else { return }
        if NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
            panel.orderOut(nil)
            return
        }
        NSAnimationContext.runAnimationGroup({ context in
            context.duration = TargetOutline.fadeSeconds
            panel.animator().alphaValue = 0
        }, completionHandler: { [weak self] in
            MainActor.assumeIsolated { if mine == self?.generation { self?.panel?.orderOut(nil) } }
        })
    }

    private func dismiss() {
        generation += 1
        panel?.orderOut(nil)
    }
}
