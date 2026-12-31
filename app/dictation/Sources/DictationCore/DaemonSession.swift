import Foundation
import Network

/// Which URLSession a daemon request goes through. To a loopback address it must never go by the macOS system or PAC
/// proxy: the proxy would receive it in cleartext: audio, text, screen content and the owner bearer.
/// AVFoundation loads an `http:` asset itself and does not come here: meeting playback goes through `DaemonAudioLoader`.
public enum DaemonSession {
    /// `URLSessionConfiguration.default` (the shared session's cache, cookies, credentials and timeouts) with no proxy.
    static let direct: URLSession = {
        let configuration = URLSessionConfiguration.default
        configuration.connectionProxyDictionary = [:]
        return URLSession(configuration: configuration)
    }()

    /// `direct` for a loopback host, the shared session for any other.
    public static func session(for url: URL?) -> URLSession {
        guard let host = url?.host else { return .shared }
        let loopback = host.lowercased() == "localhost"
            || IPv4Address(host)?.rawValue.first == 127 // all of 127/8; isLoopback is 127.0.0.1 only
            || IPv6Address(host)?.isLoopback == true
        return loopback ? direct : .shared
    }
}
