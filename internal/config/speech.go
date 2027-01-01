package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/speechpacks"
)

// Where the selected speech language came from.
const (
	SpeechSourceEnv    = "env"    // OX_SAY_STT_LANGUAGES (or --stt-languages): the API cannot change it
	SpeechSourceSaved  = "saved"  // chosen over the API
	SpeechSourceSystem = "system" // the Mac's preferred languages
)

// parakeetLanguages are the 25 languages of the Parakeet model, as its model card lists them. A language here needs no
// TinyASR pack; Russian among them is routed to GigaAM.
var parakeetLanguages = []string{
	"bg", "cs", "da", "de", "el", "en", "es", "et", "fi", "fr", "hr", "hu", "it",
	"lt", "lv", "mt", "nl", "pl", "pt", "ro", "ru", "sk", "sl", "sv", "uk",
}

// ParakeetLanguages is a copy of the Parakeet language codes.
func ParakeetLanguages() []string { return slices.Clone(parakeetLanguages) }

// packsWithoutLID run without tinylid: the uz pack measured better when it decodes everything itself.
var packsWithoutLID = []string{"uz"}

// PackNeedsLID reports whether pack id is run with the language identification model.
func PackNeedsLID(id string) bool { return !slices.Contains(packsWithoutLID, id) }

// speechChoiceFile holds the language chosen over the API, under the home directory.
const speechChoiceFile = "speech-language.json"

// SpeechChoice is the saved speech language. Pending is set while its pack is still downloading: until then the
// language in Pending.Effective keeps answering.
type SpeechChoice struct {
	Language string         `json:"language"`
	Pending  *SpeechPending `json:"pending,omitempty"`
}

// SpeechPending is what a choice replaces until its download ends.
type SpeechPending struct {
	// Effective is the language that answers meanwhile.
	Effective string `json:"effective"`
	// Saved is the choice that was saved before this one ("" = none): cancelling the download restores it.
	Saved string `json:"saved,omitempty"`
}

// SpeechChoicePath is the file of the saved choice.
func (c *Config) SpeechChoicePath() string { return filepath.Join(c.Home, speechChoiceFile) }

// SavedSpeechChoice loads the saved choice. Absent, unreadable, malformed or naming a language nothing can serve all
// read as "no choice": the file is user-editable and a bad one must not take dictation down.
func (c *Config) SavedSpeechChoice() *SpeechChoice {
	if c.Home == "" {
		return nil
	}
	raw, err := os.ReadFile(c.SpeechChoicePath())
	if err != nil {
		return nil
	}
	var ch SpeechChoice
	if json.Unmarshal(raw, &ch) != nil || !SpeechLanguageKnown(ch.Language) {
		return nil
	}
	if ch.Pending != nil && !SpeechLanguageKnown(ch.Pending.Effective) {
		return nil
	}
	return &ch
}

// speechCatalog is the pack catalog; it is embedded and validated by its own tests, so a load error leaves only the
// recognizers that need no pack.
var speechCatalog, _ = speechpacks.Load()

// SpeechPackFor is the pack that serves a language and the catalog's entry for it; false for a language Parakeet (or
// GigaAM) serves, or one nobody has. "no" and "nb" mean Bokmål, "nn" Nynorsk, "ckb" Sorani: the Mac's own spellings.
func SpeechPackFor(code string) (speechpacks.Pack, speechpacks.Language, bool) {
	if speechCatalog == nil || slices.Contains(parakeetLanguages, strings.ToLower(code)) {
		return speechpacks.Pack{}, speechpacks.Language{}, false
	}
	if strings.EqualFold(code, "no") {
		code = "nb"
	}
	// The exact pack code or tag first, then the first variant of a plain language ("zh" -> "zh-Hans").
	for _, exact := range []bool{true, false} {
		for _, p := range speechCatalog.Packs {
			for _, l := range p.Languages {
				tag, _, _ := strings.Cut(l.Tag, "-")
				if exact && (strings.EqualFold(l.Code, code) || strings.EqualFold(l.Tag, code)) ||
					!exact && strings.EqualFold(tag, code) {
					return p, l, true
				}
			}
		}
	}
	return speechpacks.Pack{}, speechpacks.Language{}, false
}

// SpeechLanguageKnown reports whether some recognizer serves code.
func SpeechLanguageKnown(code string) bool {
	if slices.Contains(parakeetLanguages, strings.ToLower(code)) {
		return true
	}
	_, _, ok := SpeechPackFor(code)
	return ok
}

// pickLanguage reduces a list of preferred languages to "my language": the first one other than English that a
// recognizer serves, else English.
func pickLanguage(list []string) string {
	for _, l := range list {
		if l != "en" && SpeechLanguageKnown(l) {
			return l
		}
	}
	return "en"
}

// beyondGigaAM reports a language in the list that Parakeet has and GigaAM, which knows Russian and English, does not.
func beyondGigaAM(list []string) bool {
	return slices.ContainsFunc(list, func(l string) bool {
		return l != "ru" && l != "en" && slices.Contains(parakeetLanguages, l)
	})
}

// SpeechPackPath is where a pack is installed, unpacked (the engine reads no gzip).
func (c *Config) SpeechPackPath(id string) string {
	return filepath.Join(c.Home, "models", "tinyasr-"+id+".tzf")
}

// SpeechLIDPath is the language identification model every pack but packsWithoutLID runs with.
func (c *Config) SpeechLIDPath() string { return filepath.Join(c.Home, "models", "tinyasr-lid.bin") }

// SpeechPackInstalled reports whether pack id and what it runs with are in place.
func (c *Config) SpeechPackInstalled(id string) bool {
	regular := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular()
	}
	return regular(c.SpeechPackPath(id)) && (!PackNeedsLID(id) || regular(c.SpeechLIDPath()))
}

// SpeechAssetFor names what choosing code may download: the language's pack, or GigaAM for Russian. false when the
// API fetches nothing for it, a GigaAM model at the user's own path included.
func (c *Config) SpeechAssetFor(code string) (id string, ok bool) {
	if strings.EqualFold(code, "ru") {
		if c.STTGigaAMModelOwn {
			return "", false
		}
		return RecognizerGigaAM, true
	}
	p, _, ok := SpeechPackFor(code)
	return p.ID, ok
}

// SpeechAssetInstalled reports whether what SpeechAssetFor named is in place.
func (c *Config) SpeechAssetInstalled(id string) bool {
	if id != RecognizerGigaAM {
		return c.SpeechPackInstalled(id)
	}
	st, err := os.Stat(c.STTGigaAMModel)
	return err == nil && st.Mode().IsRegular()
}

// SpeechRoute is which recognizers serve the selected language.
type SpeechRoute struct {
	Language string // the selected language
	Source   string // env | saved | system
	// Effective is the language that is routed: it differs from Language while the selection's pack downloads.
	Effective string
	// Main is the resident recognizer: GigaAM or Parakeet. With a Pack it is Parakeet and recognizes English speech.
	Main Recognizer
	// Backup answers when Main cannot.
	Backup *Recognizer
	// Pack recognizes the user's own language; nil when Main does. It has no backup: Parakeet writes nonsense in the
	// languages only a pack knows.
	Pack *Recognizer
	// NeedsPack is the id of the pack the selected language needs and does not have; "" when nothing is missing.
	NeedsPack string
}

// Parakeet is the recognizer of English, of its own languages, and of the English speech a pack cannot recognize.
func (c *Config) Parakeet() Recognizer {
	return Recognizer{ID: RecognizerParakeet, Bin: c.STTBin, Model: c.STTModel}
}

// Route is the one place that picks the speech recognizers. OX_SAY_STT_LANGUAGES wins, then the saved choice, then the
// Mac's preferred languages.
func (c *Config) Route() SpeechRoute {
	r := SpeechRoute{Source: SpeechSourceSystem, Language: pickLanguage(c.STTLanguages)}
	r.Effective = r.Language
	saved := c.SavedSpeechChoice()
	switch {
	case c.STTLanguagesSet:
		r.Source = SpeechSourceEnv
		saved = nil
	case saved != nil:
		r.Source, r.Language, r.Effective = SpeechSourceSaved, saved.Language, saved.Language
		if saved.Pending != nil {
			r.Effective = saved.Pending.Effective
		}
	}
	if id, ok := c.SpeechAssetFor(r.Language); ok && !c.SpeechAssetInstalled(id) {
		r.NeedsPack = id
	}

	parakeet := c.Parakeet()
	r.Main = parakeet
	// A user-set OX_SAY_STT_MODEL means "this Parakeet file, no automatic switch"; languages the user named override it.
	if r.Source == SpeechSourceSystem && c.STTModelPinned {
		return r
	}
	if strings.EqualFold(r.Effective, "ru") {
		// The Mac's preferences are not a choice: GigaAM must not take away a language Parakeet served until now.
		if r.Source == SpeechSourceSystem && beyondGigaAM(c.STTLanguages) {
			return r
		}
		r.Main = Recognizer{ID: RecognizerGigaAM, Bin: c.STTGigaAMBin, Model: c.STTGigaAMModel}
		r.Backup = &parakeet
		return r
	}
	p, l, ok := SpeechPackFor(r.Effective)
	// A committed saved choice had its pack: with the files gone, own-language speech is an error, not Parakeet's
	// guess. A default never downloads, so without the pack it keeps Parakeet.
	committed := saved != nil && saved.Pending == nil
	if !ok || (!committed && !c.SpeechPackInstalled(p.ID)) {
		return r
	}
	pack := Recognizer{ID: RecognizerTinyASR, Bin: c.STTPackBin, Model: c.SpeechPackPath(p.ID),
		Pack: p.ID, Lang: l.Code, English: p.English}
	if PackNeedsLID(p.ID) {
		pack.LID = c.SpeechLIDPath()
	}
	r.Pack = &pack
	return r
}
