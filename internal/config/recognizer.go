package config

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Recognizer ids. They are also the --engine value the recognizer's binary is run with and the "engine" field of
// its results.
const (
	RecognizerParakeet = "parakeet"
	RecognizerGigaAM   = "gigaam"
	RecognizerTinyASR  = "tinyasr"
)

// STTGigaAMModelFile is the one GigaAM filename fetch-models.sh and the default OX_SAY_STT_GIGAAM_MODEL path share.
const STTGigaAMModelFile = "gigaam-v4-e2e-rnnt-Q8_0.gguf"

// Recognizer is a speech model and the engine binary that runs it. The last four fields are a TinyASR pack's.
type Recognizer struct {
	ID    string
	Bin   string
	Model string

	Pack    string // the catalog id of the pack
	Lang    string // the pack's code of the user's language
	LID     string // the language identification model; "" runs without it
	English bool   // the pack recognizes English itself
}

// Recognizers is Route's resident recognizer and its backup; a nil backup means there is none.
func (c *Config) Recognizers() (main Recognizer, backup *Recognizer) {
	r := c.Route()
	return r.Main, r.Backup
}

// preferredLanguages reads the Mac's preferred languages; a var so tests do not depend on the host's.
var preferredLanguages = macPreferredLanguages

func macPreferredLanguages() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/defaults", "read", "-g", "AppleLanguages").Output()
	if err != nil {
		return nil // not a Mac, or no preference stored: nothing to go by
	}
	return parseLanguages(string(out))
}

// parseLanguages reads a list of language tags into lowercase primary subtags ("ru-RU" → "ru"): the comma or space
// separated form of OX_SAY_STT_LANGUAGES and the parenthesised list `defaults read` prints.
func parseLanguages(v string) []string {
	var langs []string
	for _, tag := range strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(" \t\r\n,;()\"", r) }) {
		if i := strings.IndexAny(tag, "-_"); i >= 0 {
			tag = tag[:i]
		}
		if tag = strings.ToLower(tag); tag != "" && !slices.Contains(langs, tag) {
			langs = append(langs, tag)
		}
	}
	return langs
}

// loadRecognizers reads the keys the recognizer choice rests on.
func loadRecognizers(c *Config, get func(string) string, engineDir string) {
	c.STTModelPinned = get("OX_SAY_STT_MODEL") != ""
	if c.STTGigaAMBin = get("OX_SAY_STT_GIGAAM_BIN"); c.STTGigaAMBin == "" {
		c.STTGigaAMBin = filepath.Join(engineDir, "ox-gigaam")
	}
	if c.STTPackBin = get("OX_SAY_STT_PACK_BIN"); c.STTPackBin == "" {
		c.STTPackBin = filepath.Join(engineDir, "ox-tinyasr")
	}
	def := filepath.Join(c.Home, "models", STTGigaAMModelFile)
	if c.STTGigaAMModel = get("OX_SAY_STT_GIGAAM_MODEL"); c.STTGigaAMModel == "" {
		c.STTGigaAMModel = def
	}
	c.STTGigaAMModelOwn = filepath.Clean(c.STTGigaAMModel) != def
	if c.STTLanguages = parseLanguages(get("OX_SAY_STT_LANGUAGES")); len(c.STTLanguages) > 0 {
		c.STTLanguagesSet = true
		return
	}
	c.STTLanguages = preferredLanguages()
}
