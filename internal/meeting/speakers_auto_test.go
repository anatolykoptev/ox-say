package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeAutoRoster(t *testing.T, dir string) {
	t.Helper()
	r := rosterWith(remotePerson("Anna Test", 2, 3, 20), selfPerson("You"))
	r.Decision = DecideAuto(r, "Owner Test")
	if err := SaveRoster(dir, r); err != nil {
		t.Fatal(err)
	}
}

// A user name is authority; an automatic name is only the fallback beneath it.
// Mutation: internal/meeting/speakers.go Present, drop the user-name precedence in the auto loop -> RED.
func TestAutoNameNeverOverridesUserName(t *testing.T) {
	st := SpeakerState{
		Names: map[string]string{SpeakerThem: "Boris Test"},
		Auto:  map[string]AutoName{SpeakerThem: {Name: "Anna Test", Provenance: ProvenanceAX}},
	}
	turns := []Turn{voiced(SpeakerThem, "", 1, 3, "hello there")}
	out := render(manifest(""), st, turns)
	if !strings.Contains(out, "**Boris Test**") || strings.Contains(out, "Anna Test") {
		t.Fatalf("transcript =\n%s", out)
	}

	// Clearing the user name (the empty string edit) reveals the derived name again.
	st.Names[SpeakerThem] = ""
	out = render(manifest(""), st, turns)
	if !strings.Contains(out, "**Anna Test**") {
		t.Fatalf("a cleared user name did not reveal the automatic one:\n%s", out)
	}
	if got := View(manifest(""), st, turns).Speakers[0]; got.Auto != "Anna Test" || got.Name != "" {
		t.Fatalf("speaker view = %+v", got)
	}
}

// The transcribe stage renders transcript.md through the roster overlay.
// Mutation: internal/meeting/speakers.go LoadSpeakers, remove the DecideAuto/LoadRoster overlay -> RED.
func TestRunnerTranscriptUsesRosterAutoName(t *testing.T) {
	f := newFixture(t)
	id := f.start(t, 30, 30, 5000, false)
	dir, _ := f.r.Store.Dir(id)
	writeAutoRoster(t, dir)
	if err := f.r.Process(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	tr := readFile(t, dir, TranscriptMD)
	if !strings.Contains(tr, "**Anna Test**") {
		t.Fatalf("transcript.md lacks the automatic name:\n%s", tr)
	}
}

// The automatic layer is derived on load and cannot be persisted by a whole-state save.
// Mutation: internal/meeting/speakers.go SpeakerState.Auto, change the json tag to `json:"auto"` -> RED.
func TestSaveSpeakersNeverWritesAutoName(t *testing.T) {
	f := newFixture(t)
	id := f.start(t, 30, 30, 5000, false)
	dir, _ := f.r.Store.Dir(id)
	writeAutoRoster(t, dir)
	st, err := LoadSpeakers(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Auto[SpeakerThem].Name != "Anna Test" {
		t.Fatalf("the roster did not overlay: %+v", st.Auto)
	}
	st.NotesStale = true
	if err := SaveSpeakers(dir, st); err != nil {
		t.Fatal(err)
	}
	raw := readFile(t, dir, SpeakersJSON)
	if strings.Contains(raw, "Anna Test") {
		t.Fatalf("speakers.json laundered the automatic name:\n%s", raw)
	}
	var disk SpeakerState
	if err := json.Unmarshal([]byte(raw), &disk); err != nil {
		t.Fatal(err)
	}
	if disk.Names[SpeakerThem] == "Anna Test" {
		t.Fatalf("the automatic name became a user name: %+v", disk.Names)
	}
}

func fillNonzero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Map:
		keyType, elemType := v.Type().Key(), v.Type().Elem()
		if keyType.Kind() != reflect.String {
			t.Fatalf("unsupported map key type in SpeakerState: %s", keyType)
		}
		key := reflect.New(keyType).Elem()
		key.SetString("x")
		elem := reflect.New(elemType).Elem()
		fillNonzero(t, elem)
		m := reflect.MakeMapWithSize(v.Type(), 1)
		m.SetMapIndex(key, elem)
		v.Set(m)
	case reflect.Slice:
		elem := reflect.New(v.Type().Elem()).Elem()
		fillNonzero(t, elem)
		v.Set(reflect.Append(v, elem))
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fillNonzero(t, v.Field(i))
		}
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillNonzero(t, p.Elem())
		v.Set(p)
	default:
		t.Fatalf("unsupported SpeakerState field kind %s", v.Kind())
	}
}

// Apply rebuilds SpeakerState field by field; every field, including ones added
// later, must survive or the edit silently drops speaker state.
// Mutation: internal/meeting/speakers.go Apply, delete the Auto copy loop -> RED.
func TestApplyCarriesEverySpeakerStateField(t *testing.T) {
	var st SpeakerState
	fillNonzero(t, reflect.ValueOf(&st).Elem())
	st.Version = SpeakersVersion
	got, err := st.Apply(manifest(""), groupTurns, Edit{})
	if err != nil {
		t.Fatal(err)
	}
	before := reflect.ValueOf(st)
	after := reflect.ValueOf(got)
	typ := reflect.TypeOf(st)
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !reflect.DeepEqual(before.Field(i).Interface(), after.Field(i).Interface()) {
			t.Errorf("Apply dropped %s: before %#v, after %#v", field.Name, before.Field(i).Interface(), after.Field(i).Interface())
		}
	}
}

// An automatic name is a specific name in already-written notes: replacing it
// by a user rename is a free-word substitution, unlike the generic "Other".
// Mutation: internal/meeting/labels.go changesBetween, restore the before.Names test -> RED
// (the summary keeps "Anna Test").
func TestRenamingAnAutoNamedFarSideSubstitutesFreeText(t *testing.T) {
	f := newFixture(t)
	chat := setNotes(f, replyJSON(t, ChunkNotes{
		Summary:     "Anna Test said hello.",
		ActionItems: []ActionItem{{Who: "Anna Test", What: "send the plan", When: "Friday"}},
	}))
	id := f.start(t, 30, 30, 5000, false)
	dir, _ := f.r.Store.Dir(id)
	writeAutoRoster(t, dir)
	if err := f.r.Process(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	asked := len(chat.reqs)
	if _, err := f.r.EditSpeakers(id, Edit{Rename: map[string]string{SpeakerThem: "Boris Test"}}); err != nil {
		t.Fatal(err)
	}
	notes := readFile(t, dir, NotesMD)
	if !strings.Contains(notes, "Boris Test said hello.") {
		t.Fatalf("notes.md kept the automatic name in free text:\n%s", notes)
	}
	if len(chat.reqs) != asked {
		t.Errorf("the model was asked again for a substitution")
	}
}

// A roster candidate that is the owner, or a name the user editor would refuse,
// never reaches the transcript.
func TestInvalidAutoNamesNeverApply(t *testing.T) {
	for _, name := range []string{"Owner Test", "Bad\u202eName"} {
		r := rosterWith(remotePerson(name, 2, 3, 20), selfPerson("You"))
		st := SpeakerState{Auto: DecideAuto(r, "Owner Test")}
		if len(st.Auto) != 0 {
			t.Fatalf("%q was decided: %+v", name, st.Auto)
		}
		out := render(manifest(""), st, []Turn{voiced(SpeakerThem, "", 1, 3, "hello")})
		if !strings.Contains(out, "**Other**") || strings.Contains(out, name) {
			t.Errorf("%q reached the transcript:\n%s", name, out)
		}
	}
}

// While voices show, slice 1 names no voice: the single remote roster name is
// only exposed as a suggestion for the speakers view.
func TestVoicesShownKeepAutoNameAsSuggestionOnly(t *testing.T) {
	st := SpeakerState{Auto: map[string]AutoName{SpeakerThem: {Name: "Anna Test", Provenance: ProvenanceAX}}}
	v := View(manifest(VoicesAuto), st, groupTurns)
	if v.AutoSuggestion != "Anna Test" {
		t.Fatalf("auto_suggestion = %q in %+v", v.AutoSuggestion, v)
	}
	for _, sv := range v.Speakers {
		if sv.Name == "Anna Test" || sv.Auto == "Anna Test" || sv.Label == "Anna Test" {
			t.Errorf("a voice was named automatically: %+v", sv)
		}
	}
	out := render(manifest(VoicesAuto), st, groupTurns)
	if strings.Contains(out, "Anna Test") {
		t.Errorf("the automatic name reached a voiced transcript:\n%s", out)
	}
}

// Fitness function: the derived layer is structurally one-way. Production code
// must never assign a roster/Auto value into SpeakerState.Names, because that
// would turn a third-party guess into a user edit and persist it.
func TestProductionNeverWritesAutoIntoSpeakerNames(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	var offenders []string
	for _, sub := range []string{filepath.Join("internal", "meeting"), filepath.Join("internal", "daemon")} {
		base := filepath.Join(root, sub)
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						left := nodeText(fset, lhs)
						if !strings.Contains(left, ".Names") {
							continue
						}
						for _, rhs := range n.Rhs {
							if suspiciousAutoSource(nodeText(fset, rhs)) {
								offenders = append(offenders, fset.Position(n.Pos()).String()+": "+left+" = "+nodeText(fset, rhs))
							}
						}
					}
				case *ast.KeyValueExpr:
					if nodeText(fset, n.Key) == "Names" && suspiciousAutoSource(nodeText(fset, n.Value)) {
						offenders = append(offenders, fset.Position(n.Pos()).String()+": Names assigned from "+nodeText(fset, n.Value))
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(offenders) != 0 {
		t.Fatalf("automatic names can enter SpeakerState.Names:\n%s", strings.Join(offenders, "\n"))
	}
}

func suspiciousAutoSource(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "auto") || strings.Contains(s, "roster") || strings.Contains(s, "decideauto")
}

func nodeText(fset *token.FileSet, n any) string {
	var b bytes.Buffer
	if err := format.Node(&b, fset, n); err != nil {
		return ""
	}
	return b.String()
}
