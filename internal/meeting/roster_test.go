package meeting

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rosterWith(people ...RosterPerson) Roster {
	return Roster{Version: RosterVersion, Source: "meet", People: people, MaxNonSelfTiles: 1}
}

func remotePerson(name string, seen int, first, last float64) RosterPerson {
	remote := false
	return RosterPerson{Name: name, Self: &remote, FirstS: first, LastS: last, Seen: seen, Provenance: ProvenanceAX}
}

func selfPerson(name string) RosterPerson {
	self := true
	return RosterPerson{Name: name, Self: &self, FirstS: 3, LastS: 20, Seen: 2, Provenance: ProvenanceAX}
}

func rosterObservation(at float64, captureID string, tiles ...RosterTile) Observation {
	return Observation{AtS: at, CaptureID: captureID, Source: "meet", Tiles: tiles}
}

func rosterTestTiles(remoteName string) []RosterTile {
	remote, self := false, true
	return []RosterTile{{Name: remoteName, Self: &remote}, {Name: "You", Self: &self}}
}

// Exactly one evidenced non-self participant becomes the automatic far-side name.
// Mutation: internal/meeting/roster.go DecideAuto, return nil unconditionally -> RED.
func TestDecideAutoNamesOneRemoteParticipant(t *testing.T) {
	r := rosterWith(remotePerson("Anna Test", 2, 3, 20), selfPerson("You"))
	got := DecideAuto(r, "Owner Test")
	if got[SpeakerThem].Name != "Anna Test" || got[SpeakerThem].Provenance != ProvenanceAX || got[SpeakerThem].Basis != "single non-self, seen 2x" {
		t.Fatalf("decision = %+v", got)
	}
}

// Two remote candidates are ambiguity, and ambiguity is no name.
func TestDecideAutoRefusesTwoRemoteCandidates(t *testing.T) {
	r := rosterWith(
		remotePerson("Anna Test", 2, 3, 20),
		remotePerson("Boris Test", 2, 3, 20),
		selfPerson("You"),
	)
	if got := DecideAuto(r, "Owner Test"); len(got) != 0 {
		t.Fatalf("decision = %+v, want none", got)
	}
}

// With two people in the window and no positive self evidence the daemon does
// not guess which of them is the owner.
func TestDecideAutoRefusesTwoPeopleWithoutSelfEvidence(t *testing.T) {
	unknown := remotePerson("Boris Test", 2, 3, 20)
	unknown.Self = nil
	r := rosterWith(remotePerson("Anna Test", 2, 3, 20), unknown)
	if got := DecideAuto(r, "Owner Test"); len(got) != 0 {
		t.Fatalf("decision = %+v, want none", got)
	}
}

// The self tile can be proven by the localized marker, the panel suffix, or
// the owner's own label; each leaves the other tile as the single candidate.
func TestDecideAutoSelfRules(t *testing.T) {
	for _, tc := range []struct {
		name, selfName, me string
	}{
		{"localized you", "You", "Owner Test"},
		{"cyrillic you", "Вы", "Owner Test"},
		{"panel suffix", "Owner Test (You)", "Owner Test"},
		{"owner label", "Owner Test", "Owner Test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self := selfPerson(tc.selfName)
			self.Self = nil // the name alone must carry the rule
			r := rosterWith(remotePerson("Anna Test", 2, 3, 20), self)
			if got := DecideAuto(r, tc.me); got[SpeakerThem].Name != "Anna Test" {
				t.Fatalf("decision = %+v", got)
			}
		})
	}
}

// A candidate named like the owner is self/ambiguous, never the far side.
func TestDecideAutoRefusesCandidateEqualToMeLabel(t *testing.T) {
	r := rosterWith(remotePerson("Owner Test", 2, 3, 20))
	if got := DecideAuto(r, "owner test"); len(got) != 0 {
		t.Fatalf("decision = %+v, want none", got)
	}
}

// One glimpse is not a name: the candidate needs two sightings or a fifteen-second span.
func TestDecideAutoNeedsEvidence(t *testing.T) {
	oneGlimpse := rosterWith(remotePerson("Anna Test", 1, 3, 3), selfPerson("You"))
	if got := DecideAuto(oneGlimpse, "Owner Test"); len(got) != 0 {
		t.Fatalf("one glimpse: %+v, want none", got)
	}
	twoSightings := rosterWith(remotePerson("Anna Test", 2, 3, 3), selfPerson("You"))
	if got := DecideAuto(twoSightings, "Owner Test"); got[SpeakerThem].Name != "Anna Test" {
		t.Errorf("two sightings: %+v", got)
	}
	longEnough := rosterWith(remotePerson("Anna Test", 1, 3, 18), selfPerson("You"))
	if got := DecideAuto(longEnough, "Owner Test"); got[SpeakerThem].Name != "Anna Test" {
		t.Errorf("fifteen seconds: %+v", got)
	}
}

// Two same-named remote tiles are two tiles before dedup: the window was
// ambiguous once, so the roster never auto-names from it.
// Mutation: roster.go Merge, count non-self tiles after the sanitize/dedup loop -> RED.
func TestRosterMergeDuplicateRemoteTilesWithholdName(t *testing.T) {
	remote, self := false, true
	var r Roster
	dup := rosterObservation(3, "capture-dup",
		RosterTile{Name: "Anna Test", Self: &remote},
		RosterTile{Name: "Anna Test", Self: &remote},
		RosterTile{Name: "You", Self: &self},
	)
	if err := r.Merge(dup, 3, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	if r.MaxNonSelfTiles != 2 {
		t.Fatalf("max non-self tiles = %d, want 2", r.MaxNonSelfTiles)
	}
	for _, p := range r.People {
		if p.Name == "Anna Test" && p.Seen != 1 {
			t.Fatalf("a duplicated tile counted twice inside one observation: %+v", p)
		}
	}
	clean := rosterObservation(20, "capture-clean", rosterTestTiles("Anna Test")...)
	if err := r.Merge(clean, 20, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	var anna RosterPerson
	for _, p := range r.People {
		if p.Name == "Anna Test" {
			anna = p
		}
	}
	if anna.Seen != 2 {
		t.Fatalf("anna = %+v, want two sightings", anna)
	}
	if got := DecideAuto(r, "Owner Test"); len(got) != 0 {
		t.Fatalf("an ambiguous window was named: %+v", got)
	}
}

// One usable remote tile plus one unusable remote tile is still two remote
// tiles: empty and overlong tile text counts before sanitizing.
// Mutation: roster.go Merge, count only names that survive sanitizing -> RED.
func TestRosterMergeUnusableRemoteTileWithholdsName(t *testing.T) {
	remote, self := false, true
	for _, tc := range []struct {
		name, bad string
	}{
		{"overlong", strings.Repeat("a", MaxNameRunes+1)},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Roster
			mixed := rosterObservation(3, "capture-mixed-"+tc.name,
				RosterTile{Name: "Anna Test", Self: &remote},
				RosterTile{Name: tc.bad, Self: &remote},
				RosterTile{Name: "You", Self: &self},
			)
			if err := r.Merge(mixed, 3, "Owner Test"); err != nil {
				t.Fatal(err)
			}
			clean := rosterObservation(20, "capture-clean-"+tc.name, rosterTestTiles("Anna Test")...)
			if err := r.Merge(clean, 20, "Owner Test"); err != nil {
				t.Fatal(err)
			}
			if r.MaxNonSelfTiles != 2 {
				t.Fatalf("max non-self tiles = %d, want 2", r.MaxNonSelfTiles)
			}
			if got := DecideAuto(r, "Owner Test"); len(got) != 0 {
				t.Fatalf("an ambiguous window was named: %+v", got)
			}
		})
	}
}

// Tile text is hostile third-party text: direction and control characters are
// stripped, and an over-cap tile is dropped rather than truncated into a wrong name.
func TestRosterMergeSanitizesNames(t *testing.T) {
	var r Roster
	err := r.Merge(rosterObservation(3, "capture-sanitize",
		RosterTile{Name: "An\u202e\nna Test"},
		RosterTile{Name: strings.Repeat("a", MaxNameRunes+1)},
	), 3, "Owner Test")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.People) != 1 || r.People[0].Name != "Anna Test" {
		t.Fatalf("people = %+v", r.People)
	}
	for _, p := range r.People {
		if strings.ContainsRune(p.Name, '\u202e') || strings.ContainsRune(p.Name, '\n') {
			t.Errorf("control characters survived in %+v", p)
		}
	}
}

// Repeated observations accumulate sightings and the observed span once per
// observation, not once per duplicated tile.
func TestRosterMergeAccumulatesEvidence(t *testing.T) {
	var r Roster
	obs := func(at float64, captureID string) Observation {
		return rosterObservation(at, captureID, rosterTestTiles("Anna Test")...)
	}
	if err := r.Merge(obs(3, "capture-3"), 3, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	if err := r.Merge(obs(20, "capture-20"), 20, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	if len(r.People) != 2 {
		t.Fatalf("people = %+v", r.People)
	}
	var anna RosterPerson
	for _, p := range r.People {
		if p.Name == "Anna Test" {
			anna = p
		}
	}
	if anna.Seen != 2 || anna.FirstS != 3 || anna.LastS != 20 {
		t.Fatalf("anna = %+v", anna)
	}
	if got := DecideAuto(r, "Owner Test"); got[SpeakerThem].Name != "Anna Test" {
		t.Fatalf("decision = %+v", got)
	}
}

// A replayed capture is a no-op, not a second sighting: two POSTs of the same
// observation never produce the evidence floor for an automatic name.
// Mutation: roster.go Merge, remove the CaptureIDs replay check -> RED (Seen is 2 and the name appears).
func TestRosterMergeIgnoresReplayedCaptureID(t *testing.T) {
	var r Roster
	obs := rosterObservation(3, "capture-replay", rosterTestTiles("Anna Test")...)
	if err := r.Merge(obs, 3, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	if err := r.Merge(obs, 3, "Owner Test"); err != nil {
		t.Fatal(err)
	}
	var anna RosterPerson
	for _, p := range r.People {
		if p.Name == "Anna Test" {
			anna = p
		}
	}
	if anna.Seen != 1 {
		t.Fatalf("anna = %+v, want one sighting", anna)
	}
	if len(r.CaptureIDs) != 1 || r.CaptureIDs[0] != "capture-replay" {
		t.Fatalf("capture ids = %v", r.CaptureIDs)
	}
	if got := DecideAuto(r, "Owner Test"); len(got) != 0 {
		t.Fatalf("a replay counted as evidence: %+v", got)
	}
}

// capture_id is required and bounded; invalid input merges nothing.
func TestRosterMergeRequiresBoundedCaptureID(t *testing.T) {
	for _, tc := range []struct {
		name, captureID string
	}{
		{"missing", ""},
		{"too long", strings.Repeat("x", rosterMaxCaptureIDRunes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Roster
			err := r.Merge(rosterObservation(3, tc.captureID, rosterTestTiles("Anna Test")...), 3, "Owner Test")
			if err == nil {
				t.Fatal("an invalid capture id merged")
			}
			if len(r.People) != 0 || len(r.CaptureIDs) != 0 {
				t.Fatalf("invalid input changed the roster: %+v", r)
			}
		})
	}
}

// Replay memory is bounded to the newest 256 capture ids.
func TestRosterMergeKeepsLast256CaptureIDs(t *testing.T) {
	var r Roster
	for i := 0; i < rosterCaptureIDsHeld+1; i++ {
		obs := rosterObservation(float64(i), fmt.Sprintf("capture-%03d", i), rosterTestTiles("Anna Test")...)
		if err := r.Merge(obs, float64(i), "Owner Test"); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.CaptureIDs) != rosterCaptureIDsHeld {
		t.Fatalf("capture ids held = %d", len(r.CaptureIDs))
	}
	if r.CaptureIDs[0] != "capture-001" || r.CaptureIDs[len(r.CaptureIDs)-1] != fmt.Sprintf("capture-%03d", rosterCaptureIDsHeld) {
		t.Fatalf("capture id window = %q ... %q", r.CaptureIDs[0], r.CaptureIDs[len(r.CaptureIDs)-1])
	}
}

func TestRosterFileRoundTripAndMode(t *testing.T) {
	dir := t.TempDir()
	r := rosterWith(remotePerson("Anna Test", 2, 3, 20), selfPerson("You"))
	r.Decision = DecideAuto(r, "Owner Test")
	if err := SaveRoster(dir, r); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, RosterJSON))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("roster.json mode = %o, want 600", info.Mode().Perm())
	}
	got := LoadRoster(dir)
	if len(got.People) != 2 || got.Decision[SpeakerThem].Name != "Anna Test" || got.MaxNonSelfTiles != 1 {
		t.Fatalf("round trip = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, RosterJSON), []byte(`{"version":99`), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := LoadRoster(dir); len(bad.People) != 0 || bad.Version != RosterVersion {
		t.Fatalf("a foreign roster must read empty: %+v", bad)
	}
}
