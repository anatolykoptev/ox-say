package meeting

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/anatolykoptev/ox-say/internal/vproject"
)

const (
	// RosterVersion is the roster.json schema.
	RosterVersion = 1
	// MaxRosterPeople bounds the people one observation, and one roster, may hold.
	MaxRosterPeople = 64
	// ProvenanceAX marks a name read from the call window's accessibility tree.
	ProvenanceAX = "ax"

	// rosterMinSightings and rosterMinSpanS are the evidence floor for an automatic
	// name: two independent sightings, or one continuous presence long enough that
	// a flicker cannot have made it up.
	rosterMinSightings = 2
	rosterMinSpanS     = 15.0
	// rosterMaxCaptureIDRunes bounds one capture id; rosterCaptureIDsHeld is how
	// many recent ids replay protection keeps. The app reads every 20 s, so 8192
	// ids cover a ~45 h recording: no id is evicted within a real meeting, and a
	// late replay of an early capture cannot count as a second sighting.
	rosterMaxCaptureIDRunes = 64
	rosterCaptureIDsHeld    = 8192
)

// ErrRoster marks an observation the roster cannot take. Its text never carries a person's name.
var ErrRoster = errors.New("meeting: roster")

func rosterErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrRoster, fmt.Sprintf(format, a...))
}

// AutoName is a derived participant name. It is evidence, never a user edit:
// SpeakerState keeps it outside Names, and speakers.json never stores it.
type AutoName struct {
	Name       string `json:"name"`
	Provenance string `json:"provenance"`
	Basis      string `json:"basis,omitempty"`
}

// RosterTile is one participant tile in one observation of the call window.
// Self and Speaking are pointers because the window may not say either.
type RosterTile struct {
	Name     string `json:"name"`
	Self     *bool  `json:"self"`
	Speaking *bool  `json:"speaking"`
}

// Observation is one POSTed read of the call window. AtS is call-relative seconds.
// CaptureID names the read on the client, so a retried POST cannot count as a
// second sighting.
type Observation struct {
	AtS       float64      `json:"at_s"`
	CaptureID string       `json:"capture_id"`
	Source    string       `json:"source"`
	PageHost  string       `json:"page_host,omitempty"`
	Tiles     []RosterTile `json:"tiles"`
}

// RosterPerson is one participant accumulated over the call.
type RosterPerson struct {
	Name       string  `json:"name"`
	Self       *bool   `json:"self"`
	FirstS     float64 `json:"first_s"`
	LastS      float64 `json:"last_s"`
	Seen       int     `json:"seen"`
	Provenance string  `json:"provenance"`
}

// Roster is roster.json: the observations accumulated as data, plus the last
// decision for operators to inspect. The decision is not authority: the one
// overlay is LoadSpeakers, which re-runs DecideAuto from People.
//
// The rules are fail-closed. The daemon accepts observations only while the
// meeting is recording, so the roster is frozen when transcription and notes
// are written. CaptureID makes a retried POST a no-op instead of a second
// sighting. MaxNonSelfTiles is the largest number of non-self tiles in any
// one observation, counted before names are sanitized or deduplicated; when
// it is not exactly one, DecideAuto withholds the name as ambiguous.
type Roster struct {
	Version         int                 `json:"version"`
	Source          string              `json:"source,omitempty"`
	People          []RosterPerson      `json:"people,omitempty"`
	MaxNonSelfTiles int                 `json:"max_non_self_tiles,omitempty"`
	CaptureIDs      []string            `json:"capture_ids,omitempty"`
	Decision        map[string]AutoName `json:"decision,omitempty"`
}

// LoadRoster reads roster.json. A missing, unreadable or foreign-version file
// is an empty roster: roster data can only be absent, never break the meeting.
func LoadRoster(dir string) Roster {
	raw, err := os.ReadFile(filepath.Join(dir, RosterJSON))
	if err != nil {
		return Roster{Version: RosterVersion}
	}
	var r Roster
	if err := json.Unmarshal(raw, &r); err != nil || r.Version != RosterVersion {
		return Roster{Version: RosterVersion}
	}
	return r
}

// SaveRoster writes roster.json atomically and privately. The file holds
// third-party names, so it is always mode 0600.
func SaveRoster(dir string, r Roster) error {
	r.Version = RosterVersion
	people := append([]RosterPerson(nil), r.People...)
	sort.Slice(people, func(i, j int) bool { return people[i].Name < people[j].Name })
	r.People = people
	if len(r.Decision) == 0 {
		r.Decision = nil
	}
	raw, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return vproject.WriteAtomic(filepath.Join(dir, RosterJSON), raw, 0o600)
}

// Merge folds one window observation into the roster. now is the current
// call-relative second, used only when the observation carries no timestamp;
// a tile repeated inside one observation is one sighting, not several. The
// non-self tile count is taken before any name is sanitized or deduplicated,
// because even an unusable tile is evidence that the window was ambiguous.
func (r *Roster) Merge(obs Observation, now float64, meLabel string) error {
	if len(obs.Tiles) > MaxRosterPeople {
		return rosterErr("at most %d people in one observation", MaxRosterPeople)
	}
	captureID := strings.TrimSpace(obs.CaptureID)
	if captureID == "" {
		return rosterErr("capture_id is required")
	}
	if utf8.RuneCountInString(captureID) > rosterMaxCaptureIDRunes {
		return rosterErr("capture_id has at most %d characters", rosterMaxCaptureIDRunes)
	}
	if !validRosterTime(now) {
		return rosterErr("the observation clock is invalid")
	}
	at := obs.AtS
	if at == 0 {
		at = now
	}
	if !validRosterTime(at) {
		return rosterErr("the observation time is invalid")
	}
	for _, id := range r.CaptureIDs {
		if id == captureID {
			return nil
		}
	}

	nonSelfTiles := 0
	for _, tile := range obs.Tiles {
		if !rosterTileIsSelf(tile, meLabel) {
			nonSelfTiles++
		}
	}
	people := append([]RosterPerson(nil), r.People...)
	index := make(map[string]int, len(people))
	for i, p := range people {
		index[p.Name] = i
	}
	seenInObs := map[string]bool{}
	for _, tile := range obs.Tiles {
		name := sanitizeRosterName(tile.Name)
		if name == "" || seenInObs[name] {
			continue
		}
		seenInObs[name] = true
		i, ok := index[name]
		if !ok {
			if len(people) >= MaxRosterPeople {
				return rosterErr("at most %d people in a roster", MaxRosterPeople)
			}
			people = append(people, RosterPerson{Name: name, FirstS: at, LastS: at, Provenance: ProvenanceAX})
			i = len(people) - 1
			index[name] = i
		}
		p := &people[i]
		p.Self = mergeSelf(p.Self, tile.Self)
		if at < p.FirstS {
			p.FirstS = at
		}
		if at > p.LastS {
			p.LastS = at
		}
		p.Seen++
		if p.Provenance == "" {
			p.Provenance = ProvenanceAX
		}
	}
	if r.Version == 0 {
		r.Version = RosterVersion
	}
	if r.Source == "" {
		r.Source = sanitizeRosterSource(obs.Source)
	}
	r.People = people
	if nonSelfTiles > r.MaxNonSelfTiles {
		r.MaxNonSelfTiles = nonSelfTiles
	}
	r.CaptureIDs = append(r.CaptureIDs, captureID)
	if len(r.CaptureIDs) > rosterCaptureIDsHeld {
		r.CaptureIDs = append([]string(nil), r.CaptureIDs[len(r.CaptureIDs)-rosterCaptureIDsHeld:]...)
	}
	return nil
}

func validRosterTime(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

// mergeSelf keeps positive self evidence: a tile once marked as the owner is
// not made remote again by a later read where the marker was pruned.
func mergeSelf(old, incoming *bool) *bool {
	if old != nil && *old {
		return boolPtr(true)
	}
	if incoming != nil && *incoming {
		return boolPtr(true)
	}
	if old != nil {
		return boolPtr(*old)
	}
	if incoming != nil {
		return boolPtr(*incoming)
	}
	return nil
}

func boolPtr(v bool) *bool { return &v }

// sanitizeRosterName makes third-party tile text a display candidate: text
// direction and control characters are removed, ends are trimmed, and a tile
// over the name cap is dropped whole rather than truncated into a different
// name.
func sanitizeRosterName(s string) string {
	if utf8.RuneCountInString(s) > MaxNameRunes {
		return ""
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || isBidiControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(clean)
}

func sanitizeRosterSource(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidiControl(r) {
			return -1
		}
		return r
	}, s))
}

// DecideAuto applies the slice-1 rule: exactly one non-self participant, with
// enough evidence, may become the automatic far-side name. Every ambiguity —
// two remote candidates, two people with no positive self marker, a candidate
// named like the owner, a name the user editor itself would refuse — is no
// name at all.
func DecideAuto(r Roster, meLabel string) map[string]AutoName {
	if len(r.People) == 0 || r.MaxNonSelfTiles != 1 {
		return nil
	}
	selfSeen := false
	var candidates []RosterPerson
	for _, p := range r.People {
		if rosterPersonIsSelf(p, meLabel) {
			selfSeen = true
			continue
		}
		candidates = append(candidates, p)
	}
	if len(r.People) == 2 && !selfSeen {
		return nil
	}
	if len(candidates) != 1 {
		return nil
	}
	p := candidates[0]
	name := strings.TrimSpace(p.Name)
	if name == "" || checkName(name) != nil {
		return nil
	}
	if me := strings.TrimSpace(meLabel); me != "" && strings.EqualFold(me, name) {
		return nil
	}
	if p.Seen < rosterMinSightings && p.LastS-p.FirstS < rosterMinSpanS {
		return nil
	}
	provenance := p.Provenance
	if provenance == "" {
		provenance = ProvenanceAX
	}
	return map[string]AutoName{SpeakerThem: {
		Name:       name,
		Provenance: provenance,
		Basis:      fmt.Sprintf("single non-self, seen %dx", p.Seen),
	}}
}

// rosterNameIsSelf is the positive self-name rule. rosterTileIsSelf and
// rosterPersonIsSelf share it, so a tile counted as non-self is exactly a tile
// that could become a remote candidate. A false Self flag is only the window's
// claim that the tile is remote; it is not positive evidence of who the self
// tile is.
func rosterNameIsSelf(name, meLabel string) bool {
	name = strings.TrimSpace(name)
	lower := strings.ToLower(name)
	if lower == "you" || lower == "вы" || strings.HasSuffix(lower, "(you)") {
		return true
	}
	me := strings.TrimSpace(meLabel)
	return me != "" && strings.EqualFold(me, name)
}

func rosterTileIsSelf(tile RosterTile, meLabel string) bool {
	if tile.Self != nil && *tile.Self {
		return true
	}
	return rosterNameIsSelf(tile.Name, meLabel)
}

func rosterPersonIsSelf(p RosterPerson, meLabel string) bool {
	if p.Self != nil && *p.Self {
		return true
	}
	return rosterNameIsSelf(p.Name, meLabel)
}
