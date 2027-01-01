package stt

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/pcm"
)

// pieceServer answers each posted piece with one segment and one word in the half second after the 1 s lead-in, in "tr" then "en" turns,
// and records each piece's samples.
type pieceServer struct {
	mu     sync.Mutex
	pieces [][]int16
	status int
	// drop makes the next request end without an answer, as a child that died.
	drop bool
}

func (p *pieceServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.drop {
		p.drop = false
		panic(http.ErrAbortHandler)
	}
	at := bytes.Index(body, []byte("RIFF"))
	var clip pcm.Clip
	err := errors.New("no audio")
	if at >= 0 {
		clip, err = pcm.Decode(wavOf(body[at:]))
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Every post starts with a second of silence before the audio itself.
	if len(clip.S) < 16000 || slices.ContainsFunc(clip.S[:16000], func(s int16) bool { return s != 0 }) {
		http.Error(w, "no lead-in", http.StatusBadRequest)
		return
	}
	p.pieces = append(p.pieces, clip.S[16000:])
	n := len(p.pieces)
	w.WriteHeader(p.status)
	lang := []string{"tr", "en"}[(n-1)%2]
	_, _ = fmt.Fprintf(w, `{"engine":"tinyasr","language":%q,"text":"p%d","segments":[{"s":1,"e":1.5,"text":"p%d"}],`+
		`"words":[{"w":"p%d","s":1.25,"e":1.5}]}`, lang, n, n, n)
}

// wavOf cuts a WAV that starts b at the end of its data chunk (a multipart boundary follows).
func wavOf(b []byte) []byte {
	i := bytes.Index(b, []byte("data"))
	if i < 0 || len(b) < i+8 {
		return b
	}
	return b[:min(len(b), i+8+int(binary.LittleEndian.Uint32(b[i+4:])))]
}

// A server-only recognizer never reaches the CLI: a long recording goes to the server in pieces cut at pauses, in the
// file's time, a request with no answer is sent once more, and a server failure is the request's.
// Mutations: in Transcribe drop the ServerOnly branch; drop the `from+` shift of segments or of words; in postPiece drop
// the second try; cut at `from+serverPieceSecs` instead of pauseBefore; post without the lead-in, or leave it in the
// times -> each RED.
func TestServerOnly(t *testing.T) {
	dir := t.TempDir()
	opts, log := fakeOpts(t, dir)
	opts.ServerOnly = true
	ps := &pieceServer{status: http.StatusOK, drop: true}
	srv := httptest.NewServer(ps)
	defer srv.Close()
	opts.Server = func(context.Context) (string, func(), error) { return srv.URL, func() {}, nil }
	oldPiece, oldCut := serverPieceSecs, serverCutSecs
	serverPieceSecs, serverCutSecs = 3, 2
	defer func() { serverPieceSecs, serverCutSecs = oldPiece, oldCut }()

	// 6 s of sound with one pause, at 2.0..2.5 s: the first cut moves from the 3 s mark into it.
	const rate = 16000
	clip := pcm.Clip{Rate: rate, S: make([]int16, 6*rate)}
	for i := range clip.S {
		if i < 2*rate || i >= 5*rate/2 {
			clip.S[i] = int16(8000 * math.Sin(float64(i)*2*math.Pi*440/rate))
		}
	}
	src := filepath.Join(dir, "long.wav")
	if err := os.WriteFile(src, clip.Encode(), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Transcribe(context.Background(), src, opts)
	if err != nil {
		t.Fatal(err)
	}
	var sent []int16
	for _, p := range ps.pieces {
		sent = append(sent, p...)
	}
	if !slices.Equal(sent, clip.S) {
		t.Fatalf("pieces hold %d samples, want the file's %d, each once", len(sent), len(clip.S))
	}
	cut := float64(len(ps.pieces[0])) / rate
	if cut < 2.0 || cut > 2.5 {
		t.Fatalf("first cut at %.3f s, want in the pause 2.0..2.5", cut)
	}
	if res.Text != "p1 p2" && res.Text != "p1 p2 p3" {
		t.Fatalf("text = %q", res.Text)
	}
	if res.Language != nil || len(res.Segments) < 2 || res.Segments[0].S != 0 ||
		res.Segments[1].S != cut || len(res.Words) < 2 || res.Words[1].S != cut+0.25 {
		t.Fatalf("result = %+v", res)
	}
	ps.status = http.StatusInternalServerError
	if res, err := Transcribe(context.Background(), src, opts); err == nil {
		t.Fatalf("a refused request answered %+v", res)
	}
	opts.Server = nil
	if res, err := Transcribe(context.Background(), src, opts); err == nil {
		t.Fatalf("with no server: %+v", res)
	}
	if runs := sttRuns(t, log); len(runs) != 0 {
		t.Fatalf("CLI runs = %d, want none", len(runs))
	}
}

// Waiting for a server-only recognizer's server does not hold the slot other recognitions queue on.
// Mutation: in Transcribe, drop the wait for opts.Server before the slot -> RED.
func TestWaitingForThePackServerDoesNotHoldTheQueue(t *testing.T) {
	dir := t.TempDir()
	main, _ := fakeOpts(t, dir)
	pack := main
	pack.ServerOnly = true
	asked, up := make(chan struct{}), make(chan struct{})
	var once sync.Once
	pack.Server = func(ctx context.Context) (string, func(), error) {
		once.Do(func() { close(asked) })
		select {
		case <-up:
		case <-ctx.Done():
		}
		return "", nil, errors.New("still restarting")
	}
	src := filepath.Join(dir, "a.wav")
	sineWAV(t, src, 1)
	done := make(chan error, 1)
	go func() { _, err := Transcribe(context.Background(), src, pack); done <- err }()
	<-asked
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := Transcribe(ctx, src, main)
	close(up)
	if err != nil {
		t.Fatalf("the other recognition: %v", err)
	}
	if err := <-done; err == nil {
		t.Fatal("the pack recognition answered without a server")
	}
}

// A pack server that cannot start is waited for once, before the slot, and not again inside it.
// Mutation: in Transcribe go on to the recognition after the server could not be had -> RED.
func TestPackServerThatCannotStartIsAskedOnce(t *testing.T) {
	dir := t.TempDir()
	pack, _ := fakeOpts(t, dir)
	pack.ServerOnly = true
	asked := 0
	pack.Server = func(context.Context) (string, func(), error) {
		asked++
		return "", nil, errors.New("cannot start")
	}
	src := filepath.Join(dir, "a.wav")
	sineWAV(t, src, 1)
	if _, err := Transcribe(context.Background(), src, pack); err == nil || !strings.Contains(err.Error(), "cannot start") || asked != 1 {
		t.Fatalf("asked %d times: %v", asked, err)
	}
}
