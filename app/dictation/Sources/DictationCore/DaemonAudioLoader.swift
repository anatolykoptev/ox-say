import AVFoundation
import UniformTypeIdentifiers

/// The asset for a WAV the daemon serves. AVFoundation loads an `http:` asset itself, by the system or PAC proxy, so
/// this asset has a scheme it cannot load: it asks this delegate, which fetches bounded ranges through `DaemonSession`.
/// Nothing is written to disk. `asset.resourceLoader` holds its delegate weakly: keep the loader as long as the item.
public final class DaemonAudioLoader: NSObject, AVAssetResourceLoaderDelegate, @unchecked Sendable {
    /// The address AVFoundation sees; the real one stays here.
    public let asset = AVURLAsset(url: URL(string: "oxsay-audio:meeting")!)
    private let url: URL
    private let chunkBytes: Int64
    // The two below, and every call on a loading request: on `queue` only.
    private let queue = DispatchQueue(label: "oxsay.daemon-audio")
    private var fetches: [ObjectIdentifier: URLSessionDataTask] = [:]
    private var cancelled = false

    public init(url: URL, chunkBytes: Int = 1 << 20) {
        self.url = url
        self.chunkBytes = Int64(chunkBytes)
        super.init()
        asset.resourceLoader.setDelegate(self, queue: queue)
    }

    /// Stops every fetch in flight; nothing is fetched afterwards.
    public func cancel() {
        queue.async { [self] in
            cancelled = true
            fetches.values.forEach { $0.cancel() }
            fetches = [:]
        }
    }

    public func resourceLoader(_ resourceLoader: AVAssetResourceLoader,
                               shouldWaitForLoadingOfRequestedResource loading: AVAssetResourceLoadingRequest) -> Bool {
        guard !cancelled else { return false }
        fetch(loading)
        return true
    }

    public func resourceLoader(_ resourceLoader: AVAssetResourceLoader, didCancel loading: AVAssetResourceLoadingRequest) {
        fetches.removeValue(forKey: ObjectIdentifier(loading))?.cancel()
    }

    /// One range of at most `chunkBytes`, from where the request stands.
    private func fetch(_ loading: AVAssetResourceLoadingRequest) {
        let wanted = loading.dataRequest
        let from = wanted?.currentOffset ?? 0
        var count: Int64 = 2 // a request for the content information alone
        if let wanted {
            count = chunkBytes
            if !wanted.requestsAllDataToEndOfResource {
                count = min(count, wanted.requestedOffset + Int64(wanted.requestedLength) - from)
            }
        }
        var request = URLRequest(url: url)
        request.setValue("bytes=\(from)-\(from + count - 1)", forHTTPHeaderField: "Range")
        let task = DaemonSession.session(for: url).dataTask(with: request) { [weak self] body, response, error in
            guard let self else { return }
            queue.async { self.answer(loading, from: from, count: count, body, response, error) }
        }
        fetches[ObjectIdentifier(loading)] = task
        task.resume()
    }

    private func answer(_ loading: AVAssetResourceLoadingRequest, from: Int64, count: Int64,
                        _ body: Data?, _ response: URLResponse?, _ error: Error?) {
        // Gone from the table: cancelled, and AVFoundation no longer listens.
        guard fetches.removeValue(forKey: ObjectIdentifier(loading)) != nil, !loading.isCancelled else { return }
        guard error == nil, let body, let total = Self.total(response, holding: body.count, from: from, count: count) else {
            loading.finishLoading(with: error ?? URLError(.badServerResponse))
            return
        }
        if let information = loading.contentInformationRequest {
            information.contentType = UTType.wav.identifier
            information.contentLength = total
            information.isByteRangeAccessSupported = true
        }
        if let wanted = loading.dataRequest {
            wanted.respond(with: body)
            let end = wanted.requestsAllDataToEndOfResource
                ? total : min(total, wanted.requestedOffset + Int64(wanted.requestedLength))
            if wanted.currentOffset < end { return fetch(loading) }
        }
        loading.finishLoading()
    }

    /// The resource's length, only from a 206 that holds the whole range asked for (cut short by the resource's end
    /// alone): a truncated range must never pass for a complete one.
    static func total(_ response: URLResponse?, holding bytes: Int, from: Int64, count: Int64) -> Int64? {
        guard let http = response as? HTTPURLResponse, http.statusCode == 206,
              let header = http.value(forHTTPHeaderField: "Content-Range"), header.hasPrefix("bytes ") else { return nil }
        let numbers = header.split { !$0.isNumber }.compactMap { Int64($0) } // first, last, total
        guard numbers.count == 3, numbers[0] == from, numbers[1] == min(from + count, numbers[2]) - 1,
              Int64(bytes) == numbers[1] - from + 1 else { return nil }
        return numbers[2]
    }
}
