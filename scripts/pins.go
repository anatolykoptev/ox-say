// Package scripts gives Go code the model pins the installer scripts hold, so no pin is written twice.
package scripts

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
)

//go:embed fetch-models.sh
var fetchModels string

// Pin is one downloadable file: where it is, what it hashes to and how long it is.
type Pin struct {
	File, URL, SHA256 string
	Size              int64
}

func shellVar(name string) string {
	m := regexp.MustCompile(`(?m)^` + name + `=(\S+)$`).FindStringSubmatch(fetchModels)
	if m == nil {
		return ""
	}
	return m[1]
}

// GigaAM is the GigaAM model fetch-models.sh installs with --with-gigaam.
func GigaAM() (Pin, error) {
	p := Pin{File: shellVar("gigaam_file"), SHA256: shellVar("gigaam_sha256")}
	base := shellVar("gigaam")
	size, err := strconv.ParseInt(shellVar("gigaam_bytes"), 10, 64)
	if base == "" || p.File == "" || len(p.SHA256) != 64 || err != nil || size <= 0 {
		return Pin{}, fmt.Errorf("fetch-models.sh does not pin GigaAM")
	}
	p.URL, p.Size = base+"/"+p.File, size
	return p, nil
}
