import AppKit
import DictationCore
import SwiftUI

private struct CommandPillView: View {
    @ObservedObject var model: CommandModeController
    @State private var typed = ""
    @FocusState private var focused: Bool

    var body: some View {
        if let content = model.content {
            VStack(alignment: .leading, spacing: 6) {
                switch content.kind {
                case .entry:
                    field(content.title) { model.submit($0) }
                case .status:
                    row(content.title, stop: content.showsStop, confirm: false, resume: content.showsResume)
                case .confirm:
                    row(content.title, stop: true, confirm: true)
                case .ask:
                    row(content.title, stop: true, confirm: false)
                    field(L10nKey.commandReplyPlaceholder.text) { model.answer(.reply($0)) }
                }
                if let detail = content.detail {
                    Text(detail).font(.callout).foregroundStyle(.secondary).lineLimit(3)
                }
            }
            .padding(.horizontal, 16).padding(.vertical, 10)
            .frame(width: 420, alignment: .leading)
            // The entry text must not leak into the reply field (or back).
            .onChange(of: content.kind) { typed = "" }
            // A field takes focus once its panel is key; before that the request is lost.
            .onReceive(NotificationCenter.default.publisher(for: NSWindow.didBecomeKeyNotification)) { note in
                if note.object is CommandPillPanel, content.takesTyping { focused = true }
            }
        }
    }

    private func row(_ title: String, stop: Bool, confirm: Bool, resume: Bool = false) -> some View {
        HStack(spacing: 8) {
            Text(title).font(.system(size: 13, weight: .medium)).lineLimit(3)
            Spacer(minLength: 8)
            if confirm {
                Button(L10nKey.commandYes.text) { model.answer(.confirm(true)) }
                Button(L10nKey.commandNo.text) { model.answer(.confirm(false)) }
            }
            if resume { Button(L10nKey.commandResume.text) { model.resume() } }
            if stop { Button(L10nKey.commandStop.text) { model.stop() } }
        }
    }

    private func field(_ placeholder: String, send: @escaping (String) -> Void) -> some View {
        TextField(placeholder, text: $typed)
            .textFieldStyle(.plain)
            .font(.system(size: 14))
            .focused($focused)
            .onSubmit { let text = typed; typed = ""; send(text) }
            .onExitCommand { typed = ""; model.closeEntry() }
    }
}

/// A panel that can take typing without making OxSay the frontmost app: the run observes whatever app is in front.
final class CommandPillPanel: NSPanel {
    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }
}

/// The command pill: one small panel above the dictation pill, carrying the typed-entry field, the run's state, the
/// confirm buttons and the reply field. It goes through `PlateWindowSpec.apply` like every overlay, so it stays out
/// of screen shares. It is taken down before a task is handed to the session, so the first look at the screen never
/// finds it.
@MainActor
final class CommandPillPresenter {
    private let panel: CommandPillPanel
    private let host: NSHostingView<CommandPillView>
    private var finishTimer: Timer?
    /// How long a finished run's pill stays up.
    private static let finishedSeconds: TimeInterval = 8

    init(controller: CommandModeController) {
        host = NSHostingView(rootView: CommandPillView(model: controller))
        panel = CommandPillPanel(contentRect: NSRect(x: 0, y: 0, width: 420, height: 48),
                                 styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        PlateWindowSpec.apply(to: panel, extra: .ignoresCycle)
        panel.isReleasedWhenClosed = false
        panel.backgroundColor = .clear
        panel.isOpaque = false
        panel.hasShadow = true
        panel.appearance = NSAppearance(named: .vibrantDark)
        let material = NSVisualEffectView()
        material.material = .hudWindow
        material.blendingMode = .behindWindow
        material.state = .active
        material.wantsLayer = true
        material.layer?.cornerRadius = 14
        material.layer?.masksToBounds = true
        host.translatesAutoresizingMaskIntoConstraints = false
        material.addSubview(host)
        NSLayoutConstraint.activate([
            host.leadingAnchor.constraint(equalTo: material.leadingAnchor), host.trailingAnchor.constraint(equalTo: material.trailingAnchor),
            host.topAnchor.constraint(equalTo: material.topAnchor), host.bottomAnchor.constraint(equalTo: material.bottomAnchor),
        ])
        panel.contentView = material

        controller.onChange = { [weak self, weak controller] in self?.show(controller) }
    }

    /// Puts the pill up, redraws it or takes it down, as `controller.content` says.
    private func show(_ controller: CommandModeController?) {
        finishTimer?.invalidate()
        finishTimer = nil
        let content = controller?.content
        // A pill that is no longer a field gives the key back first, so the app behind is key again before the run posts.
        let gaveUpKey = CommandPillContent.keyAction(for: content, panelIsKey: panel.isKeyWindow) == .giveUpKey
        if gaveUpKey { panel.resignKey() }
        guard let content else {
            panel.orderOut(nil)
            return
        }
        if content.finished {
            finishTimer = Timer.scheduledTimer(withTimeInterval: Self.finishedSeconds, repeats: false) { [weak controller] _ in
                MainActor.assumeIsolated { controller?.dismissFinished() }
            }
        }
        // The hosting view lays out on the next turn: size the panel to it once it has.
        DispatchQueue.main.async { [weak self] in
            // A newer show (or the takedown) may have come in since: only the pill still wanted is put up.
            guard let self, controller?.content == content else { return }
            let fit = self.host.fittingSize
            let screen = (NSScreen.main ?? NSScreen.screens.first)?.visibleFrame ?? .zero
            self.panel.setFrame(NSRect(x: screen.midX - 210, y: screen.minY + 72, width: 420, height: max(fit.height, 40)), display: true)
            if content.takesTyping {
                self.panel.makeKeyAndOrderFront(nil)
            } else {
                // A panel that was key is ordered out and back: the app behind must be key again, not the pill.
                if gaveUpKey { self.panel.orderOut(nil) }
                self.panel.orderFrontRegardless()
            }
        }
    }

    /// The mode went off: the timer stops and the panel goes; the presenter is let go of after this.
    func close() {
        finishTimer?.invalidate()
        finishTimer = nil
        panel.orderOut(nil)
    }
}
