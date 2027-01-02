package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func speechCfg(t *testing.T, system ...string) *Config {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Config{
		Home: home, STTBin: "ox-stt", STTGigaAMBin: "ox-gigaam", STTPackBin: "ox-tinyasr",
		STTModel: "parakeet.bin", STTGigaAMModel: "gigaam.gguf", STTLanguages: system,
	}
}

func save(t *testing.T, c *Config, body string) {
	t.Helper()
	if err := os.WriteFile(c.SpeechChoicePath(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func install(t *testing.T, c *Config, pack string) {
	t.Helper()
	for _, p := range []string{c.SpeechPackPath(pack), c.SpeechLIDPath()} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// OX_SAY_STT_LANGUAGES, then the saved choice, then the Mac's languages.
// Mutation: in Route, drop the `saved = nil` of the env case, or the saved case -> RED.
func TestSpeechLanguagePrecedence(t *testing.T) {
	c := speechCfg(t, "de", "en")
	if r := c.Route(); r.Language != "de" || r.Source != SpeechSourceSystem {
		t.Fatalf("system default = %+v", r)
	}
	save(t, c, `{"language":"ru"}`)
	if r := c.Route(); r.Language != "ru" || r.Source != SpeechSourceSaved || r.Main.ID != RecognizerGigaAM {
		t.Fatalf("saved choice = %+v", r)
	}
	c.STTLanguagesSet, c.STTLanguages = true, []string{"en"}
	if r := c.Route(); r.Language != "en" || r.Source != SpeechSourceEnv || r.Main.ID != RecognizerParakeet {
		t.Fatalf("setting = %+v", r)
	}
}

// A saved choice is explicit, so it overrides a pinned model; the Mac's languages do not.
// Mutation: in Route, test STTModelPinned without the source -> RED.
func TestSavedChoiceOverridesPinnedModel(t *testing.T) {
	c := speechCfg(t, "ru")
	c.STTModelPinned = true
	if r := c.Route(); r.Main.ID != RecognizerParakeet || r.Backup != nil {
		t.Fatalf("pinned model, Mac in Russian = %+v", r)
	}
	save(t, c, `{"language":"ru"}`)
	if r := c.Route(); r.Main.ID != RecognizerGigaAM || r.Backup == nil || r.Backup.ID != RecognizerParakeet {
		t.Fatalf("pinned model, Russian chosen = %+v", r)
	}
}

// Parakeet's languages need no pack (Ukrainian included); another language runs its pack, never with a backup.
// Mutation: drop "uk" from parakeetLanguages, or give the pack route a Backup -> RED.
func TestSpeechRouting(t *testing.T) {
	for _, lang := range []string{"en", "de", "uk", "mt"} {
		c := speechCfg(t)
		save(t, c, `{"language":"`+lang+`"}`)
		if r := c.Route(); r.Main.ID != RecognizerParakeet || r.Pack != nil || r.NeedsPack != "" {
			t.Errorf("%s: %+v", lang, r)
		}
	}
	c := speechCfg(t)
	save(t, c, `{"language":"tr"}`)
	r := c.Route()
	if r.Pack == nil || r.Backup != nil || r.Pack.ID != RecognizerTinyASR || r.Pack.Lang != "tr" ||
		r.Pack.LID != c.SpeechLIDPath() || r.Pack.English || r.NeedsPack == "" {
		t.Fatalf("Turkish, files gone = %+v pack %+v", r, r.Pack)
	}
	install(t, c, r.Pack.Pack)
	if r := c.Route(); r.NeedsPack != "" || r.Pack == nil {
		t.Fatalf("Turkish, installed = %+v", r)
	}
}

// A default never downloads: without the pack Parakeet stays; with it the pack serves. A choice still downloading keeps
// the recognizer that answered before it.
// Mutation: in Route, drop the `!committed && !c.SpeechPackInstalled` condition, or ignore Pending.Effective -> RED.
func TestSpeechRouteWithoutPack(t *testing.T) {
	c := speechCfg(t, "tr")
	r := c.Route()
	if r.Pack != nil || r.Main.ID != RecognizerParakeet || r.NeedsPack == "" {
		t.Fatalf("Mac in Turkish, no pack = %+v", r)
	}
	pack := r.NeedsPack
	install(t, c, pack)
	if r := c.Route(); r.Pack == nil || r.Pack.Pack != pack {
		t.Fatalf("Mac in Turkish, installed = %+v", r)
	}

	c = speechCfg(t)
	save(t, c, `{"language":"tr","pending":{"effective":"ru"}}`)
	if r := c.Route(); r.Main.ID != RecognizerGigaAM || r.Pack != nil || r.Language != "tr" || r.NeedsPack != pack {
		t.Fatalf("Turkish downloading after Russian = %+v", r)
	}
}

// An explicit pack port that another listener was given is refused; a default one never blocks the daemon.
// Mutation: config.go loadSTTPackPort, drop the collision check -> RED; drop `c.STTPackPortSet &&` -> RED.
func TestSTTPackPortCollision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		refused bool
	}{
		{"explicit onto the STT port", map[string]string{"OX_SAY_STT_PACK_PORT": strconv.Itoa(DefaultSTTPort)}, true},
		{"explicit onto a chosen notes port", map[string]string{"OX_SAY_STT_PACK_PORT": "9555", "OX_SAY_NOTES_PORT": "9555"}, true},
		{"notes port on the pack default", map[string]string{"OX_SAY_NOTES_PORT": strconv.Itoa(DefaultSTTPackPort)}, false},
		{"STT port on the pack default", map[string]string{"OX_SAY_STT_PORT": strconv.Itoa(DefaultSTTPackPort)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OX_SAY_HOME", t.TempDir())
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := Load(nil); (err != nil) != tc.refused {
				t.Fatalf("Load = %v, want refused = %v", err, tc.refused)
			}
		})
	}
}

// An update never takes away a language that worked before: GigaAM knows Russian and English only, so the Mac's
// preferences pick it only when no other language of Parakeet's is listed and Russian comes before any other
// language but English. An explicit choice always wins.
// Mutation: in Route, drop the other-Parakeet-language condition; in pickLanguage, return "ru" whenever it is
// listed -> RED.
func TestSystemLanguagesNeverLoseALanguage(t *testing.T) {
	for _, tc := range []struct {
		list, recognizer string
	}{
		{"ru", RecognizerGigaAM},
		{"ru en", RecognizerGigaAM},
		{"en ru", RecognizerGigaAM},
		{"ru tr", RecognizerGigaAM},
		{"tr ru", RecognizerParakeet},
		{"uk ru", RecognizerParakeet},
		{"de ru", RecognizerParakeet},
		{"ru uk", RecognizerParakeet},
		{"en de ru", RecognizerParakeet},
		{"ru de en", RecognizerParakeet},
	} {
		c := speechCfg(t, strings.Fields(tc.list)...)
		if r := c.Route(); r.Main.ID != tc.recognizer || r.Pack != nil {
			t.Errorf("%s: main %s, pack %+v, want %s", tc.list, r.Main.ID, r.Pack, tc.recognizer)
		}
		save(t, c, `{"language":"ru"}`)
		if r := c.Route(); r.Main.ID != RecognizerGigaAM {
			t.Errorf("%s, Russian chosen: main %s", tc.list, r.Main.ID)
		}
	}
}
