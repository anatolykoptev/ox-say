package daemon

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

func unifiedMemory(c *config.Config) { c.GPUMemory = config.GPUMemoryUnified }

func settingsOf(t *testing.T, mux http.Handler) meetingSettingsAnswer {
	t.Helper()
	var got meetingSettingsAnswer
	rec := call(t, mux, "GET", "/v1/meetings/settings", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET settings = %d %s", rec.Code, rec.Body)
	}
	return got
}

// The default follows the Mac: on for Apple Silicon, off for Intel (a decode there is ten times slower and is what a
// dictation could wait behind). A choice the user made wins either way, and both sides are checked.
// Mutation: internal/daemon/meetings_live.go liveDefault, `return d.Cfg.UnifiedMemory()` -> `return true` -> RED
// (an Intel Mac captions by default).
func TestLiveCaptionsDefaultFollowsTheMacAndTheChoiceWins(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edit        func(*config.Config)
		wantDefault bool
	}{{"Intel (discrete memory)", nil, false}, {"Apple Silicon (unified memory)", unifiedMemory, true}} {
		t.Run(tc.name, func(t *testing.T) {
			d, mux := meetingFixture(t, tc.edit)
			if got := settingsOf(t, mux); got.LiveCaptions != tc.wantDefault || got.LiveCaptionsDefault != tc.wantDefault {
				t.Fatalf("settings = %+v, want live captions and their default both %v", got, tc.wantDefault)
			}
			if d.liveEnabled() != tc.wantDefault {
				t.Fatalf("liveEnabled = %v before any choice, want %v", d.liveEnabled(), tc.wantDefault)
			}
			for _, choice := range []bool{!tc.wantDefault, tc.wantDefault} {
				body := `{"live_captions":false}`
				if choice {
					body = `{"live_captions":true}`
				}
				if rec := call(t, mux, "PUT", "/v1/meetings/settings", body); rec.Code != http.StatusOK {
					t.Fatalf("PUT %s = %d %s", body, rec.Code, rec.Body)
				}
				if got := settingsOf(t, mux); got.LiveCaptions != choice || got.LiveCaptionsDefault != tc.wantDefault || !d.liveEnabled() == choice {
					t.Fatalf("after choosing %v: settings = %+v", choice, got)
				}
			}
		})
	}
}

// A settings file written before the option existed (no live_captions) is "never chosen", not "off".
func TestLiveCaptionsAnOldSettingsFileMeansNeverChosen(t *testing.T) {
	d, _ := meetingFixture(t, unifiedMemory)
	if err := os.MkdirAll(d.Meet.Store.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Meet.Store.Root, meeting.SettingsFile), []byte(`{"retention_days":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !d.liveEnabled() {
		t.Fatal("an Apple Silicon Mac with a pre-option settings file has captions off: the missing field was read as false")
	}
}

// A PUT changes the fields it carries and keeps the rest, and refuses an empty one; a file that cannot be read is
// never overwritten by a change that does not mention retention.
// Mutation: internal/daemon/meetings_http.go handleMeetingSettingsSet, replace `cur, err := d.Meet.Store.LoadSettings()`
// with `cur, err := d.Meet.Store.Settings(), error(nil)` -> RED (the unusable file is written over with 30 days).
func TestMeetingSettingsPutMergesAndProtectsAnUnusableFile(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	put := func(body string) int { return call(t, mux, "PUT", "/v1/meetings/settings", body).Code }
	if put(`{"retention_days":90}`) != 200 || put(`{"live_captions":true}`) != 200 {
		t.Fatal("PUT failed")
	}
	if got := settingsOf(t, mux); got.RetentionDays != 90 || !got.LiveCaptions {
		t.Fatalf("after two PUTs: %+v, want retention 90 and live on", got)
	}
	if put(`{"retention_days":7}`) != 200 {
		t.Fatal("PUT retention failed")
	}
	if got := settingsOf(t, mux); got.RetentionDays != 7 || !got.LiveCaptions {
		t.Fatalf("a retention PUT changed the live choice: %+v", got)
	}
	for _, body := range []string{`{}`, ``, `{"retention_days":null}`} {
		if c := put(body); c != http.StatusBadRequest {
			t.Errorf("PUT %q = %d, want 400", body, c)
		}
	}

	path := filepath.Join(d.Meet.Store.Root, meeting.SettingsFile)
	if err := os.WriteFile(path, []byte(`{"retention_days":15}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := put(`{"live_captions":false}`); c == http.StatusOK {
		t.Fatalf("a live-only PUT was accepted over an unusable settings file")
	}
	if raw, _ := os.ReadFile(path); string(raw) != `{"retention_days":15}` {
		t.Fatalf("the unusable file was rewritten: %s", raw)
	}
	if c := put(`{"retention_days":30}`); c != http.StatusOK {
		t.Fatalf("an explicit retention does not repair the file: %d", c)
	}
}

// The cursor over HTTP: every poll with the returned next yields the new captions once; a bad cursor is a 400, an
// unknown meeting a 404, and an empty answer carries [] and the cursor unchanged.
func TestMeetingLiveRouteCursor(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	m, dir, err := d.Meet.Store.Create(meeting.Manifest{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		ID       string                `json:"id"`
		Segments []meeting.LiveSegment `json:"segments"`
		Next     int                   `json:"next"`
		State    liveState             `json:"state"`
	}
	poll := func(after int) answer {
		t.Helper()
		rec := call(t, mux, "GET", "/v1/meetings/"+m.ID+"/live?after="+strconv.Itoa(after), "")
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET live = %d (Cache-Control %q) %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body)
		}
		var a answer
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := poll(0)
	if len(first.Segments) != 0 || first.Next != 0 || !first.State.Recording {
		t.Fatalf("a meeting with no captions answers %+v", first)
	}
	var raw map[string]any
	_ = json.Unmarshal(call(t, mux, "GET", "/v1/meetings/"+m.ID+"/live", "").Body.Bytes(), &raw)
	if segs, ok := raw["segments"].([]any); !ok || segs == nil {
		t.Fatalf("an empty answer carries segments %#v, want []", raw["segments"])
	}
	l, _ := meeting.OpenLiveLog(dir)
	for _, txt := range []string{"one", "two", "three"} {
		_, _ = l.Append(meeting.LiveMe, 0, 1, txt)
	}
	a := poll(first.Next)
	if len(a.Segments) != 3 || a.Next != 3 || a.Segments[0].Text != "one" {
		t.Fatalf("first poll = %+v", a)
	}
	if b := poll(a.Next); len(b.Segments) != 0 || b.Next != 3 {
		t.Fatalf("a poll with nothing new = %+v", b)
	}
	_, _ = l.Append(meeting.LiveThem, 1, 2, "four")
	if c := poll(a.Next); len(c.Segments) != 1 || c.Segments[0].Seq != 4 || c.Next != 4 {
		t.Fatalf("poll after one more = %+v", c)
	}
	if rec := call(t, mux, "GET", "/v1/meetings/"+m.ID+"/live?after=-1", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("after=-1 = %d, want 400", rec.Code)
	}
	if rec := call(t, mux, "GET", "/v1/meetings/"+m.ID+"/live?after=x", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("after=x = %d, want 400", rec.Code)
	}
	if rec := call(t, mux, "GET", "/v1/meetings/nope/live", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown meeting = %d, want 404", rec.Code)
	}
}

// liveQuiet makes the dictation quiet window short enough for a test to wait out.
func liveQuiet(t *testing.T) {
	t.Helper()
	old := interactiveQuiet
	interactiveQuiet = 120 * time.Millisecond
	t.Cleanup(func() { interactiveQuiet = old })
}

// Why a caption is held, and in what order. Each line of liveHold is a guard whose breakage shows nowhere but in a
// dictation that pastes late.
// Mutations (internal/daemon/meetings_live.go liveHold): delete `d.inflight.Load() > 0 ||` -> RED on "a request in
// flight"; delete `time.Since(...) < interactiveQuiet ||` -> RED on "just after one"; delete `d.sttSessions() > 0` ->
// RED on "a dictation session open"; `lvl >= livePressureHold` -> `lvl > livePressureHold` -> RED on level 2;
// delete the `d.liveLowPower()` branch -> RED on "low power".
func TestLiveHoldReasons(t *testing.T) {
	liveQuiet(t)
	d, _ := meetingFixture(t, unifiedMemory)
	old := memoryPressureLevel
	t.Cleanup(func() { memoryPressureLevel = old })
	memoryPressureLevel = func() int { return 1 }
	oldPmset := pmsetOutput
	t.Cleanup(func() { pmsetOutput = oldPmset })
	lowPower := false
	pmsetOutput = func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) == 2 { // -g batt
			return []byte("Now drawing from 'Battery Power'\n"), nil
		}
		if lowPower {
			return []byte(" lowpowermode         1\n"), nil
		}
		return []byte(" lowpowermode         0\n"), nil
	}
	expect := func(what, want string) {
		t.Helper()
		if got := d.liveHold(); got != want {
			t.Fatalf("%s: hold = %q, want %q", what, got, want)
		}
	}
	time.Sleep(interactiveQuiet) // the daemon's own start counts as quiet only once the window passed
	expect("nothing going on (on battery, not low power)", "")

	end := d.beginInteractive()
	expect("a request in flight", "dictation")
	end()
	expect("just after one", "dictation")
	time.Sleep(interactiveQuiet + 30*time.Millisecond)
	expect("after the quiet window", "")

	d.noteSTTSession("0123456789abcdef0123456789abcdef")
	expect("a dictation session open", "dictation")
	d.dropSTTSession("0123456789abcdef0123456789abcdef")
	expect("the session closed", "")

	memoryPressureLevel = func() int { return 2 }
	expect("memory pressure: warning", "memory")
	memoryPressureLevel = func() int { return 4 }
	expect("memory pressure: critical", "memory")
	memoryPressureLevel = func() int { return 0 }
	expect("pressure unreadable", "")
	memoryPressureLevel = func() int { return 1 }

	lowPower = true
	d.live.powerAt = time.Time{} // the cached read is stale
	expect("low power mode", "power")
	lowPower = false
	d.live.powerAt = time.Time{}
	expect("low power mode off again", "")

	memoryPressureLevel = func() int { return 2 }
	end = d.beginInteractive()
	expect("dictation and memory together: dictation is named", "dictation")
	end()
}

// pcmFile writes a channel: quiet seconds then speech seconds then quiet seconds.
func pcmFile(t *testing.T, path string, quiet1, speech, quiet2 int) {
	t.Helper()
	var s []int16
	s = append(s, make([]int16, quiet1*meeting.SampleRate)...)
	for range speech * meeting.SampleRate {
		s = append(s, 5000)
	}
	s = append(s, make([]int16, quiet2*meeting.SampleRate)...)
	b := make([]byte, 2*len(s))
	for i, v := range s {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The journey and the guard together: a meeting recording on Apple Silicon is captioned; while a dictation is in
// flight nothing is decoded, and the captions resume only after the quiet window — the real worker, the real
// liveHold and the real d.interactive wrapper of the dictation routes.
// Mutation: internal/daemon/meetings_live.go liveHold, delete `d.inflight.Load() > 0 ||` -> RED (a decode runs
// while the dictation request is open).
func TestLiveCaptionsNeverDecodeWhileADictationIsInFlight(t *testing.T) {
	liveQuiet(t)
	d, mux := meetingFixture(t, unifiedMemory)
	var mu sync.Mutex
	var decodes []time.Time
	d.live.decode = func(context.Context, []byte) (string, error) {
		mu.Lock()
		decodes = append(decodes, time.Now())
		mu.Unlock()
		return "hello from the call", nil
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(decodes) }

	// a dictation request held open: the daemon's own wrapper around a handler of the interactive routes
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(d.interactive(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
	}))
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() { closeRelease(); srv.Close() }) // a failed assertion must not leave the request open
	if !slices.Contains(interactiveRoutes, "POST /v1/audio/transcriptions/sessions/{id}/audio") {
		t.Fatal("the dictation session route is not wrapped by d.interactive")
	}
	reqDone := make(chan struct{})
	go func() {
		resp, err := http.Post(srv.URL, "text/plain", nil)
		if err == nil {
			_ = resp.Body.Close()
		}
		close(reqDone)
	}()
	<-started

	rec := call(t, mux, "POST", "/v1/meetings", `{"title":"Call"}`)
	var created createMeetingResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	if _, ok := d.live.state(created.ID); !ok {
		t.Fatal("no live worker started for a recording on Apple Silicon")
	}
	pcmFile(t, filepath.Join(created.Dir, meeting.MePCM), 1, 2, 1)
	pcmFile(t, filepath.Join(created.Dir, meeting.ThemPCM), 1, 2, 1)

	time.Sleep(400 * time.Millisecond)
	if n := count(); n != 0 {
		t.Fatalf("%d decodes while a dictation request was in flight", n)
	}
	st := call(t, mux, "GET", "/v1/meetings/"+created.ID+"/live", "")
	if !strings.Contains(st.Body.String(), `"paused":"dictation"`) || !strings.Contains(st.Body.String(), `"lagging":true`) {
		t.Fatalf("the app is not told captions are held for the dictation: %s", st.Body)
	}

	released := time.Now()
	closeRelease()
	<-reqDone
	deadline := time.Now().Add(5 * time.Second)
	for count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	first := decodes[0]
	mu.Unlock()
	if count() < 2 {
		t.Fatalf("captions did not resume after the dictation: %d decodes", count())
	}
	if first.Sub(released) < interactiveQuiet-20*time.Millisecond {
		t.Fatalf("the first decode came %v after the dictation ended, inside the %v quiet window", first.Sub(released), interactiveQuiet)
	}
	a, err := d.Live(created.ID, 0, 0)
	if err != nil || len(a.Segments) != 2 || a.Segments[0].Text != "hello from the call" || !a.State.Recording || !a.State.Active {
		t.Fatalf("live = %+v (%v), want two captions on a recording meeting", a, err)
	}

	// the worker ends with the recording and the final pass is queued as always
	if rec := call(t, mux, "POST", "/v1/meetings/"+created.ID+"/finish", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("finish = %d", rec.Code)
	}
	for time.Now().Before(deadline) {
		if _, ok := d.live.state(created.ID); !ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the live worker is still running after the meeting finished")
}

// On Intel, a recording starts no worker unless the user turned captions on; turning them off mid-call stops it, and
// turning them on again starts one.
// Mutation: internal/daemon/meetings_live.go reconcile, delete `delete(m.workers, id)` -> RED.
func TestLiveWorkerStartsOnlyWhenEnabledAndStopsWhenSwitchedOff(t *testing.T) {
	d, mux := meetingFixture(t, nil) // discrete memory: off by default
	d.live.decode = func(context.Context, []byte) (string, error) { return "x", nil }
	rec := call(t, mux, "POST", "/v1/meetings", `{}`)
	var created createMeetingResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if _, ok := d.live.state(created.ID); ok {
		t.Fatal("a worker runs on an Intel Mac that never turned captions on")
	}
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"live_captions":true}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rec.Code)
	}
	if _, ok := d.live.state(created.ID); !ok {
		t.Fatal("turning captions on did not start the worker of the meeting being recorded")
	}
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"live_captions":false}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rec.Code)
	}
	if _, ok := d.live.state(created.ID); ok {
		t.Fatal("turning captions off left the worker in the table: a quick switch back on would find it and start nothing")
	}
	// off and on again at once: the recording gets a worker again, though the old goroutine may still be ending
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"live_captions":true}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rec.Code)
	}
	if _, ok := d.live.state(created.ID); !ok {
		t.Fatal("switching captions back on started no worker for the recording")
	}
}

// Off and on again at once must not leave a moment where two workers append to live.jsonl: the old worker's
// goroutine may still be inside a decode when the switch back on runs, and a second LiveLog with its own Seq
// counter would hand out a Seq the old one still uses, breaking the cursor contract (#618). The old decode here is
// held open on a channel — cancellation cannot free it — so the switch back on must wait for the old worker to
// fully return before a second one starts.
// Mutation: internal/daemon/meetings_live.go ensure, skip the wait for the retiring entry -> RED (a second worker
// starts while the first is still mid-decode: two appenders, duplicate Seq).
func TestLiveToggleOffOnKeepsOneWriterPerMeeting(t *testing.T) {
	liveQuiet(t)
	d, mux := meetingFixture(t, unifiedMemory)
	gate := make(chan struct{})
	var gateOnce sync.Once
	release := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(release) // a failed assertion must not leave the worker held in its decode
	var mu sync.Mutex
	calls := 0
	d.live.decode = func(context.Context, []byte) (string, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			<-gate // the old worker is held mid-decode, past its cancellation
		}
		return "x", nil
	}
	// the test seam: it fires as the restart finds the cancelled worker of this meeting and is about to wait for
	// it to end, so the wait is observed without any timing window (#618)
	retiring := make(chan string, 1)
	d.live.onRetiring = func(id string) {
		select {
		case retiring <- id:
		default:
		}
	}
	rec := call(t, mux, "POST", "/v1/meetings", `{"title":"Call"}`)
	var created createMeetingResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	d.live.mu.Lock()
	e0 := d.live.workers[created.ID]
	d.live.mu.Unlock()
	if e0 == nil {
		t.Fatal("no live worker started for the recording")
	}
	pcmFile(t, filepath.Join(created.Dir, meeting.MePCM), 1, 2, 1)
	testutil.WaitFor(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls > 0
	}, "the worker to reach its first decode")

	// off, then on at once while the old worker's goroutine is still held inside its decode
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"live_captions":false}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT off = %d", rec.Code)
	}
	putOn := make(chan *httptest.ResponseRecorder, 1)
	go func() { putOn <- call(t, mux, "PUT", "/v1/meetings/settings", `{"live_captions":true}`) }()
	// the restart must enter the wait for the retiring worker before anything else happens for this meeting: with
	// the wait skipped a second writer would start right away and the seam would never fire
	testutil.WaitFor(t, 5*time.Second, func() bool {
		select {
		case id := <-retiring:
			return id == created.ID
		default:
			return false
		}
	}, "the switch back on to wait for the retiring worker instead of starting a second writer (#618)")
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		d.live.mu.Lock()
		e := d.live.workers[created.ID]
		d.live.mu.Unlock()
		if e != nil && e != e0 {
			release()
			t.Fatal("a second live worker started while the first was still mid-decode: two appenders would own live.jsonl (#618)")
		}
		time.Sleep(time.Millisecond)
	}
	release() // the held decode ends; the first worker may now fully return
	if rec := <-putOn; rec.Code != http.StatusOK {
		t.Fatalf("PUT on = %d", rec.Code)
	}
	select {
	case <-e0.done:
	default:
		t.Fatal("the switch back on went on before the old worker had fully returned: two appenders would own live.jsonl (#618)")
	}

	// the switch-back-on worker captions the meeting again, from one appender
	testutil.WaitFor(t, 5*time.Second, func() bool {
		segs, _, err := meeting.ReadLive(created.Dir, 0, 0)
		return err == nil && len(segs) > 0
	}, "a caption after the switch back on")
	d.live.mu.Lock()
	e1 := d.live.workers[created.ID]
	d.live.mu.Unlock()
	if e1 == nil || e1 == e0 {
		t.Fatal("the meeting has no fresh live worker after the switch back on")
	}
	segs, _, err := meeting.ReadLive(created.Dir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for i, s := range segs {
		if i > 0 && s.Seq <= segs[i-1].Seq {
			t.Fatalf("live.jsonl Seq is not strictly increasing: %+v", segs)
		}
		if seen[s.Seq] {
			t.Fatalf("duplicate Seq %d in live.jsonl: %+v", s.Seq, segs)
		}
		seen[s.Seq] = true
	}

	// the worker ends with the recording, as always
	if rec := call(t, mux, "POST", "/v1/meetings/"+created.ID+"/finish", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("finish = %d", rec.Code)
	}
	testutil.WaitFor(t, 5*time.Second, func() bool {
		d.live.mu.Lock()
		defer d.live.mu.Unlock()
		return d.live.workers[created.ID] == nil
	}, "the worker to end with the recording")
}

// Two requests that each change one field cannot overwrite one another with what they read: the retention the user
// chose decides whether audio is deleted. Many of both run at once; the retention must be the one chosen.
// Mutation: internal/meeting/retention.go UpdateSettings, delete `s.settingsMu.Lock()` -> RED (the retention
// reverts to 30 under the live toggles).
func TestConcurrentSettingsPutsDoNotLoseTheRetention(t *testing.T) {
	_, mux := meetingFixture(t, nil)
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"retention_days":90}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := `{"live_captions":true}`
			if i%2 == 1 {
				body = `{"live_captions":false}`
			}
			if rec := call(t, mux, "PUT", "/v1/meetings/settings", body); rec.Code != http.StatusOK {
				t.Error(rec.Body)
			}
		}()
		if i == 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if rec := call(t, mux, "PUT", "/v1/meetings/settings", `{"retention_days":0}`); rec.Code != http.StatusOK {
					t.Error(rec.Body)
				}
			}()
		}
	}
	wg.Wait()
	if got := settingsOf(t, mux); got.RetentionDays != 0 {
		t.Fatalf("retention = %d after a concurrent change to never-delete, want 0", got.RetentionDays)
	}
}

// Two calls recording at once: their captions are decoded one at a time, so a dictation never waits behind two
// of them, and a worker that waited for the other's decode asks the hold again once it has the turn.
// Mutation: internal/daemon/meetings_live.go decoder, delete `m.decodeMu.Lock()` -> RED (two decodes in flight);
// delete the `if m.d.liveHold() != "" {` block -> RED (a decode runs on a hold that began while it waited).
func TestLiveDecodesAreOneAtATimeAcrossRecordingsAndRecheckTheHold(t *testing.T) {
	liveQuiet(t)
	d, _ := meetingFixture(t, unifiedMemory)
	var mu sync.Mutex
	inFlight, maxInFlight, calls := 0, 0, 0
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	d.live.decode = func(context.Context, []byte) (string, error) {
		mu.Lock()
		inFlight++
		calls++
		maxInFlight = max(maxInFlight, inFlight)
		mu.Unlock()
		entered <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		return "x", nil
	}
	decode := d.live.decoder()
	run := func() { _, _ = decode(context.Background(), nil) }
	time.Sleep(interactiveQuiet + 30*time.Millisecond)
	go run()
	<-entered
	second := make(chan struct{})
	go func() { run(); close(second) }()
	time.Sleep(100 * time.Millisecond) // the second waits for the turn
	mu.Lock()
	if maxInFlight != 1 {
		t.Fatalf("%d decodes in flight at once", maxInFlight)
	}
	mu.Unlock()
	end := d.beginInteractive() // a dictation begins while the second one waits
	close(release)
	<-second
	end()
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("%d decodes, want 1: the second must see the dictation that began while it waited", calls)
	}
}

// A speech server that never answers must not hold the worker for ever: the decode ends at its deadline, as a
// refusal, so the chunk is given up after a few tries.
// Mutation: internal/daemon/meetings_live.go liveDecode, `dctx, cancel := context.WithTimeout(ctx, liveDecodeTimeout)`
// -> `dctx, cancel := context.WithCancel(ctx)` -> RED (the decode never returns).
func TestLiveDecodeEndsAtItsDeadlineWhenTheServerNeverAnswers(t *testing.T) {
	old := liveDecodeTimeout
	liveDecodeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { liveDecodeTimeout = old })
	d, _ := meetingFixture(t, unifiedMemory)
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	t.Cleanup(func() { close(hang); srv.Close() })
	var released atomic.Int32
	d.live.server = func(context.Context) (string, func(), error) { return srv.URL, func() { released.Add(1) }, nil }
	type result struct{ err error }
	done := make(chan result, 1)
	go func() { _, err := d.liveDecode(context.Background(), []byte("wav")); done <- result{err} }()
	select {
	case r := <-done:
		if !errors.Is(r.err, meeting.ErrLiveRejected) {
			t.Fatalf("err = %v, want a refusal (ErrLiveRejected)", r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the decode is still waiting for a server that never answers")
	}
	if released.Load() != 1 {
		t.Fatalf("the server guard was released %d times, want 1", released.Load())
	}
}

// A settings file that cannot be read keeps captions off, even on Apple Silicon: the default would undo an opt-out
// stored in that very file.
// Mutation: internal/daemon/meetings_live.go liveEnabled, the `return false` of the error branch -> `return d.liveDefault()` -> RED.
func TestLiveCaptionsStayOffWhenTheSettingsFileIsUnusable(t *testing.T) {
	d, _ := meetingFixture(t, unifiedMemory)
	if err := os.MkdirAll(d.Meet.Store.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.Meet.Store.Root, meeting.SettingsFile)
	if err := os.WriteFile(path, []byte(`{"retention_days":15,"live_captions":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if d.liveEnabled() {
		t.Fatal("captions are on although the settings file (holding an opt-out) cannot be read")
	}
	if err := os.WriteFile(path, []byte(`{"retention_days":30}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !d.liveEnabled() {
		t.Fatal("captions did not come back on the Apple Silicon default once the file is readable")
	}
}

// What GET answers can be sent back: live_captions_default is accepted and ignored.
func TestSettingsPutAcceptsTheGetAnswerBack(t *testing.T) {
	_, mux := meetingFixture(t, nil)
	got := call(t, mux, "GET", "/v1/meetings/settings", "").Body.String()
	if rec := call(t, mux, "PUT", "/v1/meetings/settings", got); rec.Code != http.StatusOK {
		t.Fatalf("PUT of the GET answer %s = %d %s", got, rec.Code, rec.Body)
	}
	if a := settingsOf(t, mux); a.LiveCaptionsDefault {
		t.Fatal("the default was changed by a PUT that only echoed it")
	}
}

// meeting_aec is on until chosen off — the never-chosen "" and a settings file written before the key existed
// both read as on; a PUT of it keeps the other fields, one of the others keeps it, and a value that is
// neither "on" nor "off" is a 400 that stores nothing.
// Mutation: internal/daemon/meetings_http.go handleMeetingSettingsSet, delete the `cur.AEC = *in.AEC` line -> RED
// (the choice is acknowledged and never stored); internal/meeting/retention.go AECEnabled,
// `st.AEC != AECOff` -> `st.AEC == AECOn` -> RED (the never-chosen settings read as off).
func TestMeetingAECSettingDefaultsOnAndIsStored(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	put := func(body string) int { return call(t, mux, "PUT", "/v1/meetings/settings", body).Code }
	if got := settingsOf(t, mux); got.AEC != meeting.AECOn {
		t.Fatalf("a never-chosen meeting_aec reads %q, want on", got.AEC)
	}
	// An existing install's file, written before the key existed: no meeting_aec line, still on.
	if err := d.Meet.Store.SetSettings(meeting.Settings{RetentionDays: 30}); err != nil {
		t.Fatal(err)
	}
	if got := settingsOf(t, mux); got.AEC != meeting.AECOn {
		t.Fatalf("a settings file without meeting_aec reads %q, want on", got.AEC)
	}
	if put(`{"retention_days":90}`) != http.StatusOK || put(`{"meeting_aec":"off"}`) != http.StatusOK {
		t.Fatal("PUT failed")
	}
	if got := settingsOf(t, mux); got.AEC != meeting.AECOff || got.RetentionDays != 90 {
		t.Fatalf("after retention then aec: %+v, want aec off and retention 90", got)
	}
	if put(`{"live_captions":true}`) != http.StatusOK || settingsOf(t, mux).AEC != meeting.AECOff {
		t.Fatal("a live_captions PUT changed meeting_aec")
	}
	for _, body := range []string{`{"meeting_aec":"maybe"}`, `{"meeting_aec":""}`} {
		if c := put(body); c != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", body, c)
		}
	}
	if settingsOf(t, mux).AEC != meeting.AECOff {
		t.Fatal("a refused PUT changed the stored choice")
	}
	if put(`{"meeting_aec":"on"}`) != http.StatusOK || settingsOf(t, mux).AEC != meeting.AECOn {
		t.Fatal("meeting_aec could not be switched back on")
	}
}

// /status says whether the canceller is configured, whether the binary is on this Mac, and how the last stage ended;
// the runner's AEC dep runs the configured binary, not a path fixed at startup.
func TestAECStatusAndWiring(t *testing.T) {
	d, _ := meetingFixture(t, nil)
	st := d.Status().AEC
	if st.Setting != meeting.AECOn || st.Bin != "missing" || st.Last != nil {
		t.Fatalf("fresh status = %+v, want on/missing/no last run", st)
	}
	if _, err := d.Meet.AEC(context.Background(), t.TempDir()); !errors.Is(err, meeting.ErrAECMissing) {
		t.Fatalf("the runner's AEC dep with no binary = %v, want ErrAECMissing", err)
	}
	bin := filepath.Join(t.TempDir(), "ox-aec")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d.Cfg.AECBin = bin
	if st := d.Status().AEC; st.Setting != meeting.AECOn || st.Bin != "ready" {
		t.Fatalf("status with a binary and the setting on = %+v, want on/ready", st)
	}
	if _, err := d.Meet.AEC(context.Background(), t.TempDir()); errors.Is(err, meeting.ErrAECMissing) {
		t.Fatal("the runner's AEC dep ignored Cfg.AECBin")
	}
}

// An explicit live_captions null clears the stored choice: the key is removed and the Mac's default is back in force.
func TestMeetingSettingsLiveCaptionsNullClearsTheChoice(t *testing.T) {
	d, mux := meetingFixture(t, unifiedMemory)
	put := func(body string) int { return call(t, mux, "PUT", "/v1/meetings/settings", body).Code }
	if c := put(`{"live_captions":false}`); c != http.StatusOK {
		t.Fatalf("PUT live_captions false = %d, want 200", c)
	}
	if got := settingsOf(t, mux); got.LiveCaptions {
		t.Fatalf("after PUT false: live_captions = true, want false")
	}
	if c := put(`{"live_captions":null}`); c != http.StatusOK {
		t.Fatalf("PUT live_captions null = %d, want 200", c)
	}
	st, err := d.Meet.Store.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if st.LiveCaptions != nil {
		t.Fatalf("after PUT null: stored live_captions = %v, want nil", *st.LiveCaptions)
	}
	if got := settingsOf(t, mux); got.LiveCaptions != d.liveDefault() {
		t.Fatalf("after PUT null: live_captions = %v, want the Mac default %v", got.LiveCaptions, d.liveDefault())
	}
	if c := put(`{"retention_days":7,"live_captions":null}`); c != http.StatusOK {
		t.Fatalf("PUT retention+null = %d, want 200", c)
	}
	if got := settingsOf(t, mux); got.RetentionDays != 7 || got.LiveCaptions != d.liveDefault() {
		t.Fatalf("after PUT retention+null: %+v, want retention 7 and the Mac default", got)
	}
	if c := put(`{"live_captions":"yes"}`); c != http.StatusBadRequest {
		t.Fatalf("PUT live_captions \"yes\" = %d, want 400", c)
	}
}
