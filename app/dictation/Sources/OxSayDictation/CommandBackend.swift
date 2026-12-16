import AppKit
import ApplicationServices
import Carbon.HIToolbox
import DictationCore
import Foundation

/// The real pieces command mode drives, assembled into one `CommandSession`. Nothing here is logged: the screen, the
/// lines and the text typed are the user's.

/// The latest observation of the frontmost window. The executor resolves ids and labels against it, and it is replaced
/// only between turns (the session reads the screen at a turn's start and end, never in the middle of one).
final class CommandScreen: @unchecked Sendable {
    private let lock = NSLock()
    private var current: CommandObservation<AXElementHandle>?

    var observation: CommandObservation<AXElementHandle>? { lock.lock(); defer { lock.unlock() }; return current }

    /// One full read of the frontmost window. Runs on the session's executor, never on the main thread.
    func observe() -> CommandObserved {
        guard let app = NSWorkspace.shared.frontmostApplication else { return CommandObserved(text: "frontmost: none", hash: 0) }
        if ConfirmPolicy.isWithheld(bundleID: app.bundleIdentifier, windowTitle: nil) {
            lock.lock(); current = nil; lock.unlock()
            return CommandObserved(text: ConfirmPolicy.withheldLine, hash: 0)
        }
        let pid = app.processIdentifier
        let root = AXUIElementCreateApplication(pid)
        let identity = AppIdentity.onDisk(bundleID: app.bundleIdentifier, contents: app.bundleURL?.appendingPathComponent("Contents"))
        let assistive = NSWorkspace.shared.isVoiceOverEnabled || NSWorkspace.shared.isSwitchControlEnabled
        if AXTreeWake.ensure(identity: identity, attributes: AppElementAttributes(root: root), assistiveTechOn: assistive) {
            Thread.sleep(forTimeInterval: 0.3) // the tree needs a moment to appear
        }
        let anchors = AXUIElementNodeSource.anchors(pid: pid)
        var selected: CFTypeRef?
        if let focused = anchors.focusedElement {
            AXUIElementCopyAttributeValue(focused.element, kAXSelectedTextAttribute as CFString, &selected)
        }
        let clock = { ProcessInfo.processInfo.systemUptime }
        let observation = CommandObservation.build(
            source: AXUIElementNodeSource(), appName: app.localizedName ?? "", windows: anchors.windows,
            focusedWindow: anchors.focusedWindow, focusedElement: anchors.focusedElement,
            selectedText: selected as? String, menuBar: AXUIElementNodeSource.menuBar(pid: pid),
            bundleID: app.bundleIdentifier, now: clock)
        lock.lock(); current = observation; lock.unlock()
        return CommandObserved(text: observation.text, hash: observation.text.hashValue, cut: observation.cut != nil)
    }

    /// The cheap read the settle wait polls: no tree walk, only what moves when a screen changes (the frontmost app,
    /// the window count, the focused window's and element's title and value).
    func probe() -> Int {
        guard let app = NSWorkspace.shared.frontmostApplication else { return 0 }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        AXUIElementSetMessagingTimeout(root, 0.3)
        var hasher = Hasher()
        hasher.combine(app.processIdentifier)
        func read(_ element: AXUIElement, _ names: [String]) {
            for name in names {
                var value: CFTypeRef?
                if AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success, let value {
                    if let s = value as? String { hasher.combine(s) } else if let n = value as? NSNumber { hasher.combine(n) }
                }
            }
        }
        var windows: CFTypeRef?
        if AXUIElementCopyAttributeValue(root, kAXWindowsAttribute as CFString, &windows) == .success {
            hasher.combine((windows as? [AXUIElement])?.count ?? 0)
        }
        for name in [kAXFocusedWindowAttribute, kAXFocusedUIElementAttribute] {
            var value: CFTypeRef?
            if AXUIElementCopyAttributeValue(root, name as CFString, &value) == .success, let value,
               CFGetTypeID(value) == AXUIElementGetTypeID() {
                read(value as! AXUIElement, [kAXTitleAttribute, kAXValueAttribute, kAXSelectedTextAttribute])
            }
        }
        return hasher.finalize()
    }
}

/// Accessibility actions on the elements of the current observation.
struct CommandAX: AXActions {
    let screen: CommandScreen

    private func handle(_ e: ResolvedElement) -> AXUIElement? { screen.observation?.element(forID: e.id)?.element }

    func press(_ e: ResolvedElement) -> Bool {
        guard let element = handle(e) else { return false }
        var role: CFTypeRef?
        AXUIElementCopyAttributeValue(element, kAXRoleAttribute as CFString, &role)
        let action: String
        switch role as? String {
        case "AXPopUpButton", "AXMenuButton": action = kAXShowMenuAction
        case "AXRow", "AXCell", "AXTab": action = kAXPickAction
        case "AXTextField", "AXTextArea", "AXSearchField", "AXComboBox": action = kAXConfirmAction
        default: action = kAXPressAction
        }
        // The role's own action when the element offers it, else a plain press.
        var names: CFArray?
        AXUIElementCopyActionNames(element, &names)
        let offered = (names as? [String]) ?? []
        return AXUIElementPerformAction(element, (offered.contains(action) ? action : kAXPressAction) as CFString) == .success
    }

    func focus(_ e: ResolvedElement) -> Bool {
        guard let element = handle(e) else { return false }
        return AXUIElementSetAttributeValue(element, kAXFocusedAttribute as CFString, kCFBooleanTrue) == .success
    }

    func setValue(_ e: ResolvedElement, to text: String) -> Bool {
        guard let element = handle(e) else { return false }
        return AXUIElementSetAttributeValue(element, kAXValueAttribute as CFString, text as CFString) == .success
    }

    /// `dy` 0 scrolls the element into view; otherwise by `dy` lines (positive down) through a marked wheel event at
    /// the element's centre.
    func scroll(_ e: ResolvedElement, dy: Int) -> Bool {
        guard let element = handle(e) else { return false }
        if dy == 0 { return AXUIElementPerformAction(element, "AXScrollToVisible" as CFString) == .success }
        var position: CFTypeRef?, size: CFTypeRef?
        var origin = CGPoint.zero, extent = CGSize.zero
        guard AXUIElementCopyAttributeValue(element, kAXPositionAttribute as CFString, &position) == .success,
              AXUIElementCopyAttributeValue(element, kAXSizeAttribute as CFString, &size) == .success,
              let position, let size,
              AXValueGetValue(position as! AXValue, .cgPoint, &origin),
              AXValueGetValue(size as! AXValue, .cgSize, &extent),
              let event = CGEvent(scrollWheelEvent2Source: nil, units: .line, wheelCount: 1, wheel1: Int32(-dy), wheel2: 0, wheel3: 0)
        else { return false }
        event.location = CGPoint(x: origin.x + extent.width / 2, y: origin.y + extent.height / 2)
        CommandEventMarker.mark(event)
        event.post(tap: .cghidEventTap)
        return true
    }
}

struct CommandLauncher: AppLauncher {
    func open(_ nameOrBundleID: String) async -> Bool {
        // A name or a bundle id, never a path: the model must not open an arbitrary file.
        guard !nameOrBundleID.contains("/"), !nameOrBundleID.contains("..") else { return false }
        let workspace = NSWorkspace.shared
        let url = workspace.urlForApplication(withBundleIdentifier: nameOrBundleID)
            ?? ["/Applications", "/System/Applications", "/System/Applications/Utilities", "/Applications/Utilities"]
                .map { URL(fileURLWithPath: "\($0)/\(nameOrBundleID).app") }
                .first { FileManager.default.fileExists(atPath: $0.path) }
        guard let url else { return false }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = true
        return (try? await workspace.openApplication(at: url, configuration: configuration)) != nil
    }
}

struct CommandWorld: CommandEnvironment {
    var frontmostBundleID: String? { NSWorkspace.shared.frontmostApplication?.bundleIdentifier }
    /// Chat and mail apps are covered by the policy's own list; a composer in any other app is not detected yet.
    var focusedIsMessageComposer: Bool { false }
    var isSecureInputOn: Bool { IsSecureEventInputEnabled() }
    var focus: FocusSnapshot {
        guard let app = NSWorkspace.shared.frontmostApplication else { return FocusSnapshot() }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        AXUIElementSetMessagingTimeout(root, 0.3)
        func attribute(_ element: AXUIElement, _ name: String) -> CFTypeRef? {
            var value: CFTypeRef?
            return AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success ? value : nil
        }
        func element(_ name: String) -> AXUIElement? {
            guard let value = attribute(root, name), CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
            return (value as! AXUIElement)
        }
        var snapshot = FocusSnapshot()
        if let window = element(kAXFocusedWindowAttribute) {
            snapshot.windowTitle = attribute(window, kAXTitleAttribute) as? String
            // Best effort: the flag is not documented and many apps do not set it.
            snapshot.documentEdited = ["AXEdited", "AXDocumentEdited"].contains { (attribute(window, $0) as? NSNumber)?.boolValue == true }
        }
        if let focused = element(kAXFocusedUIElementAttribute) {
            snapshot.elementRole = attribute(focused, kAXRoleAttribute) as? String
            snapshot.elementDescription = (attribute(focused, kAXDescriptionAttribute) as? String)
                ?? (attribute(focused, kAXTitleAttribute) as? String)
        }
        return snapshot
    }
    var language: CommandLanguage { Locale.preferredLanguages.first?.lowercased().hasPrefix("ru") == true ? .ru : .en }
}

/// macOS's symbolic hotkey table, read once per run.
final class SystemHotKeys: SymbolicHotKeySource, @unchecked Sendable {
    private let lock = NSLock()
    private var cached: [String: Any]??

    func reset() { lock.lock(); cached = nil; lock.unlock() }

    func symbolicHotKeys() -> [String: Any]? {
        lock.lock(); defer { lock.unlock() }
        if let cached { return cached }
        let table = UserDefaults(suiteName: "com.apple.symbolichotkeys")?.dictionary(forKey: "AppleSymbolicHotKeys")
        cached = .some(table)
        return table
    }
}

/// Seam over NSWorkspace for the focus gate.
struct WorkspaceFocus: FocusSystem {
    func frontmost() -> FocusApp? {
        NSWorkspace.shared.frontmostApplication.map {
            FocusApp(pid: $0.processIdentifier, bundleID: $0.bundleIdentifier, name: $0.localizedName ?? "")
        }
    }
    func activate(_ app: FocusApp) {
        NSRunningApplication(processIdentifier: app.pid)?.activate()
    }
}

/// The stop layer's lifetime for a run: its monitor lives from `start` to `finish` and no longer.
final class CommandRunControl: CommandStopControl {
    private let stop: StopController
    private let monitor = CommandEventMonitor()
    private let hotkeys: SystemHotKeys
    private let focus: FocusRestore

    init(stop: StopController, hotkeys: SystemHotKeys, focus: FocusRestore) {
        self.stop = stop
        self.hotkeys = hotkeys
        self.focus = focus
    }

    func start() {
        hotkeys.reset()
        focus.remember()
        stop.start()
        let stop = self.stop
        _ = monitor.start { [weak stop] event in stop?.feed(event) }
    }

    func finish() {
        monitor.stop()
        stop.finish()
    }
}

enum CommandBackendFactory {
    /// The session with every real seam. The stop key (⌃⇧Space) is exempt from "the person took control".
    static func make(defaults: UserDefaults = .standard) -> CommandSession {
        let screen = CommandScreen()
        let sink: (CGEvent) -> Void = { $0.post(tap: .cghidEventTap) }
        let release = ReleaseAll(poster: CommandReleasePoster(sink: sink))
        let box = SessionBox()
        let stop = StopController(takeover: TakeoverDetector(exempt: CommandShortcut.chord), release: release,
                                  onStop: { reason in Task { await box.session?.stop(reason) } })
        let hotkeys = SystemHotKeys()
        let world = CommandWorld()
        let settlerBox = SettlerBox()
        let focus = FocusRestore(system: WorkspaceFocus())
        let executor = CommandExecutor(
            resolver: ObservationResolver(current: { screen.observation }), ax: CommandAX(screen: screen),
            launcher: CommandLauncher(), keys: CommandInput(release: release, stopped: { stop.reason != nil }, sink: sink),
            hotkeys: HotkeyTable(source: hotkeys), environment: world, settler: settlerBox, clock: SleepClock(),
            stopped: { stop.reason != nil },
            focus: CommandFocusGate(ensure: { (try? await focus.ensureFocus()) != nil }, remember: { focus.remember() }),
            confirmGate: { question in await box.session?.confirm(question) ?? false })
        let session = CommandSession(
            client: CommandClient.current(), runner: ExecutorRunner(executor: executor),
            observe: { screen.observe() }, probe: { screen.probe() }, trusted: { AXIsProcessTrusted() },
            stop: CommandRunControl(stop: stop, hotkeys: hotkeys, focus: focus),
            window: CommandExclusiveWindow(hooks: {
                (CommandModeSettings.startHook(defaults), CommandModeSettings.endHook(defaults))
            }))
        box.session = session
        settlerBox.inner = session.settler
        return session
    }
}

private final class SessionBox: @unchecked Sendable { var session: CommandSession? }

/// The executor is built before the session; `wait settle` reaches the session through this.
private final class SettlerBox: Settler, @unchecked Sendable {
    var inner: Settler?
    func settle() async { await inner?.settle() }
}

private struct SleepClock: CommandClock {
    func sleep(milliseconds: Int) async { try? await Task.sleep(nanoseconds: UInt64(milliseconds) * 1_000_000) }
}
