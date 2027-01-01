package config

import (
	"slices"
	"testing"
)

// The selection rule, from the environment to the pick. Mutation: drop the STTModelPinned clause in Recognizers ->
// "a pinned Parakeet file" goes RED; drop the "ru" clause -> "English only" goes RED.
func TestRecognizers(t *testing.T) {
	old := preferredLanguages
	t.Cleanup(func() { preferredLanguages = old })
	for _, tc := range []struct {
		name   string
		mac    []string
		env    map[string]string
		main   string
		backup string
		model  string // of the Parakeet side, when pinned
	}{
		{name: "Russian Mac", mac: []string{"en", "ru"}, main: "gigaam", backup: "parakeet"},
		{name: "English only", mac: []string{"en"}, main: "parakeet"},
		{name: "German", mac: []string{"de", "en"}, main: "parakeet"},
		{name: "nothing known", main: "parakeet"},
		{name: "the key wins over the Mac", mac: []string{"ru"}, env: map[string]string{"OX_SAY_STT_LANGUAGES": "en"}, main: "parakeet"},
		{name: "the key picks GigaAM", mac: []string{"en"}, env: map[string]string{"OX_SAY_STT_LANGUAGES": "ru-RU, en"}, main: "gigaam", backup: "parakeet"},
		{name: "a pinned Parakeet file", mac: []string{"ru"}, env: map[string]string{"OX_SAY_STT_MODEL": "/m/f16.bin"}, main: "parakeet", model: "/m/f16.bin"},
		{name: "a pinned file behind an explicit pick", env: map[string]string{"OX_SAY_STT_MODEL": "/m/f16.bin", "OX_SAY_STT_LANGUAGES": "ru"}, main: "gigaam", backup: "parakeet", model: "/m/f16.bin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preferredLanguages = func() []string { return tc.mac }
			c, err := load(func(k string) string { return tc.env[k] }, nil)
			if err != nil {
				t.Fatal(err)
			}
			main, backup := c.Recognizers()
			got := ""
			if backup != nil {
				got = backup.ID
			}
			if main.ID != tc.main || got != tc.backup {
				t.Fatalf("main=%q backup=%q, want %q %q", main.ID, got, tc.main, tc.backup)
			}
			if tc.model != "" {
				para := main
				if backup != nil {
					para = *backup
				}
				if para.Model != tc.model {
					t.Fatalf("parakeet model = %q, want %q", para.Model, tc.model)
				}
			}
		})
	}
}

func TestParseLanguages(t *testing.T) {
	got := parseLanguages("(\n    \"en-US\",\n    \"ru-RU\",\n    uk,\n    \"en-GB\"\n)\n")
	if want := []string{"en", "ru", "uk"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
