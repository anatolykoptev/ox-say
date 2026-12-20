import AppKit
import ApplicationServices
import Carbon.HIToolbox
import DictationCore
import Foundation

/// The real pieces command mode drives, assembled into one `CommandSession`. Nothing here is logged: the screen, the
/// lines and the text typed are the user's.

/// The latest observation of the frontmost window. The executor resolves ids and labels against it, and it is replaced
/// only between turns (the session reads the screen at a turn's start and end, never in the middle of one).
final class CommandScreen: @unchecked Sendable, ScreenTextSource {
    private let lock = NSLock()
    private var current: CommandObservation<AXElementHandle>?

    var observation: CommandObservation<AXElementHandle>? { lock.lock(); defer { lock.unlock() }; return current }

    /// One full read of the frontmost window. Runs on the session's executor, never on the main thread.
    func observe() -> CommandObserved {
        guard let app = NSWorkspace.shared.frontmostApplication else { return CommandObserved(text: "frontmost: none", hash: 0) }
        if ConfirmPolicy.isWithheld(bundleID: app.bundleIdentifier, windowTitle: nil) {
            lock.lock(); current = nil; lock.unlock()
            return CommandObserved(text: ConfirmPolicy.withheldText(bundleID: app.bundleIdentifier), hash: 0)
        }
        guard let observation = build() else { return CommandObserved(text: "frontmost: none", hash: 0) }
        lock.lock(); current = observation; lock.unlock()
        return CommandObserved(text: observation.text, hash: observation.text.hashValue, cut: observation.cut != nil,
                               skeleton: observation.skeleton)
    }

    /// The screen as text for `wait until`. The element map of the running turn is left as it is.
    func text() -> String { build()?.text ?? "" }

    private func build() -> CommandObservation<AXElementHandle>? {
        guard let app = NSWorkspace.shared.frontmostApplication else { return nil }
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
        return CommandObservation.build(
            source: AXUIElementNodeSource(), appName: app.localizedName ?? "", windows: anchors.windows,
            focusedWindow: anchors.focusedWindow, focusedElement: anchors.focusedElement,
            selectedText: selected as? String, menuBar: AXUIElementNodeSource.menuBar(pid: pid),
            mainWindow: anchors.mainWindow,
            bundleID: app.bundleIdentifier, now: clock)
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

    /// Menu bar item by title path: AXMenuBar of the frontmost app, then AXMenuBarItem / AXMenuItem children, which sit
    /// under an AXMenu child. Pressing works on a closed menu.
    func pressMenu(path: [String]) -> MenuOutcome {
        guard let app = NSWorkspace.shared.frontmostApplication else { return .noMenuBar }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        AXUIElementSetMessagingTimeout(root, 0.5)
        guard let bar = Self.element(root, kAXMenuBarAttribute) else { return .noMenuBar }
        let resolution = MenuPath.resolve(path, roots: Self.children(bar),
                                          title: { Self.string($0, kAXTitleAttribute) ?? "" },
                                          children: { Self.children($0).flatMap { Self.string($0, kAXRoleAttribute) == "AXMenu" ? Self.children($0) : [] } })
        switch resolution {
        case .missing(let level, let available): return .missing(level: level, available: available)
        case .found(let item):
            var enabled: CFTypeRef?
            if AXUIElementCopyAttributeValue(item, kAXEnabledAttribute as CFString, &enabled) == .success,
               (enabled as? Bool) == false { return .disabled }
            // A parent item only opens its submenu: pressing it leaves the menu open and no action done.
            let submenu = Self.children(item).first { Self.string($0, kAXRoleAttribute) == "AXMenu" }
            let titles = submenu.map { Self.children($0).map { Self.string($0, kAXTitleAttribute) ?? "" } } ?? []
            if titles.contains(where: { !$0.isEmpty }) { return .submenu(titles: titles) }
            return AXUIElementPerformAction(item, kAXPressAction as CFString) == .success ? .pressed : .failed
        }
    }

    /// The selected menu bar item is the one whose menu is open.
    private func openBarItem() -> AXUIElement? {
        guard let app = NSWorkspace.shared.frontmostApplication else { return nil }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        AXUIElementSetMessagingTimeout(root, 0.5)
        guard let bar = Self.element(root, kAXMenuBarAttribute) else { return nil }
        return Self.children(bar).first { item in
            var selected: CFTypeRef?
            return AXUIElementCopyAttributeValue(item, kAXSelectedAttribute as CFString, &selected) == .success
                && (selected as? Bool) == true
        }
    }

    func menuIsOpen() -> Bool { openBarItem() != nil }

    func closeMenu() {
        guard let item = openBarItem() else { return }
        if let menu = Self.children(item).first(where: { Self.string($0, kAXRoleAttribute) == "AXMenu" }) {
            AXUIElementPerformAction(menu, kAXCancelAction as CFString)
        }
    }

    func menuStartsAtAppleMenu(_ path: [String]) -> Bool {
        guard let first = path.first, let app = NSWorkspace.shared.frontmostApplication else { return false }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        AXUIElementSetMessagingTimeout(root, 0.5)
        guard let bar = Self.element(root, kAXMenuBarAttribute) else { return false }
        return MenuPath.startsAtFirstItem(first, roots: Self.children(bar), title: { Self.string($0, kAXTitleAttribute) ?? "" })
    }

    private static func element(_ parent: AXUIElement, _ name: String) -> AXUIElement? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(parent, name as CFString, &value) == .success, let value,
              CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        return (value as! AXUIElement)
    }

    private static func children(_ parent: AXUIElement) -> [AXUIElement] {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(parent, kAXChildrenAttribute as CFString, &value) == .success else { return [] }
        return value as? [AXUIElement] ?? []
    }

    private static func string(_ element: AXUIElement, _ name: String) -> String? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success else { return nil }
        return value as? String
    }

    /// The live element against what the model saw: still there, still enabled, still labelled the same. Electron and
    /// browsers re-render, and an element id can then point at something else.
    func revalidate(_ e: ResolvedElement) -> String? {
        guard let element = handle(e) else { return "the element is gone" }
        guard let node = AXUIElementNodeSource().read(AXElementHandle(element)) else { return "the element is gone" }
        var enabled: CFTypeRef?
        if AXUIElementCopyAttributeValue(element, kAXEnabledAttribute as CFString, &enabled) == .success,
           let enabled = enabled as? Bool, !enabled { return "the element is disabled" }
        if let seen = e.label, !seen.isEmpty, CommandObservation<AXElementHandle>.printedLabel(of: node) != seen {
            return "the element changed since it was read; observe again"
        }
        return nil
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

/// `click X,Y`: the last look's geometry of this run, resolved against the live screen. Only numbers are kept: no
/// image, and the accessibility elements read for a click are released when `resolve` returns.
final class CommandLookPointer: @unchecked Sendable, PointTarget {
    private let lock = NSLock()
    private var anchor: LookAnchor?

    func set(_ new: LookAnchor?) { lock.lock(); anchor = new; lock.unlock() }

    /// A new run starts without a look: a click must follow a look of its own run.
    func clear() { set(nil) }
    func invalidate() { clear() }

    private static let climb = 3
    /// Ancestors that hold a whole area, not the control under the point: their labels say nothing about it.
    private static let areaRoles: Set<String> = ["AXWindow", "AXApplication", "AXWebArea", "AXScrollArea", "AXSplitGroup",
                                                  "AXTabGroup", "AXList", "AXTable", "AXOutline", "AXToolbar"]

    func resolve(x: Int, y: Int) -> PointResolution {
        lock.lock(); let anchor = anchor; lock.unlock()
        guard let anchor, let front = NSWorkspace.shared.frontmostApplication,
              let point = anchor.point(x: x, y: y, windowNow: Self.onScreenFrame(of: anchor.windowID),
                                       frontPID: front.processIdentifier) else { return .staleLook }
        switch Self.hits(at: point) {
        case .none: return .point(point, hits: [])
        case .some(let (pid, hits)): return anchor.isCovered(hitPID: pid) ? .covered : .point(point, hits: hits)
        }
    }

    /// The window's current bounds (global, top-left); nil when it is no longer on screen.
    private static func onScreenFrame(of windowID: UInt32) -> CGRect? {
        guard let info = (CGWindowListCopyWindowInfo([.optionIncludingWindow], windowID) as? [[String: Any]])?.first,
              (info[kCGWindowIsOnscreen as String] as? Bool) == true,
              let bounds = info[kCGWindowBounds as String] as? NSDictionary else { return nil }
        return CGRect(dictionaryRepresentation: bounds as CFDictionary)
    }

    /// The topmost element at the point on the whole screen (whatever app owns it) with its owner, then up to
    /// `climb` ancestors that are not whole areas, labelled the way the observation labels them so the policy reads
    /// the same text it would for `press`. nil when nothing answers there.
    private static func hits(at point: CGPoint) -> (pid: pid_t, hits: [ResolvedElement])? {
        let system = AXUIElementCreateSystemWide()
        AXUIElementSetMessagingTimeout(system, 0.5)
        var found: AXUIElement?
        guard AXUIElementCopyElementAtPosition(system, Float(point.x), Float(point.y), &found) == .success, var element = found
        else { return nil }
        var owner: pid_t = 0
        guard AXUIElementGetPid(element, &owner) == .success else { return nil }
        let source = AXUIElementNodeSource()
        var out: [ResolvedElement] = []
        for level in 0...climb {
            guard let node = source.read(AXElementHandle(element)) else { break }
            if level > 0, let role = node.role, areaRoles.contains(role) { break }
            let label = CommandObservation<AXElementHandle>.printedLabel(of: node)
            out.append(ResolvedElement(id: "", label: label.isEmpty ? nil : label, role: node.role,
                                       description: node.description))
            var parent: CFTypeRef?
            guard AXUIElementCopyAttributeValue(element, kAXParentAttribute as CFString, &parent) == .success, let parent,
                  CFGetTypeID(parent) == AXUIElementGetTypeID() else { break }
            element = parent as! AXUIElement
        }
        return (owner, out)
    }
}

struct CommandLauncher: AppLauncher {
    private func appURL(_ nameOrBundleID: String) -> URL? {
        // A Spotlight lookup by display name is left out: it is asynchronous and a miss here is a clear "no such app".
        let running = NSWorkspace.shared.runningApplications.compactMap { app -> RunningAppRef? in
            guard let name = app.localizedName, let url = app.bundleURL else { return nil }
            return RunningAppRef(name: name, url: url)
        }
        return AppResolver.resolve(nameOrBundleID, running: running,
                                   bundleIDURL: { NSWorkspace.shared.urlForApplication(withBundleIdentifier: $0) },
                                   folders: AppResolver.searchFolders(),
                                   exists: { FileManager.default.fileExists(atPath: $0.path) })
    }

    private func identity(_ running: NSRunningApplication?) -> FocusApp? {
        running.map { FocusApp(pid: $0.processIdentifier, bundleID: $0.bundleIdentifier, name: $0.localizedName ?? "") }
    }

    func open(_ nameOrBundleID: String) async -> FocusApp? {
        guard let url = appURL(nameOrBundleID) else { return nil }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = true
        return identity(try? await NSWorkspace.shared.openApplication(at: url, configuration: configuration))
    }

    func openTarget(_ target: String, app: String?) async -> FocusApp? {
        guard let url = OpenTarget.url(for: target), !url.isFileURL || FileManager.default.fileExists(atPath: url.path) else {
            return nil
        }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = true
        if let app {
            guard let appURL = appURL(app) else { return nil }
            return identity(try? await NSWorkspace.shared.open([url], withApplicationAt: appURL, configuration: configuration))
        }
        return identity(try? await NSWorkspace.shared.open(url, configuration: configuration))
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
            var settable = DarwinBoolean(false)
            let valueSettable = AXUIElementIsAttributeSettable(focused, kAXValueAttribute as CFString, &settable) == .success
                && settable.boolValue
            snapshot.acceptsText = valueSettable || (attribute(focused, "AXEditable") as? NSNumber)?.boolValue == true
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
        guard let target = NSRunningApplication(processIdentifier: app.pid) else { return }
        // macOS 14 cooperative activation: the caller yields first, or the request may be ignored.
        NSApplication.shared.yieldActivation(to: target)
        target.activate(from: NSRunningApplication.current)
    }
}

/// The stop layer's lifetime for a run: its monitor lives from `start` to `finish` and no longer.
final class CommandRunControl: CommandStopControl {
    private let stop: StopController
    private let monitor = CommandEventMonitor()
    private let hotkeys: SystemHotKeys
    private let focus: FocusRestore
    private let pointer: CommandLookPointer

    init(stop: StopController, hotkeys: SystemHotKeys, focus: FocusRestore, pointer: CommandLookPointer) {
        self.stop = stop
        self.hotkeys = hotkeys
        self.focus = focus
        self.pointer = pointer
    }

    func start() {
        hotkeys.reset()
        pointer.clear()
        focus.remember()
        stop.start()
        let stop = self.stop
        _ = monitor.start { [weak stop] event in stop?.feed(event) }
    }

    func finish() {
        monitor.stop()
        stop.finish()
    }

    func resume() { stop.resume() }
    func adoptFrontmost() { focus.remember() }
    func waiting(_ on: Bool) { stop.waiting(on) }
    var lastInput: TimeInterval { stop.lastInput }
}

enum CommandBackendFactory {
    /// The session with every real seam. The stop key (⌃⇧Space) is exempt from "the person took control".
    static func make(defaults: UserDefaults = .standard, client: CommandClient = .current(),
                     wrapRunner: (CommandRunner) -> CommandRunner = { $0 },
                     onObserve: (@Sendable (CommandObserved) -> Void)? = nil) -> CommandSession {
        let screen = CommandScreen()
        let sink: (CGEvent) -> Void = { $0.post(tap: .cghidEventTap) }
        let release = ReleaseAll(poster: CommandReleasePoster(sink: sink))
        let box = SessionBox()
        let stop = StopController(takeover: TakeoverDetector(exempt: CommandShortcut.chord), release: release,
                                  onPause: { Task { await box.session?.pause() } },
                                  onStop: { reason in Task { await box.session?.stop(reason) } })
        let hotkeys = SystemHotKeys()
        let world = CommandWorld()
        let settlerBox = SettlerBox()
        let focus = FocusRestore(system: WorkspaceFocus())
        let pointer = CommandLookPointer()
        let executor = CommandExecutor(
            resolver: ObservationResolver(current: { screen.observation }), ax: CommandAX(screen: screen),
            launcher: CommandLauncher(), keys: CommandInput(release: release, stopped: { stop.halted }, sink: sink),
            hotkeys: HotkeyTable(source: hotkeys), environment: world, settler: settlerBox, clock: SleepClock(), screen: screen,
            stopped: { stop.halted },
            focus: CommandFocusGate(ensure: { (try? await focus.ensureFocus()) != nil }, remember: { focus.remember() },
                                    follow: { await focus.follow($0) }),
            pointer: pointer,
            confirmGate: { question in await box.session?.confirm(question) ?? false })
        let session = CommandSession(
            client: client, runner: wrapRunner(ExecutorRunner(executor: executor)),
            observe: { let seen = screen.observe(); onObserve?(seen); return seen }, probe: { screen.probe() }, trusted: { AXIsProcessTrusted() },
            stop: CommandRunControl(stop: stop, hotkeys: hotkeys, focus: focus, pointer: pointer),
            window: CommandExclusiveWindow(hooks: {
                (CommandModeSettings.startHook(defaults), CommandModeSettings.endHook(defaults))
            }),
            frontApp: { NSWorkspace.shared.frontmostApplication?.localizedName }, events: AXScreenEvents(),
            look: { await lookOnce(pointer) })
        box.session = session
        settlerBox.inner = session.settler
        return session
    }
}

/// One look for the session: the frontmost window as JPEG, or why not. Only sizes and reason codes are ever logged.
private func lookOnce(_ pointer: CommandLookPointer) async -> CommandLookResult {
    pointer.clear() // a look that fails leaves no older screenshot to click on
    do {
        switch try await CommandLookCapture.capture() {
        case .frame(let frame):
            pointer.set(frame.anchor)
            return .image(CommandImage(mime: "image/jpeg", data: frame.jpeg))
        case .unavailable(.permissionDenied): return .denied
        case .unavailable(let reason): return .failed(reason.rawValue)
        }
    } catch {
        return .failed("cancelled")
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
