import Foundation

/// What the daemon's `GET /v1/meetings/notes-model/reachable` says about the external notes model server. `unknown`
/// is every answer that proves nothing: not asked yet, the probe in flight, an older daemon without the route (404),
/// a daemon that could not be asked, or an engine that is not external.
public enum NotesReachability: Equatable {
    case unknown
    case reachable
    /// The server does not answer (transport error, timeout, or an HTTP status other than 200).
    case notAnswering
    /// It answers but does not list the notes model; the id is the one the daemon would ask for.
    case modelNotServed(model: String)
    /// The daemon cannot read the server's key file.
    case keyUnreadable

    /// The route's JSON. An engine that is not "external", or a shape this app does not know, is `unknown`.
    public static func decode(_ data: Data) -> NotesReachability {
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              obj["engine"] as? String == "external", let reachable = obj["reachable"] as? Bool else { return .unknown }
        if reachable { return .reachable }
        switch obj["reason"] as? String {
        case "model_not_served": return .modelNotServed(model: obj["model"] as? String ?? "")
        case "key_unreadable": return .keyUnreadable
        case "unreachable": return .notAnswering
        case let reason? where reason.hasPrefix("http_"): return .notAnswering
        default: return .unknown
        }
    }
}
