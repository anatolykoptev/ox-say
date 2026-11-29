package meeting

import (
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Grounding: a number the model reports must occur in the chunk it was written from, or its line is dropped. Only
// numeric values are compared. A number is never bound into a date or a time, and month names play no role: binding
// them dropped real facts whenever punctuation or a neighbouring number confused it (a missed drop costs a wrong
// month; a false drop costs the fact). The writing of one value is forgiven: leading zeros, thousands grouping, and
// the decimal separator.

const groupDigits = 3 // a thousands group after the first

var (
	digitRun   = regexp.MustCompile(`\d+`)
	valueToken = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	separator  = regexp.MustCompile(`[.,]`)
)

// valueNeed is one number of a candidate line: its whole value ("3.14", with the separator normalized) or, when
// the token has separators ("9.30", "03.06.2026"), all of its parts as values of their own ("9" and "30").
type valueNeed struct {
	whole string
	parts []string
}

// parseValues reads the numbers of s. NFKC turns NBSP, thin and narrow spaces into plain ones.
func parseValues(s string) (need []valueNeed, have []string) {
	s = collapseGroups(norm.NFKC.String(s))
	for _, tok := range valueToken.FindAllString(s, -1) {
		parts := separator.Split(tok, -1)
		n := valueNeed{whole: trimZeros(parts[0])}
		for _, p := range parts[1:] {
			n.whole += "." + p
		}
		if len(parts) > 1 {
			for _, p := range parts {
				n.parts = append(n.parts, trimZeros(p))
			}
		}
		need = append(need, n)
		have = append(have, n.whole)
		have = append(have, n.parts...)
	}
	return need, have
}

func trimZeros(digits string) string {
	if t := strings.TrimLeft(digits, "0"); t != "" {
		return t
	}
	return "0"
}

// collapseGroups removes the spaces inside a thousands-grouped number: a group of one to three digits followed by
// groups of exactly three ("120 000", "1 200 000"). Other digit runs stay apart, so "3 14" is not "314".
func collapseGroups(s string) string {
	runs := digitRun.FindAllStringIndex(s, -1)
	var b strings.Builder
	pos := 0
	for i := 0; i+1 < len(runs); i++ {
		a, n := runs[i], runs[i+1]
		startsLikeGroup := a[1]-a[0] <= groupDigits && (a[0] == 0 || !strings.ContainsRune(".,", rune(s[a[0]-1])))
		if startsLikeGroup && s[a[1]:n[0]] == " " && n[1]-n[0] == groupDigits {
			b.WriteString(s[pos:a[1]])
			pos = n[0]
		}
	}
	b.WriteString(s[pos:])
	return b.String()
}

// groundNumbers keeps only the lines whose numbers all occur in the chunk. A line without digits is kept.
func groundNumbers(lines []string, idx textIndex) []string {
	var out []string
	for _, line := range lines {
		if grounded(line, idx) {
			out = append(out, line)
		}
	}
	return out
}

// groundWhen keeps a date or time only when every number in it occurs in the chunk.
func groundWhen(when string, idx textIndex) string {
	if !grounded(when, idx) {
		return ""
	}
	return when
}

func grounded(s string, idx textIndex) bool {
	need, _ := parseValues(s)
	for _, n := range need {
		if !idx.facts[n.whole] && !allPresent(n.parts, idx.facts) {
			return false
		}
	}
	return true
}

// allPresent: parts is not empty and every part is a key of have.
func allPresent(parts []string, have map[string]bool) bool {
	for _, p := range parts {
		if !have[p] {
			return false
		}
	}
	return len(parts) > 0
}
