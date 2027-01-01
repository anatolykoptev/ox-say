package speechpacks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCatalog(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// Facts read off the model repository by hand, independently of the generator.
	if got := len(c.Packs); got != 38 {
		t.Errorf("packs = %d, want 38", got)
	}
	var english []string
	for _, p := range c.Packs {
		if p.English {
			english = append(english, p.ID)
		}
	}
	if want := []string{"en-es-it-pt", "en-fa", "en-km", "en-ru-uk", "uz"}; !slices.Equal(english, want) {
		t.Errorf("packs with English = %v, want %v", english, want)
	}
	i := slices.IndexFunc(c.Packs, func(p Pack) bool { return p.ID == "en-ru-uk" })
	if i < 0 {
		t.Fatal("no en-ru-uk pack")
	}
	var codes []string
	for _, l := range c.Packs[i].Languages {
		codes = append(codes, l.Code+":"+l.Name)
	}
	if want := []string{"en:English", "ru:русский", "uk:українська"}; !slices.Equal(codes, want) {
		t.Errorf("en-ru-uk languages = %v, want %v", codes, want)
	}
	if got := c.URL(c.LID); !strings.HasSuffix(got, "/resolve/"+c.Revision+"/models/tinylid.bin.gz") {
		t.Errorf("lid URL = %s", got)
	}
}

func TestParseRefusesABrokenCatalog(t *testing.T) {
	for name, breakIt := range map[string]func(*Catalog){
		"short revision":       func(c *Catalog) { c.Revision = "0b8ad96" },
		"no lid hash":          func(c *Catalog) { c.LID.SHA256 = "" },
		"repeated id":          func(c *Catalog) { c.Packs = append(c.Packs, c.Packs[0]) },
		"file of another pack": func(c *Catalog) { c.Packs[0].File.File = c.Packs[1].File.File },
		"truncated hash":       func(c *Catalog) { c.Packs[0].SHA256 = c.Packs[0].SHA256[:62] },
		"zero size":            func(c *Catalog) { c.Packs[0].Size = 0 },
		"no languages":         func(c *Catalog) { c.Packs[0].Languages = nil },
		"nameless language":    func(c *Catalog) { c.Packs[0].Languages[0].Name = "" },
		"english flag":         func(c *Catalog) { c.Packs[0].English = !c.Packs[0].English },
	} {
		t.Run(name, func(t *testing.T) {
			c, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			breakIt(c)
			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parse(data); err == nil {
				t.Error("parse accepted it")
			}
		})
	}
}
