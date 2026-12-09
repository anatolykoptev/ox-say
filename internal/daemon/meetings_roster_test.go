package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

var rosterCaptureSeq atomic.Int64

func createRosterMeeting(t *testing.T, mux http.Handler) (id, dir string) {
	t.Helper()
	rec := call(t, mux, "POST", "/v1/meetings", `{"title":"Plan","labels":{"me":"Owner Test","them":"Other"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var created createMeetingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	return created.ID, created.Dir
}

func rosterBody(t *testing.T, at float64, tiles []meeting.RosterTile, captureID ...string) string {
	t.Helper()
	id := fmt.Sprintf("capture-%d", rosterCaptureSeq.Add(1))
	if len(captureID) != 0 {
		id = captureID[0]
	}
	raw, err := json.Marshal(meeting.Observation{AtS: at, CaptureID: id, Source: "meet", PageHost: "meet.google.com", Tiles: tiles})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func rosterTiles() []meeting.RosterTile {
	remote, self := false, true
	return []meeting.RosterTile{{Name: "Anna Test", Self: &remote}, {Name: "You", Self: &self}}
}

func postRoster(t *testing.T, mux http.Handler, id, body string) int {
	t.Helper()
	rec := call(t, mux, "POST", "/v1/meetings/"+id+"/roster", body)
	return rec.Code
}

// Two observations of one remote participant are accepted while recording,
// stored privately, decided once in Go, and exposed both on the roster answer
// and the additive meeting GET field.
// Mutations: internal/daemon/meetings_http.go meetingRoutes, delete the roster route -> RED (404);
// meetings_roster.go, remove the DecideAuto call -> RED (roster.json has no decision);
// meetings_http.go handleMeetingGet, remove AutoNames -> RED (GET lacks the field).
func TestMeetingRosterPostAndGetAutoNames(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	id, dir := createRosterMeeting(t, mux)
	for _, at := range []float64{3, 20} {
		rec := call(t, mux, "POST", "/v1/meetings/"+id+"/roster", rosterBody(t, at, rosterTiles()))
		if rec.Code != http.StatusOK {
			t.Fatalf("post at %v = %d %s", at, rec.Code, rec.Body)
		}
		var answer struct {
			AutoNames map[string]string `json:"auto_names"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if at == 3 && len(answer.AutoNames) != 0 {
			t.Fatalf("one sighting was already named: %v", answer.AutoNames)
		}
		if at == 20 && answer.AutoNames[meeting.SpeakerThem] != "Anna Test" {
			t.Fatalf("auto_names = %v", answer.AutoNames)
		}
	}
	info, err := os.Stat(filepath.Join(dir, meeting.RosterJSON))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("roster.json mode = %o, want 600", info.Mode().Perm())
	}
	roster := meeting.LoadRoster(dir)
	if roster.Decision[meeting.SpeakerThem].Name != "Anna Test" || len(roster.People) != 2 {
		t.Fatalf("roster = %+v", roster)
	}

	rec := call(t, mux, "GET", "/v1/meetings/"+id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	var detail map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	auto, ok := detail["auto_names"].(map[string]any)
	if !ok || auto[meeting.SpeakerThem] != "Anna Test" {
		t.Fatalf("GET auto_names = %v in %v", detail["auto_names"], detail)
	}
	if got, _ := d.Meet.Store.Load(id); got.Status != meeting.StatusRecording {
		t.Errorf("a roster post changed recording state to %s", got.Status)
	}
}

// The endpoint accepts only a live recording: once the meeting is finished the
// roster is frozen, and the refusal changes no meeting state.
// Mutation: meetings_roster.go handleMeetingRoster, restore any post-finish grace -> RED (the first post is 200).
func TestMeetingRosterWindow(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	id, dir := createRosterMeeting(t, mux)
	ended := time.Now().Add(-30 * time.Second)
	if _, err := d.Meet.Store.Update(id, func(m *meeting.Manifest) {
		m.Status, m.Ended = meeting.StatusDone, &ended
	}); err != nil {
		t.Fatal(err)
	}
	if code := postRoster(t, mux, id, rosterBody(t, 3, rosterTiles())); code != http.StatusConflict {
		t.Errorf("finished 30 s ago = %d, want 409", code)
	}
	if _, err := os.Stat(filepath.Join(dir, meeting.RosterJSON)); !os.IsNotExist(err) {
		t.Errorf("a refused post wrote roster.json: %v", err)
	}
	if got, _ := d.Meet.Store.Load(id); got.Status != meeting.StatusDone || !got.Ended.Equal(ended) {
		t.Errorf("the refusal changed the meeting: %+v", got)
	}
	if code := postRoster(t, mux, "20260101-000000-aaaaaa", rosterBody(t, 3, rosterTiles())); code != http.StatusNotFound {
		t.Errorf("unknown meeting = %d, want 404", code)
	}
}

// A replayed POST is accepted as a no-op: Seen stays one and the automatic
// name never reaches the evidence floor.
// Mutation: roster.go Merge, remove the CaptureIDs replay check -> RED (Seen is 2 and auto_names is populated).
func TestMeetingRosterReplayDoesNotCountAsSecondSighting(t *testing.T) {
	_, mux := meetingFixture(t, nil)
	id, dir := createRosterMeeting(t, mux)
	body := rosterBody(t, 3, rosterTiles(), "capture-replay")
	for i := 0; i < 2; i++ {
		rec := call(t, mux, "POST", "/v1/meetings/"+id+"/roster", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("replay post %d = %d %s", i+1, rec.Code, rec.Body)
		}
		var answer struct {
			AutoNames map[string]string `json:"auto_names"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if len(answer.AutoNames) != 0 {
			t.Fatalf("replay produced auto_names: %v", answer.AutoNames)
		}
	}
	roster := meeting.LoadRoster(dir)
	var anna meeting.RosterPerson
	for _, p := range roster.People {
		if p.Name == "Anna Test" {
			anna = p
		}
	}
	if anna.Seen != 1 {
		t.Fatalf("anna = %+v, want one sighting", anna)
	}
	if len(roster.CaptureIDs) != 1 || roster.CaptureIDs[0] != "capture-replay" {
		t.Fatalf("capture ids = %v", roster.CaptureIDs)
	}
}

// auto_names is the automatic layer after user precedence, not the raw roster
// decision: once the user names the far side, neither the POST response nor GET
// carries an automatic name for that id.
// Mutation: speakers.go AutoNames, ignore st.Names -> RED (them is present in both answers).
func TestMeetingRosterAutoNamesYieldToUserName(t *testing.T) {
	_, mux := meetingFixture(t, nil)
	id, dir := createRosterMeeting(t, mux)
	if code := postRoster(t, mux, id, rosterBody(t, 3, rosterTiles())); code != http.StatusOK {
		t.Fatalf("first post = %d", code)
	}
	if err := meeting.SaveSpeakers(dir, meeting.SpeakerState{Names: map[string]string{meeting.SpeakerThem: "Boris Test"}}); err != nil {
		t.Fatal(err)
	}
	rec := call(t, mux, "POST", "/v1/meetings/"+id+"/roster", rosterBody(t, 20, rosterTiles()))
	if rec.Code != http.StatusOK {
		t.Fatalf("second post = %d %s", rec.Code, rec.Body)
	}
	var answer struct {
		AutoNames map[string]string `json:"auto_names"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if _, ok := answer.AutoNames[meeting.SpeakerThem]; ok {
		t.Fatalf("POST auto_names overrode the user name: %v", answer.AutoNames)
	}

	rec = call(t, mux, "GET", "/v1/meetings/"+id, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	var detail map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if auto, ok := detail["auto_names"].(map[string]any); ok {
		if _, named := auto[meeting.SpeakerThem]; named {
			t.Fatalf("GET auto_names overrode the user name: %v", auto)
		}
	}
}

// Caps and hostile tile text are enforced without ever carrying a person's
// name into an error or changing the recording.
func TestMeetingRosterCapsAndSanitizing(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	id, dir := createRosterMeeting(t, mux)
	remote, self := false, true
	var many []meeting.RosterTile
	for i := 0; i <= meeting.MaxRosterPeople; i++ {
		many = append(many, meeting.RosterTile{Name: fmt.Sprintf("Person %02d Test", i), Self: &remote})
	}
	if code := postRoster(t, mux, id, rosterBody(t, 3, many)); code != http.StatusBadRequest {
		t.Errorf("65 people = %d, want 400", code)
	}
	long := strings.Repeat("a", meeting.MaxNameRunes+1)
	if code := postRoster(t, mux, id, rosterBody(t, 3, []meeting.RosterTile{{Name: long, Self: &remote}, {Name: "You", Self: &self}})); code != http.StatusOK {
		t.Fatalf("an overlong tile is dropped, not a recording failure: %d", code)
	}
	for _, at := range []float64{4, 20} {
		tiles := []meeting.RosterTile{{Name: "An\u202e\nna Test", Self: &remote}, {Name: "You", Self: &self}}
		if code := postRoster(t, mux, id, rosterBody(t, at, tiles)); code != http.StatusOK {
			t.Fatalf("sanitized post = %d", code)
		}
	}
	roster := meeting.LoadRoster(dir)
	var names []string
	for _, p := range roster.People {
		names = append(names, p.Name)
		if strings.ContainsRune(p.Name, '\u202e') || strings.ContainsRune(p.Name, '\n') {
			t.Errorf("control text survived in roster: %+v", p)
		}
	}
	if len(roster.People) != 2 || roster.Decision[meeting.SpeakerThem].Name != "Anna Test" {
		t.Errorf("names %v, decision %+v", names, roster.Decision)
	}
	if got, _ := d.Meet.Store.Load(id); got.Status != meeting.StatusRecording {
		t.Errorf("bad roster input changed recording state to %s", got.Status)
	}
}
