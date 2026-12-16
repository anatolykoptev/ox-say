import AppKit

/// Where the outline around a command's target goes. Accessibility frames are global with the origin at the top left
/// of the primary display; a window frame is global with the origin at the bottom left of it. The same flip serves
/// every display, whatever side of the primary it sits on: only the primary's height matters.
public enum TargetOutline {
    /// Room between the element and the stroke.
    public static let padding: CGFloat = 3
    public static let lineWidth: CGFloat = 2.5
    public static let cornerRadius: CGFloat = 6
    /// How long the outline stays once shown, and how long it takes to fade (none with Reduce Motion).
    public static let visibleSeconds: TimeInterval = 0.6
    public static let fadeSeconds: TimeInterval = 0.15

    /// The panel frame for an accessibility frame, or nil when there is nothing to draw: an empty or non-finite frame,
    /// or one on none of `screens` (window-space frames, as `NSScreen.frame`).
    public static func panelFrame(forAXFrame ax: CGRect, primaryHeight: CGFloat, screens: [CGRect]) -> CGRect? {
        guard [ax.minX, ax.minY, ax.width, ax.height, primaryHeight].allSatisfy(\.isFinite), ax.width >= 2, ax.height >= 2
        else { return nil }
        let flipped = CGRect(x: ax.minX, y: primaryHeight - ax.maxY, width: ax.width, height: ax.height)
        guard screens.contains(where: { $0.intersects(flipped) }) else { return nil }
        return flipped.insetBy(dx: -padding, dy: -padding)
    }
}
