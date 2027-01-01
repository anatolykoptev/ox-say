// Command gen writes the speech pack catalog from the model repository at the pinned revision: sizes and hashes
// from the repository's file listing, each pack's language codes from the head of the pack file itself, and each
// language's own name from the Unicode CLDR locale data. Run with `go generate ./internal/speechpacks`.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/language"

	"github.com/anatolykoptev/ox-say/internal/speechpacks"
)

const (
	repo     = "TelegramMessenger/TinyASR"
	revision = "0b8ad96c026b90e3d47e20fa2b3d7b0c87a68239"
	license  = "Apache-2.0"

	lidFile     = "models/tinylid.bin.gz"
	cldrVersion = "49.1.0"
	// headBytes of a compressed pack hold more than its settings, which come before the first weight.
	headBytes = 64 << 10
)

// tags maps the pack codes that are not BCP 47 tags, or not the tag a system preference uses.
var tags = map[string]string{
	"sr_latn":          "sr-Latn",
	"no-Bokmål":        "nb",
	"no-Nynorsk":       "nn",
	"ku-Kurmanji":      "ku",
	"ku-Sorani":        "ckb",
	"ar-Levantine":     "ar",
	"ar-Gulf":          "ar",
	"uz-Latin-Russian": "uz-Latn",
}

func main() {
	out := flag.String("out", "catalog.json", "file to write")
	flag.Parse()
	if err := run(context.Background(), *out); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	var tree []struct {
		Path string `json:"path"`
		LFS  struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"lfs"`
	}
	listing, err := get(ctx, "https://huggingface.co/api/models/"+repo+"/tree/"+revision+"/models", "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(listing, &tree); err != nil {
		return fmt.Errorf("file listing: %w", err)
	}

	names := ownNames{}
	c := speechpacks.Catalog{Repo: repo, Revision: revision, License: license}
	for _, e := range tree {
		f := speechpacks.File{File: e.Path, Size: e.LFS.Size, SHA256: e.LFS.OID}
		if e.Path == lidFile {
			c.LID = f
		}
		id, ok := strings.CutSuffix(strings.TrimPrefix(e.Path, "models/"), ".tzf.gz")
		if !ok {
			continue
		}
		head, err := get(ctx, c.URL(f), fmt.Sprintf("bytes=0-%d", headBytes-1))
		if err != nil {
			return err
		}
		codes, err := packLanguages(head)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Path, err)
		}
		p := speechpacks.Pack{ID: id, File: f, English: slices.Contains(codes, "en")}
		for _, code := range codes {
			tag := code
			if t, ok := tags[code]; ok {
				tag = t
			}
			name, err := names.of(ctx, tag)
			if err != nil {
				return fmt.Errorf("%s: language %q: %w", e.Path, code, err)
			}
			p.Languages = append(p.Languages, speechpacks.Language{Code: code, Tag: tag, Name: name})
		}
		c.Packs = append(c.Packs, p)
	}
	slices.SortFunc(c.Packs, func(a, b speechpacks.Pack) int { return strings.Compare(a.ID, b.ID) })

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(data, '\n'), 0o644)
}

func get(ctx context.Context, url, byteRange string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	want := http.StatusOK
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
		want = http.StatusPartialContent
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != want {
		return nil, &statusError{url: url, code: res.StatusCode}
	}
	return io.ReadAll(io.LimitReader(res.Body, 1<<20))
}

type statusError struct {
	url  string
	code int
}

func (e *statusError) Error() string { return fmt.Sprintf("GET %s: HTTP %d", e.url, e.code) }

// ownNames caches CLDR's language name lists, one per locale.
type ownNames map[string]map[string]string

// of returns the name a language gives itself: from its own locale (with the script when the tag names one, so that
// Traditional Chinese is written in Traditional characters), falling back to the plain language.
func (n ownNames) of(ctx context.Context, tag string) (string, error) {
	t, err := language.Parse(tag)
	if err != nil {
		return "", err
	}
	base, _ := t.Base()
	keys := []string{base.String()}
	if script, conf := t.Script(); conf == language.Exact {
		keys = append([]string{base.String() + "-" + script.String()}, keys...)
	}
	for _, locale := range keys {
		list, err := n.locale(ctx, locale)
		if err != nil {
			return "", err
		}
		for _, k := range keys {
			if name := list[k]; name != "" {
				return name, nil
			}
		}
	}
	return "", fmt.Errorf("CLDR %s has no own name for %q", cldrVersion, tag)
}

// locale returns CLDR's language names as written in locale; an empty list when CLDR has no such locale.
func (n ownNames) locale(ctx context.Context, locale string) (map[string]string, error) {
	if list, ok := n[locale]; ok {
		return list, nil
	}
	data, err := get(ctx, "https://raw.githubusercontent.com/unicode-org/cldr-json/"+cldrVersion+
		"/cldr-json/cldr-localenames-full/main/"+locale+"/languages.json", "")
	var status *statusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		n[locale] = map[string]string{}
		return n[locale], nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Main map[string]struct {
			Names struct {
				Languages map[string]string `json:"languages"`
			} `json:"localeDisplayNames"`
		} `json:"main"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("CLDR %s: %w", locale, err)
	}
	n[locale] = doc.Main[locale].Names.Languages
	return n[locale], nil
}

// packLanguages reads the language codes from the start of a gzip-compressed TZF3 (or later) file: the magic,
// the integer settings, then the text settings, "lang.K" holding the code of language K.
func packLanguages(head []byte) ([]string, error) {
	zr, err := gzip.NewReader(bytes.NewReader(head))
	if err != nil {
		return nil, err
	}
	var failed error
	read := func(n int) []byte {
		b := make([]byte, n)
		if failed == nil {
			_, failed = io.ReadFull(zr, b)
		}
		return b
	}
	count := func() int {
		n := binary.LittleEndian.Uint32(read(4))
		if failed == nil && n > 4096 {
			failed = errors.New("implausible setting count")
		}
		if failed != nil {
			return 0
		}
		return int(n)
	}
	str := func() string { return string(read(int(binary.LittleEndian.Uint16(read(2))))) }

	if magic := string(read(4)); failed != nil || magic < "TZF3" || magic > "TZF7" {
		return nil, errors.New("not a TZF3 to TZF7 model file")
	}
	ints := map[string]uint32{}
	for range count() {
		k := str()
		ints[k] = binary.LittleEndian.Uint32(read(4))
	}
	text := map[string]string{}
	for range count() {
		k := str()
		text[k] = str()
	}
	if failed != nil {
		return nil, fmt.Errorf("settings: %w", failed)
	}
	var codes []string
	for k := range ints["n_langs"] {
		code := text[fmt.Sprintf("lang.%d", k)]
		if code == "" {
			return nil, fmt.Errorf("language %d has no code", k)
		}
		codes = append(codes, code)
	}
	if len(codes) == 0 {
		return nil, errors.New("no languages")
	}
	return codes, nil
}
