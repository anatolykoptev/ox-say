import Foundation

/// A meeting id as a URL path segment. The daemon's ids are `YYYYMMDD-HHMMSS-<6 hex>`; the client accepts any
/// non-empty run of ASCII letters, digits, `-` and `_` (the daemon answers 404 to the rest), so nothing the client
/// is handed can add a path segment (`/`, `..`), a query (`?`), a fragment or an escape (`%`).
enum MeetingID {
    static func isSafe(_ id: String) -> Bool {
        !id.isEmpty && id.utf8.allSatisfy { ($0 >= 0x30 && $0 <= 0x39) || ($0 >= 0x41 && $0 <= 0x5A) || ($0 >= 0x61 && $0 <= 0x7A) || $0 == 0x2D || $0 == 0x5F }
    }

    /// What the audio address uses for an id that is not safe: one inert segment the daemon answers 404 to.
    static let inert = "invalid-id"
}

extension StudioClient {
    /// `v1/meetings/{id}{tail}`, or `StudioError.badResponse` for an id that is not one plain segment: the id came
    /// out of a daemon answer the app cannot trust, and nothing is sent.
    func meetingPath(_ id: String, _ tail: String = "") throws -> String {
        guard MeetingID.isSafe(id) else { throw StudioError.badResponse }
        return "v1/meetings/\(id)\(tail)"
    }
}

/// The meeting calls to the ox-say daemon, on the studio client's transport
/// and error handling.
extension StudioClient {
    /// POST /v1/meetings: opens a meeting and returns the directory to record into.
    public func createMeeting(title: String, source: String, me: String, them: String, speaker: String = "", echoRisk: Bool) async throws -> MeetingInfo {
        // The daemon answers 400 to a text over its caps; a long display name must not stop a recording (#252).
        var labels = ["me": MeetingLimits.clamp(me, to: MeetingLimits.labelMax), "them": MeetingLimits.clamp(them, to: MeetingLimits.labelMax)]
        if !speaker.isEmpty { labels["speaker"] = MeetingLimits.clamp(speaker, to: MeetingLimits.labelMax) }
        let body = try JSONSerialization.data(withJSONObject: [
            "title": MeetingLimits.clamp(title, to: MeetingLimits.titleMax), "source": MeetingLimits.clamp(source, to: MeetingLimits.sourceMax),
            "labels": labels, "echo_risk": echoRisk,
        ] as [String: Any], options: [.sortedKeys])
        let data = try await succeed(post("v1/meetings", body: body, timeout: Self.quickTimeout))
        guard let info = MeetingInfo.decode(data), info.dir != nil else { throw StudioError.badResponse }
        return info
    }

    /// POST /v1/meetings/{id}/finish: the recording is over; transcription starts.
    public func finishMeeting(id: String, timeout: TimeInterval = StudioClient.quickTimeout) async throws -> MeetingInfo {
        let data = try await succeed(post(try meetingPath(id, "/finish"), body: nil, timeout: timeout))
        guard let info = MeetingInfo.decode(data) else { throw StudioError.badResponse }
        return info
    }

    /// GET /v1/meetings/{id}, with the notes and transcript texts when asked.
    public func meeting(id: String, withTexts: Bool = false) async throws -> MeetingInfo {
        var request = get(try meetingPath(id))
        if withTexts { request.timeoutInterval = Self.meetingTextsTimeout }
        if withTexts, let url = request.url, var parts = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            parts.queryItems = [URLQueryItem(name: "include", value: "notes,transcript")]
            request.url = parts.url
        }
        let data = try await succeed(request)
        guard let info = MeetingInfo.decode(data) else { throw StudioError.badResponse }
        return info
    }

    /// GET /v1/meetings: newest first.
    public func meetings() async throws -> [MeetingInfo] {
        let data = try await succeed(get("v1/meetings"))
        guard let list = MeetingInfo.decodeList(data) else { throw StudioError.badResponse }
        return list
    }

    /// POST /v1/meetings/{id}/notes: write the notes again (after the model arrived).
    public func retryMeetingNotes(id: String) async throws {
        _ = try await succeed(post(try meetingPath(id, "/notes"), body: nil, timeout: Self.quickTimeout))
    }

    /// POST /v1/meetings/{id}/voices: tell the far side's voices apart again (the voice engine broke the first
    /// time). The daemon transcribes the meeting again, which `retryMeetingNotes` never does.
    public func retryMeetingVoices(id: String) async throws {
        _ = try await succeed(post(try meetingPath(id, "/voices"), body: nil, timeout: Self.quickTimeout))
    }

    /// PATCH /v1/meetings/{id}: the user's title. Trimmed and cut to the daemon's cap first (the daemon answers 400 to
    /// a longer one). The answer is the meeting as it is now.
    public func renameMeeting(id: String, title: String) async throws -> MeetingInfo {
        let body = try JSONSerialization.data(withJSONObject: ["title": MeetingLimits.clamp(title, to: MeetingLimits.titleMax)])
        var request = post(try meetingPath(id), body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PATCH"
        let data = try await succeed(request)
        guard let info = MeetingInfo.decode(data) else { throw StudioError.badResponse }
        return info
    }

    /// DELETE /v1/meetings/{id}: removes the meeting from the daemon. A meeting that is recording or being processed
    /// answers 409 (`StudioError.refused(status: 409, …)`).
    public func deleteMeeting(id: String) async throws {
        var request = get(try meetingPath(id))
        request.httpMethod = "DELETE"
        _ = try await succeed(request)
    }

    /// GET /v1/meetings/settings: what the daemon itself keeps (how long the audio stays).
    public func meetingDaemonSettings() async throws -> MeetingDaemonSettings {
        let data = try await succeed(get("v1/meetings/settings"))
        guard let settings = MeetingDaemonSettings.decode(data) else { throw StudioError.badResponse }
        return settings
    }

    /// GET /v1/meetings/notes-model/reachable: whether the external notes model server answers. An older daemon without
    /// the route (404) proves nothing, so it is `unknown`; any other failure throws and the caller keeps what it had.
    public func notesModelReachability() async throws -> NotesReachability {
        let (data, status) = try await perform(get("v1/meetings/notes-model/reachable", timeout: Self.quickTimeout))
        if status == 404 { return .unknown }
        guard (200..<300).contains(status) else { throw Self.refusal(status: status, body: data) }
        return NotesReachability.decode(data)
    }

    /// PUT /v1/meetings/settings: how long the daemon keeps audio (0 = forever).
    public func setMeetingRetention(days: Int) async throws {
        let body = try JSONSerialization.data(withJSONObject: ["retention_days": days])
        var request = post("v1/meetings/settings", body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PUT"
        _ = try await succeed(request)
    }

    /// PUT /v1/meetings/settings: `llm_endpoint` on/off — whether other local apps may reach the notes model
    /// through the daemon's OpenAI-compatible surface. Turning it ON is the owner's call: the daemon wants the owner
    /// bearer (`owner.token`, read by the caller at this moment and kept nowhere) and answers 401 without it. Off
    /// needs nobody, so a missing token does not stop it.
    public func setLLMEndpoint(on: Bool, ownerToken: String?) async throws {
        if on, ownerToken == nil { throw LLMEndpointOwnerError.tokenMissing }
        let body = try JSONSerialization.data(withJSONObject: ["llm_endpoint": on ? "on" : "off"])
        var request = post("v1/meetings/settings", body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PUT"
        if let ownerToken { request.setValue("Bearer \(ownerToken)", forHTTPHeaderField: "Authorization") }
        _ = try await ownerRequest(request)
    }

    /// PUT /v1/meetings/settings: `command_mode_enabled` — whether the daemon answers `POST /v1/command/turn`. Turning it ON
    /// is the owner's call, like the endpoint: the owner bearer goes with it (a missing token sends nothing), off needs none.
    public func setCommandMode(on: Bool, ownerToken: String?) async throws {
        if on, ownerToken == nil { throw LLMEndpointOwnerError.tokenMissing }
        let body = try JSONSerialization.data(withJSONObject: ["command_mode_enabled": on])
        var request = post("v1/meetings/settings", body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PUT"
        if let ownerToken { request.setValue("Bearer \(ownerToken)", forHTTPHeaderField: "Authorization") }
        _ = try await ownerRequest(request)
    }

    /// GET /v1/meetings/llm-endpoint/key: the per-install bearer other apps send, for the owner only.
    public func llmEndpointKey(ownerToken: String?) async throws -> String {
        try decodeKey(await ownerRequest(try ownerAuthorized(get("v1/meetings/llm-endpoint/key"), ownerToken)))
    }

    /// POST /v1/meetings/llm-endpoint/key: a fresh per-install bearer for the endpoint, for the owner only; the old
    /// one stops working the moment the daemon answers.
    public func regenerateLLMEndpointKey(ownerToken: String?) async throws -> String {
        let request = post("v1/meetings/llm-endpoint/key", body: nil, timeout: Self.quickTimeout)
        return try decodeKey(await ownerRequest(try ownerAuthorized(request, ownerToken)))
    }

    private func ownerAuthorized(_ request: URLRequest, _ ownerToken: String?) throws -> URLRequest {
        guard let ownerToken else { throw LLMEndpointOwnerError.tokenMissing }
        var request = request
        request.setValue("Bearer \(ownerToken)", forHTTPHeaderField: "Authorization")
        return request
    }

    /// `succeed`, with the daemon's 401 for a missing or wrong owner bearer named as such.
    private func ownerRequest(_ request: URLRequest) async throws -> Data {
        do { return try await succeed(request) } catch StudioError.refused(401, _) { throw LLMEndpointOwnerError.denied }
    }

    private func decodeKey(_ data: Data) throws -> String {
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let key = obj["llm_endpoint_key"] as? String, !key.isEmpty else { throw StudioError.badResponse }
        return key
    }

    /// PUT /v1/meetings/settings: live captions on or off. Only this field is sent; a PUT keeps the rest.
    public func setMeetingLiveCaptions(_ on: Bool) async throws {
        let body = try JSONSerialization.data(withJSONObject: ["live_captions": on])
        var request = post("v1/meetings/settings", body: body, timeout: Self.quickTimeout)
        request.httpMethod = "PUT"
        _ = try await succeed(request)
    }

    /// POST /v1/meetings/notes-model/install: download the notes model.
    public func installNotesModel() async throws {
        _ = try await succeed(post("v1/meetings/notes-model/install", body: nil, timeout: Self.quickTimeout))
    }

    /// GET /v1/meetings/{id}/speakers: the far side's speakers as the transcript shows them.
    public func speakers(id: String) async throws -> SpeakersState {
        let data = try await succeed(get(try meetingPath(id, "/speakers")))
        guard let state = SpeakersState.decode(data) else { throw StudioError.badResponse }
        return state
    }

    /// PATCH /v1/meetings/{id}/speakers: names, merges and the split. The daemon writes the transcript
    /// again and queues the notes to be written again; the answer is the new state.
    public func editSpeakers(id: String, edits: SpeakerEdits) async throws -> SpeakersState {
        var request = post(try meetingPath(id, "/speakers"), body: try edits.body(), timeout: Self.quickTimeout)
        request.httpMethod = "PATCH"
        let data = try await succeed(request)
        guard let state = SpeakersState.decode(data) else { throw StudioError.badResponse }
        return state
    }
}
