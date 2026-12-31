import Foundation
import Network

/// Which URLSession a daemon request goes through. To a loopback address it must never go by the macOS system or PAC
/// proxy: the proxy would receive it in cleartext, owner bearer included.
enum DaemonSession {
    /// `URLSessionConfiguration.default` (the shared session's cache, cookies, credentials and timeouts) with no proxy.
    static let direct: URLSession = {
        let configuration = URLSessionConfiguration.default
        configuration.connectionProxyDictionary = [:]
        return URLSession(configuration: configuration)
    }()

    /// `direct` for a loopback host, the shared session for any other.
    static func session(for url: URL?) -> URLSession {
        guard let host = url?.host else { return .shared }
        let loopback = host.lowercased() == "localhost"
            || IPv4Address(host)?.isLoopback == true || IPv6Address(host)?.isLoopback == true
        return loopback ? direct : .shared
    }
}
