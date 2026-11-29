package meeting

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/stt"
)

// The product rule for the far side's voices (design: "P0d diarization spike"; plan Task 20, Decision 7).
// The constants come from the FluidAudio spike's 44 channels (11 single-speaker, 12 long single-speaker up to
// 112 minutes, 15 two-speaker, 6 mixes; TestDecideOnTheSpikeChannels pins each): FluidAudio's biggest spurious
// cluster was 5 s, the quietest real speaker of a pair 54.7 s, of a four-person mix 78.7 s and 10 % of the speech.
const (
	// SubstantialSeconds and SubstantialShare: a cluster counts as a person only
	// when it holds at least this much speech AND this share of all diarized speech.
	// 45 s sits between the 5 s spurious cluster and the 54.7 s quiet speaker. The share bar only matters on long
	// recordings (it binds above 25 min of speech); it was 8 %, which caps a meeting at 12 voices and, with a chair
	// holding half the speech, at 6: on three public hour-long meetings (TestDecideKeepsEveryClusterOfALongMeeting)
	// it folded 2 to 4 real clusters into the nearest voice and cost 9 and 20 points of who-said-what accuracy.
	// Every cluster of 45 s or more in those meetings was a real voice. 3 % was picked on those three meetings (2 % and
	// 4 % score the same there); the cost is a false split of one speaker between 3 % and 8 % of the speech, which
	// used to fold back into its speaker and is now a voice of its own: of the 15 files of the 2026-10-30 bake-off
	// it changes one, ru_movie_podcast (a 319 s false split, 5.6 %, 3 speakers read as 4). Only speaker embeddings
	// can tell that split from a real quiet speaker.
	SubstantialSeconds = 45.0
	SubstantialShare   = 0.03
	// AutoVoices: this many substantial clusters or more label the transcript
	// "Speaker 1..N" by themselves. Exactly two keep the single far-side label and
	// offer the split.
	AutoVoices = 3
	// flipSeconds: a word shorter than this between two words of one speaker is
	// that speaker's (the spike's join.py smoothing).
	flipSeconds = 0.5
	// nearSeconds: a word with no overlapping segment takes the nearest segment
	// when it lies within this distance.
	nearSeconds = 1.0
	// DiarizationVersion is the ox-diar JSON schema this package reads.
	DiarizationVersion = 1
)

// Why a meeting has no voices (Manifest.DiarReason). The unavailable ones are found before anything runs
// (Deps.DiarizeReady, or ox-diar's own refusal); the others are what a run did.
const (
	DiarOSTooOld        = "os_too_old"       // macOS older than 15: Apple's BNNS bug can crash the Core ML models there
	DiarCPUUnsupported  = "cpu_unsupported"  // this CPU is not covered (set only if the Intel smoke of Task 20a failed)
	DiarEngineMissing   = "engine_missing"   // this install has no ox-diar
	DiarModelsMissing   = "models_missing"   // the models were never fetched, or the fetch was cut short
	DiarModelsUnusable  = "models_unusable"  // the models are all there and will not load (corrupt, or not plannable on this hardware)
	DiarInputUnreadable = "input_unreadable" // ox-diar could not read the channel file (exit 4): a retry meets the same file
	DiarTooLong         = "too_long"         // the far-side recording is longer than ox-diar can hold in memory
	DiarEngineError     = "engine_error"     // ox-diar exited with an error
	DiarBadOutput       = "bad_output"       // ox-diar's answer could not be read
	DiarTimeout         = "timeout"          // ox-diar ran past its limit
)

// retryableUnavailable are the DiarReason codes of a WarnDiarUnavailable meeting that a later retry can fix, because
// the cause lives in the install or the Mac and not in the recording: the engine or models arrive with a download or
// an update, an OS upgrade clears os_too_old. Deps.DiarizeReady decides at the moment of the retry whether the cause is
// gone. Not here: models_unusable (the models are all there and will not load: DiarizeReady would say ready and the run
// fail again), input_unreadable (the same file), too_long (the same recording), and any code this build does not know.
// The app mirrors the failed kind by itself (DiarProblem.canRetry); this table is the one source for unavailable.
var retryableUnavailable = map[string]bool{
	DiarOSTooOld: true, DiarCPUUnsupported: true, DiarEngineMissing: true, DiarModelsMissing: true,
}

// DiarUnavailableError is what Deps.Diarize returns when ox-diar itself says this Mac cannot do it, for a reason that
// trying again will not change: it exits 5 on macOS older than 15, 4 when the channel file is unreadable, and 3 when the models, though marked complete,
// will not load (a corrupt file, or a model Core ML cannot plan for this hardware). The meeting records
// WarnDiarUnavailable, not WarnNoDiarization, so the app offers no "Try Again" that would transcribe the call a
// second time for nothing. Detail is ox-diar's last words, for the log.
type DiarUnavailableError struct{ Reason, Detail string }

func (e *DiarUnavailableError) Error() string {
	if e.Detail == "" {
		return "meeting: diarization unavailable: " + e.Reason
	}
	return "meeting: diarization unavailable: " + e.Reason + ": " + e.Detail
}

// Voice modes of a meeting (Manifest.VoiceMode).
const (
	VoicesAuto  = "auto"  // three or more substantial voices: the transcript names them
	VoicesOffer = "offer" // exactly two: one far-side label, "split by voice" on offer
)

// Diarization is ox-diar's answer for a them.pcm (work/diarization.json): speakers are the clusters that kept a
// segment, ids 0..n-1 by descending speech; segments are the exclusive timeline.
type Diarization struct {
	Version   int            `json:"version"`
	DurationS float64        `json:"duration_s"`
	Speakers  []DiarSpeaker  `json:"speakers"`
	Segments  []DiarSegment  `json:"segments"`
	Timing    map[string]any `json:"timing_s,omitempty"`
}

// DiarSpeaker is one cluster: its id is the index ox-diar numbers segments by.
type DiarSpeaker struct {
	ID        int       `json:"id"`
	SpeechS   float64   `json:"speech_s"`
	Embedding []float32 `json:"embedding,omitempty"`
}

// DiarSegment is one exclusive span of one cluster, in seconds of the channel.
type DiarSegment struct {
	S   float64 `json:"s"`
	E   float64 `json:"e"`
	Spk int     `json:"spk"`
}

// ParseDiarization reads and validates ox-diar's JSON: a known version, every
// speaker id equal to its index, every segment inside the speaker list, with end after start, and the segments
// in order and not overlapping (the exclusive timeline Decide and AssignVoices rely on).
func ParseDiarization(raw []byte) (*Diarization, error) {
	var d Diarization
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("meeting: diarization: %w", err)
	}
	if d.Version != DiarizationVersion {
		return nil, fmt.Errorf("meeting: diarization version %d, want %d", d.Version, DiarizationVersion)
	}
	for i, sp := range d.Speakers { // Decide and AssignVoices index by speaker id
		if sp.ID != i {
			return nil, fmt.Errorf("meeting: diarization speaker %d has id %d: ids must be dense and equal to their index", i, sp.ID)
		}
	}
	prevEnd := 0.0
	for i, s := range d.Segments { // AssignVoices binary-searches the segments by end: they must not overlap
		if s.Spk < 0 || s.Spk >= len(d.Speakers) || !(s.E > s.S) || s.S < prevEnd {
			return nil, fmt.Errorf("meeting: diarization segment %d overlaps the one before, is out of order or names no speaker", i)
		}
		prevEnd = s.E
	}
	return &d, nil
}

// Plan is the product rule applied to one diarization.
type Plan struct {
	// Mode is VoicesAuto, VoicesOffer or "" (one far-side label, nothing to offer).
	Mode string
	// Group maps a cluster id to its voice group (0..Voices-1): substantial
	// clusters are their own group, every other cluster joins the substantial one
	// nearest it — by centroid (cosine) when it and every substantial cluster
	// carry an embedding, by time when any does not. Empty when Mode is "".
	Group map[int]int
	// Voices is the number of substantial clusters.
	Voices int
}

// Decide applies the rule: count the substantial clusters, assign the rest.
func Decide(d *Diarization) Plan {
	var total float64
	for _, s := range d.Speakers {
		total += s.SpeechS
	}
	var big []int
	for _, s := range d.Speakers {
		if total > 0 && s.SpeechS >= SubstantialSeconds && s.SpeechS/total >= SubstantialShare {
			big = append(big, s.ID)
		}
	}
	p := Plan{Voices: len(big)}
	switch {
	case len(big) >= AutoVoices:
		p.Mode = VoicesAuto
	case len(big) == 2:
		p.Mode = VoicesOffer
	default:
		return Plan{Voices: len(big)}
	}
	byID := map[int]DiarSpeaker{}
	for _, s := range d.Speakers {
		byID[s.ID] = s
	}
	segsBySpk := map[int][]DiarSegment{}
	for _, s := range d.Segments {
		segsBySpk[s.Spk] = append(segsBySpk[s.Spk], s)
	}
	bigSegs := make([][]DiarSegment, len(big))
	bigEmb := true
	for g, id := range big {
		bigSegs[g] = segsBySpk[id]
		bigEmb = bigEmb && len(byID[id].Embedding) > 0
	}
	p.Group = map[int]int{}
	for g, id := range big {
		p.Group[id] = g
	}
	for _, s := range d.Speakers {
		if _, ok := p.Group[s.ID]; ok {
			continue
		}
		if len(s.Embedding) > 0 && bigEmb {
			best, bestSim := 0, math.Inf(-1)
			for g, id := range big {
				if sim := cosine(s.Embedding, byID[id].Embedding); sim > bestSim {
					best, bestSim = g, sim
				}
			}
			p.Group[s.ID] = best
		} else {
			p.Group[s.ID] = nearestInTime(segsBySpk[s.ID], bigSegs)
		}
	}
	return p
}

func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// nearestInTime joins a minor cluster to the substantial one nearest it in
// time, the fallback when an engine emits no embeddings (Nemotron writes
// `embedding: []`): the smallest sum, over the minor's segments, of the gap
// from a segment to that cluster's nearest one wins, a tie going to the
// earlier entry of big. A substantial cluster with no segments can never win
// (its sum is infinite); a minor one with no segments joins big[0].
func nearestInTime(minor []DiarSegment, big [][]DiarSegment) int {
	if len(minor) == 0 {
		return 0
	}
	best, bestSum := 0, math.Inf(1)
	for g, segs := range big {
		var sum float64
		for _, m := range minor {
			sum += segGap(m, segs)
		}
		if sum < bestSum {
			best, bestSum = g, sum
		}
	}
	return best
}

// segGap is the gap between m and the nearest segment of segs — 0 when they
// touch or overlap. segs are in order, so once one starts past m the rest are
// only farther.
func segGap(m DiarSegment, segs []DiarSegment) float64 {
	gap := math.Inf(1)
	for _, s := range segs {
		g := math.Max(s.S-m.E, m.S-s.E)
		if g <= 0 {
			return 0
		}
		gap = math.Min(gap, g)
		if s.S > m.E {
			break
		}
	}
	return gap
}

// VoiceID is the Turn.Voice of voice number n (1-based, by first appearance).
func VoiceID(n int) string { return fmt.Sprintf("%s:%d", SpeakerThem, n) }

// AssignVoices gives each of the far side's words a voice, "them:<n>" with n
// counted from 1 in order of first appearance, or "" for a plan without voices.
//  1. the segment overlapping the word the most (segments are exclusive, so this
//     is usually the only one); a word between segments takes the nearest one
//     within nearSeconds; a word farther than that takes the previous word's
//     voice, or the next word's at the start;
//  2. a word shorter than flipSeconds between two words of one voice joins it
//     (one pass in word order, each decision seeing the earlier ones).
func AssignVoices(words []stt.Word, d *Diarization, p Plan) []string {
	out := make([]string, len(words))
	if p.Mode == "" || len(words) == 0 {
		return out
	}
	group := make([]int, len(words))
	for i, w := range words {
		group[i] = voiceOfWord(w, d, p)
	}
	for i := range group { // a word no segment explains: its neighbour's voice
		if group[i] >= 0 {
			continue
		}
		if i > 0 && group[i-1] >= 0 {
			group[i] = group[i-1]
		}
	}
	for i := len(group) - 1; i >= 0; i-- {
		if group[i] < 0 && i+1 < len(group) {
			group[i] = group[i+1]
		}
	}
	for i := 1; i+1 < len(group); i++ {
		if group[i-1] >= 0 && group[i-1] == group[i+1] && group[i] != group[i-1] && words[i].E-words[i].S < flipSeconds {
			group[i] = group[i-1]
		}
	}
	number := map[int]int{} // group -> 1-based order of first appearance
	for i, g := range group {
		if g < 0 {
			continue
		}
		if _, ok := number[g]; !ok {
			number[g] = len(number) + 1
		}
		out[i] = VoiceID(number[g])
	}
	return out
}

// voiceOfWord returns the voice group of one word, or -1.
func voiceOfWord(w stt.Word, d *Diarization, p Plan) int {
	segs := d.Segments
	i := sort.Search(len(segs), func(i int) bool { return segs[i].E > w.S })
	overlap := map[int]float64{}
	for ; i < len(segs) && segs[i].S < w.E; i++ {
		overlap[p.Group[segs[i].Spk]] += math.Min(segs[i].E, w.E) - math.Max(segs[i].S, w.S)
	}
	best, bestV := -1, 0.0
	for g, v := range overlap { // the largest overlap; a tie goes to the lower group
		if v > bestV || (v == bestV && best >= 0 && g < best) {
			best, bestV = g, v
		}
	}
	if best >= 0 {
		return best
	}
	mid := (w.S + w.E) / 2
	j := sort.Search(len(segs), func(i int) bool { return segs[i].S > mid })
	near, nearD := -1, nearSeconds
	for _, k := range []int{j - 2, j - 1, j, j + 1} {
		if k < 0 || k >= len(segs) {
			continue
		}
		dist := math.Min(math.Abs(segs[k].S-mid), math.Abs(segs[k].E-mid))
		if dist < nearD {
			near, nearD = p.Group[segs[k].Spk], dist
		}
	}
	return near
}

// SplitByVoice cuts every far-side turn where its voice changes. voice maps a
// word, by its (start, end), to its voice. The turns keep their order; "me"
// turns pass through untouched. Run it after DropEcho: that gate measures whole
// channel turns, and adjacent voice turns would double-count its overlap.
func SplitByVoice(turns []Turn, voice map[[2]float64]string) []Turn {
	out := make([]Turn, 0, len(turns))
	for _, t := range turns {
		if t.Speaker != SpeakerThem || len(t.Words) == 0 {
			out = append(out, t)
			continue
		}
		start := 0
		flush := func(end int) {
			ws := t.Words[start:end]
			text := make([]string, len(ws))
			for i, w := range ws {
				text[i] = strings.TrimSpace(w.W)
			}
			out = append(out, Turn{Speaker: SpeakerThem, Voice: voice[[2]float64{ws[0].S, ws[0].E}], S: ws[0].S, E: ws[len(ws)-1].E,
				Text: strings.Join(text, " "), Words: ws})
		}
		for i := 1; i < len(t.Words); i++ {
			if voice[[2]float64{t.Words[i].S, t.Words[i].E}] != voice[[2]float64{t.Words[start].S, t.Words[start].E}] {
				flush(i)
				start = i
			}
		}
		flush(len(t.Words))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].S < out[j].S })
	return out
}
