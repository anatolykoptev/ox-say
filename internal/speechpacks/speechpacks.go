// Package speechpacks is the catalog of TinyASR language packs: which pack covers which language, where its file
// is and what its bytes must hash to. catalog.json is generated from the model repository (see gen), never edited
// by hand. Nothing here downloads anything.
package speechpacks

import (
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/text/language"
)

//go:generate go run ./gen -out catalog.json

//go:embed catalog.json
var catalogJSON []byte

// Catalog is the content of catalog.json. All files are at one revision of one repository.
type Catalog struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	License  string `json:"license"`
	// LID is tinylid, the language identification model the engine takes with --lid.
	LID   File   `json:"lid"`
	Packs []Pack `json:"packs"`
}

// File is one gzip-compressed model file of the repository.
type File struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Pack is one language pack.
type Pack struct {
	ID string `json:"id"`
	File
	// English reports that the pack recognizes English itself; without it English speech goes to the main model.
	English   bool       `json:"english"`
	Languages []Language `json:"languages"`
}

// Language is one language (or written variant) of a pack.
type Language struct {
	// Code is the pack's own code, the value of the engine's --language.
	Code string `json:"code"`
	// Tag is the BCP 47 tag of the language, what a system language preference is matched against.
	Tag string `json:"tag"`
	// Name is the language's own name for itself.
	Name string `json:"name"`
}

// URL is where f is downloaded from.
func (c *Catalog) URL(f File) string {
	return "https://huggingface.co/" + c.Repo + "/resolve/" + c.Revision + "/" + f.File
}

// Load returns the embedded catalog, validated.
func Load() (*Catalog, error) { return parse(catalogJSON) }

func parse(data []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("speech pack catalog: %w", err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("speech pack catalog: %w", err)
	}
	return &c, nil
}

func (c *Catalog) validate() error {
	if c.Repo == "" || !isHex(c.Revision, 20) || c.License == "" {
		return errors.New("repo, a 40-digit revision and license are required")
	}
	if err := c.LID.validate(); err != nil {
		return fmt.Errorf("lid: %w", err)
	}
	if len(c.Packs) == 0 {
		return errors.New("no packs")
	}
	seen := map[string]bool{}
	for _, p := range c.Packs {
		if p.ID == "" || seen[p.ID] {
			return fmt.Errorf("pack id %q is empty or repeated", p.ID)
		}
		seen[p.ID] = true
		if p.File.File != "models/"+p.ID+".tzf.gz" {
			return fmt.Errorf("pack %s: file %q does not match its id", p.ID, p.File.File)
		}
		if err := p.File.validate(); err != nil {
			return fmt.Errorf("pack %s: %w", p.ID, err)
		}
		if len(p.Languages) == 0 {
			return fmt.Errorf("pack %s: no languages", p.ID)
		}
		for _, l := range p.Languages {
			if _, err := language.Parse(l.Tag); err != nil || l.Code == "" || l.Name == "" {
				return fmt.Errorf("pack %s: language %+v needs a code, a BCP 47 tag and a name", p.ID, l)
			}
		}
		if english := slices.ContainsFunc(p.Languages, func(l Language) bool { return l.Code == "en" }); english != p.English {
			return fmt.Errorf("pack %s: english is %v but its languages say %v", p.ID, p.English, english)
		}
	}
	return nil
}

func (f File) validate() error {
	if f.File == "" || f.Size <= 0 || !isHex(f.SHA256, 32) {
		return fmt.Errorf("file %q needs a positive size and a sha256", f.File)
	}
	return nil
}

func isHex(s string, bytes int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == bytes
}
