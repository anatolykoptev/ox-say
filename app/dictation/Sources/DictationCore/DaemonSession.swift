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
        guard var host = url?.host?.lowercased() else { return .shared }
        if host.hasSuffix(".") { host.removeLast() } // the fully qualified spelling of the same name
        let v6 = IPv6Address(host)
        let loopback = host == "localhost"
            || IPv4Address(host)?.rawValue.first == 127 // all of 127/8; isLoopback is 127.0.0.1 only
            || v6?.isLoopback == true
            || (v6?.isIPv4Mapped == true && v6?.asIPv4?.rawValue.first == 127)
        return loopback ? direct : .shared
    }
}
