import AppKit
import ApplicationServices
import DictationCore

/// Settle signal from the frontmost app's accessibility notifications. One observer per settle: `begin` creates it,
/// the returned teardown removes its source from the main run loop and drops it. Nothing is read from a notification
/// (no AX call in the callback): it only stamps the time, so a burst costs one lock and one double each.
///
/// Threading: `begin` runs on the session's executor (never main), so the AX subscription IPC cannot stall the UI.
/// The observer's run-loop source goes on the main run loop (CFRunLoop calls are thread-safe) in the common modes,
/// so it keeps firing while a menu is tracking; the callback body is a timestamp store.
struct AXScreenEvents: ScreenEventSource {
    static let names = [
        kAXValueChangedNotification, kAXFocusedUIElementChangedNotification, kAXCreatedNotification,
        kAXUIElementDestroyedNotification, kAXWindowCreatedNotification, kAXTitleChangedNotification,
        kAXLayoutChangedNotification, kAXSelectedChildrenChangedNotification, kAXMenuOpenedNotification,
        kAXMenuClosedNotification,
    ]

    func begin(onEvent: @escaping @Sendable () -> Void) -> (@Sendable () -> Void)? {
        guard let app = NSWorkspace.shared.frontmostApplication else { return nil }
        let box = Unmanaged.passRetained(EventBox(onEvent))
        var created: AXObserver?
        let callback: AXObserverCallback = { _, _, _, refcon in
            guard let refcon else { return }
            Unmanaged<EventBox>.fromOpaque(refcon).takeUnretainedValue().fire()
        }
        guard AXObserverCreate(app.processIdentifier, callback, &created) == .success, let observer = created else {
            box.release()
            return nil
        }
        let root = AXUIElementCreateApplication(app.processIdentifier)
        // Registration must not hold the settle: each call gets 100 ms and the loop stops after 100 ms in all. The
        // probe poll runs regardless, and a notification counts once it is registered.
        AXUIElementSetMessagingTimeout(root, 0.1)
        let began = ProcessInfo.processInfo.systemUptime
        var added = 0
        for name in Self.names {
            if ProcessInfo.processInfo.systemUptime - began > 0.1 { break }
            if AXObserverAddNotification(observer, root, name as CFString, box.toOpaque()) == .success { added += 1 }
        }
        guard added > 0 else {
            box.release()
            return nil
        }
        // A different app coming to the front (a launch, a switch) is not one of the app's own notifications.
        let front = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didActivateApplicationNotification, object: nil, queue: nil) { _ in onEvent() }
        let source = AXObserverGetRunLoopSource(observer)
        CFRunLoopAddSource(CFRunLoopGetMain(), source, .commonModes)
        let handle = TeardownHandle(observer: observer, source: source, front: front, box: box)
        return { handle.run() }
    }
}

private final class EventBox {
    let onEvent: @Sendable () -> Void
    init(_ onEvent: @escaping @Sendable () -> Void) { self.onEvent = onEvent }
    func fire() { onEvent() }
}

/// Runs once: a second call (stop and cancel racing) does nothing.
private final class TeardownHandle: @unchecked Sendable {
    private let lock = NSLock()
    private var live: (observer: AXObserver, source: CFRunLoopSource, front: NSObjectProtocol, box: Unmanaged<EventBox>)?
    init(observer: AXObserver, source: CFRunLoopSource, front: NSObjectProtocol, box: Unmanaged<EventBox>) {
        live = (observer, source, front, box)
    }
    func run() {
        lock.lock(); let l = live; live = nil; lock.unlock()
        guard let l else { return }
        NSWorkspace.shared.notificationCenter.removeObserver(l.front)
        // Removing the source stops delivery. Subscriptions are not removed one by one: they are dropped when the
        // observer is released, which happens when `l` goes out of scope here (nothing else holds it).
        CFRunLoopRemoveSource(CFRunLoopGetMain(), l.source, .commonModes)
        CFRunLoopSourceInvalidate(l.source)
        // Released on main, after any callback already running there: the refcon is never freed under it.
        let box = l.box
        DispatchQueue.main.async { box.release() }
    }
}
