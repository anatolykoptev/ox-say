import ApplicationServices
import Foundation

/// An accessibility element that compares by identity (`CFEqual`), as the walk needs.
public struct AXElementHandle: Equatable {
    public let element: AXUIElement

    public init(_ element: AXUIElement) { self.element = element }

    public static func == (a: AXElementHandle, b: AXElementHandle) -> Bool { CFEqual(a.element, b.element) }
}

/// The real `AXNodeSource`: every element is read with ONE
/// `AXUIElementCopyMultipleAttributeValues` call (measured 12-16: 2.5-5x faster than
/// one call per attribute). Not exercised by tests: it needs a running app.
public struct AXUIElementNodeSource: AXNodeSource {
    /// A hung app answers within this or the read fails (the element is skipped).
    public static let timeout: Float = 1

    private static let names = [
        kAXRoleAttribute, kAXTitleAttribute, kAXDescriptionAttribute, kAXValueAttribute,
        kAXChildrenAttribute, kAXPositionAttribute, kAXSizeAttribute,
        // State and subrole ride the same batched call: no extra IPC round trip per node, only 4 more
        // attribute slots (7 -> 11) in the one request.
        kAXSubroleAttribute, kAXPlaceholderValueAttribute, kAXEnabledAttribute, kAXSelectedAttribute,
    ] as CFArray

    public init() {}

    public func read(_ handle: AXElementHandle) -> AXNodeRead<AXElementHandle>? {
        AXUIElementSetMessagingTimeout(handle.element, Self.timeout)
        var raw: CFArray?
        let error = AXUIElementCopyMultipleAttributeValues(handle.element, Self.names,
                                                           AXCopyMultipleAttributeOptions(rawValue: 0), &raw)
        guard error == .success, let values = raw as? [CFTypeRef], values.count == 11 else { return nil }
        // A per-attribute AXError comes back as an AXValue of type .axError: that attribute is missing.
        func present(_ v: CFTypeRef) -> CFTypeRef? {
            if CFGetTypeID(v) == AXValueGetTypeID(), AXValueGetType(v as! AXValue) == .axError { return nil }
            return v
        }
        func string(_ v: CFTypeRef) -> String? { present(v).flatMap { $0 as? String } }
        func point(_ v: CFTypeRef) -> CGPoint? {
            guard let v = present(v), CFGetTypeID(v) == AXValueGetTypeID() else { return nil }
            var p = CGPoint.zero
            return AXValueGetValue(v as! AXValue, .cgPoint, &p) ? p : nil
        }
        func size(_ v: CFTypeRef) -> CGSize? {
            guard let v = present(v), CFGetTypeID(v) == AXValueGetTypeID() else { return nil }
            var s = CGSize.zero
            return AXValueGetValue(v as! AXValue, .cgSize, &s) ? s : nil
        }
        func bool(_ v: CFTypeRef) -> Bool? {
            guard let v = present(v), CFGetTypeID(v) == CFBooleanGetTypeID() else { return nil }
            return CFBooleanGetValue((v as! CFBoolean))
        }
        // A checkbox or switch reports its state as a CFNumber (0, 1, 2 = mixed); a text field as a string.
        let number: Double? = present(values[3]).flatMap { v in
            CFGetTypeID(v) == CFNumberGetTypeID() ? (v as? NSNumber)?.doubleValue : nil
        }
        let children = (present(values[4]) as? [AXUIElement] ?? []).map(AXElementHandle.init)
        let frame = point(values[5]).flatMap { p in size(values[6]).map { CGRect(origin: p, size: $0) } }
        return AXNodeRead(role: string(values[0]), title: string(values[1]), description: string(values[2]),
                          value: string(values[3]), frame: frame, children: children,
                          placeholder: string(values[8]), enabled: bool(values[9]), selected: bool(values[10]),
                          number: number, subrole: string(values[7]))
    }

    /// The app's menu bar element, for the one-line menu summary; nil when the app publishes none.
    public static func menuBar(pid: pid_t) -> AXElementHandle? {
        let app = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(app, timeout)
        var v: CFTypeRef?
        guard AXUIElementCopyAttributeValue(app, kAXMenuBarAttribute as CFString, &v) == .success, let v,
              CFGetTypeID(v) == AXUIElementGetTypeID() else { return nil }
        return AXElementHandle(v as! AXUIElement)
    }

    /// The anchors an observation starts from, for one app. Windows, the focused window
    /// and the focused element (nil when the app publishes none).
    public static func anchors(pid: pid_t) -> (windows: [AXElementHandle], focusedWindow: AXElementHandle?,
                                               focusedElement: AXElementHandle?, mainWindow: AXElementHandle?) {
        let app = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(app, timeout)
        func element(_ name: String) -> AXElementHandle? {
            var v: CFTypeRef?
            guard AXUIElementCopyAttributeValue(app, name as CFString, &v) == .success, let v,
                  CFGetTypeID(v) == AXUIElementGetTypeID() else { return nil }
            return AXElementHandle(v as! AXUIElement)
        }
        var list: CFTypeRef?
        let windows = AXUIElementCopyAttributeValue(app, kAXWindowsAttribute as CFString, &list) == .success
            ? (list as? [AXUIElement] ?? []).map(AXElementHandle.init) : []
        return (windows, element(kAXFocusedWindowAttribute), element(kAXFocusedUIElementAttribute),
                element(kAXMainWindowAttribute))
    }
}

/// Chromium and Electron publish their tree only once a client asks for it (#220).
/// The observation needs the tree, and the executor acts on it afterwards, so unlike
/// the selection read the switch is left on.
public enum AXTreeWake {
    /// Switches the app's tree on when it is a web-engine app that has it off.
    /// Returns true when it wrote the attribute (the tree then needs a moment to appear).
    /// An app that is neither is never touched; neither is one while VoiceOver or Switch
    /// Control is on (the user's tree may depend on the attribute), or one whose value
    /// could not be read.
    @discardableResult
    public static func ensure(identity: AppIdentity, attributes: AXAppAttributes, assistiveTechOn: Bool) -> Bool {
        guard let kind = WebAppKind.classify(identity), !assistiveTechOn else { return false }
        switch attributes.read(kind.attribute) {
        case .bool(true), .error: return false
        case .bool(false), .unsupported: return attributes.write(kind.attribute, true) == 0
        }
    }
}
