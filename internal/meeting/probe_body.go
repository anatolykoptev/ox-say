package meeting

// ChunkProbeRequest is one production map-step request (the real chunkSystem prompt and chunkSchema) over a short fixed
// transcript: what scripts/probe-notes-mlx.sh sends to the child, and what a test sends through the production path to
// compare the bytes.
func ChunkProbeRequest() Request {
	user := "This is part 1 of 1 of a meeting transcript. Write the notes for this part only.\n\nTRANSCRIPT PART:\n" +
		"Me: Let's ship the release on Friday.\nThem: Agreed. Dana will update the changelog by Thursday.\n"
	return Request{
		System:    chunkSystem(Labels{Me: "Me", Them: "Them"}, "en"),
		User:      user,
		Schema:    chunkSchema(),
		MaxTokens: maxAnswer,
	}
}

// ChunkProbeBody is the wire body of that request as HTTPChat sends it to an engine whose backend adds the extra
// top-level fields (notesBackend.ThinkingOff): the same serializer production uses, so an F1 pass verifies the real
// request, not a sibling of it.
func ChunkProbeBody(model string, extra map[string]any) ([]byte, error) {
	return HTTPChat{Model: model, Extra: extra}.Body(ChunkProbeRequest())
}
