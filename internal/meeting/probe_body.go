package meeting

import "encoding/json"

// ChunkProbeBody is the wire body of one production map-step request (the same newChatBody the notes run sends, with the
// real chunkSystem prompt and chunkSchema) over a short fixed transcript. scripts/probe-notes-mlx.sh sends it to the
// child to prove the engine enforces the PRODUCTION schema, not a stand-in: one definition, taken from the code.
func ChunkProbeBody(model string) ([]byte, error) {
	user := "This is part 1 of 1 of a meeting transcript. Write the notes for this part only.\n\nTRANSCRIPT PART:\n" +
		"Me: Let's ship the release on Friday.\nThem: Agreed. Dana will update the changelog by Thursday.\n"
	req := Request{
		System:    chunkSystem(Labels{Me: "Me", Them: "Them"}, "en"),
		User:      user,
		Schema:    chunkSchema(),
		MaxTokens: maxAnswer,
	}
	return json.Marshal(newChatBody(req, model))
}
