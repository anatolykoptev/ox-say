package daemon

import (
	"slices"
	"testing"

	"github.com/anatolykoptev/ox-say/internal/stt"
)

// A piece's empty stretch can hold English and speech the re-decode wrote in the speaker's language. What its words
// leave free is still Parakeet's when it is long enough to be speech, and a short rest is not.
// Mutations: in redecoded drop a stretch that has any word; cut at every gap whatever its length -> each RED.
func TestRedecodedKeepsWhatTheWordsLeaveFree(t *testing.T) {
	words := []stt.Word{{W: "bir", S: 7.3, E: 8}, {W: "iki", S: 9, E: 10.5}}
	got := redecoded("tinyasr", "bir iki", words, []stt.Segment{{S: 0, E: 11.3}})
	want := []stt.Segment{{S: 0, E: 7.3}, {S: 7.3, E: 10.5, Text: "bir iki"}}
	if !slices.Equal(got.Segments, want) {
		t.Fatalf("segments = %+v, want %+v", got.Segments, want)
	}
}
